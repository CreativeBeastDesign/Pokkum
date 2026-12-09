package bunexec

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The handler patch redirects two directories adapter-node resolves relative
// to its own directory (dir, i.e. /app/server in a layered image):
//
//   - the client asset tree, which Pokkum mounts at /app/client, and
//   - the prerendered page tree, which Pokkum mounts at /app/prerendered.
//
// Every recognised expression is wrapped so it reads the matching environment
// variable (POKKUM_CLIENT_DIR / POKKUM_PRERENDERED_DIR, set by the packager)
// and falls back to the adapter's own default when it is unset.
//
// The client half matters more and fails more quietly: a missing prerendered
// directory only loses prerendered routes, while a missing client directory
// loses every stylesheet and script. adapter-node 5 drops a missing static
// directory from its middleware chain without an error (serve() returns false
// and the chain is built with .filter(Boolean)), so the image boots, passes
// both probes and serves unstyled, non-hydrated HTML with a 200.
//
// adapter-node writes these paths in several shapes across its versions, and
// each is recognised by its structure, not by a fixed spelling:
//
//	path.join(dir, 'client')        adapter-node 3 and 5 (either quote style)
//	`${dir}/client${base}`          adapter-node 5 (asset_dir) and 6.x
//	dir + '/client'                 plain concatenation
//
// The directory and module identifiers are matched as any JavaScript
// identifier (dir, __dirname, server_dir, a bundler-renamed dir$1, a path
// module bound as node_path), because a bundler may rename either. Only a join
// of a bare identifier with exactly that segment is rewritten: 'clientele', a
// further path segment inside path.join, or a computed first argument are
// left alone.

// pathSubdirs are the two segments the patch redirects, with the variable
// each one reads.
var pathSubdirs = []struct {
	segment string
	envVar  string
}{
	{"prerendered", "POKKUM_PRERENDERED_DIR"},
	{"client", "POKKUM_CLIENT_DIR"},
}

const jsIdent = `[A-Za-z_$][\w$]*`

// compiledSubdir holds the recognisers for one segment.
type compiledSubdir struct {
	segment string
	envVar  string
	// join matches path.join(<ident>, '<segment>') with either quote style;
	// the module may be any identifier or dotted chain (node_path.default).
	join *regexp.Regexp
	// concat matches <ident> + '/<segment>'.
	concat *regexp.Regexp
	// template matches `${<ident>}/<segment>` followed by the end of the
	// literal, the next interpolation or a further path separator (never
	// `${dir}/clientele`), capturing the identifier and that character.
	template *regexp.Regexp
}

func compileSubdir(segment, envVar string) compiledSubdir {
	seg := regexp.QuoteMeta(segment)
	return compiledSubdir{
		segment:  segment,
		envVar:   envVar,
		join:     regexp.MustCompile(`(?:` + jsIdent + `\.)*join\(\s*` + jsIdent + `\s*,\s*(?:'` + seg + `'|"` + seg + `")\s*\)`),
		concat:   regexp.MustCompile(jsIdent + `\s*\+\s*(?:'/` + seg + `'|"/` + seg + `")`),
		template: regexp.MustCompile(`\$\{\s*(` + jsIdent + `)\s*\}/` + seg + "([`$/])"),
	}
}

var (
	prerenderedSubdir = compileSubdir("prerendered", "POKKUM_PRERENDERED_DIR")
	clientSubdir      = compileSubdir("client", "POKKUM_CLIENT_DIR")
)

