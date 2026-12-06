package packager

import (
	"archive/tar"
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// imagePaths lists every regular file in img, in layer order.
func imagePaths(t *testing.T, img v1.Image) []string {
	t.Helper()
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range layers {
		rc, err := l.Uncompressed()
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(rc)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if h.Typeflag == tar.TypeReg {
				out = append(out, "/"+strings.TrimPrefix(h.Name, "/"))
			}
		}
		_ = rc.Close()
	}
	return out
}

func layeredShrinkRequest(t *testing.T) ports.PackageRequest {
	req := newRequest(t, ports.LinuxAMD64)
	req.Strategy = ports.StrategyLayered
	req.BunRuntime = ports.BunResolverResult{BinaryPath: writeBinary(t, "bun", []byte("#!/bin/sh\necho bun"))}
	req.AppServerDir = writeStrategyDir(t, map[string]string{
		"index.js":     "import { f } from 'lib/format'\n//# sourceMappingURL=index.js.map",
		"index.js.map": `{"version":3}`,
	})
	req.AppClientDir = writeStrategyDir(t, map[string]string{"app.js": "client asset"})
	req.AppNodeModulesDir = writeStrategyDir(t, map[string]string{
		"lib/package.json": `{"exports":{".":"./index.js","./format":"./format.js"}}`,
		"lib/index.js":     `export * from "./format.js"`,
		"lib/format.js":    `export const f = 1`,
		"lib/cdn.min.js":   `!function(){}()`,
	})
	return req
}

// TestBuild_ShipsOnlyReachableDependenciesAndNoServerMaps guards items 6 and
// 10 of the 2026-12-05 size audit: node_modules JavaScript nothing can load is
// not shipped, nor are the server's source maps, and each has its opt-out.
func TestBuild_ShipsOnlyReachableDependenciesAndNoServerMaps(t *testing.T) {
	req := layeredShrinkRequest(t)
	img, err := NewPackager(testLogger()).Build(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	paths := imagePaths(t, img)
	for _, gone := range []string{"/app/node_modules/lib/cdn.min.js", "/app/server/index.js.map"} {
		if slices.Contains(paths, gone) {
			t.Errorf("%s shipped", gone)
		}
	}
	for _, kept := range []string{"/app/node_modules/lib/format.js", "/app/node_modules/lib/index.js", "/app/server/index.js"} {
		if !slices.Contains(paths, kept) {
			t.Errorf("%s missing", kept)
		}
	}

	req = layeredShrinkRequest(t)
	req.NoPruneUnreachable = true
	req.Sourcemap = true
	img, err = NewPackager(testLogger()).Build(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	paths = imagePaths(t, img)
	for _, kept := range []string{"/app/node_modules/lib/cdn.min.js", "/app/server/index.js.map"} {
		if !slices.Contains(paths, kept) {
			t.Errorf("opt-out: %s missing", kept)
		}
	}
}

// TestBuild_LayersOrderedByVolatility pins the layered layer order: the
// dependency trees come before the app's own server and client output, so a
// deploy that changes only app code leaves the shared prefix intact.
func TestBuild_LayersOrderedByVolatility(t *testing.T) {
	req := layeredShrinkRequest(t)
	img, err := NewPackager(testLogger()).Build(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, h := range cfg.History {
		if strings.HasPrefix(h.CreatedBy, "pokkum: add /app/") {
			order = append(order, strings.TrimPrefix(h.CreatedBy, "pokkum: add "))
		}
	}
	nm, server, client := slices.Index(order, "/app/node_modules"), slices.Index(order, "/app/server"), slices.Index(order, "/app/client")
	if nm < 0 || server < 0 || client < 0 || nm > server || server > client {
		t.Fatalf("layer order %v: want /app/node_modules before /app/server before /app/client", order)
	}
}

// TestBuild_StaticZstdSidecarsAreOptIn: .zst copies only with
// --precompress-zstd (PrecompressZstd); br and gzip always.
func TestBuild_StaticZstdSidecarsAreOptIn(t *testing.T) {
	big := strings.Repeat("function f(){return 1}\n", 400)
	for _, zst := range []bool{false, true} {
		req := newRequest(t, ports.LinuxAMD64)
		req.Strategy = ports.StrategyStatic
		req.StaticServer = []byte("fake-pokkum-static-binary")
		req.AppClientDir = writeStrategyDir(t, map[string]string{"app.js": big})
		req.AppPrerenderedDir = writeStrategyDir(t, map[string]string{"index.html": "page"})
		req.PrecompressZstd = zst
		img, err := NewPackager(testLogger()).Build(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		paths := imagePaths(t, img)
		if !slices.Contains(paths, "/app/client/app.js.br") || !slices.Contains(paths, "/app/client/app.js.gz") {
			t.Errorf("zstd=%v: br/gz sidecars missing: %v", zst, paths)
		}
		if got := slices.Contains(paths, "/app/client/app.js.zst"); got != zst {
			t.Errorf("PrecompressZstd=%v but .zst shipped=%v", zst, got)
		}
	}
}
