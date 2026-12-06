<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: layer-volatility-order)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Layered images order layers by volatility

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | hardening |
| Tier | polish |
| Area | Build & Packaging |

## Summary

Bun, pokkum-init, then the dependency trees (vendor, node_modules, native), then the app's server, client and prerendered output, so an app-only deploy leaves the shared prefix intact.

## Implementation

- [internal/adapters/packager/packager.go](../../internal/adapters/packager/packager.go)

