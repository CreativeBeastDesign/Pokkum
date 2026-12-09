package bunexec

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the adapter-node 6.x handler shapes: a multi-level re-export
// barrel starting with `export *`, and client/prerendered paths written as
// template literals. Pokkum v1.4.0–v1.5.0 recognised neither, so every
// SvelteKit 3 app on adapter-node 6.0.x failed to build with "no recognizable
// prerendered or client path pattern". See testdata/adapter-node/README.md,
// section bundled-6.0.7/.

const (
	an607Dir       = "bundled-6.0.7"
	an607ImplRel   = "server/adapter-node-handler.js"
	an607MiddleRel = "server/handler.js"
	clientTplWrap  = "${(process.env.POKKUM_CLIENT_DIR || `${dir}/client`)}${base}"
	prerendTplWrap = "${(process.env.POKKUM_PRERENDERED_DIR || `${dir}/prerendered`)}${base}"
	clientTplRaw   = "`${dir}/client${base}`"
	prerendTplRaw  = "`${dir}/prerendered${base}`"
)

// writeFiles writes name → content under dir, creating parent directories.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestPatchPrerenderedHandler_RealAdapterNode607 drives the verbatim
// adapter-node 6.0.7 build output through the locator, the way Prepare calls
// it. Without the fix this fails with the error users saw.
func TestPatchPrerenderedHandler_RealAdapterNode607(t *testing.T) {
	fixtureDir := filepath.Join(repoRootTestdataDir, "adapter-node", an607Dir)
	origTop := readFile(t, filepath.Join(fixtureDir, "handler.js"))
	origMiddle := readFile(t, filepath.Join(fixtureDir, filepath.FromSlash(an607MiddleRel)))
	origImpl := readFile(t, filepath.Join(fixtureDir, filepath.FromSlash(an607ImplRel)))

	// Preconditions that make the fixture mean something: the two barrels
	// are pure forwarding, and the implementation carries the template forms
	// and none of the path.join forms.
	if strings.TrimSpace(origTop) != `export * from './server/handler.js';` {
		t.Fatalf("fixture handler.js is not the adapter-node 6.0.x export-star barrel:\n%s", origTop)
	}
	if !strings.Contains(origMiddle, `as handler } from "./adapter-node-handler.js"`) {
		t.Fatalf("fixture server/handler.js is not the named re-export barrel:\n%s", origMiddle)
	}
	if n := strings.Count(origImpl, "${dir}/client${base}"); n != 2 {
		t.Fatalf("expected the client template literal twice in the fixture (create_file_map and asset_dir), found %d", n)
	}
	if n := strings.Count(origImpl, "${dir}/prerendered${base}"); n != 1 {
		t.Fatalf("expected the prerendered template literal once in the fixture, found %d", n)
	}
	if strings.Contains(origImpl, "path.join(dir, 'client')") || strings.Contains(origImpl, "path.join(dir, 'prerendered')") {
		t.Fatal("fixture unexpectedly contains a path.join form; it would not test the template-literal shape")
	}

	work := t.TempDir()
	buildDir := filepath.Join(work, "build")
	copyTree(t, fixtureDir, buildDir)

	c := &Compiler{logger: discLogger()}
	if err := c.patchPrerenderedHandler(buildDir, work); err != nil {
		t.Fatalf("patchPrerenderedHandler on adapter-node 6.0.7 output: %v", err)
	}

	impl := readFile(t, filepath.Join(buildDir, filepath.FromSlash(an607ImplRel)))
	if n := strings.Count(impl, clientTplWrap); n != 2 {
		t.Errorf("expected 2 patched client template literals, found %d", n)
	}
	if n := strings.Count(impl, prerendTplWrap); n != 1 {
		t.Errorf("expected 1 patched prerendered template literal, found %d", n)
	}
	// Every remaining ${dir}/... must be the default inside a wrap.
	rest := strings.NewReplacer("`${dir}/client`", "", "`${dir}/prerendered`", "").Replace(impl)
	if strings.Contains(rest, "${dir}/client") || strings.Contains(rest, "${dir}/prerendered") {
		t.Error("an unpatched ${dir}/client or ${dir}/prerendered remains in the implementation module")
	}

	// The barrels have nothing to patch and must be left byte-identical.
	if got := readFile(t, filepath.Join(buildDir, "handler.js")); got != origTop {
		t.Errorf("handler.js barrel was modified:\n%s", got)
	}
	if got := readFile(t, filepath.Join(buildDir, filepath.FromSlash(an607MiddleRel))); got != origMiddle {
		t.Errorf("server/handler.js barrel was modified:\n%s", got)
	}

	// The sandbox records the file that changed.
	if staged := readFile(t, filepath.Join(work, ".pokkum", "adapter-node-handler.js")); staged != impl {
		t.Error("staged copy in .pokkum differs from the patched module")
	}

	if readFile(t, filepath.Join(fixtureDir, filepath.FromSlash(an607ImplRel))) != origImpl {
		t.Fatal("the checked-in fixture was mutated by the test")
	}

	assertNodeParsesModule(t, impl)
}

