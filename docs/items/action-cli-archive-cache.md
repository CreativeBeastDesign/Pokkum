<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml (item id: action-cli-archive-cache)
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# GitHub Action caches the verified CLI archive

| Field | Value |
| --- | --- |
| Status | shipped |
| Kind | infra |
| Tier | polish |
| Area | Build & Packaging |

## Summary

The action resolves the CLI version to a concrete tag and caches the release archive per version, OS and architecture; install.sh re-verifies a cached archive against a freshly downloaded checksums.txt and replaces it on mismatch.

## Implementation

- [action.yml](../../action.yml)
- [install.sh](../../install.sh)