// isIdentByte reports whether b can continue a JavaScript identifier. A match
// preceded by one starts inside a longer identifier (`myjoin(dir, 'client')`),
// and a match preceded by '.' is the tail of a member expression the pattern
// could not consume (`obj[k].join(...)`, `a.dir + '/client'`). Both are
// rejected: wrapping either would split an expression. Go's regexp has no
// look-behind to express that in the pattern itself.
func isIdentByte(b byte) bool {
	return b == '_' || b == '$' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// applyDirPatch wraps every recognised expression for one segment in src.
//
// An expression already wrapped by this function (preceded by
// `process.env.<VAR> || `) is left as is, so applying the patch twice yields
// the same source as applying it once.
func applyDirPatch(src string, sub compiledSubdir) (string, bool) {
	patched := false
	guard := `process.env.` + sub.envVar + ` || `

	wrap := func(re *regexp.Regexp, s string) string {
		var b strings.Builder
		last := 0
		for _, loc := range re.FindAllStringIndex(s, -1) {
			start, end := loc[0], loc[1]
			if start > 0 && (isIdentByte(s[start-1]) || s[start-1] == '.') {
				continue
			}
			if strings.HasSuffix(s[:start], guard) || inLineComment(s, start) {
				continue
			}
			b.WriteString(s[last:start])
			b.WriteString(`(` + guard + s[start:end] + `)`)
			last = end
			patched = true
		}
		b.WriteString(s[last:])
		return b.String()
	}
	src = wrap(sub.join, src)
	src = wrap(sub.concat, src)

	// Template form: `${dir}/client${base}` becomes
	// `${(process.env.POKKUM_CLIENT_DIR || `${dir}/client`)}${base}`. The
	// default is itself a nested template literal, so the rewrite is valid
	// JavaScript even if the match was inside an ordinary string (where it
	// is inert text) and not a template. The nested `${dir}/client` is
	// preceded by the guard and a backtick, which marks it as already
	// rewritten, so a second pass leaves it alone.
	{
		var b strings.Builder
		last := 0
		for _, m := range sub.template.FindAllStringSubmatchIndex(src, -1) {
			start, end := m[0], m[1]
			if strings.HasSuffix(src[:start], guard+"`") || inLineComment(src, start) {
				continue
			}
			ident := src[m[2]:m[3]]
			follow := src[m[4]:m[5]]
			b.WriteString(src[last:start])
			b.WriteString("${(" + guard + "`${" + ident + "}/" + sub.segment + "`)}" + follow)
			last = end
			patched = true
		}
		b.WriteString(src[last:])
		src = b.String()
	}
	return src, patched
}

// inLineComment reports whether offset i in s sits on a line that starts a
// comment (`//`, `/*`, or a JSDoc ` * ` continuation). Generated handlers
// document their paths in such comments; counting a match there as patched
// would report success while redirecting nothing. A comment after code on the
// same line is not detected: telling it apart from `//` inside a string needs
// a tokenizer, and adapter-node's output does not put one there.
func inLineComment(s string, i int) bool {
	lineStart := strings.LastIndexByte(s[:i], '\n') + 1
	prefix := strings.TrimLeft(s[lineStart:i], " \t")
	return strings.HasPrefix(prefix, "//") || strings.HasPrefix(prefix, "/*") || strings.HasPrefix(prefix, "*")
}

// applyClientPatch wraps every recognised client-path expression in src so it
// reads POKKUM_CLIENT_DIR first.
func applyClientPatch(src string) (string, bool) {
	return applyDirPatch(src, clientSubdir)
}

// applyPrerenderedPatch wraps every recognised prerendered-path expression in
// src so it reads POKKUM_PRERENDERED_DIR first.
func applyPrerenderedPatch(src string) (string, bool) {
	return applyDirPatch(src, prerenderedSubdir)
}

// applyHandlerPathPatches applies both redirections to src and reports
// whether any matched. Both are attempted on the same source: the two
// expressions usually live in the same generated module, and an app may have
// client assets without prerendered pages.
func applyHandlerPathPatches(src string) (string, bool) {
	src, prerendered := applyPrerenderedPatch(src)
	src, client := applyClientPatch(src)
	return src, prerendered || client
}

// Re-export shapes a generated handler module may use to forward `handler`
// to the module that implements it. None of the local identifiers or chunk
// hashes are stable — the bundler assigns them per build — so only the
// exported name `handler`, the statement shape and the relative specifier are
// relied upon.
var (
	// export { h as handler } from './server/chunks/handler-Cl6LqmpI.js';
	// (Rollup, adapter-node 5; also adapter-node 6.x's build/server/handler.js:
	// export { t as handler } from "./adapter-node-handler.js";)
	handlerReExportPattern = regexp.MustCompile(`export\s*\{[^}]*\bhandler\b[^}]*\}\s*from\s*['"]([^'"]+)['"]`)

	// import { n as handler } from "./server/chunks/handler-CKPSwPdR.js";
	// export { handler };
	// (Rolldown, the adapter-node 6.0.0-next release candidates.) The two are
	// required together: an import alone is not evidence of a barrel, since a
	// module may import a handler to use it. The anchor (a `;` or the end of
	// the line after the brace) excludes `export { handler } from '...'`,
	// which the pattern above covers, without requiring the semicolon.
	handlerSplitImportPattern = regexp.MustCompile(`import\s*\{[^}]*\bhandler\b[^}]*\}\s*from\s*['"]([^'"]+)['"]`)
	handlerLocalExportPattern = regexp.MustCompile(`(?m)export\s*\{[^}]*\bhandler\b[^}]*\}[ \t]*(?:;|$)`)

	// export * from './server/handler.js';
	// (adapter-node 6.x's build/handler.js.) `export * as ns from` binds a
	// namespace rather than forwarding `handler`, and is not matched.
	exportStarPattern = regexp.MustCompile(`export\s*\*\s*from\s*['"]([^'"]+)['"]`)
)

// handlerReExport is one re-export statement found in a handler module.
type handlerReExport struct {
	shape string // statement shape, for error messages
	spec  string // module specifier as written
}

// handlerReExports lists the re-export statements in src that can forward
// `handler`, in a fixed order (named, split, star) so the walk is
// deterministic.
func handlerReExports(src string) []handlerReExport {
	var out []handlerReExport
	for _, m := range handlerReExportPattern.FindAllStringSubmatch(src, -1) {
		out = append(out, handlerReExport{shape: "export { handler } from", spec: m[1]})
	}
	if handlerLocalExportPattern.MatchString(src) {
		for _, m := range handlerSplitImportPattern.FindAllStringSubmatch(src, -1) {
			out = append(out, handlerReExport{shape: "import { handler } from + export { handler }", spec: m[1]})
		}
	}
	for _, m := range exportStarPattern.FindAllStringSubmatch(src, -1) {
		out = append(out, handlerReExport{shape: "export * from", spec: m[1]})
	}
	return out
}

// isRelativeSpecifier reports whether spec names a file emitted alongside the
// importing module. Bare package names, absolute paths and URL-style
// specifiers (node:, file:) are never followed.
func isRelativeSpecifier(spec string) bool {
	return strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../")
}

// handlerReExportTargets resolves every relative module specifier that
// handlerSrc re-exports `handler` from, against handlerPath's own directory.
// It is one step of walkHandlerModules and does no containment check itself;
// the walk does.
func handlerReExportTargets(handlerPath, handlerSrc string) []string {
	baseDir := filepath.Dir(handlerPath)
	var targets []string
	seen := make(map[string]bool)
	for _, re := range handlerReExports(handlerSrc) {
		if !isRelativeSpecifier(re.spec) {
			continue
		}
		resolved := filepath.Join(baseDir, filepath.FromSlash(re.spec))
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		targets = append(targets, resolved)
	}
	return targets
}

// Bounds on the re-export walk. Real builds need at most two hops
// (adapter-node 6.x: handler.js → server/handler.js →
// server/adapter-node-handler.js); the limits only stop a pathological build
// output from making the walk expensive.
const (
	maxHandlerReExportDepth = 8
	maxHandlerModules       = 64
)

// handlerModule is one module reached from handler.js through re-exports.
type handlerModule struct {
	path  string   // absolute, symlinks resolved
	rel   string   // slash-separated, relative to the build root, for messages
	src   string   // original contents
	shape []string // re-export statements seen in this module, for messages
}

// walkHandlerModules follows `handler` re-exports from handlerPath
// breadth-first and returns every module reached, handlerPath first.
//
// A specifier is followed only if it is relative and resolves, after
// symlinks, to a regular file inside root: the patch writes to what it finds
// and must never write outside the build output it was asked to patch. Each
// module is visited once (so a cycle terminates), the walk stops at
// maxHandlerReExportDepth hops and maxHandlerModules modules, and everything
// not followed is recorded in notes so a failure can say what was seen.
func walkHandlerModules(root, handlerPath string) (modules []*handlerModule, notes []string, err error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, fmt.Errorf("bunexec: resolve build dir %s: %w", root, err)
	}
	realHandler, err := filepath.EvalSymlinks(handlerPath)
	if err != nil {
		return nil, nil, fmt.Errorf("bunexec: read handler %s: %w", handlerPath, err)
	}
	if !pathWithin(realRoot, realHandler) {
		return nil, nil, fmt.Errorf("bunexec: handler %s resolves outside the build dir %s", handlerPath, root)
	}
	data, err := os.ReadFile(realHandler)
	if err != nil {
		return nil, nil, fmt.Errorf("bunexec: read handler %s: %w", handlerPath, err)
	}

	relOf := func(p string) string {
		if r, err := filepath.Rel(realRoot, p); err == nil {
			return filepath.ToSlash(r)
		}
		return p
	}

	type queued struct {
		mod   *handlerModule
		depth int
	}
	first := &handlerModule{path: realHandler, rel: relOf(realHandler), src: string(data)}
	visited := map[string]bool{realHandler: true}
	queue := []queued{{first, 0}}
	modules = []*handlerModule{first}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, re := range handlerReExports(cur.mod.src) {
			stmt := fmt.Sprintf("%s '%s'", re.shape, re.spec)
			cur.mod.shape = append(cur.mod.shape, stmt)
			skip := func(why string) {
				notes = append(notes, fmt.Sprintf("%s: %s not followed (%s)", cur.mod.rel, stmt, why))
			}
			if !isRelativeSpecifier(re.spec) {
				skip("not a relative path")
				continue
			}
			if cur.depth+1 > maxHandlerReExportDepth {
				skip(fmt.Sprintf("re-export depth limit %d reached", maxHandlerReExportDepth))
				continue
			}
			target := filepath.Join(filepath.Dir(cur.mod.path), filepath.FromSlash(re.spec))
			realTarget, err := filepath.EvalSymlinks(target)
			if err != nil {
				skip("does not resolve to an existing file")
				continue
			}
			if !pathWithin(realRoot, realTarget) {
				skip("resolves outside the build dir")
				continue
			}
			if visited[realTarget] {
				continue // already walked: a cycle or a diamond
			}
			info, err := os.Stat(realTarget)
			if err != nil || !info.Mode().IsRegular() {
				skip("not a regular file")
				continue
			}
			if len(modules) >= maxHandlerModules {
				skip(fmt.Sprintf("module limit %d reached", maxHandlerModules))
				continue
			}
			src, err := os.ReadFile(realTarget)
			if err != nil {
				skip(err.Error())
				continue
			}
			visited[realTarget] = true
			mod := &handlerModule{path: realTarget, rel: relOf(realTarget), src: string(src)}
			modules = append(modules, mod)
			queue = append(queue, queued{mod, cur.depth + 1})
		}
	}
	return modules, notes, nil
}