// assertNodeParsesModule checks that patched source is still valid ES module
// syntax. The template-literal rewrite nests an expression inside `${…}`; a
// mistake there yields a file that patches "successfully" and then fails at
// boot. Skipped when node is not on PATH.
func assertNodeParsesModule(t *testing.T, src string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Logf("node not on PATH; skipping the syntax check of the patched module")
		return
	}
	p := filepath.Join(t.TempDir(), "patched.mjs")
	if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, "--check", p).CombinedOutput(); err != nil {
		t.Fatalf("patched module is not valid JavaScript (node --check): %v\n%s", err, out)
	}
}

// TestApplyDirPatch_TemplateLiteralEvaluatesToEnvOrDefault evaluates the
// rewritten template literal in node, with and without the variable set, so
// the rewrite is checked for meaning, not only for its text.
func TestApplyDirPatch_TemplateLiteralEvaluatesToEnvOrDefault(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	src := "const dir = '/app/server'; const base = '/base';\n" +
		"console.log(" + clientTplRaw + " + '|' + " + prerendTplRaw + ");\n"
	patched, ok := applyHandlerPathPatches(src)
	if !ok {
		t.Fatal("template literals not recognised")
	}
	p := filepath.Join(t.TempDir(), "eval.mjs")
	if err := os.WriteFile(p, []byte(patched), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(env ...string) string {
		cmd := exec.Command(node, p)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node %s: %v\n%s\nsource:\n%s", p, err, out, patched)
		}
		return strings.TrimSpace(string(out))
	}
	if got, want := run("POKKUM_CLIENT_DIR=", "POKKUM_PRERENDERED_DIR="), "/app/server/client/base|/app/server/prerendered/base"; got != want {
		t.Errorf("unset: got %q, want %q (the adapter default must be unchanged)", got, want)
	}
	if got, want := run("POKKUM_CLIENT_DIR=/app/client", "POKKUM_PRERENDERED_DIR=/app/prerendered"), "/app/client/base|/app/prerendered/base"; got != want {
		t.Errorf("set: got %q, want %q", got, want)
	}
}

