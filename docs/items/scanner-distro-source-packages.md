<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: scanner-distro-source-packages)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Image scanner finds Debian/Alpine library CVEs and rates them

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | hardening |
| Tier | foundation |
| Area | Supply Chain & Attestation |

## Summary

`pokkum scan` and the build's base-image CVE gate query OS packages under their source package, hydrate OSV's batch stubs, and score CVSS vectors — matching trivy's findings on distroless bases.

## Problem

The OSV-backed image scanner queried Debian binary packages (`libssl3`) where OSV keys
advisories by source package (`openssl`), read severity from `querybatch` results that only
ever carry `{id, modified}`, parsed CVSS vectors as numbers and matched fix versions across
Debian releases. On `distroless/cc-debian12` it reported none of trivy's libssl3 finding and
rated every Debian finding "medium". The test mock encoded the same assumptions.

## Implementation

- [internal/adapters/scanner/osvrecord.go](../../internal/adapters/scanner/osvrecord.go)
- [internal/adapters/scanner/adapter.go](../../internal/adapters/scanner/adapter.go)
- [internal/adapters/scannerutils/scannerutils.go](../../internal/adapters/scannerutils/scannerutils.go)

## Known Limitations

- Where Debian has not assigned an urgency, severity comes from the record's CVSS v3 vector (NVD-style), which can rank unfixed glibc/openssl CVEs HIGH or CRITICAL where trivy's vendor consensus says LOW/MEDIUM — so an opt-in `--fail-on-cve` gate on a Debian base is stricter than trivy.
- Records carrying only CVSS v2 or v4 vectors fall back to a `medium` rating.
- Each distinct advisory costs one extra OSV request per process (eight in parallel); a failed fetch marks the scan incomplete.

## Related

- [Dedicated chainguard-static base image preset](chainguard-static-preset.md)
- [CVE gate counts only fixable findings; base-image scans can be reused locally](cve-gate-fixable-only-and-scan-reuse.md)

