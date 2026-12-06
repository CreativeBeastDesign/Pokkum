package pruneutils

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestUnreachableModuleFiles pins what the node_modules pruning may remove:
// only code files no entry point, import, deep import, app file or file-name
// mention can reach, and only in packages with an exports map and no computed
// require/import.
func TestUnreachableModuleFiles(t *testing.T) {
	dir := t.TempDir()
	nm := filepath.Join(dir, "node_modules")
	app := filepath.Join(dir, "server")
	writeTree(t, dir, map[string]string{
		// exports map: cdn.min.js and an unexported helper are unreachable;
		// format.js is reached through exports, its relative import too.
		"node_modules/lib/package.json":   `{"exports":{".":{"import":"./index.js","require":"./index.cjs"},"./format":"./format.js","./locale/*":"./locale/*.js","./package.json":"./package.json"}}`,
		"node_modules/lib/index.js":       `export * from "./format.js"`,
		"node_modules/lib/index.cjs":      `module.exports = require("./format.cjs")`,
		"node_modules/lib/format.js":      `import { pad } from "./_lib/pad"; export const f = pad`,
		"node_modules/lib/format.cjs":     `exports.f = 1`,
		"node_modules/lib/_lib/pad.js":    `export const pad = 1`,
		"node_modules/lib/_lib/dead.js":   `export const dead = 1`,
		"node_modules/lib/locale/de.js":   `export default {}`,
		"node_modules/lib/cdn.min.js":     `!function(){}()`,
		"node_modules/lib/data.json":      `{}`, // not code: never pruned
		"node_modules/lib/worker.js":      `postMessage(1)`,
		"node_modules/lib/uses-worker.js": `export const w = () => new Worker(new URL("./worker.js", import.meta.url))`,
		"node_modules/lib/deep/hidden.js": `export const h = 1`,
		"node_modules/lib/bymention.js":   `export const m = 1`,
		"node_modules/lib/fsread.js":      `export const r = 1`,
		"node_modules/lib/_lib/reader.js": `readFileSync(join(__dirname, "fsread.js"))`,

		// no exports map: the whole package is public
		"node_modules/old/package.json": `{"main":"main.js"}`,
		"node_modules/old/main.js":      `module.exports = 1`,
		"node_modules/old/extra.js":     `module.exports = 2`,

		// computed require: left whole
		"node_modules/dyn/package.json": `{"exports":"./index.js"}`,
		"node_modules/dyn/index.js":     `module.exports = (n) => require("./plugins/" + n)`,
		"node_modules/dyn/plugins/a.js": `module.exports = 1`,
		"node_modules/dyn/unrelated.js": `module.exports = 2`,

		// a bin script without extension loads dist/bin.js
		"node_modules/cli/package.json":  `{"exports":{".":"./dist/index.js"},"bin":{"cli":"./bin/cli"}}`,
		"node_modules/cli/dist/index.js": `export {}`,
		"node_modules/cli/dist/bin.js":   `export {}`,
		"node_modules/cli/bin/cli":       "#!/usr/bin/env node\nrequire('../dist/bin.js')",

		// a nested copy of lib under another package resolves separately
		"node_modules/host/package.json":                    `{"exports":"./index.js"}`,
		"node_modules/host/index.js":                        `import "lib/deep/hidden.js"; import "lib/format"`,
		"node_modules/host/node_modules/lib/package.json":   `{"exports":"./a.js"}`,
		"node_modules/host/node_modules/lib/a.js":           `export {}`,
		"node_modules/host/node_modules/lib/deep/hidden.js": `export {}`,

		// the app deep-imports two paths lib's exports map does not list
		// (Bun resolves them anyway); reader.js mentions fsread.js by name.
		"server/index.js": `import "lib/bymention.js"; import "lib/_lib/reader.js"`,
	})
	_ = os.Remove(filepath.Join(nm, "lib", "uses-worker.js")) // re-added below as an entry
	writeTree(t, dir, map[string]string{
		"node_modules/lib/package.json":   `{"exports":{".":{"import":"./index.js","require":"./index.cjs"},"./format":"./format.js","./locale/*":"./locale/*.js","./worker":"./uses-worker.js","./package.json":"./package.json"}}`,
		"node_modules/lib/uses-worker.js": `export const w = () => new Worker(new URL("./worker.js", import.meta.url))`,
	})

	got, err := UnreachableModuleFiles(nm, []string{app})
	if err != nil {
		t.Fatal(err)
	}
	gotSet := map[string]bool{}
	for _, g := range got {
		gotSet[g] = true
	}
	for _, mustPrune := range []string{"lib/_lib/dead.js", "lib/cdn.min.js"} {
		if !gotSet[mustPrune] {
			t.Errorf("%s not pruned; got %v", mustPrune, got)
		}
	}
	for _, mustKeep := range []string{
		"lib/index.js", "lib/index.cjs", "lib/format.js", "lib/format.cjs", "lib/_lib/pad.js",
		"lib/locale/de.js", "lib/data.json", "lib/worker.js", "lib/uses-worker.js",
		"lib/bymention.js", "lib/_lib/reader.js", "lib/fsread.js",
		"old/extra.js", "dyn/unrelated.js", "dyn/plugins/a.js", "cli/dist/bin.js",
		// host's own import of "lib/deep/hidden.js" resolves to its nested
		// copy, which must therefore be kept.
		"host/node_modules/lib/deep/hidden.js",
	} {
		if gotSet[mustKeep] {
			t.Errorf("%s pruned but reachable", mustKeep)
		}
	}
	// lib/deep/hidden.js (top-level copy) is reached by no one: host's
	// import resolves to its nested copy.
	if !gotSet["lib/deep/hidden.js"] {
		t.Errorf("top-level lib/deep/hidden.js kept although only the nested copy is imported")
	}
}

func TestUnreachableModuleFiles_UnresolvedEntryKeepsPackage(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"node_modules/odd/package.json": `{"exports":{".":"./dist/missing.js"}}`,
		"node_modules/odd/other.js":     `1`,
	})
	got, err := UnreachableModuleFiles(filepath.Join(dir, "node_modules"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("a package whose declared entry does not exist must be left whole, pruned %v", got)
	}
}
