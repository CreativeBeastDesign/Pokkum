package packager

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/pruneutils"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// TestDependencyLayers_DiffIDStableAcrossSourceDateEpoch guards the 2026-12-05
// fix: /app/node_modules, /app/vendor and /app/native are fixed by the lockfile,
// not by the commit, so changing only SOURCE_DATE_EPOCH (i.e. committing an
// app-only change) must not change their diffIDs. Before the fix they took the
// commit time, and every commit re-uploaded and re-pulled them.
func TestDependencyLayers_DiffIDStableAcrossSourceDateEpoch(t *testing.T) {
	ctx := context.Background()
	nm := writeStrategyDir(t, map[string]string{"dep/index.js": "module.exports = 1", "dep/package.json": `{"name":"dep"}`})
	vendor := writeStrategyDir(t, map[string]string{"v/index.js": "vendored"})
	native := writeStrategyDir(t, map[string]string{"addon.txt": "not an ELF, just bytes"})

	build := func(createdAt time.Time) map[string]string {
		t.Setenv("POKKUM_CACHE_DIR", t.TempDir()) // no cache hit may stand in for a rebuild
		req := newRequest(t, ports.LinuxAMD64)
		req.Strategy = ports.StrategyLayered
		req.CreatedAt = createdAt
		req.NoStrip = true
		req.BunRuntime = ports.BunResolverResult{BinaryPath: writeBinary(t, "bun", []byte("#!/bin/sh\necho bun"))}
		req.AppServerDir = writeStrategyDir(t, map[string]string{"index.js": "server entry"})
		req.AppNodeModulesDir, req.AppVendorDir, req.AppNativeDir = nm, vendor, native
		img, err := NewPackager(testLogger()).Build(ctx, req)
		if err != nil {
			t.Fatalf("build (createdAt=%s): %v", createdAt, err)
		}
		return diffIDsByHistory(t, img)
	}

	a := build(buildEpoch)
	b := build(buildEpoch.Add(97 * 24 * time.Hour))
	for _, prefix := range []string{ports.AppNodeModulesDirPrefix, ports.AppVendorDirPrefix, ports.AppNativeDirPrefix} {
		da, db := a[prefix], b[prefix]
		if da == "" || db == "" {
			t.Fatalf("no %s layer found (got %v)", prefix, a)
		}
		if da != db {
			t.Errorf("%s diffID changed with SOURCE_DATE_EPOCH alone (%s vs %s): an app-only commit would re-upload it", prefix, da, db)
		}
	}
	// The opposite direction, side by side: the server layer IS this commit's content.
	if a[ports.AppServerDirPrefix] == b[ports.AppServerDirPrefix] {
		t.Errorf("server layer diffID did not change with SOURCE_DATE_EPOCH; the test is not varying what it claims to")
	}
}

func diffIDsByHistory(t *testing.T, img v1.Image) map[string]string {
	t.Helper()
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	layers, err := img.Layers()
	if err != nil {
		t.Fatalf("layers: %v", err)
	}
	out := map[string]string{}
	li := 0
	for _, h := range cfg.History {
		if h.EmptyLayer {
			continue
		}
		if li >= len(layers) {
			break
		}
		if p, ok := strings.CutPrefix(h.CreatedBy, "pokkum: add "); ok {
			d, err := layers[li].DiffID()
			if err != nil {
				t.Fatalf("diffID: %v", err)
			}
			out[p] = d.String()
		}
		li++
	}
	return out
}

// TestDependencyTreeEpoch pins the epoch's contract: deterministic, inside its
// span, moved by a change the layer would carry (a path or a size), and not
// moved by what the layer ignores (directory entries, file modes).
func TestDependencyTreeEpoch(t *testing.T) {
	ctx := context.Background()
	dir := writeStrategyDir(t, map[string]string{"a/x.js": "12345", "b.js": "1"})
	e1, err := dependencyTreeEpoch(ctx, dir, pruneutils.PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if e2, _ := dependencyTreeEpoch(ctx, dir, pruneutils.PruneOptions{}); !e1.Equal(e2) {
		t.Fatalf("not deterministic: %s vs %s", e1, e2)
	}
	if e1.Unix() < 0 || e1.Unix() >= dependencyEpochSpan {
		t.Fatalf("epoch %s outside [1970, 1970+2^30s)", e1)
	}

	if err := os.Chmod(filepath.Join(dir, "b.js"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if e, _ := dependencyTreeEpoch(ctx, dir, pruneutils.PruneOptions{}); !e.Equal(e1) {
		t.Errorf("mode change / empty dir moved the epoch (%s -> %s): the layer ignores both, so two checkouts would disagree", e1, e)
	}

	// A file the layer prunes (macOS metadata) must not move it either: one
	// machine's .DS_Store would otherwise change the diffID of identical bytes.
	if err := os.WriteFile(filepath.Join(dir, "a", ".DS_Store"), []byte("finder junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if e, _ := dependencyTreeEpoch(ctx, dir, pruneutils.PruneOptions{}); !e.Equal(e1) {
		t.Errorf("a pruned junk file moved the epoch (%s -> %s): the layer drops it, so the timestamp must ignore it", e1, e)
	}

	if err := os.WriteFile(filepath.Join(dir, "a/x.js"), []byte("123456"), 0o644); err != nil {
		t.Fatal(err)
	}
	if e, _ := dependencyTreeEpoch(ctx, dir, pruneutils.PruneOptions{}); e.Equal(e1) {
		t.Errorf("a size change did not move the epoch: mtime-based ETags would survive a dependency upgrade")
	}
}
