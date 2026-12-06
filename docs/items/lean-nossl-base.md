<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: lean-nossl-base)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Lean distroless/base-nossl base for default Bun builds

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | feature |
| Tier | polish |
| Area | Build & Packaging |

## Summary

When `base` is unset, a default Bun build whose dependency trees need only glibc gets distroless/base-nossl-debian12 — about 9 MB smaller and without OpenSSL, the source of the default base's only HIGH CVE.

## Problem

Bun links only against glibc, yet every image carried cc-debian12's libstdc++, libgcc and
libssl3. The base must be chosen before the build (the CVE gate, VEX labels and cache key
bind to it), so the choice is predicted from `node_modules`, then re-verified against the
built trees and the Bun binary; a need outside glibc fails the build and names it.

## Flags

- `--base`
- `base`

## Implementation

- [internal/core/leanbase.go](../../internal/core/leanbase.go)
- [internal/adapters/nativeinspect/sharedlibs.go](../../internal/adapters/nativeinspect/sharedlibs.go)

## Known Limitations

- Libraries loaded with dlopen at runtime (Bun FFI) are invisible to the check; such projects should set `base: distroless`.
- Applies only to the pinned default Bun version without `--bun-binary` or a stub launcher, and never to offline/hermetic builds; anything else keeps cc-debian12.
- A production dependency with a prebuilt for another OS on the build host (sharp on a Mac) keeps cc-debian12, because the Linux counterpart's needs cannot be checked from that host — even when that counterpart would have been fine.

