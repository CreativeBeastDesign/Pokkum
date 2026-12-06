package packager

import (
	"context"
	"io"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// gzipXFL returns the gzip header's XFL byte: 2 for maximum compression,
// 4 for the fastest level. It is the observable the effort tiers set.
func gzipXFL(t *testing.T, l v1.Layer) byte {
	t.Helper()
	rc, err := l.Compressed()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close() //nolint:errcheck // test
	hdr := make([]byte, 10)
	if _, err := io.ReadFull(rc, hdr); err != nil {
		t.Fatal(err)
	}
	return hdr[8]
}

// TestCompressionEffort_CachedLayersUseBestCompression guards the 2026-12-05
// change: the Bun/init/static layers are compressed once per version and pulled
// by every deploy, so they get best compression; per-build layers stay fast.
func TestCompressionEffort_CachedLayersUseBestCompression(t *testing.T) {
	t.Setenv("POKKUM_CACHE_DIR", t.TempDir())
	ctx := context.Background()
	bin := writeBinary(t, "bun", []byte("#!/bin/sh\necho bun-runtime"))
	cached, err := BuildCustomFileLayer(ctx, ports.LinuxAMD64, ports.BunBinaryPath, bin, "", pinnedImmutableBinaryEpoch, ports.CompressionGzip)
	if err != nil {
		t.Fatal(err)
	}
	if x := gzipXFL(t, cached); x != 2 {
		t.Errorf("cached Bun layer gzip XFL = %d, want 2 (best compression)", x)
	}
	tree := writeStrategyDir(t, map[string]string{"index.js": "app"})
	perBuild, err := BuildDirectoryTreeLayer(ctx, ports.LinuxAMD64, tree, ports.AppServerDirPrefix, buildEpoch, ports.CompressionGzip)
	if err != nil {
		t.Fatal(err)
	}
	if x := gzipXFL(t, perBuild); x != 4 {
		t.Errorf("per-build tree layer gzip XFL = %d, want 4 (fastest): it is recompressed on every build", x)
	}
}
