<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: base-image-blob-cache)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Verified on-disk cache of base-image blobs

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | feature |
| Tier | polish |
| Area | Build & Packaging |

## Summary

Base-image manifests, configs and layers are cached by sha256 under the Pokkum cache dir, shared across projects, verified on write and on every read. A warm build on an unchanged pokkum.lock makes no base-image registry requests (was 3 manifest + 14 blob GETs). --no-base-cache / POKKUM_NO_BASE_CACHE=1 opt out; POKKUM_BASE_CACHE_MAX_MB caps it (2 GiB, LRU).

## Implementation

- [internal/adapters/blobcacheutils/blobcacheutils.go](../../internal/adapters/blobcacheutils/blobcacheutils.go)
- [internal/adapters/baseimage/blobcache.go](../../internal/adapters/baseimage/blobcache.go)

## Known Limitations

- Base signature verification still fetches the mutable .sig tag every build.