// TestApplyDirPatch_Shapes covers each recognised expression shape and the
// near misses that must be left alone.
func TestApplyDirPatch_Shapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		want string // "" means: must not match
	}{
		// adapter-node 6.x
		{"template with base", "x(`${dir}/client${base}`)", "x(`${(process.env.POKKUM_CLIENT_DIR || `${dir}/client`)}${base}`)"},
		{"template end of literal", "x(`${dir}/client`)", "x(`${(process.env.POKKUM_CLIENT_DIR || `${dir}/client`)}`)"},
		{"template further segment", "x(`${dir}/client/x`)", "x(`${(process.env.POKKUM_CLIENT_DIR || `${dir}/client`)}/x`)"},
		{"template spaced and renamed", "x(`${ dir$1 }/client${base}`)", "x(`${(process.env.POKKUM_CLIENT_DIR || `${dir$1}/client`)}${base}`)"},
		// adapter-node 3/5 and variants a bundler may produce
		{"join single quote", "serve(path.join(dir, 'client'), true)", "serve((process.env.POKKUM_CLIENT_DIR || path.join(dir, 'client')), true)"},
		{"join renamed module", `serve(node_path.join(dir, "client"))`, `serve((process.env.POKKUM_CLIENT_DIR || node_path.join(dir, "client")))`},
		{"join dotted module", `serve(node_path.default.join(dir, "client"))`, `serve((process.env.POKKUM_CLIENT_DIR || node_path.default.join(dir, "client")))`},
		{"bare join import", `serve(join(__dirname, 'client'))`, `serve((process.env.POKKUM_CLIENT_DIR || join(__dirname, 'client')))`},
		{"concat", `serve(dir + '/client')`, `serve((process.env.POKKUM_CLIENT_DIR || dir + '/client'))`},
		// near misses
		{"template clientele", "x(`${dir}/clientele`)", ""},
		{"template computed", "x(`${a.dir}/client`)", ""},
		{"join extra segment", "path.join(dir, 'client', 'nested')", ""},
		{"join clientele", "path.join(dir, 'clientele')", ""},
		{"join computed first arg", "path.join(get_dir(), 'client')", ""},
		{"longer identifier ending in join", "myjoin(dir, 'client')", ""},
		{"join on a computed member", "obj[k].join(dir, 'client')", ""},
		{"concat on a member", "x(a.dir + '/client')", ""},
		{"plain string", `const s = "/client";`, ""},
		{"line comment", "// was: path.join(dir, 'client')", ""},
		{"jsdoc comment", "\t* resolves `${dir}/client${base}` at boot", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := applyClientPatch(tc.src)
			if tc.want == "" {
				if ok || got != tc.src {
					t.Errorf("must not match, but was rewritten:\n%s", got)
				}
				return
			}
			if !ok || got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// TestApplyHandlerPathPatches_Idempotent: patching an already patched module
// must change nothing. Without the guard the join and concat forms would be
// wrapped again on every pass.
func TestApplyHandlerPathPatches_Idempotent(t *testing.T) {
	impl := readFile(t, filepath.Join(repoRootTestdataDir, "adapter-node", an607Dir, filepath.FromSlash(an607ImplRel)))
	v5 := readFile(t, filepath.Join(repoRootTestdataDir, "adapter-node", "v5", "handler.js"))
	for name, src := range map[string]string{
		"adapter-node 6.0.7": impl,
		"adapter-node 5":     v5,
		"concat":             `serve(dir + '/client'); serve(dir + "/prerendered")`,
	} {
		once, ok := applyHandlerPathPatches(src)
		if !ok {
			t.Errorf("%s: nothing recognised", name)
			continue
		}
		if twice, _ := applyHandlerPathPatches(once); twice != once {
			t.Errorf("%s: second pass changed the source", name)
		}
	}
}

// TestPatchHandlerTree_ReExportShapes walks each barrel shape seen in real
// builds, built synthetically so the implementation module is the only place
// the pattern can be found.
func TestPatchHandlerTree_ReExportShapes(t *testing.T) {
	const impl = "const handler = serve(`${dir}/client${base}`);\nexport { handler as t };\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		impl  string
	}{
		{"adapter-node 6.x: export * then named", map[string]string{
			"handler.js":                     "export * from './server/handler.js';\n",
			"server/handler.js":              `export { t as handler } from "./adapter-node-handler.js";` + "\n",
			"server/adapter-node-handler.js": impl,
		}, "server/adapter-node-handler.js"},
		{"export * one level", map[string]string{
			"handler.js":        "export * from './server/impl.js';\n",
			"server/impl.js":    impl,
			"server/unused.js":  "serve(`${dir}/client`)", // not re-exported: must not be touched
			"server/unused2.js": "",
		}, "server/impl.js"},
		{"rc: import + local export", map[string]string{
			"handler.js":                        "import { n as handler } from \"./server/chunks/handler-CKPSwPdR.js\";\nexport { handler };\n",
			"server/chunks/handler-CKPSwPdR.js": impl,
		}, "server/chunks/handler-CKPSwPdR.js"},
		{"adapter-node 5: named re-export", map[string]string{
			"handler.js":                 "export { h as handler } from './server/chunks/handler-x.js';\n",
			"server/chunks/handler-x.js": impl,
		}, "server/chunks/handler-x.js"},
		{"re-export reaching back up with ../", map[string]string{
			"handler.js":  "export * from './server/a.js';\n",
			"server/a.js": "export * from '../lib/impl.js';\n",
			"lib/impl.js": impl,
		}, "lib/impl.js"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			if err := patchPrerenderedEnv(filepath.Join(dir, "handler.js"), filepath.Join(dir, ".pokkum"), discLogger()); err != nil {
				t.Fatalf("patchPrerenderedEnv: %v", err)
			}
			for name, orig := range tc.files {
				got := readFile(t, filepath.Join(dir, filepath.FromSlash(name)))
				if name == tc.impl {
					if !strings.Contains(got, "POKKUM_CLIENT_DIR") {
						t.Errorf("%s was not patched:\n%s", name, got)
					}
					continue
				}
				if got != orig {
					t.Errorf("%s must be left untouched, got:\n%s", name, got)
				}
			}
		})
	}
}

