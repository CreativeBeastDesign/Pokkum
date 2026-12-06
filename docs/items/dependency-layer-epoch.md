<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: dependency-layer-epoch)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Dependency layers no longer change with every commit

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | hardening |
| Tier | polish |
| Area | Build & Packaging |

## Summary

node_modules, vendor and native layers take their tar timestamp from the dependency tree instead of SOURCE_DATE_EPOCH, so an app-only commit re-pushes and re-pulls only the app layers.

## Implementation

- [internal/adapters/packager/depepoch.go](../../internal/adapters/packager/depepoch.go)

## Known Limitations

- The timestamp hashes paths and sizes only, so an edit that changes no size anywhere in the tree keeps the old time (the layer bytes still change).

