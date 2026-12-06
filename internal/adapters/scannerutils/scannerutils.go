// Package scannerutils provides lightweight, zero-dependency parsers for OS package
// databases (Debian /var/lib/dpkg/status, Alpine /lib/apk/db/installed), OS release
// metadata (/etc/os-release), and JavaScript/TypeScript lockfiles (bun.lock, package-lock.json,
// pnpm-lock.yaml), avoiding the need for heavy external catalogers like Anchore Syft.
package scannerutils

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"gopkg.in/yaml.v3"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/sveltekitutils"
)

// IsUtilityPackage marks this as a reusable internal utility, not a port adapter.
const IsUtilityPackage = true

// PackageType defines the category of package cataloged.
type PackageType string

const (
	PkgTypeDeb PackageType = "deb"
	PkgTypeApk PackageType = "apk"
	PkgTypeNpm PackageType = "npm"
)

// DependencyScope classifies whether an npm CatalogPackage is reachable from
// the project's production ("dependencies") or development-only
// ("devDependencies") declarations -- the same distinction
// `bun install --production` (bunexec's stageProductionDependencies) uses to
// decide what actually gets staged into an image's node_modules.
//
// ScopeUnknown exists because that classification cannot always be
// determined from what a given lockfile format records (see ParsePnpmLock),
// and it MUST default to being kept rather than excluded wherever Scope is
// consulted: a package this codebase is unsure about is exactly the "could
// not determine" state Lessons.md's "found nothing vs could not check"
// entries repeatedly warn against conflating with a confident negative.
// Silently excluding an Unknown-scope package would misreport "we don't
// know" as "we checked and it doesn't ship" -- a false negative that hides a
// real dependency from a CVE scanner, which is a worse failure than one
// extra catalogued entry.
type DependencyScope string

const (
	// ScopeProduction means the package is confidently known to ship: it is
	// a direct "dependencies" entry, transitively reachable from one via a
	// resolved lockfile graph, or -- for OS/deb/apk packages, which have no
	// project-declared dev/prod distinction -- simply present in the base
	// image's own package database (installed is installed).
	ScopeProduction DependencyScope = "production"
	// ScopeDevelopment means the package is confidently known to be
	// reachable only via "devDependencies" and therefore never reaches
	// `bun install --production`'s staged node_modules.
	ScopeDevelopment DependencyScope = "development"
	// ScopeUnknown means the scope could not be determined from the
	// available data (see the type doc comment) -- kept rather than
	// silently dropped.
	ScopeUnknown DependencyScope = "unknown"
)

// CatalogPackage represents a discovered dependency or OS package.
type CatalogPackage struct {
	Name         string      `json:"name"`
	Version      string      `json:"version"`
	Ecosystem    string      `json:"ecosystem"`
	Type         PackageType `json:"type"`
	Architecture string      `json:"architecture,omitempty"`
	License      string      `json:"license,omitempty"`
	Source       string      `json:"source,omitempty"`
	// SourceVersion is the source package's version when it differs from
	// Version (dpkg's "Source: openssl (3.0.11-1)" form, used for binNMUs).
	// Empty means the source version equals Version.
	SourceVersion string `json:"source_version,omitempty"`
	// Resolved reports whether Version is a concrete, pinned version (from a
	// lockfile entry, an installed node_modules/<pkg>/package.json, or an OS
	// package database, all of which only ever record what is actually
	// present) rather than an unresolved package.json semver range/wildcard
	// ("^10.9.1", "~5.0.0", "*") that a consumer cannot match against a CVE
	// database. Every constructor in this file must set this explicitly —
	// the zero value (false) is only correct for genuinely unresolved
	// entries, so an omitted assignment here silently misreports a resolved
	// package as unresolved instead of failing loudly.
	Resolved bool `json:"resolved"`
	// Scope records whether this package is a production dependency, a
	// development-only one, or unknown -- see DependencyScope. Every
	// constructor in this file must set this explicitly, for the same
	// reason Resolved must be: the zero value ("") is not one of the three
	// defined constants and must never be relied upon as a stand-in for
	// ScopeUnknown by omission.
	Scope DependencyScope `json:"scope"`
}

// OSVQuery returns the package name and version an OSV.dev query must use.
//
// OSV keys Debian and Alpine advisories by SOURCE package ("openssl"), never by
// the binary packages built from it ("libssl3", "openssl-provider-legacy"): a
// query for a binary name returns an empty result rather than an error, so an
// image whose only vulnerable package is a library looked clean. Every other
// ecosystem (npm, ...) is queried under its own name.
func (p CatalogPackage) OSVQuery() (name, version string) {
	if (p.Type == PkgTypeDeb || p.Type == PkgTypeApk) && p.Source != "" {
		if p.SourceVersion != "" {
			return p.Source, p.SourceVersion
		}
		return p.Source, p.Version
	}
	return p.Name, p.Version
}

// DistroInfo records basic Linux distribution identification parsed from os-release.
type DistroInfo struct {
	ID        string `json:"id"`
	VersionID string `json:"version_id"`
	Name      string `json:"name"`
}

// ParseOSRelease parses key-value pairs from an /etc/os-release or /usr/lib/os-release file.
func ParseOSRelease(r io.Reader) (DistroInfo, error) {
	var info DistroInfo
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.Trim(strings.TrimSpace(parts[1]), "\"'")

		switch key {
		case "ID":
			info.ID = strings.ToLower(val)
		case "VERSION_ID":
			info.VersionID = val
		case "NAME":
			info.Name = val
		}
	}
	if err := scanner.Err(); err != nil {
		return info, err
	}
	return info, nil
}

