<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: precompress-min-saving)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Precompressed sidecars only when they save enough; .zst opt-in

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | hardening |
| Tier | polish |
| Area | Build & Packaging |

## Summary

.gz/.br sidecars are written only when they save at least 1 KB and 10%; a sidecar from an earlier, compressible version of a file is removed. .zst sidecars for --strategy=static return with --precompress-zstd.

## Implementation

- [internal/adapters/precompressutils/precompressutils.go](../../internal/adapters/precompressutils/precompressutils.go)