// pathWithin reports whether p is root or lies below it. Both must already be
// clean, absolute and symlink-resolved.
func pathWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// describeHandlerWalk renders what the walk saw, one line per module and per
// skipped specifier, for the no-match error.
func describeHandlerWalk(modules []*handlerModule, notes []string) string {
	var b strings.Builder
	for _, m := range modules {
		b.WriteString("\n  ")
		b.WriteString(m.rel)
		b.WriteString(": ")
		if len(m.shape) > 0 {
			b.WriteString(strings.Join(m.shape, "; "))
		} else {
			b.WriteString("no handler re-export")
		}
		var mentions []string
		for _, s := range pathSubdirs {
			if strings.Contains(m.src, s.segment) {
				mentions = append(mentions, "'"+s.segment+"'")
			}
		}
		if len(mentions) > 0 {
			b.WriteString("; mentions " + strings.Join(mentions, " and ") + ", but in no recognised path expression")
		} else {
			b.WriteString("; no client or prerendered path expression")
		}
	}
	for _, n := range notes {
		b.WriteString("\n  ")
		b.WriteString(n)
	}
	return b.String()
}

// writePatchedHandler materializes patched source for the file it was read
// from, staging a copy under pokkumDir first as stagedName (see
// patchHandlerTree). The staged copy is named after the file that was
// actually transformed, so the sandbox records which build artifact changed;
// that is often not handler.js itself.
func writePatchedHandler(targetPath, pokkumDir, stagedName, src string, log *slog.Logger) error {
	if err := os.MkdirAll(pokkumDir, 0o700); err != nil {
		return fmt.Errorf("bunexec: create sandbox dir %s: %w", pokkumDir, err)
	}
	staged := filepath.Join(pokkumDir, stagedName)
	if err := os.WriteFile(staged, []byte(src), 0o600); err != nil {
		return fmt.Errorf("bunexec: write staged handler %s: %w", staged, err)
	}
	if err := os.WriteFile(targetPath, []byte(src), 0o600); err != nil {
		return fmt.Errorf("bunexec: write patched handler %s: %w", targetPath, err)
	}
	log.Debug("bunexec: handler patched to honor POKKUM_PRERENDERED_DIR/POKKUM_CLIENT_DIR", "handler", targetPath, "staged", staged)
	return nil
}