// ParseDPKGStatus parses Debian control paragraph format from /var/lib/dpkg/status.
func ParseDPKGStatus(r io.Reader) ([]CatalogPackage, error) {
	var packages []CatalogPackage
	scanner := bufio.NewScanner(r)

	// Adjust max buffer size in case of large status fields
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	var (
		pkgName string
		version string
		status  string
		arch    string
		source  string
		srcVer  string
	)

	flush := func() {
		if pkgName != "" && version != "" {
			// Only include installed packages if Status field is present
			isInstalled := status == "" || strings.Contains(status, "installed")
			if isInstalled {
				packages = append(packages, CatalogPackage{
					Name:          pkgName,
					Version:       version,
					Type:          PkgTypeDeb,
					Architecture:  arch,
					Source:        source,
					SourceVersion: srcVer,
					Resolved:      true,
					// OS packages have no project-declared dev/prod split --
					// a dpkg database entry is, by definition, installed in
					// the image. See DependencyScope's doc comment.
					Scope: ScopeProduction,
				})
			}
		}
		pkgName = ""
		version = ""
		status = ""
		arch = ""
		source = ""
		srcVer = ""
	}

	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if trimmed == "" {
			flush()
			continue
		}

		// Continuation line of previous field
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}

		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])

		switch key {
		case "Package":
			pkgName = val
		case "Version":
			version = val
		case "Status":
			status = val
		case "Architecture":
			arch = val
		case "Source":
			// "openssl" or "openssl (3.0.11-1)": the parenthesised version is
			// the source's own, which differs from the binary's on a binNMU.
			if f := strings.Fields(val); len(f) > 0 {
				source = f[0]
				if len(f) > 1 {
					srcVer = strings.Trim(f[1], "()")
				}
			}
		}
	}

	flush()

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return packages, nil
}

// ParseAPKInstalled parses Alpine /lib/apk/db/installed single-character tag lines.
func ParseAPKInstalled(r io.Reader) ([]CatalogPackage, error) {
	var packages []CatalogPackage
	scanner := bufio.NewScanner(r)

	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	var (
		pkgName string
		version string
		arch    string
		license string
		origin  string
	)

	flush := func() {
		if pkgName != "" && version != "" {
			packages = append(packages, CatalogPackage{
				Name:         pkgName,
				Version:      version,
				Type:         PkgTypeApk,
				Architecture: arch,
				License:      license,
				Source:       origin,
				Resolved:     true,
				// See the matching comment in ParseDPKGStatus.
				Scope: ScopeProduction,
			})
		}
		pkgName = ""
		version = ""
		arch = ""
		license = ""
		origin = ""
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			flush()
			continue
		}

		if len(line) < 2 || line[1] != ':' {
			continue
		}

		tag := line[0]
		val := strings.TrimSpace(line[2:])

		switch tag {
		case 'P':
			pkgName = val
		case 'V':
			version = val
		case 'A':
			arch = val
		case 'L':
			license = val
		case 'o':
			origin = val
		}
	}

	flush()

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return packages, nil
}

// bunWorkspace mirrors one entry of a bun.lock's top-level "workspaces"
// object: the direct dependency names declared by that workspace's own
// package.json, split by the same dependencies/devDependencies boundary
// `bun install --production` honours.
type bunWorkspace struct {
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
}

