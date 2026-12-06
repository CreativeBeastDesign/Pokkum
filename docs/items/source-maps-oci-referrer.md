<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: source-maps-oci-referrer)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Source maps as an OCI referrer

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | feature |
| Tier | polish |
| Area | Build & Packaging |

## Summary

Layered images no longer ship the server's *.map files (unless --sourcemap). They are archived reproducibly to .pokkum/sourcemaps/server-sourcemaps.tar.gz and, on push, attached to the image digest as an OCI 1.1 referrer (artifactType application/vnd.pokkum.sourcemaps.v1.tar+gzip).

## Implementation

- [internal/core/sourcemaps.go](../../internal/core/sourcemaps.go)
- [internal/adapters/registry/referrer.go](../../internal/adapters/registry/referrer.go)

## Known Limitations

- A registry without the OCI 1.1 Referrers API keeps the local archive only; there is no tag fallback.
- No Sentry upload of its own: an error tracker or a CI step fetches the referrer by the image digest.

