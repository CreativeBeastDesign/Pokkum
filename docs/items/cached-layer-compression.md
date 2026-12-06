<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: cached-layer-compression)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Smaller cached layers, and a layer cache keyed on encoder settings

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | hardening |
| Tier | polish |
| Area | Build & Packaging |

## Summary

The Bun, pokkum-init and pokkum-static layers are compressed at gzip BestCompression (Bun 1.4.4: 44.2 → 38.4 MB per platform), and the layer cache key now includes the encoder version and levels. PID-1 binaries are built with nethttpomithttp2; static builds no longer write .zst sidecars.

## Implementation

- [internal/adapters/packager/effort.go](../../internal/adapters/packager/effort.go)
- [internal/adapters/layercacheutils/layercacheutils.go](../../internal/adapters/layercacheutils/layercacheutils.go)

## Known Limitations

- First build after upgrading recompresses the Bun layer once (about 3.5 s per platform); later builds hit the cache.