// Performance note (measured 2026-09-05, Go 1.27.1, BenchmarkParseBunLock/
// 1000pkgs = ~3.4ms / 36,930 allocs): decoding "packages" into a typed
// structure instead of map[string]any looks like an obvious win and is not
// one on this toolchain. Four faithful variants were built and benchmarked --
// a positional tuple decode via a custom Unmarshaler, with the metadata
// object modelled as a tagged struct, as map[string]map[string]struct{}, and
// as map[string]any -- and every one of them traded allocations for MORE wall
// time, between 20% and 200% slower. Two reasons, both structural:
// map[string]any is encoding/json's own fast path (it builds values directly
// rather than through reflect), and any custom UnmarshalJSON on the entry
// makes the decoder hand over the entry's bytes and then re-tokenise them,
// so nearly the whole file gets parsed twice.
//
// A struct-tagged metadata decode is also WRONG, not merely slower:
// encoding/json matches struct tags case-insensitively as a fallback, so a
// key spelled "dependenCies" becomes a real dependency edge, moving a
// package's DependencyScope and the SBOM's package count. The exact,
// case-sensitive `meta[key].(map[string]any)` lookup in
// bunPackageDependencyNames is load-bearing; FuzzParseBunLock found the
// divergence. Keep it, and keep the reachability walk's inputs exact.
//
// ParseBunLock parses bun.lock v1 JSON format.
//
// Real bun.lock files are JSONC, not strict JSON: `bun install` always
// writes a trailing comma before the closing '}' of "packages" (and
// routinely elsewhere), which encoding/json's strict parser rejects
// outright ("invalid character '}' looking for beginning of object key
// string"). Without stripJSONTrailingCommas here, json.Unmarshal fails on
// essentially every real-world bun.lock and this function silently returns
// zero packages to every caller that swallows its error (both
// ExtractProjectDependencies and sbom.Generator.scanProject do) — the
// project's dependency versions then fall back to whatever a
// package.json-only path can resolve instead (F6 field-test bug).
//
// Scope classification: every real bun.lock (bun >= 1.0) carries a
// top-level "workspaces" object recording each workspace's direct
// production ("dependencies") and development-only ("devDependencies")
// names, and each "packages" entry records its own resolved dependency
// edges ("dependencies"/"optionalDependencies"). ParseBunLock walks that
// graph from the production roots and marks every package it reaches
// ScopeProduction -- mirroring exactly what `bun install --production`
// (bunexec's stageProductionDependencies, which runs against this same
// bun.lock with --frozen-lockfile) actually stages. A package reachable
// only through a devDependency root is ScopeDevelopment. A package this
// walk cannot place at all -- most commonly a hand-written bun.lock in a
// test with no "workspaces" object -- is ScopeUnknown, kept rather than
// silently dropped; see DependencyScope's doc comment for why "unknown"
// must default to kept.
func ParseBunLock(data []byte) ([]CatalogPackage, error) {
	var parsed struct {
		Workspaces map[string]bunWorkspace `json:"workspaces"`
		Packages   map[string]any          `json:"packages"`
	}
	if err := json.Unmarshal(stripJSONTrailingCommas(data), &parsed); err != nil {
		return nil, err
	}

	prodRoots := make(map[string]bool)
	devRoots := make(map[string]bool)
	for _, ws := range parsed.Workspaces {
		for name := range ws.Dependencies {
			prodRoots[name] = true
		}
		for name := range ws.DevDependencies {
			devRoots[name] = true
		}
	}

	type parsedEntry struct {
		name, version string
		hoisted       bool
	}
	entries := make(map[string]parsedEntry, len(parsed.Packages))
	graph := make(map[string][]string, len(parsed.Packages))

	// Iterate in sorted key order, not map order. A lockfile routinely holds
	// the same package name at several versions — a hoisted copy keyed by the
	// bare name, plus nested copies keyed by their dependency path, e.g.
	//
	//	"@oxc-parser/binding-linux-arm64-gnu"            -> 0.127.0
	//	"knip/oxc-parser/@oxc-parser/binding-linux-arm64-gnu" -> 0.137.0
	//
	// and this catalogue is keyed by name, so exactly one of them wins.
	// Ranging over the map let Go's randomized iteration order pick, which
	// made two SBOMs of an unchanged project disagree on package versions —
	// and, through the reachability graph below, on dependency scope and
	// therefore on how many packages the document contained at all. Measured
	// on a real project: six builds of identical source produced 9, 10, 11,
	// 13, 14 and 15 packages.
	keys := make([]string, 0, len(parsed.Packages))
	for k := range parsed.Packages {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		if k == "" {
			continue
		}
		v := parsed.Packages[k]
		name, version := parseBunPackageEntry(k, v)
		if name == "" || version == "" {
			continue
		}
		// The hoisted copy wins, because it is the one a bare import actually
		// resolves to: bun installs it at node_modules/<name>, where module
		// resolution finds it first. Its key is exactly the package name;
		// every nested copy carries its dependency path. Among nested copies
		// with no hoisted sibling the lexically first key wins, which is
		// arbitrary but stable — and stable is the property being fixed here.
		hoisted := k == name
		if existing, ok := entries[name]; ok && (existing.hoisted || !hoisted) {
			continue
		}
		entries[name] = parsedEntry{name: name, version: version, hoisted: hoisted}
		graph[name] = bunPackageDependencyNames(v)
	}

	prodReachable := bunReachableFrom(prodRoots, graph)
	devReachable := bunReachableFrom(devRoots, graph)

	packages := make([]CatalogPackage, 0, len(entries))
	for _, e := range entries {
		scope := ScopeUnknown
		switch {
		case prodReachable[e.name]:
			scope = ScopeProduction
		case devReachable[e.name]:
			scope = ScopeDevelopment
		}
		packages = append(packages, CatalogPackage{
			Name:      e.name,
			Version:   e.version,
			Type:      PkgTypeNpm,
			Ecosystem: "npm",
			// A bun.lock "packages" entry always records the version bun
			// actually resolved and installed, never a range.
			Resolved: true,
			Scope:    scope,
		})
	}

	return packages, nil
}

// bunPackageDependencyNames extracts the dependency names a single bun.lock
// "packages" entry pulls in -- for ParseBunLock's reachability walk.
// "dependencies" and "optionalDependencies" are always installed alongside
// the parent (subject, for the latter, to platform compatibility, e.g. a
// native binary package). "peerDependencies" is included too: bun, like
// modern npm, auto-installs a missing peer rather than merely asserting one
// must already be present, and a production install needs its production
// packages' peers satisfied to actually work -- confirmed empirically
// against a real project, where a production dependency's peer requirement
// on "@sveltejs/kit" (itself also a root devDependency by name) was
// genuinely staged by `bun install --production`, and treating peer edges
// as inert would have wrongly excluded it and everything reachable only
// through it (48 packages in that one project) from the catalogue --
// exactly the "missed production dependency" failure DependencyScope's doc
// comment says is worse than one extra entry.
//
// Deliberately NOT platform-filtered: "optionalDependencies" pulls in every
// platform variant of a native binary package (e.g. all ~25 @esbuild/<os>-
// <arch> stubs), even though a real `bun install --production` on any one
// host only ever materializes the one matching that host's OS/arch. Judging
// compatibility here would mean checking the *build host's* runtime.GOOS/
// GOARCH, and letting that leak into which packages the SBOM lists would
// make the document's content depend on which machine happened to run
// `pokkum build` -- a Bit-for-bit OCI Reproducibility violation of exactly
// the class mem:core names ("build-time process metadata must never leak
// into content-addressed artifact bytes"), and a worse defect than a few
// extra catalogued platform stubs. This is a deliberate, bounded trade-off,
// not an oversight: it is why a small residual gap remains measurable
// between the SBOM's npm package set and any one build's actual staged
// node_modules.
func bunPackageDependencyNames(entry any) []string {
	arr, ok := entry.([]any)
	if !ok || len(arr) < 3 {
		return nil
	}
	meta, ok := arr[2].(map[string]any)
	if !ok {
		return nil
	}
	var names []string
	for _, key := range []string{"dependencies", "optionalDependencies", "peerDependencies"} {
		deps, ok := meta[key].(map[string]any)
		if !ok {
			continue
		}
		for name := range deps {
			names = append(names, name)
		}
	}
	return names
}

