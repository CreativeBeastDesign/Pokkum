package pruneutils

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// UnreachableModuleFiles returns the JavaScript files under nodeModulesDir
// that nothing can load at runtime, as slash-separated paths relative to
// nodeModulesDir, sorted. The packager omits them from the node_modules layer.
//
// A file is reachable when any of these leads to it:
//   - an entry point of its package: every target of "exports" (all
//     conditions, subpath patterns expanded), "main", "module", "browser",
//     "bin" and "imports";
//   - a static import, export-from, require(), import() or
//     new URL(..., import.meta.url) with a literal specifier in a reachable
//     file, including deep imports into other packages ("pkg/dist/x.js"),
//     which Bun resolves even when "exports" does not list them;
//   - the same in any file under seedDirs (the app's own server output and
//     vendor tree), which is how the app reaches its dependencies;
//   - its file name appearing as a string literal in a reachable file of the
//     same package, which covers fs reads, path.join(__dirname, "x.js") and
//     worker scripts.
//
// It is deliberately conservative. Only files with a JavaScript or TypeScript
// extension are ever candidates (data, wasm, native addons and everything else
// are kept), and a package is left whole when it has no "exports" field (its
// public surface is then every file), when any of its reachable files calls
// require() or import() with a computed argument, or when an entry point does
// not resolve. Packages with an exports map are the ones that carry the large
// unreachable files in practice: prebuilt CDN/UMD bundles and alternate builds
// (date-fns' cdn.min.js, 5.5 MB of the benchmark app's 11.7 MB).
func UnreachableModuleFiles(nodeModulesDir string, seedDirs []string) ([]string, error) {
	g := &reachGraph{
		root:    filepath.Clean(nodeModulesDir),
		pkgs:    map[string]*modulePkg{},
		reached: map[string]bool{},
		scanned: map[string]bool{},
	}
	if err := g.indexPackages(); err != nil {
		return nil, err
	}
	dirs := sortedKeys(g.pkgs)
	for _, dir := range dirs {
		g.seedEntries(g.pkgs[dir])
	}
	for _, sd := range seedDirs {
		if sd == "" {
			continue
		}
		if err := g.seedDir(sd); err != nil {
			return nil, err
		}
	}
	g.drain()

	// Keep-by-name, to a global fixpoint: a candidate whose file name a
	// scanned file of the same package mentions as a string literal is kept,
	// and scanning it may mention (or reach into other packages) more.
	for {
		added := false
		for _, dir := range dirs {
			p := g.pkgs[dir]
			for _, f := range p.candidates {
				if g.reached[f] {
					continue
				}
				base := filepath.Base(f)
				if p.tokens[base] || p.tokens[strings.TrimSuffix(base, filepath.Ext(base))] {
					g.reach(f)
					added = true
				}
			}
		}
		g.drain()
		if !added {
			break
		}
	}

	var out []string
	for _, dir := range dirs {
		p := g.pkgs[dir]
		if !p.hasExports || p.unsafe {
			continue
		}
		for _, f := range p.candidates {
			if g.reached[f] {
				continue
			}
			rel, err := filepath.Rel(g.root, f)
			if err != nil {
				return nil, err
			}
			out = append(out, filepath.ToSlash(rel))
		}
	}
	slices.Sort(out)
	return out, nil
}

type modulePkg struct {
	dir        string
	manifest   map[string]json.RawMessage
	hasExports bool
	unsafe     bool
	candidates []string // absolute paths, sorted
	files      map[string]bool
	tokens     map[string]bool // base names and stems of string literals in scanned files
}

type reachGraph struct {
	root    string
	pkgs    map[string]*modulePkg // by absolute dir
	reached map[string]bool
	scanned map[string]bool
	queue   []string
}

// isNodeModules reports whether d is a directory packages are installed into.
func (g *reachGraph) isNodeModules(d string) bool {
	return d == g.root || filepath.Base(d) == "node_modules"
}

func mapsKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	k := mapsKeys(m)
	slices.Sort(k)
	return k
}

