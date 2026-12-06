package layercacheutils

import (
	"strings"
	"testing"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// TestComputeKey_EncoderFormatIsAnInput guards the 2026-12-05 fix: the cached
// layer's compression level and compressor version determine its bytes, so they
// must determine its key. Without this, raising the level (or upgrading
// klauspost/compress) served the old bytes from a warm cache and made the image
// digest depend on the state of ~/.cache.
func TestComputeKey_EncoderFormatIsAnInput(t *testing.T) {
	a := computeKey("layer-format/1 klauspost-compress/v1.18.0", "/usr/local/bin/bun", "abc", ports.LinuxAMD64, ports.CompressionGzip)
	b := computeKey("layer-format/2 klauspost-compress/v1.18.0", "/usr/local/bin/bun", "abc", ports.LinuxAMD64, ports.CompressionGzip)
	c := computeKey("layer-format/2 klauspost-compress/v1.18.1", "/usr/local/bin/bun", "abc", ports.LinuxAMD64, ports.CompressionGzip)
	if a == b || b == c {
		t.Fatalf("encoder format does not reach the key: %s %s %s", a, b, c)
	}
	if got := ComputeKey("/usr/local/bin/bun", "abc", ports.LinuxAMD64, ports.CompressionGzip); got != computeKey(EncoderFormat(), "/usr/local/bin/bun", "abc", ports.LinuxAMD64, ports.CompressionGzip) {
		t.Fatalf("ComputeKey does not use EncoderFormat()")
	}
	if f := EncoderFormat(); !strings.Contains(f, "klauspost-compress/v") {
		t.Errorf("EncoderFormat() = %q: the compressor version is missing, so a library upgrade would not invalidate the cache", f)
	}
}