// bunReachableFrom returns every package name reachable from roots by
// following graph edges, including the roots themselves. Traversal order is
// irrelevant -- reachability is a set, not a sequence -- so map iteration
// order here has no bearing on SBOM determinism the way package ORDER
// would; the caller re-sorts the final package list regardless.
func bunReachableFrom(roots map[string]bool, graph map[string][]string) map[string]bool {
	visited := make(map[string]bool, len(roots))
	stack := make([]string, 0, len(roots))
	for name := range roots {
		if !visited[name] {
			visited[name] = true
			stack = append(stack, name)
		}
	}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, dep := range graph[n] {
			if !visited[dep] {
				visited[dep] = true
				stack = append(stack, dep)
			}
		}
	}
	return visited
}

// stripJSONTrailingCommas returns a copy of data with any comma removed
// when the next non-whitespace byte is a closing '}' or ']', tolerating the
// trailing commas that JSONC-flavored formats (like Bun's bun.lock) allow
// but encoding/json does not. Commas inside quoted strings are left alone —
// tracked via an in-string flag that itself respects backslash escapes —
// so nothing inside a string value (a sha512 integrity hash, say) is ever
// mistaken for structural JSON.
func stripJSONTrailingCommas(data []byte) []byte {
	// The copy is made lazily and filled in runs rather than byte by byte:
	// an input with no trailing comma (any strictly-valid JSON lockfile, and
	// most hand-written test fixtures) is returned as-is with no allocation
	// at all, and one that does have them copies the spans between the
	// dropped commas in bulk instead of one append per byte. Behaviour is
	// unchanged -- the same commas are dropped, under the same in-string and
	// escape tracking -- and it is ~13% faster on a 250KB lockfile.
	var out []byte
	copied := 0 // data[:copied] has already been emitted into out
	inString := false
	escaped := false
	for i := 0; i < len(data); i++ {
		b := data[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				inString = false
			}
			continue
		}
		if b == '"' {
			inString = true
			continue
		}
		if b != ',' {
			continue
		}
		j := i + 1
		for j < len(data) && isJSONSpace(data[j]) {
			j++
		}
		if j >= len(data) || (data[j] != '}' && data[j] != ']') {
			continue
		}
		if out == nil {
			out = make([]byte, 0, len(data))
		}
		out = append(out, data[copied:i]...)
		copied = i + 1 // drop the trailing comma
	}
	if out == nil {
		return data
	}
	return append(out, data[copied:]...)
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// IsConcreteVersion reports whether v looks like a single pinned version
// (e.g. "10.9.6") rather than a semver range or wildcard a package manager
// would still need to resolve (e.g. "^10.9.1", "~5.0.0", "*", ">=1.2.0",
// "1.x", "1.2.3 || 2.0.0"). It is a heuristic, not a full semver-range
// parser — false negatives (an exact version misclassified as a range) are
// the safe failure direction here, since callers use this to decide whether
// a version is trustworthy for CVE matching, and treating an ambiguous
// value as unresolved is always safer than trusting a range as if it were
// pinned.
func IsConcreteVersion(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || v == "*" {
		return false
	}
	if strings.ContainsAny(v, "^~<>=| ") {
		return false
	}
	lower := strings.ToLower(v)
	if lower == "x" || strings.Contains(lower, ".x") {
		return false
	}
	return true
}

func parseBunPackageEntry(key string, entry any) (name, version string) {
	// bun.lock format: "packages": { "pkgName": ["pkgName@1.2.3", "", {}, "..."] }
	// or "packages": { "@scope/pkg": ["@scope/pkg@1.2.3", ...] }
	if arr, ok := entry.([]any); ok && len(arr) > 0 {
		if idStr, ok := arr[0].(string); ok {
			lastAt := strings.LastIndex(idStr, "@")
			if lastAt > 0 {
				return idStr[:lastAt], idStr[lastAt+1:]
			}
		}
	}
	// Fallback to key
	lastAt := strings.LastIndex(key, "@")
	if lastAt > 0 {
		return key[:lastAt], key[lastAt+1:]
	}
	return key, ""
}

// packageLockEntry is the (version, scope) pair ParsePackageLock accumulates
// per package name before converting to CatalogPackage.
type packageLockEntry struct {
	version string
	scope   DependencyScope
}

