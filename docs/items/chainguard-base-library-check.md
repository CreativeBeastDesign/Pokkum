<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: chainguard-base-library-check)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# --base chainguard is checked against its own library set

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | hardening |
| Tier | polish |
| Area | Build & Packaging |

## Summary

Builds on cgr.dev/chainguard/glibc-dynamic verify after Prepare that nothing shipped needs a library the image lacks (it has glibc, libgcc_s and libstdc++, but no libssl or libgomp), and fail with the opt-out instead of producing an image that cannot start.

## Implementation

- [internal/core/leanbase.go](../../internal/core/leanbase.go)

## Related

- [Lean distroless/base-nossl base for default Bun builds](lean-nossl-base.md)