// patchPrerenderedEnv patches the handler at handlerPath, taking its own
// directory as the build root (see patchHandlerTree).
func patchPrerenderedEnv(handlerPath, pokkumDir string, log *slog.Logger) error {
	return patchHandlerTree(filepath.Dir(handlerPath), handlerPath, pokkumDir, log)
}

// patchHandlerTree rewrites a generated adapter-node handler so the client and
// prerendered trees are resolved from POKKUM_CLIENT_DIR and
// POKKUM_PRERENDERED_DIR when set, falling back to the adapter's defaults
// otherwise. This lets the image serve them from their own /app/client and
// /app/prerendered layers.
//
// The paths are often not in handler.js. Bundled builds make it a re-export
// barrel, and the barrel may forward through more than one module:
//
//	adapter-node 5 (Rollup)    handler.js → server/chunks/handler-<hash>.js
//	adapter-node 6.0.0-next    handler.js (import + export { handler }) → chunk
//	adapter-node 6.x           handler.js (export *) → server/handler.js
//	                           (export { t as handler } from) → server/adapter-node-handler.js
//
// So handler.js and every module it re-exports `handler` from, transitively
// (walkHandlerModules), are patched wherever a recognised expression appears.
// Modules without one are left byte-identical.
//
// The transform is staged under pokkumDir (<projectDir>/.pokkum), the same
// sandbox convention used for the virtual svelte.config.js injection, and then
// materialized in place, because the packager reads the build output directly
// when it assembles the server layer.
//
// A handler tree with no recognised expression anywhere fails the build, and
// the error lists every module the walk reached and what it saw there: an
// unpatched handler still builds and runs, but silently serves client assets
// and prerendered pages from directories Pokkum does not mount.
func patchHandlerTree(root, handlerPath, pokkumDir string, log *slog.Logger) error {
	modules, notes, err := walkHandlerModules(root, handlerPath)
	if err != nil {
		return err
	}

	type change struct {
		mod *handlerModule
		src string
	}
	var changes []change
	var sawPrerendered, sawClient bool
	for _, m := range modules {
		src, prerendered := applyPrerenderedPatch(m.src)
		src, client := applyClientPatch(src)
		if !prerendered && !client {
			continue
		}
		sawPrerendered = sawPrerendered || prerendered
		sawClient = sawClient || client
		changes = append(changes, change{m, src})
	}

	if len(changes) == 0 {
		return fmt.Errorf("bunexec: handler %s has no recognizable prerendered or client path pattern; prerendered pages and client assets would silently resolve from the adapter default (/app/server/...) instead of the layers Pokkum mounts them in. Modules reached from it:%s", handlerPath, describeHandlerWalk(modules, notes))
	}
	if !sawClient || !sawPrerendered {
		missing := "client"
		if sawClient {
			missing = "prerendered"
		}
		log.Warn("bunexec: handler patched, but it has no recognised "+missing+" path expression; that directory will resolve from the adapter default", "handler", handlerPath)
	}

	// Stage each patched module under its base name; when two share one
	// (handler.js and server/handler.js), use the build-relative path instead
	// so neither staged copy overwrites the other.
	baseCount := map[string]int{}
	for _, c := range changes {
		baseCount[filepath.Base(c.mod.path)]++
	}
	for _, c := range changes {
		staged := filepath.Base(c.mod.path)
		if baseCount[staged] > 1 {
			staged = strings.ReplaceAll(c.mod.rel, "/", "__")
		}
		log.Debug("bunexec: patching handler module", "handler", handlerPath, "module", c.mod.rel)
		if err := writePatchedHandler(c.mod.path, pokkumDir, staged, c.src, log); err != nil {
			return err
		}
	}
	return nil
}

