package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// selectLeanBase replaces the implicit distroless/cc-debian12 default with
// distroless/base-nossl-debian12 when nothing the build will ship can need a
// library the lean base lacks. The cc variant adds libstdc++, libgcc_s,
// libgomp and libssl/libcrypto (8.8 MB, and the source of the default image's
// only HIGH CVE in December 2026); Bun 1.4.x needs none of them.
//
// It is a prediction made before the base is resolved, because everything
// downstream (signature verification, the CVE gate, the remote-cache key, the
// image labels) is bound to the resolved base. It only says yes when it can
// prove it from what is on disk now:
//
//   - the base was not chosen by the user (PresetDefaulted) — an explicit
//     `base: distroless` keeps cc-debian12 and is the documented opt-out;
//   - the build is layered and runs the embedded Bun at Pokkum's pinned
//     DefaultBunVersion, whose shared-library needs were measured (glibc only);
//     a custom version or binary is not something this check has seen;
//   - the project's node_modules exists and no ELF in it needs a soname
//     outside ports.NoSSLBaseSharedLibs (an ELF it cannot parse counts as
//     needing more).
//
// verifyLeanBase re-checks what actually ships once Prepare and the Bun
// resolve are done, and fails the build with the opt-out spelled out if the
// prediction was wrong — an error at build time instead of a container that
// cannot start.
func selectLeanBase(ctx context.Context, deps Deps, req *BuildRequest, log *slog.Logger) {
	if !leanBaseEligible(deps, *req) {
		return
	}
	nm := filepath.Join(req.ProjectDir, "node_modules")
	if info, err := os.Stat(nm); err != nil || !info.IsDir() {
		log.Debug("keeping distroless/cc base: no node_modules to prove the lean base safe", "dir", nm)
		return
	}
	// Only what a production install ships: the host's node_modules also
	// holds dev tooling (Vite's @rollup/rollup-darwin-arm64 on every Mac) that
	// never reaches the image, and counting it would make the lean base
	// unreachable on macOS while proving nothing about the image.
	prodDirs, err := productionPackageDirs(req.ProjectDir)
	if err != nil {
		log.Debug("keeping distroless/cc base: cannot work out the production dependency set", "err", err)
		return
	}
	findings, err := deps.SharedLibs.UnsatisfiedLibraries(ctx, prodDirs, ports.NoSSLBaseSharedLibs)
	if err != nil {
		log.Debug("keeping distroless/cc base: shared-library check failed", "err", err)
		return
	}
	// A host that is not Linux (a Mac) has another OS's prebuilds in
	// node_modules, and the Linux build will install counterparts this check
	// cannot see — sharp-darwin on the host means sharp-linux, which needs
	// libstdc++, in the image. Predicting "lean" there turned a build that used
	// to succeed into one verifyLeanBase stops.
	foreign, err := deps.SharedLibs.ForeignNativeBinaries(ctx, prodDirs)
	if err != nil {
		log.Debug("keeping distroless/cc base: native-binary check failed", "err", err)
		return
	}
	if len(foreign) > 0 {
		log.Info("keeping distroless/cc base: node_modules holds native code built for another OS, so the Linux build's needs cannot be checked here", "first", foreign[0], "count", len(foreign))
		return
	}
	if len(findings) > 0 {
		log.Info("keeping distroless/cc base: a dependency needs more than glibc", "first", findings[0], "count", len(findings))
		return
	}
	ref, _ := BaseImageDistrolessNoSSL.DefaultRef()
	req.BaseImage.Preset = BaseImageDistrolessNoSSL
	req.BaseImage.Ref = ref
	req.BaseImage.LeanSelected = true
	log.Info("using the lean distroless/base-nossl base: nothing shipped needs libstdc++, libgcc_s or libssl", "ref", ref,
		"opt_out", "set base: distroless (or --base distroless) to keep cc-debian12")
}

func leanBaseEligible(deps Deps, req BuildRequest) bool {
	// Offline and hermetic builds resolve only what pokkum.lock already pins;
	// a project whose lock pins "distroless" has no "distroless-nossl" entry,
	// so switching would turn every such build into "base is not locked".
	return deps.SharedLibs != nil &&
		!req.BaseImage.Offline && !req.Hermetic &&
		req.BaseImage.PresetDefaulted &&
		req.BaseImage.Preset == BaseImageDistroless &&
		req.Compile.Strategy == StrategyLayered &&
		req.AppRuntime == ports.RuntimeBun &&
		req.BunRuntime.Version == DefaultBunVersion &&
		req.BunRuntime.CustomBinaryPath == "" &&
		!req.BunRuntime.StubLauncher
}