// codeExt are the extensions a runtime loads as code. Only these are ever
// pruned, and only these are scanned for specifiers.
var codeExt = map[string]bool{
	".js": true, ".cjs": true, ".mjs": true, ".jsx": true,
	".ts": true, ".cts": true, ".mts": true, ".tsx": true,
}

func isCode(p string) bool {
	if strings.HasSuffix(p, ".d.ts") || strings.HasSuffix(p, ".d.cts") || strings.HasSuffix(p, ".d.mts") {
		return false
	}
	return codeExt[path.Ext(p)]
}

// indexPackages finds every package directory (one holding a package.json
// directly under a node_modules segment, scoped or not) and its own files,
// excluding nested node_modules, which are packages of their own.
func (g *reachGraph) indexPackages() error {
	err := filepath.WalkDir(g.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() || p == g.root {
			return nil
		}
		base, parent := filepath.Base(p), filepath.Dir(p)
		if strings.HasPrefix(base, ".") || strings.HasPrefix(base, "@") {
			return nil
		}
		scoped := strings.HasPrefix(filepath.Base(parent), "@") && g.isNodeModules(filepath.Dir(parent))
		if !g.isNodeModules(parent) && !scoped {
			return nil
		}
		raw, rerr := os.ReadFile(filepath.Join(p, "package.json"))
		if rerr != nil {
			return nil // not a package (or unreadable): never pruned
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return nil
		}
		pkg := &modulePkg{dir: p, manifest: m, files: map[string]bool{}, tokens: map[string]bool{}}
		_, pkg.hasExports = m["exports"]
		if err := filepath.WalkDir(p, func(fp string, fd fs.DirEntry, ferr error) error {
			if ferr != nil {
				return ferr
			}
			if fd.IsDir() {
				if fp != p && fd.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !fd.Type().IsRegular() {
				return nil
			}
			pkg.files[fp] = true
			if isCode(fp) {
				pkg.candidates = append(pkg.candidates, fp)
			}
			return nil
		}); err != nil {
			return err
		}
		slices.Sort(pkg.candidates)
		g.pkgs[p] = pkg
		return nil
	})
	if err != nil {
		return fmt.Errorf("pruneutils: index %s: %w", g.root, err)
	}
	return nil
}

