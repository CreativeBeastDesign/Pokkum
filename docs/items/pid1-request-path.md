<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: pid1-request-path)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Faster readiness and conditional requests in the PID-1 binaries

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | hardening |
| Tier | polish |
| Area | Build & Packaging |

## Summary

pokkum-init probes the app's readiness endpoint every 150 ms until the first success (then each second) over one reused connection. pokkum-static answers a matching If-None-Match from a startup file index and its ETag cache without opening the file (about 30 µs to under 1 µs per 304).

## Implementation

- [supervisor/cmd/pokkum-init/probe.go](../../supervisor/cmd/pokkum-init/probe.go)
- [supervisor/cmd/pokkum-static/server.go](../../supervisor/cmd/pokkum-static/server.go)