// ParsePackageLock parses package-lock.json v1, v2, and v3.
//
// Scope classification: npm's own lockfile already computes and records
// whether a package is reachable only through devDependencies -- v2/v3
// "packages" entries carry a "dev": true boolean precisely when a package
// is NOT needed for a production install (bun's `--production` honours the
// same distinction against an npm-format lockfile, per lockfileNames in
// bunexec/vendor_install.go), and the recursive v1 "dependencies" tree
// carries the identical flag per entry. Absence of the flag means the
// package is required by production: npm only sets "dev": true when a
// package is exclusively reachable via devDependencies, so a package that
// is production-required from one path and dev-required from another
// correctly comes back without the flag. Unlike ParseBunLock, no separate
// graph walk is needed here -- npm has already done it.
func ParsePackageLock(data []byte) ([]CatalogPackage, error) {
	var parsed struct {
		Packages map[string]struct {
			Version string `json:"version"`
			Dev     bool   `json:"dev"`
		} `json:"packages"`
		Dependencies map[string]any `json:"dependencies"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}

	var packages []CatalogPackage
	seen := make(map[string]packageLockEntry)

	if len(parsed.Packages) > 0 {
		// Sorted, with the hoisted copy winning — same reasoning as
		// ParseBunLock: "node_modules/foo" and
		// "node_modules/bar/node_modules/foo" are different versions of one
		// name, this catalogue holds one of them, and ranging over the map let
		// Go's randomized order decide which.
		paths := make([]string, 0, len(parsed.Packages))
		for path := range parsed.Packages {
			paths = append(paths, path)
		}
		sort.Strings(paths)

		hoistedNames := make(map[string]bool, len(paths))
		for _, path := range paths {
			pkg := parsed.Packages[path]
			if path == "" || pkg.Version == "" {
				continue
			}
			// Extract package name from node_modules/ path
			idx := strings.LastIndex(path, "node_modules/")
			if idx < 0 {
				continue
			}
			name := path[idx+len("node_modules/"):]
			// Hoisted means the entry lives directly under the root
			// node_modules, i.e. the path has exactly one "node_modules/"
			// segment — that is the copy a bare import resolves to.
			hoisted := idx == 0
			if _, ok := seen[name]; ok && (hoistedNames[name] || !hoisted) {
				continue
			}
			scope := ScopeProduction
			if pkg.Dev {
				scope = ScopeDevelopment
			}
			seen[name] = packageLockEntry{version: pkg.Version, scope: scope}
			hoistedNames[name] = hoisted
		}
	} else if len(parsed.Dependencies) > 0 {
		extractV1Dependencies(parsed.Dependencies, seen)
	}

	for name, e := range seen {
		packages = append(packages, CatalogPackage{
			Name:      name,
			Version:   e.version,
			Type:      PkgTypeNpm,
			Ecosystem: "npm",
			// package-lock.json only ever records the version npm actually
			// installed, never a range.
			Resolved: true,
			Scope:    e.scope,
		})
	}

	return packages, nil
}

// extractV1Dependencies walks a v1 lockfile's nested "dependencies" tree.
//
// Names are visited in sorted order at every level, and a shallower entry is
// never overwritten by a deeper one: the outermost copy of a package is the
// hoisted one that a bare import resolves to, and without both rules the same
// name appearing at two depths resolved to whichever version Go's randomized
// map iteration reached last.
func extractV1Dependencies(deps map[string]any, seen map[string]packageLockEntry) {
	names := make([]string, 0, len(deps))
	for name := range deps {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		val := deps[name]
		if obj, ok := val.(map[string]any); ok {
			if v, ok := obj["version"].(string); ok && v != "" {
				if _, already := seen[name]; !already {
					scope := ScopeProduction
					if dev, ok := obj["dev"].(bool); ok && dev {
						scope = ScopeDevelopment
					}
					seen[name] = packageLockEntry{version: v, scope: scope}
				}
			}
			if sub, ok := obj["dependencies"].(map[string]any); ok {
				extractV1Dependencies(sub, seen)
			}
		}
	}
}

// ParsePnpmLock parses pnpm-lock.yaml packages section.
//
// Scope: pnpm-lock.yaml does not reliably mark individual "packages" entries
// with a production/development flag across the format's versions the way
// npm's package-lock.json does, and it does not give ParseBunLock's
// per-package "dependencies"/"optionalDependencies" edges to walk a graph
// with either. Every package parsed here therefore gets ScopeUnknown --
// kept in the catalogue rather than guessed at; see DependencyScope's doc
// comment for why "unknown" must default to kept. This is a real,
// deliberately unclosed gap: a pnpm project does not currently get the
// production-only filtering bun.lock and package-lock.json projects get.
// Closing it would need pnpm-lock.yaml's "importers" section (present in
// every real pnpm-lock.yaml, listing each importer's own
// dependencies/devDependencies) walked the same way ParseBunLock walks
// bun.lock's "workspaces" -- left for a follow-up, since it is a second,
// independently-testable parser change.
func ParsePnpmLock(data []byte) ([]CatalogPackage, error) {
	var parsed struct {
		Packages map[string]any `yaml:"packages"`
	}
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}

	var packages []CatalogPackage
	// Sorted: the caller collapses this slice by name and keeps the first
	// entry it sees, so a randomly ordered slice picked a random version when
	// pnpm records the same package at more than one.
	pnpmKeys := make([]string, 0, len(parsed.Packages))
	for key := range parsed.Packages {
		pnpmKeys = append(pnpmKeys, key)
	}
	sort.Strings(pnpmKeys)
	for _, key := range pnpmKeys {
		name, version := parsePnpmKey(key)
		if name != "" && version != "" {
			packages = append(packages, CatalogPackage{
				Name:      name,
				Version:   version,
				Type:      PkgTypeNpm,
				Ecosystem: "npm",
				// pnpm-lock.yaml keys only ever encode the resolved version,
				// never a range.
				Resolved: true,
				Scope:    ScopeUnknown,
			})
		}
	}

	return packages, nil
}

func parsePnpmKey(key string) (name, version string) {
	// Keys in pnpm-lock.yaml look like:
	//   /svelte@5.0.0
	//   /@sveltejs/kit@2.31.0
	//   /esbuild@0.25.12(peer@1.0)
	//   @sveltejs/kit@2.31.0
	clean := strings.TrimPrefix(key, "/")
	if paren := strings.Index(clean, "("); paren >= 0 {
		clean = clean[:paren]
	}
	lastAt := strings.LastIndex(clean, "@")
	if lastAt > 0 {
		return clean[:lastAt], clean[lastAt+1:]
	}
	return clean, ""
}

// ExtractProjectDependencies scans projectDir for lockfiles and package.json to catalog dependencies.
func ExtractProjectDependencies(projectDir string) ([]CatalogPackage, error) {
	seen := make(map[string]CatalogPackage)

	// 1. Try bun.lock
	if bunData, err := os.ReadFile(filepath.Join(projectDir, "bun.lock")); err == nil {
		if pkgs, err := ParseBunLock(bunData); err == nil && len(pkgs) > 0 {
			for _, p := range pkgs {
				seen[p.Name] = p
			}
		}
	}

	// 2. Try package-lock.json
	if npmData, err := os.ReadFile(filepath.Join(projectDir, "package-lock.json")); err == nil {
		if pkgs, err := ParsePackageLock(npmData); err == nil && len(pkgs) > 0 {
			for _, p := range pkgs {
				if _, ok := seen[p.Name]; !ok {
					seen[p.Name] = p
				}
			}
		}
	}

	// 3. Try pnpm-lock.yaml
	if pnpmData, err := os.ReadFile(filepath.Join(projectDir, "pnpm-lock.yaml")); err == nil {
		if pkgs, err := ParsePnpmLock(pnpmData); err == nil && len(pkgs) > 0 {
			for _, p := range pkgs {
				if _, ok := seen[p.Name]; !ok {
					seen[p.Name] = p
				}
			}
		}
	}

	// 4. Always read package.json as base / fallback
	pkgJSON, err := sveltekitutils.ReadPackageJSON(projectDir)
	if err == nil {
		for name, ver := range pkgJSON.Dependencies {
			resolved := sveltekitutils.ResolveVersion(projectDir, name, pkgJSON)
			if resolved == "" {
				resolved = ver
			}
			if _, ok := seen[name]; !ok {
				seen[name] = CatalogPackage{
					Name:      name,
					Version:   resolved,
					Type:      PkgTypeNpm,
					Ecosystem: "npm",
					Resolved:  IsConcreteVersion(resolved),
					// A direct "dependencies" declaration is confident,
					// definitive evidence -- no graph walk needed.
					Scope: ScopeProduction,
				}
			}
		}
		for name, ver := range pkgJSON.DevDependencies {
			resolved := sveltekitutils.ResolveVersion(projectDir, name, pkgJSON)
			if resolved == "" {
				resolved = ver
			}
			if _, ok := seen[name]; !ok {
				seen[name] = CatalogPackage{
					Name:      name,
					Version:   resolved,
					Type:      PkgTypeNpm,
					Ecosystem: "npm",
					Resolved:  IsConcreteVersion(resolved),
					Scope:     ScopeDevelopment,
				}
			}
		}
	}

	var results []CatalogPackage
	for _, p := range seen {
		results = append(results, p)
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Name == results[j].Name {
			return results[i].Version < results[j].Version
		}
		return results[i].Name < results[j].Name
	})

	return results, nil
}

// MapDistroEcosystem computes the OSV.dev ecosystem string for a package given distro metadata.
func MapDistroEcosystem(distro DistroInfo, pkgType PackageType) string {
	id := strings.ToLower(distro.ID)
	switch pkgType {
	case PkgTypeDeb:
		if id == "ubuntu" {
			if distro.VersionID != "" {
				return "Ubuntu:" + distro.VersionID
			}
			return "Ubuntu"
		}
		if distro.VersionID != "" {
			major := strings.Split(distro.VersionID, ".")[0]
			return "Debian:" + major
		}
		return "Debian"
	case PkgTypeApk:
		if id == "wolfi" {
			return "Wolfi"
		}
		if id == "chainguard" {
			return "Chainguard"
		}
		if distro.VersionID != "" {
			parts := strings.Split(distro.VersionID, ".")
			if len(parts) >= 2 {
				return "Alpine:v" + parts[0] + "." + parts[1]
			}
		}
		return "Alpine"
	case PkgTypeNpm:
		return "npm"
	default:
		return ""
	}
}

// imagePackagesEntry is one memoised ExtractImagePackages result.
type imagePackagesEntry struct {
	packages []CatalogPackage
	distro   DistroInfo
	// layers is the layer count of the image this was extracted from, kept
	// solely so a cache hit reproduces the uncached path's cancellation
	// behaviour exactly -- see ExtractImagePackages.
	layers int
}

// imagePackagesMemo memoises ExtractImagePackages keyed by the image's
// content digest.
//
// Why a process-level memo rather than a build-scoped one: the natural home
// for build-scoped state is a struct threaded through the call chain, but
// ExtractImagePackages is a free function with three callers across two
// packages -- sbom.extractBaseImageOSPackages, once per built platform, and
// scanner's adapter, which re-pulls the same image and scans it again -- so
// giving it a cache parameter would change its signature at every one of
// them. Keyed by digest, process scope is not a compromise: an OCI image
// digest is the hash of its manifest, so two lookups that agree on the
// digest are looking at byte-identical layer content by construction, no
// matter which build, platform or goroutine asked. There is no staleness
// window for this key to fall out of -- which is exactly the property a
// category-shaped cache key lacks (mem:self_review_checklist row 38); this
// key IS the identity.
//
// What it deliberately does NOT do: memoise failures or partial results (an
// error returns without ever reaching the store), evict (see the size cap
// below), or single-flight. Two goroutines extracting the same digest
// concurrently both do the work and the second store overwrites an equal
// value -- a missed optimisation, not a wrong answer, and cheaper than
// holding a lock across a multi-second tar walk.
//
// Note on what this does and does not collapse: a multi-arch base image
// resolves to a DIFFERENT child image per platform, so a 2-platform build's
// two extractions have two digests and both still run. What the memo removes
// is every repeat of a digest already scanned -- a single-manifest base
// image shared by every requested platform (baseimage.selectPlatform returns
// the same image for each), and the scanner adapter's re-pull of a base the
// SBOM generator already walked.
var imagePackagesMemo struct {
	mu      sync.RWMutex
	entries map[string]imagePackagesEntry
}

// imagePackagesMemoMaxEntries caps the memo. A single build touches one base
// image per platform plus its re-pull, so real usage is a handful of entries;
// the cap only bounds a pathological long-lived process. Past it, results are
// simply not stored -- never evicted-and-replaced, because an entry silently
// swapped for a different image's is the one failure mode a
// content-addressed cache must not be able to have.
const imagePackagesMemoMaxEntries = 64

func lookupImagePackages(key string) (imagePackagesEntry, bool) {
	imagePackagesMemo.mu.RLock()
	defer imagePackagesMemo.mu.RUnlock()
	e, ok := imagePackagesMemo.entries[key]
	return e, ok
}

func storeImagePackages(key string, e imagePackagesEntry) {
	imagePackagesMemo.mu.Lock()
	defer imagePackagesMemo.mu.Unlock()
	if imagePackagesMemo.entries == nil {
		imagePackagesMemo.entries = make(map[string]imagePackagesEntry, 8)
	}
	if _, exists := imagePackagesMemo.entries[key]; !exists && len(imagePackagesMemo.entries) >= imagePackagesMemoMaxEntries {
		return
	}
	imagePackagesMemo.entries[key] = e
}

// resetImagePackagesMemo drops every memoised result. Test-only: a memo that
// can serve a previous call's bytes makes any "compute it twice and compare"
// assertion vacuous (mem:self_review_checklist row 28), so a test that means
// to exercise a real extraction must be able to rule the memo out by
// construction rather than by hoping for a miss.
func resetImagePackagesMemo() {
	imagePackagesMemo.mu.Lock()
	defer imagePackagesMemo.mu.Unlock()
	imagePackagesMemo.entries = nil
}

// ExtractImagePackages extracts all OS and language packages from an OCI container image.
//
// Results are memoised by the image's content digest: the SBOM generator
// calls this once per built platform and the CVE scanner calls it again on a
// re-pull of the same image, and each uncached call gunzips and tar-walks
// every layer. See imagePackagesMemo for why the memo is process-scoped and
// what it deliberately does not do.
func ExtractImagePackages(ctx context.Context, img v1.Image) ([]CatalogPackage, DistroInfo, error) {
	var key string
	if digest, err := img.Digest(); err == nil {
		// An image that cannot report a digest is simply not memoised; that
		// is not an error here, because the uncached path below never needed
		// a digest to do its job.
		key = digest.String()
		if e, ok := lookupImagePackages(key); ok {
			// Reproduce the uncached path's cancellation behaviour exactly.
			// That path checks ctx.Err() at the top of every layer
			// iteration, so a cancelled context fails an image with at least
			// one layer and is never observed for an image with none. A memo
			// that turned a cancelled context into a success would be a cache
			// changing an answer, not just its cost.
			if e.layers > 0 {
				if err := ctx.Err(); err != nil {
					return nil, DistroInfo{}, err
				}
			}
			// Clone: the memoised slice must never be handed to a caller who
			// could sort, filter or append to it in place.
			return slices.Clone(e.packages), e.distro, nil
		}
	}

	packages, distro, layerCount, err := extractImagePackagesUncached(ctx, img)
	if err != nil {
		// Never memoise an error or the partial result that produced it.
		return nil, DistroInfo{}, err
	}
	if key != "" {
		storeImagePackages(key, imagePackagesEntry{packages: slices.Clone(packages), distro: distro, layers: layerCount})
	}
	return packages, distro, nil
}

func extractImagePackagesUncached(ctx context.Context, img v1.Image) ([]CatalogPackage, DistroInfo, int, error) {
	layers, err := img.Layers()
	if err != nil {
		return nil, DistroInfo{}, 0, fmt.Errorf("reading image layers: %w", err)
	}

	var (
		distroInfo DistroInfo
		osPackages []CatalogPackage
		// vendorPackages holds each vendored dependency's own declared identity
		// (name+version read from *its own* package.json, e.g.
		// /app/vendor/express/package.json), keyed by name. This is the
		// ground truth for what is actually installed in the image — see
		// ports.AppVendorDirPrefix ("/app/vendor") and how the packager lays
		// out one directory per vendored npm package.
		vendorPackages = make(map[string]CatalogPackage)
		// otherAppPackages holds packages discovered indirectly: declared
		// dependency ranges from non-vendor package.json files (e.g. the
		// app's own /app/package.json, or an image not built by Pokkum) and
		// resolved entries from bun.lock files found under app/. These are a
		// fallback for when we have no installed-version ground truth, and
		// are dropped in favor of a vendorPackages entry of the same name to
		// avoid double-counting/overriding an exact installed version with an
		// unresolved semver range.
		otherAppPackages []CatalogPackage
		dpkgStatusData   []byte
		apkData          []byte
		osReleaseData    []byte
	)

	// Scan layers from bottom to top
	for _, layer := range layers {
		if err := ctx.Err(); err != nil {
			return nil, DistroInfo{}, 0, err
		}

		r, err := layer.Uncompressed()
		if err != nil {
			return nil, DistroInfo{}, 0, fmt.Errorf("reading uncompressed layer: %w", err)
		}

		tr := tar.NewReader(r)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				_ = r.Close()
				return nil, DistroInfo{}, 0, fmt.Errorf("tar read error: %w", err)
			}

			cleanName := filepath.ToSlash(filepath.Clean(hdr.Name))
			cleanName = strings.TrimPrefix(cleanName, "./")
			cleanName = strings.TrimPrefix(cleanName, "/")

			switch {
			case cleanName == "etc/os-release" || cleanName == "usr/lib/os-release" || strings.HasSuffix(cleanName, "/os-release"):
				data, _ := io.ReadAll(tr)
				if len(data) > 0 {
					osReleaseData = data
				}
			case cleanName == "var/lib/dpkg/status" || strings.HasPrefix(cleanName, "var/lib/dpkg/status.d/"):
				data, _ := io.ReadAll(tr)
				if len(data) > 0 {
					dpkgStatusData = append(dpkgStatusData, '\n')
					dpkgStatusData = append(dpkgStatusData, data...)
					dpkgStatusData = append(dpkgStatusData, '\n')
				}
			case cleanName == "lib/apk/db/installed" || strings.HasSuffix(cleanName, "apk/db/installed"):
				data, _ := io.ReadAll(tr)
				if len(data) > 0 {
					apkData = append(apkData, '\n')
					apkData = append(apkData, data...)
					apkData = append(apkData, '\n')
				}
			case strings.HasSuffix(cleanName, "package.json") && strings.Contains(cleanName, "app/"):
				data, _ := io.ReadAll(tr)
				var p struct {
					Name            string            `json:"name"`
					Version         string            `json:"version"`
					Dependencies    map[string]string `json:"dependencies"`
					DevDependencies map[string]string `json:"devDependencies"`
				}
				if json.Unmarshal(data, &p) == nil {
					if p.Name != "" && p.Version != "" && strings.Contains(cleanName, "vendor/") {
						// This package.json belongs to a vendored dependency
						// itself (e.g. app/vendor/express/package.json) — its
						// own name+version is the actual installed identity,
						// not just a range someone else declared.
						// Found actually installed inside the image being
						// scanned -- unambiguously ScopeProduction, since it
						// shipped regardless of how it was originally
						// declared.
						vendorPackages[p.Name] = CatalogPackage{Name: p.Name, Version: p.Version, Type: PkgTypeNpm, Ecosystem: "npm", Resolved: true, Scope: ScopeProduction}
					} else {
						// Only p.Dependencies is read here, never
						// p.DevDependencies -- this loop already only ever
						// surfaces production-declared ranges from an
						// in-image (non-vendor) package.json.
						for k, v := range p.Dependencies {
							otherAppPackages = append(otherAppPackages, CatalogPackage{Name: k, Version: v, Type: PkgTypeNpm, Ecosystem: "npm", Resolved: IsConcreteVersion(v), Scope: ScopeProduction})
						}
					}
				}
			case strings.HasSuffix(cleanName, "bun.lock") && strings.Contains(cleanName, "app/"):
				data, _ := io.ReadAll(tr)
				if pkgs, err := ParseBunLock(data); err == nil {
					otherAppPackages = append(otherAppPackages, pkgs...)
				}
			}
		}
		_ = r.Close()
	}

	if len(osReleaseData) > 0 {
		distroInfo, _ = ParseOSRelease(bytes.NewReader(osReleaseData))
	}

	if len(dpkgStatusData) > 0 {
		pkgs, err := ParseDPKGStatus(bytes.NewReader(dpkgStatusData))
		if err == nil {
			for i := range pkgs {
				pkgs[i].Ecosystem = MapDistroEcosystem(distroInfo, PkgTypeDeb)
			}
			osPackages = append(osPackages, pkgs...)
		}
	}

	if len(apkData) > 0 {
		pkgs, err := ParseAPKInstalled(bytes.NewReader(apkData))
		if err == nil {
			for i := range pkgs {
				pkgs[i].Ecosystem = MapDistroEcosystem(distroInfo, PkgTypeApk)
			}
			osPackages = append(osPackages, pkgs...)
		}
	}

	appPackages := make([]CatalogPackage, 0, len(vendorPackages)+len(otherAppPackages))
	for _, pkg := range vendorPackages {
		appPackages = append(appPackages, pkg)
	}
	for _, pkg := range otherAppPackages {
		if _, ok := vendorPackages[pkg.Name]; ok {
			// Already recorded with its exact installed version from its own
			// vendored package.json; skip the declared-range/lockfile dup.
			continue
		}
		appPackages = append(appPackages, pkg)
	}
	sort.Slice(appPackages, func(i, j int) bool {
		if appPackages[i].Name == appPackages[j].Name {
			return appPackages[i].Version < appPackages[j].Version
		}
		return appPackages[i].Name < appPackages[j].Name
	})

	all := append(osPackages, appPackages...)
	return all, distroInfo, len(layers), nil
}