// TestPatchHandlerTree_ReExportOutsideBuildDirIsNotFollowed: a specifier that
// climbs out of the build dir must not be read or written, even when the file
// it names carries the pattern.
func TestPatchHandlerTree_ReExportOutsideBuildDirIsNotFollowed(t *testing.T) {
	work := t.TempDir()
	const outside = "serve(path.join(dir, 'client'))"
	writeFiles(t, work, map[string]string{
		"outside.js":        outside,
		"build/handler.js":  "export * from '../outside.js';\n",
		"build/server/x.js": "",
	})
	build := filepath.Join(work, "build")

	c := &Compiler{logger: discLogger()}
	err := c.patchPrerenderedHandler(build, work)
	if err == nil {
		t.Fatal("expected a hard failure: the only pattern is outside the build dir")
	}
	if !strings.Contains(err.Error(), "export * from '../outside.js' not followed (resolves outside the build dir)") {
		t.Errorf("error does not say why the re-export was not followed: %v", err)
	}
	if got := readFile(t, filepath.Join(work, "outside.js")); got != outside {
		t.Errorf("file outside the build dir was modified:\n%s", got)
	}
}

// TestPatchHandlerTree_SymlinkOutsideBuildDirIsNotFollowed: the containment
// check must apply to where a path really points, not to how it is spelled.
func TestPatchHandlerTree_SymlinkOutsideBuildDirIsNotFollowed(t *testing.T) {
	work := t.TempDir()
	const outside = "serve(path.join(dir, 'client'))"
	writeFiles(t, work, map[string]string{
		"elsewhere/impl.js": outside,
		"build/handler.js":  "export * from './server/impl.js';\n",
	})
	build := filepath.Join(work, "build")
	if err := os.MkdirAll(filepath.Join(build, "server"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(work, "elsewhere", "impl.js"), filepath.Join(build, "server", "impl.js")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	c := &Compiler{logger: discLogger()}
	err := c.patchPrerenderedHandler(build, work)
	if err == nil || !strings.Contains(err.Error(), "resolves outside the build dir") {
		t.Fatalf("expected a failure naming the escaping symlink, got: %v", err)
	}
	if got := readFile(t, filepath.Join(work, "elsewhere", "impl.js")); got != outside {
		t.Errorf("symlink target outside the build dir was modified:\n%s", got)
	}
}

// TestPatchHandlerTree_Cycle: barrels that re-export each other must
// terminate, and a pattern inside the cycle is still found and patched once.
func TestPatchHandlerTree_Cycle(t *testing.T) {
	t.Run("no pattern", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"handler.js": "export * from './a.js';\n",
			"a.js":       "export * from './b.js';\n",
			"b.js":       "export * from './a.js';\nexport * from './handler.js';\n",
		})
		err := patchPrerenderedEnv(filepath.Join(dir, "handler.js"), filepath.Join(dir, ".pokkum"), discLogger())
		if err == nil || !strings.Contains(err.Error(), "no recognizable prerendered or client path pattern") {
			t.Fatalf("expected the no-match error, got: %v", err)
		}
	})
	t.Run("pattern inside the cycle", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"handler.js": "export * from './a.js';\n",
			"a.js":       "export * from './handler.js';\nserve(`${dir}/prerendered${base}`);\n",
		})
		if err := patchPrerenderedEnv(filepath.Join(dir, "handler.js"), filepath.Join(dir, ".pokkum"), discLogger()); err != nil {
			t.Fatalf("patchPrerenderedEnv: %v", err)
		}
		if n := strings.Count(readFile(t, filepath.Join(dir, "a.js")), "POKKUM_PRERENDERED_DIR"); n != 1 {
			t.Errorf("expected exactly one patch in a.js, found %d", n)
		}
	})
}