// pkgOf returns the package that owns file f (the deepest package dir that is
// an ancestor of f), or nil.
func (g *reachGraph) pkgOf(f string) *modulePkg {
	for d := filepath.Dir(f); len(d) >= len(g.root); d = filepath.Dir(d) {
		if p, ok := g.pkgs[d]; ok {
			return p
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return nil
}

func (g *reachGraph) reach(f string) {
	if !g.reached[f] {
		g.reached[f] = true
		g.queue = append(g.queue, f)
	}
}

func readText(f string) string {
	b, err := os.ReadFile(f)
	if err != nil {
		return ""
	}
	return string(b)
}

// seedEntries marks every entry point the package declares as reachable. An
// entry that names no file leaves the package whole (unsafe), since the
// manifest then says something this resolver does not understand.
func (g *reachGraph) seedEntries(p *modulePkg) {
	var targets []string
	for _, field := range []string{"exports", "imports", "main", "module", "browser", "bin"} {
		raw, ok := p.manifest[field]
		if !ok {
			continue
		}
		var v any
		if json.Unmarshal(raw, &v) != nil {
			p.unsafe = true
			return
		}
		collectTargets(v, field == "browser", &targets)
	}
	if len(p.manifest["main"]) == 0 && !p.hasExports {
		targets = append(targets, "./index.js")
	}
	for _, t := range targets {
		if !strings.HasPrefix(t, "./") {
			continue // bare package names in "imports"/"browser" maps
		}
		if strings.Contains(t, "*") {
			re, err := patternRegexp(p.dir, t)
			if err != nil {
				p.unsafe = true
				return
			}
			for f := range p.files {
				if re.MatchString(filepath.ToSlash(f)) {
					g.reach(f)
				}
			}
			continue
		}
		f := filepath.Join(p.dir, filepath.FromSlash(t))
		if strings.HasSuffix(t, "/") {
			// Legacy folder mapping ("./": "./"): the whole folder is public.
			for pf := range p.files {
				if strings.HasPrefix(pf, f) {
					g.reach(pf)
				}
			}
			continue
		}
		if r, ok := resolveFile(f, p.files); ok {
			g.reach(r)
		} else if p.hasExports && isCode(f) {
			// A declared code entry that does not exist: the package is not
			// shaped the way this resolver assumes.
			p.unsafe = true
		}
	}
}

// collectTargets gathers every string leaf of a package.json entry field.
// Keys of an exports map are subpaths or conditions, not files; only the
// "browser" field's object form uses files as keys.
func collectTargets(v any, keysAreFiles bool, out *[]string) {
	switch t := v.(type) {
	case string:
		*out = append(*out, t)
	case []any:
		for _, e := range t {
			collectTargets(e, keysAreFiles, out)
		}
	case map[string]any:
		for _, k := range sortedKeys(t) {
			if keysAreFiles && strings.HasPrefix(k, "./") {
				*out = append(*out, k)
			}
			collectTargets(t[k], keysAreFiles, out)
		}
	}
}

// patternRegexp turns an exports pattern target ("./locale/*/index.js") into
// a regexp over absolute slash paths. "*" matches any substring, "/" included,
// as in Node's resolver.
func patternRegexp(dir, target string) (*regexp.Regexp, error) {
	parts := strings.Split(strings.TrimPrefix(target, "./"), "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.Compile("^" + regexp.QuoteMeta(filepath.ToSlash(dir)+"/") + strings.Join(parts, ".*") + "$")
}

// resolveFile resolves a module path the way Node/Bun do for a relative
// specifier: the file itself, then with an extension, then as a directory's
// index.
func resolveFile(f string, files map[string]bool) (string, bool) {
	if files[f] {
		return f, true
	}
	for _, ext := range []string{".js", ".cjs", ".mjs", ".ts", ".tsx", ".jsx", ".json", ".node"} {
		if files[f+ext] {
			return f + ext, true
		}
	}
	for _, idx := range []string{"index.js", "index.cjs", "index.mjs", "index.ts", "index.json"} {
		if c := filepath.Join(f, idx); files[c] {
			return c, true
		}
	}
	return "", false
}

var (
	// Literal specifiers: import x from "s"; export * from "s"; import "s";
	// require("s"); import("s"); new URL("s", import.meta.url);
	// require.resolve("s").
	specifierRe = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*|\brequire\s*\(\s*|\brequire\.resolve\s*\(\s*|\bimport\s*\(\s*|\bnew\s+URL\s*\(\s*)["'` + "`" + `]([^"'` + "`" + `\n]+)["'` + "`" + `]`)
	// A require()/import() whose argument is not a plain string literal.
	dynamicRe = regexp.MustCompile(`(?:\brequire|\bimport)\s*\(\s*([^\s"'` + "`" + `)])`)
	// require("./plugins/" + n), import(`./x/${n}.js`): a literal that is
	// only part of the argument.
	computedLiteralRe = regexp.MustCompile(`(?:\brequire|\bimport)\s*\(\s*(?:"[^"\n]*"|'[^'\n]*'|` + "`[^`]*`" + `)\s*[^\s)]|(?:\brequire|\bimport)\s*\(\s*` + "`[^`]*\\$\\{")
	fileNameRe        = regexp.MustCompile(`[A-Za-z0-9_.@-]+\.(?:[cm]?[jt]sx?)\b`)
	literalRe         = regexp.MustCompile(`["'` + "`" + `]([^"'` + "`" + `\n]{1,256})["'` + "`" + `]`)
)

func isNameSeparator(r rune) bool {
	switch r {
	case '/', '\\', ':', ' ', '$', '{', '}', '?', '#', '+', ',', '(', ')':
		return true
	}
	return false
}

func stringLiterals(src string) []string {
	var out []string
	for _, m := range literalRe.FindAllStringSubmatch(src, -1) {
		out = append(out, m[1])
	}
	return out
}

// seedDir scans every code file under dir (the app's own output) for
// specifiers into node_modules.
func (g *reachGraph) seedDir(dir string) error {
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || !isCode(p) {
			return nil
		}
		g.scanFile(p, nil)
		return nil
	})
	if err != nil {
		return fmt.Errorf("pruneutils: scan %s: %w", dir, err)
	}
	return nil
}

func (g *reachGraph) drain() {
	for len(g.queue) > 0 {
		f := g.queue[0]
		g.queue = g.queue[1:]
		// Extensionless files are scanned too: "bin" scripts ("bin/acorn")
		// are code without an extension, and load the rest of the package.
		if !isCode(f) && filepath.Ext(f) != "" {
			continue
		}
		g.scanFile(f, g.pkgOf(f))
	}
}

// scanFile follows the specifiers in f. owner is f's package, nil for app
// files outside node_modules.
func (g *reachGraph) scanFile(f string, owner *modulePkg) {
	if g.scanned[f] {
		return
	}
	g.scanned[f] = true
	src := readText(f)
	if owner != nil {
		// require()/import() with a computed argument can load any file of
		// the package: leave it whole. A false positive (a method named
		// import, a local function named require) only keeps more.
		if dynamicRe.MatchString(src) || computedLiteralRe.MatchString(src) {
			owner.unsafe = true
		}
		for _, lit := range stringLiterals(src) {
			// Every path-like segment, not only the last one after "/":
			// "virtual:x:load.js", "${dir}\\load.js" and "load.js?worker" all
			// name load.js.
			for _, seg := range strings.FieldsFunc(lit, isNameSeparator) {
				owner.tokens[seg] = true
				owner.tokens[strings.TrimSuffix(seg, path.Ext(seg))] = true
			}
		}
		// And every file-name-shaped word anywhere in the source: literal
		// boundaries are guessed, and a quote inside a template literal
		// ("`import('x:load.js')`") would otherwise hide the name.
		for _, name := range fileNameRe.FindAllString(src, -1) {
			owner.tokens[name] = true
		}
	}
	for _, m := range specifierRe.FindAllStringSubmatch(src, -1) {
		spec := m[1]
		switch {
		case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../"):
			target := filepath.Join(filepath.Dir(f), filepath.FromSlash(spec))
			if owner != nil {
				if r, ok := resolveFile(target, owner.files); ok {
					g.reach(r)
				} else if tp := g.pkgOf(target); tp != nil && tp != owner {
					if r, ok := resolveFile(target, tp.files); ok {
						g.reach(r)
					}
				}
			}
		case strings.HasPrefix(spec, "/") || strings.Contains(spec, ":"):
			// absolute paths, node:/bun: builtins, URLs
		default:
			g.reachBare(f, spec)
		}
	}
}

// reachBare resolves a bare specifier ("pkg", "pkg/sub", "@s/pkg/sub") from
// file f the way Node does: the nearest node_modules/<pkg> walking up.
func (g *reachGraph) reachBare(f, spec string) {
	name, sub := spec, ""
	segs := strings.SplitN(spec, "/", 3)
	if strings.HasPrefix(spec, "@") {
		if len(segs) < 2 {
			return
		}
		name = segs[0] + "/" + segs[1]
		if len(segs) == 3 {
			sub = segs[2]
		}
	} else if i := strings.IndexByte(spec, '/'); i >= 0 {
		name, sub = spec[:i], spec[i+1:]
	}
	var p *modulePkg
	for d := filepath.Dir(f); ; d = filepath.Dir(d) {
		cand := filepath.Join(d, "node_modules", filepath.FromSlash(name))
		if g.isNodeModules(d) {
			cand = filepath.Join(d, filepath.FromSlash(name))
		}
		if pk, ok := g.pkgs[cand]; ok {
			p = pk
			break
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	if p == nil {
		// Not found by walking up from f (an app file outside the tree):
		// the top-level install.
		p = g.pkgs[filepath.Join(g.root, filepath.FromSlash(name))]
	}
	if p == nil || sub == "" {
		return // the package's own entries are already seeded
	}
	// A subpath the exports map lists is already reachable; a deep import it
	// does not list still resolves under Bun, so follow the file itself.
	if r, ok := resolveFile(filepath.Join(p.dir, filepath.FromSlash(sub)), p.files); ok {
		g.reach(r)
	}
}
