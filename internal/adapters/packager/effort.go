package packager

import (
	"fmt"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/layercacheutils"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// compressionEffort picks how hard a layer is compressed, by how often its
// bytes are produced.
//
// Per-build layers (app server/client, dependency trees, the exe app binary)
// are compressed on every build, so they keep the fast settings. The immutable
// binary layers (Bun, pokkum-init, pokkum-static) are cached on disk by content
// (layercacheutils) and compressed once per Bun or Pokkum version, so the extra
// CPU is paid once while every pull of every image benefits. Measured on the Bun
// 1.4.4 layer (99 MB tar): gzip BestSpeed 44.2 MB in 0.4 s, BestCompression
// 38.4 MB in 3.7 s.
//
// Both settings are deterministic (single-threaded encoders), and the level is
// part of layercacheutils.EncoderFormat, so a cache written at one level is
// never served for another.
type compressionEffort int

const (
	effortPerBuild compressionEffort = iota
	effortCached
)

func (e compressionEffort) gzipLevel() int {
	if e == effortCached {
		return gzip.BestCompression
	}
	return gzip.BestSpeed
}

func (e compressionEffort) zstdLevel() zstd.EncoderLevel {
	if e == effortCached {
		return zstd.SpeedBestCompression
	}
	return zstd.SpeedDefault
}

// cacheKey is the layer-cache key for a layer compressed at this effort. The
// levels themselves are hashed in, so changing one in gzipLevel/zstdLevel
// invalidates every cached blob without anyone remembering to bump
// layercacheutils.LayerFormatRevision: before, a level change kept serving
// blobs written at the old level (found 2026-12-05, when reverting the level
// left the golden digest unchanged because the cache answered).
func (e compressionEffort) cacheKey(targetPath, contentSHA256 string, platform ports.Platform, compression ports.CompressionAlgorithm) string {
	levels := fmt.Sprintf("gzip=%d zstd=%d", e.gzipLevel(), int(e.zstdLevel()))
	return layercacheutils.ComputeKey(targetPath, contentSHA256+"\x00"+levels, platform, compression)
}