// TestPatchHandlerTree_MultipleHandlerModules: when the barrel forwards to
// several modules that each resolve a directory, every one is patched, and
// staged copies with the same base name do not overwrite each other.
func TestPatchHandlerTree_MultipleHandlerModules(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"handler.js":        "export * from './a/handler.js';\nexport * from './b/handler.js';\n",
		"a/handler.js":      "serve(`${dir}/client${base}`);\n",
		"b/handler.js":      "serve(`${dir}/prerendered${base}`);\n",
		"c/not-exported.js": "serve(`${dir}/client${base}`);\n",
	})
	pokkumDir := filepath.Join(dir, ".pokkum")
	if err := patchPrerenderedEnv(filepath.Join(dir, "handler.js"), pokkumDir, discLogger()); err != nil {
		t.Fatalf("patchPrerenderedEnv: %v", err)
	}
	if !strings.Contains(readFile(t, filepath.Join(dir, "a", "handler.js")), "POKKUM_CLIENT_DIR") {
		t.Error("a/handler.js not patched")
	}
	if !strings.Contains(readFile(t, filepath.Join(dir, "b", "handler.js")), "POKKUM_PRERENDERED_DIR") {
		t.Error("b/handler.js not patched")
	}
	if strings.Contains(readFile(t, filepath.Join(dir, "c", "not-exported.js")), "POKKUM") {
		t.Error("a module the handler does not re-export was patched")
	}
	if !strings.Contains(readFile(t, filepath.Join(pokkumDir, "a__handler.js")), "POKKUM_CLIENT_DIR") ||
		!strings.Contains(readFile(t, filepath.Join(pokkumDir, "b__handler.js")), "POKKUM_PRERENDERED_DIR") {
		t.Error("staged copies of same-named modules are missing or overwrote each other")
	}
}

// TestPatchHandlerTree_DepthLimit: the walk is bounded. A pattern exactly at
// the limit is found; one hop further it is not, and the error says so.
func TestPatchHandlerTree_DepthLimit(t *testing.T) {
	chain := func(hops int) map[string]string {
		files := map[string]string{}
		prev := "handler.js"
		for i := 1; i <= hops; i++ {
			next := "m" + string(rune('a'+i)) + ".js"
			files[prev] = "export * from './" + next + "';\n"
			prev = next
		}
		files[prev] = "serve(`${dir}/client${base}`);\n"
		return files
	}
	dir := t.TempDir()
	writeFiles(t, dir, chain(maxHandlerReExportDepth))
	if err := patchPrerenderedEnv(filepath.Join(dir, "handler.js"), filepath.Join(dir, ".pokkum"), discLogger()); err != nil {
		t.Fatalf("pattern at depth %d must be found: %v", maxHandlerReExportDepth, err)
	}

	dir = t.TempDir()
	writeFiles(t, dir, chain(maxHandlerReExportDepth+1))
	err := patchPrerenderedEnv(filepath.Join(dir, "handler.js"), filepath.Join(dir, ".pokkum"), discLogger())
	if err == nil || !strings.Contains(err.Error(), "re-export depth limit") {
		t.Fatalf("expected the depth limit to be named in the error, got: %v", err)
	}
}