// verifyLeanBase is selectLeanBase's backstop: run after Prepare and the Bun
// resolve, against the trees the packager will actually ship and the Bun
// binary it will embed. Anything there that needs more than glibc means the
// image could not start on the lean base, so the build stops and says how to
// opt out, instead of producing that image.
//
// It also runs when the user chose distroless-nossl explicitly: that base has
// the same libraries whoever picked it, and an addon needing libstdc++ must
// fail the build either way rather than the container at startup.
func verifyLeanBase(ctx context.Context, deps Deps, req BuildRequest, roots []string) error {
	if !needsLeanVerification(req) {
		return nil
	}
	if deps.SharedLibs == nil {
		return fmt.Errorf("core: lean base selected without a shared-library checker: %w", ErrBaseImageIncompatible)
	}
	var present []string
	for _, r := range roots {
		if r == "" {
			continue
		}
		if _, err := os.Lstat(r); err == nil {
			present = append(present, r)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("core: verify lean base: %w", err)
		}
	}
	provided, baseRef := baseSharedLibs(req)
	findings, err := deps.SharedLibs.UnsatisfiedLibraries(ctx, present, provided)
	if err != nil {
		return fmt.Errorf("core: verify lean base: %w", err)
	}
	if len(findings) == 0 {
		return nil
	}
	shown := findings
	if len(shown) > 5 {
		shown = append(shown[:5:5], fmt.Sprintf("… and %d more", len(findings)-5))
	}
	if req.BaseImage.Preset == BaseImageChainguard {
		return fmt.Errorf("core: the %s base provides glibc, libgcc_s and libstdc++ only (no libssl, no libgomp), but what this build ships needs more:\n  %s\n"+
			"Set `base: distroless` in .pokkum.yaml (or pass --base distroless) to build on distroless/cc-debian12: %w",
			baseRef, strings.Join(shown, "\n  "), ErrBaseImageIncompatible)
	}
	why := "Pokkum chose the lean " + baseRef + " base because node_modules needed nothing beyond glibc"
	if !req.BaseImage.LeanSelected {
		why = "the " + baseRef + " base provides only glibc"
	}
	return fmt.Errorf("core: %s, but what this build ships needs more:\n  %s\nSet `base: distroless` in .pokkum.yaml (or pass --base distroless) "+
		"to build on distroless/cc-debian12: %w",
		why, strings.Join(shown, "\n  "), ErrBaseImageIncompatible)
}

// needsLeanVerification reports whether the build ships on a base whose
// library set is known to be smaller than distroless/cc's: the nossl base,
// whether Pokkum picked it (LeanSelected) or the user did, and Chainguard's
// glibc-dynamic.
func needsLeanVerification(req BuildRequest) bool {
	provided, _ := baseSharedLibs(req)
	return provided != nil
}

// baseSharedLibs returns the sonames the build's base provides, or nil when
// the base is not one whose library set Pokkum checks against.
func baseSharedLibs(req BuildRequest) (map[string]bool, string) {
	switch {
	case req.BaseImage.LeanSelected || req.BaseImage.Preset == BaseImageDistrolessNoSSL:
		return ports.NoSSLBaseSharedLibs, ports.DistrolessNoSSLBaseRef
	case req.BaseImage.Preset == BaseImageChainguard && !req.Compile.Strategy.ApplyStatic():
		ref := req.BaseImage.Ref
		if ref == "" {
			ref = ports.ChainguardBaseRef
		}
		return ports.ChainguardBaseSharedLibs, ref
	}
	return nil, ""
}

// productionPackageDirs returns the installed directory of every package in
// the project's production dependency closure: package.json's dependencies,
// optionalDependencies and peerDependencies, followed transitively through
// each installed package's own package.json with Node's resolution (the
// nearest node_modules/<name> walking up from the requiring package). Sorted.
//
// A dependency that is not installed is skipped when it is optional or a peer
// (a platform-specific optional build for another OS is expected to be
// missing — and its installed sibling for this host is what
// ForeignNativeBinaries then flags). A missing regular dependency is an error:
// the host's tree is incomplete, so it proves nothing.
func productionPackageDirs(projectDir string) ([]string, error) {
	type manifest struct {
		Dependencies         map[string]string `json:"dependencies"`
		OptionalDependencies map[string]string `json:"optionalDependencies"`
		PeerDependencies     map[string]string `json:"peerDependencies"`
	}
	read := func(dir string) (manifest, error) {
		var m manifest
		b, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if err != nil {
			return m, err
		}
		return m, json.Unmarshal(b, &m)
	}
	resolve := func(from, name string) (string, bool) {
		for dir := from; ; {
			cand := filepath.Join(dir, "node_modules", filepath.FromSlash(name))
			if info, err := os.Stat(cand); err == nil && info.IsDir() {
				return cand, true
			}
			if dir == projectDir {
				return "", false
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				return "", false
			}
			dir = parent
		}
	}
	type edge struct {
		from, name string
		optional   bool
	}
	root, err := read(projectDir)
	if err != nil {
		return nil, fmt.Errorf("read %s/package.json: %w", projectDir, err)
	}
	var queue []edge
	push := func(from string, m manifest) {
		for n := range m.Dependencies {
			queue = append(queue, edge{from, n, false})
		}
		for n := range m.OptionalDependencies {
			queue = append(queue, edge{from, n, true})
		}
		for n := range m.PeerDependencies {
			queue = append(queue, edge{from, n, true})
		}
	}
	push(projectDir, root)
	seen := map[string]bool{}
	for len(queue) > 0 {
		e := queue[0]
		queue = queue[1:]
		dir, ok := resolve(e.from, e.name)
		if !ok {
			if e.optional {
				continue
			}
			return nil, fmt.Errorf("production dependency %q (required from %s) is not installed", e.name, e.from)
		}
		if seen[dir] {
			continue
		}
		seen[dir] = true
		m, err := read(dir)
		if err != nil {
			return nil, fmt.Errorf("read %s/package.json: %w", dir, err)
		}
		push(dir, m)
	}
	dirs := make([]string, 0, len(seen))
	for d := range seen {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	return dirs, nil
}