// patchPrerenderedHandler locates the generated adapter-node handler.js under
// outputDir and applies the POKKUM_PRERENDERED_DIR/POKKUM_CLIENT_DIR patch,
// staging the transform under projectDir's .pokkum/ sandbox (see
// patchHandlerTree). outputDir is the walk's root: re-exports are followed
// only to files inside it. When handler.js is a re-export barrel, the patched
// files are the modules it forwards to, not handler.js itself.
// Returns an error if no handler.js can be found, or if the patch itself
// fails — either means prerendered pages would silently 404 in the shipped
// image, so this is not a soft/optional step.
func (c *Compiler) patchPrerenderedHandler(outputDir, projectDir string) error {
	log := c.logger
	candidates := []string{
		filepath.Join(outputDir, "handler.js"),
		filepath.Join(outputDir, "server", "handler.js"),
	}
	var found string
	for _, cand := range candidates {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			found = cand
			break
		}
	}
	if found == "" {
		// Some adapter-node versions nest the handler deeper; do a shallow
		// walk so we still catch it without over-searching the whole tree.
		_ = filepath.WalkDir(outputDir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() != "handler.js" {
				return nil
			}
			if found == "" {
				found = p
			}
			return nil
		})
	}
	if found == "" {
		return fmt.Errorf("bunexec: no adapter-node handler.js found under %s to patch for POKKUM_PRERENDERED_DIR", outputDir)
	}
	if err := patchHandlerTree(outputDir, found, filepath.Join(projectDir, ".pokkum"), log); err != nil {
		return fmt.Errorf("bunexec: patch handler %s for POKKUM_PRERENDERED_DIR: %w", found, err)
	}
	return nil
}