// TestPatchHandlerTree_NoMatchErrorNamesShapes: when nothing can be patched,
// the error lists every module reached and the shape seen there, so the next
// adapter change is diagnosable from the build log alone.
func TestPatchHandlerTree_NoMatchErrorNamesShapes(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"handler.js":                     "export * from './server/handler.js';\nexport * from 'some-package';\n",
		"server/handler.js":              `export { t as handler } from "./adapter-node-handler.js";` + "\n",
		"server/adapter-node-handler.js": "const files = resolve(make_path(dir, 'client'), assets);\n",
	}
	writeFiles(t, dir, files)
	err := patchPrerenderedEnv(filepath.Join(dir, "handler.js"), filepath.Join(dir, ".pokkum"), discLogger())
	if err == nil {
		t.Fatal("expected a hard failure")
	}
	for _, want := range []string{
		"no recognizable prerendered or client path pattern",
		"handler.js: export * from './server/handler.js'",
		"server/handler.js: export { handler } from './adapter-node-handler.js'",
		"server/adapter-node-handler.js: no handler re-export; mentions 'client', but in no recognised path expression",
		"export * from 'some-package' not followed (not a relative path)",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error is missing %q:\n%v", want, err)
		}
	}
	for name, orig := range files {
		if got := readFile(t, filepath.Join(dir, filepath.FromSlash(name))); got != orig {
			t.Errorf("%s modified on failure", name)
		}
	}
}

// TestHandlerReExports_NamespaceStarIsNotForwarding: `export * as ns from`
// does not forward `handler`, so it is not a barrel.
func TestHandlerReExports_NamespaceStarIsNotForwarding(t *testing.T) {
	if got := handlerReExportTargets("/b/handler.js", "export * as handler from './x.js';\n"); len(got) != 0 {
		t.Errorf("handlerReExportTargets = %v, want none", got)
	}
	if got := handlerReExportTargets("/b/handler.js", "export * from './server/handler.js';\n"); len(got) != 1 || got[0] != "/b/server/handler.js" {
		t.Errorf("handlerReExportTargets = %v, want [/b/server/handler.js]", got)
	}
}

// TestApplyDirPatch_PatternInDoubleQuotedStringStaysValid: the template
// rewrite must not produce a syntax error when `${dir}/client` happens to sit
// in an ordinary string (found by the clean-context review).
func TestApplyDirPatch_PatternInDoubleQuotedStringStaysValid(t *testing.T) {
	patched, _ := applyHandlerPathPatches(`const msg = "serving ${dir}/client/";` + "\nexport { msg };\n")
	assertNodeParsesModule(t, patched)
}

// TestPatchHandlerTree_CommentOnlyMatchStillFails: a path mentioned only in a
// comment redirects nothing, so it must not count as patched.
func TestPatchHandlerTree_CommentOnlyMatchStillFails(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"handler.js": "/**\n * Serves `${dir}/client${base}`\n */\n// was: path.join(dir, 'prerendered')\nserve(compute());\n",
	})
	err := patchPrerenderedEnv(filepath.Join(dir, "handler.js"), filepath.Join(dir, ".pokkum"), discLogger())
	if err == nil || !strings.Contains(err.Error(), "no recognizable prerendered or client path pattern") {
		t.Fatalf("expected the no-match error, got: %v", err)
	}
}

// TestHandlerReExportTargets_SplitFormWithoutSemicolon: the local export may
// end the line without a semicolon.
func TestHandlerReExportTargets_SplitFormWithoutSemicolon(t *testing.T) {
	src := "import { n as handler } from \"./server/chunk.js\"\nexport { handler }\n"
	if got := handlerReExportTargets("/b/handler.js", src); len(got) != 1 || got[0] != "/b/server/chunk.js" {
		t.Errorf("handlerReExportTargets = %v, want [/b/server/chunk.js]", got)
	}
	// The combined form must still not be mistaken for a local export.
	if handlerLocalExportPattern.MatchString("export { handler } from './x.js';") {
		t.Error("`export { handler } from` matched the local-export pattern")
	}
}
