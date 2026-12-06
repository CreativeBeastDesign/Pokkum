<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: node-modules-unreachable-prune)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# node_modules JavaScript nothing can load is left out

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | feature |
| Tier | polish |
| Area | Build & Packaging |

## Summary

For packages with an exports map, .js/.cjs/.mjs/.ts files that no entry point, static or deep import, app-output import or file-name mention reaches are left out of /app/node_modules (date-fns' CDN bundles: -5.5 MB in the benchmark app). --no-prune-unreachable keeps them.

## Implementation

- [internal/adapters/pruneutils/unreachable.go](../../internal/adapters/pruneutils/unreachable.go)
- [internal/adapters/packager/packager.go](../../internal/adapters/packager/packager.go)

## Known Limitations

- Packages without an exports map, or with a computed require()/import(), are left whole.
- A file loaded only through a name built at runtime from fragments (no literal file name anywhere) would be missed; the computed-require rule catches the common forms. --no-prune-unreachable is the escape hatch.

