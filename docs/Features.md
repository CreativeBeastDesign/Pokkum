<!--
GENERATED — DO NOT EDIT BY HAND.
Source: docs/roadmap/*.yaml
Regenerate with: make docs   (or: go run ./scripts/gen-docs)
-->

# Features

## Build & Packaging

### [Verified on-disk cache of base-image blobs](items/base-image-blob-cache.md)

Base-image manifests, configs and layers are cached by sha256 under the Pokkum cache dir, shared across projects, verified on write and on every read. A warm build on an unchanged pokkum.lock makes no base-image registry requests (was 3 manifest + 14 blob GETs). --no-base-cache / POKKUM_NO_BASE_CACHE=1 opt out; POKKUM_BASE_CACHE_MAX_MB caps it (2 GiB, LRU).

- Implementation:
  - [internal/adapters/blobcacheutils/blobcacheutils.go](../internal/adapters/blobcacheutils/blobcacheutils.go)
  - [internal/adapters/baseimage/blobcache.go](../internal/adapters/baseimage/blobcache.go)

### [Bun release checksum verification](items/bun-release-integrity.md)

Every downloaded Bun release archive is checksum-verified before extraction — pinned digests for common versions, Bun's own GPG-signed SHASUMS256.txt.asc for anything else — failing closed rather than silently installing an unverifiable download.

- Implementation:
  - [internal/adapters/bunruntime/resolver.go](../internal/adapters/bunruntime/resolver.go)

### [Smaller cached layers, and a layer cache keyed on encoder settings](items/cached-layer-compression.md)

The Bun, pokkum-init and pokkum-static layers are compressed at gzip BestCompression (Bun 1.4.4: 44.2 → 38.4 MB per platform), and the layer cache key now includes the encoder version and levels. PID-1 binaries are built with nethttpomithttp2; static builds no longer write .zst sidecars.

- Implementation:
  - [internal/adapters/packager/effort.go](../internal/adapters/packager/effort.go)
  - [internal/adapters/layercacheutils/layercacheutils.go](../internal/adapters/layercacheutils/layercacheutils.go)

### [--base chainguard is checked against its own library set](items/chainguard-base-library-check.md)

Builds on cgr.dev/chainguard/glibc-dynamic verify after Prepare that nothing shipped needs a library the image lacks (it has glibc, libgcc_s and libstdc++, but no libssl or libgomp), and fail with the opt-out instead of producing an image that cannot start.

- Implementation:
  - [internal/core/leanbase.go](../internal/core/leanbase.go)

### [Dependency layers no longer change with every commit](items/dependency-layer-epoch.md)

node_modules, vendor and native layers take their tar timestamp from the dependency tree instead of SOURCE_DATE_EPOCH, so an app-only commit re-pushes and re-pulls only the app layers.

- Implementation:
  - [internal/adapters/packager/depepoch.go](../internal/adapters/packager/depepoch.go)

### [Hermetic build mode (--hermetic)](items/hermetic-build-mode.md)

Enforces real Linux network-namespace isolation for the build subprocess (no IP egress regardless of what a compromised dependency's build-time code tries), falling back to advisory-only isolation elsewhere.

- Flags: `--hermetic`, `--hermetic-mount-isolation`
- Implementation:
  - [internal/core/pipeline.go](../internal/core/pipeline.go)

### [Layered images order layers by volatility](items/layer-volatility-order.md)

Bun, pokkum-init, then the dependency trees (vendor, node_modules, native), then the app's server, client and prerendered output, so an app-only deploy leaves the shared prefix intact.

- Implementation:
  - [internal/adapters/packager/packager.go](../internal/adapters/packager/packager.go)

### [Layered-strategy runtime hardening (stub launcher + startup attestation)](items/layered-runtime-hardening.md)

Two composable mitigations for stock Bun's full CLI attack surface in a layered image: a non-foldable compiled entrypoint launcher, and a supervisor-verified startup digest over the /app tree.

- Flags: `--stub-launcher`, `POKKUM_STUB_LAUNCHER`, `POKKUM_ATTESTATION_DIGEST`
- Implementation:
  - [internal/adapters/bunexec/compiler.go](../internal/adapters/bunexec/compiler.go)
  - [internal/adapters/packager/packager.go](../internal/adapters/packager/packager.go)

### [Lean distroless/base-nossl base for default Bun builds](items/lean-nossl-base.md)

When `base` is unset, a default Bun build whose dependency trees need only glibc gets distroless/base-nossl-debian12 — about 9 MB smaller and without OpenSSL, the source of the default base's only HIGH CVE.

- Flags: `--base`, `base`
- Implementation:
  - [internal/core/leanbase.go](../internal/core/leanbase.go)
  - [internal/adapters/nativeinspect/sharedlibs.go](../internal/adapters/nativeinspect/sharedlibs.go)

### [Zero-dependency multi-arch OCI compilation](items/multi-arch-oci-compilation.md)

Compiles a SvelteKit project straight into a multi-arch (linux/amd64, linux/arm64) OCI image with no Docker daemon or buildkit, using the project's configured adapter — or injecting one virtually into .pokkum/vite.config.ts when its two preconditions hold.

- Flags: `--strategy`, `--platform`
- Implementation:
  - [internal/core/pipeline.go](../internal/core/pipeline.go)
  - [internal/adapters/bunexec/compiler.go](../internal/adapters/bunexec/compiler.go)
  - [internal/adapters/packager/packager.go](../internal/adapters/packager/packager.go)

### [node_modules JavaScript nothing can load is left out](items/node-modules-unreachable-prune.md)

For packages with an exports map, .js/.cjs/.mjs/.ts files that no entry point, static or deep import, app-output import or file-name mention reaches are left out of /app/node_modules (date-fns' CDN bundles: -5.5 MB in the benchmark app). --no-prune-unreachable keeps them.

- Implementation:
  - [internal/adapters/pruneutils/unreachable.go](../internal/adapters/pruneutils/unreachable.go)
  - [internal/adapters/packager/packager.go](../internal/adapters/packager/packager.go)

### [Faster readiness and conditional requests in the PID-1 binaries](items/pid1-request-path.md)

pokkum-init probes the app's readiness endpoint every 150 ms until the first success (then each second) over one reused connection. pokkum-static answers a matching If-None-Match from a startup file index and its ETag cache without opening the file (about 30 µs to under 1 µs per 304).

- Implementation:
  - [supervisor/cmd/pokkum-init/probe.go](../supervisor/cmd/pokkum-init/probe.go)
  - [supervisor/cmd/pokkum-static/server.go](../supervisor/cmd/pokkum-static/server.go)

### [Precompressed sidecars only when they save enough; .zst opt-in](items/precompress-min-saving.md)

.gz/.br sidecars are written only when they save at least 1 KB and 10%; a sidecar from an earlier, compressible version of a file is removed. .zst sidecars for --strategy=static return with --precompress-zstd.

- Implementation:
  - [internal/adapters/precompressutils/precompressutils.go](../internal/adapters/precompressutils/precompressutils.go)

### [Registry push throughput, tagging, and composite remote-cache](items/registry-push-and-cache.md)

Parallel HTTP/2 layer uploads, cross-repo blob mounting, idempotent pushes, repeatable --tag support, and a composite input hash that skips a full rebuild in sub-100ms on a verified registry cache hit.

- Flags: `--tag`, `--push-concurrency`, `--cache-verify`, `--compression`
- Implementation:
  - [internal/adapters/registry/push.go](../internal/adapters/registry/push.go)
  - [internal/adapters/registry/mount.go](../internal/adapters/registry/mount.go)
  - [internal/adapters/layercacheutils/layercacheutils.go](../internal/adapters/layercacheutils/layercacheutils.go)

### [Rolling-deploy asset overlay (--asset-overlay)](items/rolling-deploy-asset-overlay.md)

Merges the last N generations' immutable /_app/immutable client assets into a separate overlay layer, registry-side, so a browser holding a prior generation's HTML never hits a 404 mid-rollout.

- Flags: `--asset-overlay`, `--asset-overlay-from`
- Implementation:
  - [internal/ports/assetoverlay.go](../internal/ports/assetoverlay.go)
  - [internal/adapters/assetoverlay](../internal/adapters/assetoverlay)
  - [internal/core/pipeline.go](../internal/core/pipeline.go)
  - [internal/adapters/packager/packager.go](../internal/adapters/packager/packager.go)
  - [tests/integration/asset_overlay_e2e_test.go](../tests/integration/asset_overlay_e2e_test.go)

### [Exclude routes from the production build](items/route-exclusion-filter.md)

Dev-only routes are bundle entry points, so tree-shaking cannot remove them; a build-time filter would keep their code out of the image entirely — which output filtering cannot do.

- Flags: `--exclude-route`
- Implementation:
  - [internal/adapters/routefilterutils/mirror.go](../internal/adapters/routefilterutils/mirror.go)
  - [internal/adapters/bunexec/route_mirror.go](../internal/adapters/bunexec/route_mirror.go)
  - [internal/adapters/sveltekitutils/injector.go](../internal/adapters/sveltekitutils/injector.go)

### [Exclude prerendered routes from the packaged image](items/route-exclusion-output-filter.md)

A first phase of route exclusion: --exclude-route / build.exclude_routes drops prerendered routes from the output before packaging, and warns about links left pointing at them.

- Flags: `--exclude-route`
- Implementation:
  - [internal/adapters/routefilterutils/routefilter.go](../internal/adapters/routefilterutils/routefilter.go)
  - [internal/adapters/routefilter/adapter.go](../internal/adapters/routefilter/adapter.go)
  - [internal/ports/routefilter.go](../internal/ports/routefilter.go)

### [--runtime=node, the second runtime dimension](items/runtime-node.md)

Targets a distroless-node base and execs adapter-node output directly under /nodejs/bin/node with no Bun layer at all, proven by a real Docker boot and, since e918c52, an automated smoke test.

- Flags: `--runtime=bun`, `--runtime=node`
- Implementation:
  - [internal/core/model.go](../internal/core/model.go)
  - [internal/core/pipeline.go](../internal/core/pipeline.go)
  - [internal/core/runtime_node_test.go](../internal/core/runtime_node_test.go)
  - [tests/integration/runtime_smoke_node_test.go](../tests/integration/runtime_smoke_node_test.go)

### [Scoped secret-allow annotations](items/scoped-secret-allow-annotations.md)

--allow-secret-pattern is a global regex; an inline pokkum:allow-secret comment gives a known-safe line the scoped exemption it actually needs.

- Flags: `--allow-secret-pattern`

### [Source maps as an OCI referrer](items/source-maps-oci-referrer.md)

Layered images no longer ship the server's *.map files (unless --sourcemap). They are archived reproducibly to .pokkum/sourcemaps/server-sourcemaps.tar.gz and, on push, attached to the image digest as an OCI 1.1 referrer (artifactType application/vnd.pokkum.sourcemaps.v1.tar+gzip).

- Implementation:
  - [internal/core/sourcemaps.go](../internal/core/sourcemaps.go)
  - [internal/adapters/registry/referrer.go](../internal/adapters/registry/referrer.go)

### [--strategy=static](items/strategy-static.md)

Compiles a pure static SvelteKit site onto chainguard/static with an embedded pokkum-static Go file server as PID 1 — genuinely functional only since 2026-08-19, after six independent bugs were found by its first real boot test.

- Flags: `--strategy=static`, `--static`
- Implementation:
  - [internal/adapters/staticserver](../internal/adapters/staticserver)
  - [supervisor/cmd/pokkum-static/main.go](../supervisor/cmd/pokkum-static/main.go)
  - [supervisor/cmd/pokkum-static/server.go](../supervisor/cmd/pokkum-static/server.go)
  - [internal/adapters/bunexec/compiler.go](../internal/adapters/bunexec/compiler.go)
  - [testdata/fixtures/sveltekit-static](../testdata/fixtures/sveltekit-static)

### [Detect dependencies that will be missing at runtime](items/unresolved-import-guard.md)

A build-time check that every externalised dependency resolves inside the image, read from the manifest adapter-node itself externalises from rather than from the bundle.

- Implementation:
  - [internal/adapters/bunexec/unresolved_imports.go](../internal/adapters/bunexec/unresolved_imports.go)
  - [internal/adapters/bunexec/compiler.go](../internal/adapters/bunexec/compiler.go)

## Developer Experience

### [pokkum adopt](items/adopt-codemod.md)

Migrates SvelteKit projects off `adapter-node`, `adapter-vercel`, `adapter-auto`, or a legacy Dockerfile onto Pokkum compilation defaults.

- Implementation:
  - [cmd/pokkum/adopt.go](../cmd/pokkum/adopt.go)

### [pokkum config view / validate, build profiles](items/config-management.md)

Inspects resolved build configuration, strictly validates `.pokkum.yaml` schema and profile consistency, and applies named profile overrides at build time.

- Flags: `--profile`, `-P`
- Implementation:
  - [cmd/pokkum/config.go](../cmd/pokkum/config.go)

### [pokkum dev (container-parity hot reload)](items/dev-hot-reload.md)

Builds the image, loads it into the local Docker/Podman daemon, and rebuilds on source changes so local iteration exercises the same runtime the production image ships.

- Flags: `--debug`, `--port`, `--watch`, `--env-file`, `--platform`, `--bun-binary`, `--bun-variant`, `--bun-version`
- Implementation:
  - [cmd/pokkum/dev.go](../cmd/pokkum/dev.go)

### [pokkum doctor](items/doctor-preflight.md)

Audits local Bun runtime, SvelteKit version compatibility, `.pokkumignore`, and registry credentials, with `--fix` for mechanical repairs.

- Flags: `--fix`
- Implementation:
  - [cmd/pokkum/doctor.go](../cmd/pokkum/doctor.go)

### [pokkum init detects bun vs node, and the base image that carries it](items/init-runtime-detection.md)

`runtime: bun|node` is inferred from the project's own toolchain, and drags the paired base preset along so the two cannot disagree.

- Implementation:
  - [internal/adapters/sveltekitutils/runtimedetect.go](../internal/adapters/sveltekitutils/runtimedetect.go)
  - [internal/adapters/config/config.go](../internal/adapters/config/config.go)
  - [internal/ports/config.go](../internal/ports/config.go)
  - [cmd/pokkum/init.go](../cmd/pokkum/init.go)

### [Standardized machine-readable output (--output=json)](items/json-output-envelope.md)

`--output=json` emits a machine-readable envelope on most commands — but not on `build` or `dev`, where it is accepted and silently ignored.

- Flags: `--output`
- Implementation:
  - [cmd/pokkum/main.go](../cmd/pokkum/main.go)
  - [cmd/pokkum/build.go](../cmd/pokkum/build.go)
  - [cmd/pokkum/dev.go](../cmd/pokkum/dev.go)

### [pokkum explain / explain why / explain diff](items/layer-origin-tracing.md)

Reads a real OCI image and reports its actual per-layer digests, sizes, and file origins, and diffs two images layer-by-layer.

- Implementation:
  - [cmd/pokkum/explain.go](../cmd/pokkum/explain.go)

### [pokkum dev --no-container](items/no-container-dev-mode.md)

Runs the project's own dev server directly on the host, skipping image construction entirely, for the fastest possible local iteration loop.

- Flags: `--no-container`
- Implementation:
  - [cmd/pokkum/dev.go](../cmd/pokkum/dev.go)

### [pokkum deploy (Dokploy, SwiftWave)](items/paas-deploy-targets.md)

Hands a pushed image straight to a self-hosted PaaS control plane, so a `deploy:` block in `.pokkum.yaml` replaces a hand-written CI deploy step.

- Flags: `--no-deploy`, `--image`
- Implementation:
  - [cmd/pokkum/deploy.go](../cmd/pokkum/deploy.go)
  - [internal/core/deploy.go](../internal/core/deploy.go)
  - [internal/ports/deploy.go](../internal/ports/deploy.go)
  - [internal/adapters/deploy/deploy.go](../internal/adapters/deploy/deploy.go)
  - [internal/adapters/deploy/dokploy.go](../internal/adapters/deploy/dokploy.go)
  - [internal/adapters/deploy/swiftwave.go](../internal/adapters/deploy/swiftwave.go)

### [pokkum upgrade](items/signed-self-update.md)

Checks for new releases and verifies the release binary's checksum signature via Cosign before self-replacing.

- Implementation:
  - [cmd/pokkum/upgrade.go](../cmd/pokkum/upgrade.go)

### [pokkum build preflight for strategy: static](items/static-strategy-preflight.md)

`pokkum build --strategy=static` refuses before it starts when the project has code SvelteKit cannot prerender, listing every offending file.

- Flags: `--allow-server-code-in-static`
- Implementation:
  - [internal/ports/staticviability.go](../internal/ports/staticviability.go)
  - [internal/adapters/staticviability/staticviability.go](../internal/adapters/staticviability/staticviability.go)
  - [internal/core/pipeline.go](../internal/core/pipeline.go)
  - [internal/core/staticgate_test.go](../internal/core/staticgate_test.go)
  - [cmd/pokkum/build.go](../cmd/pokkum/build.go)
  - [cmd/pokkum/staticgate_wiring_test.go](../cmd/pokkum/staticgate_wiring_test.go)

### [Static-viability analysis (does this project need a server?)](items/static-viability-analyzer.md)

Scans a project's routes for server-side code and reports what rules a static build out, feeding `pokkum init`'s strategy default.

- Implementation:
  - [internal/adapters/sveltekitutils/staticviability.go](../internal/adapters/sveltekitutils/staticviability.go)
  - [internal/adapters/sveltekitutils/staticviability_test.go](../internal/adapters/sveltekitutils/staticviability_test.go)
  - [cmd/pokkum/init_analysis.go](../cmd/pokkum/init_analysis.go)

### [pokkum init](items/workspace-init-wizard.md)

Guided interactive setup for `.pokkum.yaml` and `.pokkumignore`, with a non-interactive `--defaults` mode.

- Flags: `--defaults`
- Implementation:
  - [cmd/pokkum/init.go](../cmd/pokkum/init.go)

## Kubernetes & Operations

### [Cluster hardening defaults](items/cluster-hardening-defaults.md)

Injects secure `securityContext`, resource requests/limits, `NetworkPolicy`/`PodDisruptionBudget` manifests, and probe defaults into resolved Kubernetes workloads.

- Flags: `--security-context`, `--no-security-context`, `--network-policy`, `--with-otel-sidecar`
- Implementation:
  - [internal/adapters/k8s/resolver.go](../internal/adapters/k8s/resolver.go)

### [pokkum apply](items/k8s-apply.md)

Resolves manifests and applies them directly to a Kubernetes cluster via `kubectl apply -f -`, seeding rollback history from live cluster state first.

- Implementation:
  - [cmd/pokkum/apply.go](../cmd/pokkum/apply.go)
  - [internal/ports/k8s.go](../internal/ports/k8s.go)

### [pokkum resolve](items/k8s-uri-resolution.md)

Resolves `pokkum://` image URIs embedded in Kubernetes YAML manifests to immutable `repo@sha256:...` digest references.

- Implementation:
  - [cmd/pokkum/resolve.go](../cmd/pokkum/resolve.go)
  - [internal/adapters/k8s/resolver.go](../internal/adapters/k8s/resolver.go)

### [Monorepo affected-detection (--since)](items/monorepo-affected-detection.md)

Diffs each project's tree against a git ref and skips builds entirely for projects with no changes and a known prior digest.

- Flags: `--since`
- Implementation:
  - [internal/adapters/gitutils/affected.go](../internal/adapters/gitutils/affected.go)
  - [cmd/pokkum/k8s.go](../cmd/pokkum/k8s.go)

### [pokkum rollback](items/multi-generation-rollback.md)

Rolls back image references in Kubernetes manifests using `pokkum.dev/image-history` annotations, with generation depth selection.

- Flags: `-g`, `--generation`, `--list`, `--to`
- Implementation:
  - [cmd/pokkum/rollback.go](../cmd/pokkum/rollback.go)

### [Multi-registry authentication (--registry-config)](items/multi-registry-auth.md)

Shells out to `docker-credential-*` binaries (ECR, GCR, OSXKeychain) with in-memory caching, falling back to static `auths` blocks.

- Flags: `--registry-config`
- Implementation:
  - [internal/adapters/registryutils/keychain.go](../internal/adapters/registryutils/keychain.go)

## Observability

### [App-controlled readiness (/readyz follows the app's own endpoint)](items/app-readiness-endpoint.md)

pokkum-init can poll an endpoint the app owns (src/routes/api/ready, auto-detected) so /readyz reflects whether the app can serve, not only whether its port is open.

- Flags: `--ready-path`
- Implementation:
  - [supervisor/cmd/pokkum-init/probe.go](../supervisor/cmd/pokkum-init/probe.go)
  - [supervisor/cmd/pokkum-init/config.go](../supervisor/cmd/pokkum-init/config.go)
  - [internal/adapters/sveltekitutils/readyroute.go](../internal/adapters/sveltekitutils/readyroute.go)
  - [cmd/pokkum/build.go](../cmd/pokkum/build.go)

### [Kubernetes OTel Collector sidecar injection (--with-otel-sidecar)](items/otel-collector-sidecar.md)

Injects an OpenTelemetry Collector sidecar spec (4317 gRPC, 4318 HTTP, 8889 metrics) directly into generated Kubernetes workload manifests.

- Flags: `--with-otel-sidecar`
- Implementation:
  - [cmd/pokkum/build.go](../cmd/pokkum/build.go)
  - [internal/adapters/k8s/resolver.go](../internal/adapters/k8s/resolver.go)

### [OpenTelemetry SDK bootstrap (--telemetry)](items/otel-sdk-bootstrap.md)

Starts a real OTel NodeSDK + OTLP trace exporter before the app runs, via a compile-entrypoint wrapper for `--strategy=exe` and a packaged `bun --preload` file for `--strategy=layered`.

- Flags: `--telemetry`, `--no-telemetry`, `--otel-export`, `--telemetry-env`, `--trace-sample-rate`, `--metrics-only`
- Implementation:
  - [internal/adapters/sveltekitutils/telemetry.go](../internal/adapters/sveltekitutils/telemetry.go)
  - [internal/core/pipeline.go](../internal/core/pipeline.go)

## Supply Chain & Attestation

### [Base image CVE build gate](items/base-image-cve-gate.md)

`pokkum build` actively queries OSV.dev against the locked base digest and can break the build on discovered CVEs by severity threshold.

- Flags: `--fail-on-cve`, `POKKUM_FAIL_ON_CVE`, `--allow-incomplete`
- Implementation:
  - [internal/adapters/scanner/adapter.go](../internal/adapters/scanner/adapter.go)
  - [internal/adapters/baseimage/resolver.go](../internal/adapters/baseimage/resolver.go)

### [Base image escrow / mirroring](items/base-image-escrow-mirroring.md)

`--mirror-registry` mirrors upstream base images and signatures to a project-controlled registry, with pulled bytes verified against pokkum.lock's pinned digest.

- Flags: `--mirror-registry`
- Implementation:
  - [internal/adapters/baseimage/resolver.go](../internal/adapters/baseimage/resolver.go)

### [Base image lockfile (pokkum.lock) and audit (pokkum base check)](items/base-image-lockfile.md)

pokkum.lock pins base image digests across multi-platform indexes and tracks scan metadata; pokkum base check audits that state without touching the network.

- Flags: `pokkum base check`, `pokkum base update`
- Implementation:
  - [internal/adapters/lockfileutils/lockfile.go](../internal/adapters/lockfileutils/lockfile.go)
  - [cmd/pokkum/base.go](../cmd/pokkum/base.go)

### [Base image signature verification](items/base-image-signature-verification.md)

Stock base presets are verified via keyless Sigstore by default; custom bases via static-key Cosign, completing the chain of custody Pokkum already applies to its own outputs.

- Flags: `--base-verify-mode`, `--base-verify-key`
- Implementation:
  - [internal/adapters/baseimage/resolver.go](../internal/adapters/baseimage/resolver.go)
  - [internal/adapters/sigstore/verifier.go](../internal/adapters/sigstore/verifier.go)

### [Dedicated chainguard-static base image preset](items/chainguard-static-preset.md)

Give --strategy=static its own base-image preset so it stops sharing a pokkum.lock slot with an explicit chainguard glibc-dynamic --base build.

- Implementation:
  - [internal/ports/baseimage.go](../internal/ports/baseimage.go)
  - [internal/adapters/baseimage/resolver.go](../internal/adapters/baseimage/resolver.go)
  - [internal/adapters/baseimage/lockkey_test.go](../internal/adapters/baseimage/lockkey_test.go)

### [Composition-root refactor for verifier injection](items/composition-root-verifier-injection.md)

cmd/pokkum now injects verifiers at every construction site instead of adapters building their own defaults, closing an empty-by-construction adapter-to-adapter import allowlist.

- Implementation:
  - [internal/architecture_test.go](../internal/architecture_test.go)
  - [internal/adapters/provenance/resolver.go](../internal/adapters/provenance/resolver.go)

### [Per-ref pokkum.lock slot for custom --base images](items/custom-base-lock-slot.md)

Give every custom --base reference its own pokkum.lock slot instead of sharing one, since two custom bases in a project still evict each other today.

- Flags: `--base`
- Implementation:
  - [internal/adapters/baseimage/resolver.go](../internal/adapters/baseimage/resolver.go)
  - [internal/adapters/lockfileutils/lockfile.go](../internal/adapters/lockfileutils/lockfile.go)
  - [cmd/pokkum/base.go](../cmd/pokkum/base.go)

### [CVE gate counts only fixable findings; base-image scans can be reused locally](items/cve-gate-fixable-only-and-scan-reuse.md)

`--fail-on-cve` gates only on findings that have a fix (like `trivy --ignore-unfixed`, `--fail-on-unfixed` restores strict), and a local build may reuse a recorded base-image scan whose inputs are unchanged and that is under 24 h old.

- Flags: `--fail-on-cve`, `--fail-on-unfixed`, `--reuse-scan`, `--rescan`
- Implementation:
  - [internal/ports/scanner.go](../internal/ports/scanner.go)
  - [internal/adapters/scanner/adapter.go](../internal/adapters/scanner/adapter.go)
  - [internal/adapters/scanner/record.go](../internal/adapters/scanner/record.go)
  - [internal/core/scanreuse.go](../internal/core/scanreuse.go)
  - [internal/core/pipeline.go](../internal/core/pipeline.go)
  - [cmd/pokkum/scanreuse.go](../cmd/pokkum/scanreuse.go)

### [Embedded PID-1 binaries brought under CI attestation](items/embedded-pid1-attestation-coverage.md)

pokkum-init and pokkum-static are now built by CI/releases and freshness-checked, closing the gap where every image's PID 1 was a developer-laptop binary outside the attested pipeline.

- Implementation:
  - [internal/adapters/staticserver/blob_freshness_test.go](../internal/adapters/staticserver/blob_freshness_test.go)
  - [Makefile](../Makefile)

### [`--strategy=exe` secret-scanning gap](items/exe-secret-scan-gap.md)

The compiled exe strategy's single binary output has no post-build secret scan, unlike layered/static/asset-overlay.

- Implementation:
  - [internal/adapters/secretguard/guard.go](../internal/adapters/secretguard/guard.go)
  - [internal/core/pipeline.go](../internal/core/pipeline.go)
  - [tests/integration/exe_secret_scan_real_bun_test.go](../tests/integration/exe_secret_scan_real_bun_test.go)

### [`--expect-source` requires verified provenance](items/expect-source-verified.md)

`--expect-source` now refuses to compare against unsigned source annotations unless the caller opts into the explicitly-marked-unverified escape hatch.

- Flags: `--expect-source`, `--allow-unverified-source`
- Implementation:
  - [internal/adapters/provenance/resolver.go](../internal/adapters/provenance/resolver.go)
  - [internal/adapters/slsa/generator.go](../internal/adapters/slsa/generator.go)

### [The generic secret rule misses camelCase and suffixed key names](items/generic-secret-rule-key-coverage.md)

password/secret/api_key/token are word-boundary anchored, so apiKey, dbPassword and accessToken are not matched at all.

- Implementation:
  - [internal/adapters/secretguard/guard.go](../internal/adapters/secretguard/guard.go)
  - [internal/adapters/secretguard/generic_key_coverage_test.go](../internal/adapters/secretguard/generic_key_coverage_test.go)
  - [internal/adapters/secretguard/minified_corpus_test.go](../internal/adapters/secretguard/minified_corpus_test.go)

### [Image signing with Cosign/DSSE](items/image-signing.md)

Builds are signed via Cosign static-key or DSSE, with a fetch-back-and-reverify step before the build is allowed to report `Signed: true`.

- Flags: `--sign`, `--signing-key`, `POKKUM_SIGNING_KEY`, `--require-signed`
- Implementation:
  - [internal/adapters/cosign/signer.go](../internal/adapters/cosign/signer.go)
  - [internal/core/pipeline.go](../internal/core/pipeline.go)

### [Multi-arch signature/attestation subject (dual-publish)](items/multi-arch-attestation-subject.md)

Signatures and attestations attach to both the image index and every per-platform manifest digest, so any verifier agrees regardless of which digest it targets.

- Implementation:
  - [internal/core/pipeline.go](../internal/core/pipeline.go)
  - [internal/adapters/cosign/signer.go](../internal/adapters/cosign/signer.go)

### [OpenVEX exemptions for the CVE gate](items/openvex-exemptions.md)

`.pokkum.yaml`'s vex_exemptions lets a specific CVE bypass the --fail-on-cve threshold, but only with a real OpenVEX justification code, a mandatory expiry, and a mandatory owner.

- Flags: `--vex-output`
- Implementation:
  - [internal/core/model.go](../internal/core/model.go)
  - [internal/adapters/vexutils/document.go](../internal/adapters/vexutils/document.go)

### [Remove shared placeholder trust-anchor fallback](items/placeholder-pubkey-fallback-removed.md)

Deleted the single hardcoded placeholder public key that silently backstopped signing, base-image, and remote-cache verification when no key was configured.

- Implementation:
  - [internal/adapters/cosign/signer.go](../internal/adapters/cosign/signer.go)
  - [internal/adapters/baseimage/resolver.go](../internal/adapters/baseimage/resolver.go)

### [POKKUM_*_PUBKEY meant two different things](items/pubkey-env-var-divergence.md)

The same public-key environment variable was resolved as a file path in one place and as literal PEM in another, so its meaning depended on which code path read it.

- Flags: `--cache-verify-key`, `POKKUM_CACHE_PUBKEY`, `POKKUM_SIGNING_PUBKEY`, `POKKUM_BASE_IMAGE_PUBKEY`
- Implementation:
  - [internal/adapters/keymaterialutils/keymaterialutils.go](../internal/adapters/keymaterialutils/keymaterialutils.go)
  - [cmd/pokkum/build.go](../cmd/pokkum/build.go)
  - [internal/adapters/remotecacheutils/remotecacheutils.go](../internal/adapters/remotecacheutils/remotecacheutils.go)
  - [internal/adapters/provenance/resolver.go](../internal/adapters/provenance/resolver.go)
  - [internal/adapters/baseimage/resolver.go](../internal/adapters/baseimage/resolver.go)

### [Remote-cache verify key should inherit the signing key](items/remote-cache-verify-key-inheritance.md)

A build signed via --signing-key alone doesn't automatically make its own remote-cache entries verifiable, since the cache-verify key chain never reads the signing public key.

- Implementation:
  - [internal/ports/cache.go](../internal/ports/cache.go)
  - [internal/core/pipeline.go](../internal/core/pipeline.go)
  - [internal/adapters/remotecacheutils/remotecacheutils.go](../internal/adapters/remotecacheutils/remotecacheutils.go)

### [SBOM coverage for base-image OS packages](items/sbom-os-package-coverage.md)

The generated SBOM now catalogues the base image's dpkg/apk packages with correct pkg:deb/pkg:apk purls alongside npm dependencies, and the npm side is scoped to what the image actually ships.

- Implementation:
  - [internal/adapters/sbom/generator.go](../internal/adapters/sbom/generator.go)
  - [internal/adapters/sbom/os_packages_test.go](../internal/adapters/sbom/os_packages_test.go)
  - [internal/adapters/scannerutils/scannerutils.go](../internal/adapters/scannerutils/scannerutils.go)

### [Image scanner finds Debian/Alpine library CVEs and rates them](items/scanner-distro-source-packages.md)

`pokkum scan` and the build's base-image CVE gate query OS packages under their source package, hydrate OSV's batch stubs, and score CVSS vectors — matching trivy's findings on distroless bases.

- Implementation:
  - [internal/adapters/scanner/osvrecord.go](../internal/adapters/scanner/osvrecord.go)
  - [internal/adapters/scanner/adapter.go](../internal/adapters/scanner/adapter.go)
  - [internal/adapters/scannerutils/scannerutils.go](../internal/adapters/scannerutils/scannerutils.go)

### [Secret-inlining guard (secretguard)](items/secret-inlining-guard.md)

Regex-based build-time scan over both pre-build source and packaged build output, catching secrets baked in by build-time dependencies as well as the project's own source.

- Flags: `--allow-secret-pattern`
- Implementation:
  - [internal/adapters/secretguard/guard.go](../internal/adapters/secretguard/guard.go)
  - [internal/core/pipeline.go](../internal/core/pipeline.go)

### [Sigstore TUF trust-root refresh](items/sigstore-tuf-refresh.md)

The embedded Sigstore trust root is regenerated from a TUF-verified fetch and can refresh live; a nightly CI job now catches it silently rotting again.

- Flags: `--sigstore-tuf-refresh`, `--sigstore-trusted-root`, `--hermetic`
- Implementation:
  - [internal/adapters/sigstore/tufrefresh.go](../internal/adapters/sigstore/tufrefresh.go)
  - [internal/adapters/sigstore/trustedroot.go](../internal/adapters/sigstore/trustedroot.go)
  - [internal/adapters/sigstore/trustedroot_freshness.go](../internal/adapters/sigstore/trustedroot_freshness.go)

### [Toolchain (Bun) CVE awareness](items/toolchain-cve-awareness.md)

Queries OSV.dev for advisories against the exact embedded Bun version recorded in SLSA provenance, without pulling or scanning any image.

- Implementation:
  - [internal/adapters/scanner/adapter.go](../internal/adapters/scanner/adapter.go)

### [TrustedRootPath should take bytes, not a file path](items/trusted-root-bytes.md)

Change the base-image trusted-root field from a file path to bytes so all three Sigstore trust-root consumers take the same shape.

- Implementation:
  - [internal/ports/baseimage.go](../internal/ports/baseimage.go)
  - [internal/adapters/baseimage/resolver.go](../internal/adapters/baseimage/resolver.go)
  - [cmd/pokkum/build.go](../cmd/pokkum/build.go)

## Known Limitations

### Build & Packaging

- Images whose only output is a local tarball carry no annotations at all, so this path cannot help them — see [Tarball output silently drops every OCI annotation](items/tarball-output-drops-annotations.md). ([pokkum verify doesn't reproduce the asset-overlay layer](items/asset-overlay-verify-gap.md))
- A monorepo member whose dependencies are hoisted to the workspace root has no local `node_modules`, so Pokkum runs `bun install` there on every build; bun resolves the workspace and the install is a fast no-op, but it is an install nonetheless. ([Install the project's dependencies when a checkout has none](items/auto-install-project-dependencies.md))
- A stale but present `node_modules` (a dependency added to `package.json` but not installed) is deliberately not detected; the build fails with Vite's own unresolved-import error, as it would outside Pokkum. ([Install the project's dependencies when a checkout has none](items/auto-install-project-dependencies.md))
- Base signature verification still fetches the mutable .sig tag every build. ([Verified on-disk cache of base-image blobs](items/base-image-blob-cache.md))
- Breaking: base.name moves from the pinned digest form back to the upstream tag for builds that had a lockfile, so every image digest changes once. `pokkum verify` against an image built before this change correctly reports a mismatch. ([base.name annotation varied with local build state](items/base-name-annotation-varied-with-build-state.md))
- The fix was itself silently undermined until 81a6fb6: Go's default -buildvcs stamping made the pokkum-init/pokkum-static binaries' own content change every commit regardless of the tar-timestamp pin, so the two layers containing them kept churning anyway — the same failure class (build metadata leaking into a content-addressed artifact) as the first bug, a second independent source of it in the identical layers. Closed with -buildvcs=false on both embedded-binary build targets; the main CLI build deliberately keeps VCS stamping since it wants version reporting. ([Bun/supervisor layer diffID stability, pinned twice](items/bun-layer-diffid-stability.md))
- This was a real bug, not a missing assertion: writing the stability test found the diffID derived its tar timestamp from SOURCE_DATE_EPOCH, which changes every commit, actively inverting what was supposed to be the single biggest fleet-wide size lever (fixed 1675d4c). ([Bun/supervisor layer diffID stability, pinned twice](items/bun-layer-diffid-stability.md))
- PB-2's first-contact gap is a stated, permanent limitation, not an open TODO: the very first resolve of a genuinely new, unlisted (version, target) on a fresh cache has no independent trust anchor beyond the GPG-signed manifest itself — GitHub's Releases API shares the same trust root as the download host and exposes no per-asset digests, so it adds no real signal. Re-running scripts/pin-bun-checksums periodically narrows this; nothing closes it fully. ([Bun release checksum verification](items/bun-release-integrity.md))
- First build after upgrading recompresses the Bun layer once (about 3.5 s per platform); later builds hit the cache. ([Smaller cached layers, and a layer cache keyed on encoder settings](items/cached-layer-compression.md))
- The timestamp hashes paths and sizes only, so an edit that changes no size anywhere in the tree keeps the old time (the layer bytes still change). ([Dependency layers no longer change with every commit](items/dependency-layer-epoch.md))
- --hermetic-mount-isolation's docker.sock mask has an honest residual gap: the sandboxed process retains CAP_SYS_ADMIN in its own namespace (the capability that created the mask), so a sufficiently sophisticated dependency aware of the mechanism could in principle umount() it. Closing this needs capset(2) to drop the capability before the final exec — not attempted. ([Hermetic build mode (--hermetic)](items/hermetic-build-mode.md))
- Requires cached base image resolution, pre-populated node_modules/, and a pre-cached Bun binary — fails closed rather than downloading, so a cold cache cannot hermetic-build. ([Hermetic build mode (--hermetic)](items/hermetic-build-mode.md))
- Startup attestation only exists for --strategy=layered; --strategy=exe and --strategy=static don't attest. ([Layered-strategy runtime hardening (stub launcher + startup attestation)](items/layered-runtime-hardening.md))
- The attested root set lives in two places that cannot share a value: ports.AttestationRoots and pokkum-init's hand-copied attestRoots (the supervisor must not import ports). Adding /app/node_modules to the packager's manifest without updating the mirror made every layered image exit 125 at startup, with the full test suite green — the build hashed 11762 files while the runtime could find 509. Both lists now carry node_modules, and TestAttestationRoots_MatchSupervisorMirror parses the supervisor's declaration with go/ast and fails on any divergence; TestAttestation_StampedDigestMatchesImageFilesystem re-derives the digest by replaying a real built image's layers rather than from the packager's own directory table, which had the same omission and so agreed with the bug. ([Layered-strategy runtime hardening (stub launcher + startup attestation)](items/layered-runtime-hardening.md))
- A production dependency with a prebuilt for another OS on the build host (sharp on a Mac) keeps cc-debian12, because the Linux counterpart's needs cannot be checked from that host — even when that counterpart would have been fine. ([Lean distroless/base-nossl base for default Bun builds](items/lean-nossl-base.md))
- Applies only to the pinned default Bun version without `--bun-binary` or a stub launcher, and never to offline/hermetic builds; anything else keeps cc-debian12. ([Lean distroless/base-nossl base for default Bun builds](items/lean-nossl-base.md))
- Libraries loaded with dlopen at runtime (Bun FFI) are invisible to the check; such projects should set `base: distroless`. ([Lean distroless/base-nossl base for default Bun builds](items/lean-nossl-base.md))
- Zero-config injection writes a transformed vite config one directory deeper (.pokkum/<viteConfigName>); __dirname/import.meta.url-derived paths and Vite's root/envDir/publicDir/build.outDir are corrected for this, but any new relative-path construct added to a future SvelteKit/Vite release needs the same audit before it can be assumed safe. ([Zero-dependency multi-arch OCI compilation](items/multi-arch-oci-compilation.md))
- A file loaded only through a name built at runtime from fragments (no literal file name anywhere) would be missed; the computed-require rule catches the common forms. --no-prune-unreachable is the escape hatch. ([node_modules JavaScript nothing can load is left out](items/node-modules-unreachable-prune.md))
- Packages without an exports map, or with a computed require()/import(), are left whole. ([node_modules JavaScript nothing can load is left out](items/node-modules-unreachable-prune.md))
- Safety rests on freshness detection being correct. A source genuinely modified mid-build would be recompressed by a later platform while an earlier one tars; that does not happen in a normal build, and is stated in the code rather than assumed away. ([Concurrent per-platform builds race on precompressed sidecars](items/precompress-fanout-race.md))
- The race has no reproducing test. Four designs were tried; the vulnerable window is roughly one syscall wide and `-race` is blind to a filesystem-mediated race. The guard is instead the freshness test — if later passes ever start rewriting again the ordering argument collapses and it fails, verified 12/12 against the reverted fix. ([Concurrent per-platform builds race on precompressed sidecars](items/precompress-fanout-race.md))
- A remote-cache hit skips VerifyBaseImage/native inspection by design (the base digest is already bound into the cache key), but the cache-verify key chain never reads req.Signing.PublicKeyPEM, so a build signed via --signing-key alone doesn't automatically make its own cache entries independently verifiable — falls through to a full rebuild rather than failing fast with a clear story (tracked in Serena mem:open_decisions, not this file's scope). ([Registry push throughput, tagging, and composite remote-cache](items/registry-push-and-cache.md))
- Before b350ecb there was no way to tag an image at all — every build published latest unconditionally. Tags apply registry-side after the image is hashed, so the tag set never affects the digest. ([Registry push throughput, tagging, and composite remote-cache](items/registry-push-and-cache.md))
- Lineage discovery is registry-side via a pokkum.dev/predecessor manifest annotation, deliberately independent of Kubernetes' pokkum.dev/image-history — a build-time flag cannot depend on cluster state without coupling build to Kubernetes. The annotation is only stamped when --asset-overlay is actually in use, so auto-discovery can only find a chain that opted in from the start of a rollout sequence. ([Rolling-deploy asset overlay (--asset-overlay)](items/rolling-deploy-asset-overlay.md))
- Requires --output=push for auto-discovery (there is no current tag to inspect for --local/--tarball); --asset-overlay-from's explicit refs work regardless of output mode. ([Rolling-deploy asset overlay (--asset-overlay)](items/rolling-deploy-asset-overlay.md))
- pokkum verify's rebuild-and-compare path does not reproduce this layer — see [pokkum verify doesn't reproduce the asset-overlay layer](items/asset-overlay-verify-gap.md). ([Rolling-deploy asset overlay (--asset-overlay)](items/rolling-deploy-asset-overlay.md))
- Falls back to output filtering (prerendered page removed, code still shipped) whenever Pokkum does not author the Vite config: a build script that does more than `vite build`, a bare `sveltekit()` whose options live in svelte.config.js, or SvelteKit below 2.62.0. The log says which mechanism applied. ([Exclude routes from the production build](items/route-exclusion-filter.md))
- SvelteKit prints `svelte.config.js is ignored when options are passed via your Vite config` when config is passed inline. Cosmetic, but user-visible, and pre-existing for adapter injection. ([Exclude routes from the production build](items/route-exclusion-filter.md))
- The mirror filters the route graph, not the filesystem. A surviving route that reaches into an excluded directory by relative import still pulls that module into the bundle — the route entry points are excluded, arbitrary modules living under the excluded path are not. ([Exclude routes from the production build](items/route-exclusion-filter.md))
- Server-rendered routes on `--strategy=layered` are compiled into the server bundle and cannot be removed by deleting a file. A pattern naming one is reported as unmatched; it is not excluded. ([Exclude prerendered routes from the packaged image](items/route-exclusion-output-filter.md))
- This phase filters **output**, not the build: it removes the prerendered HTML while the route's JavaScript chunks, imports and SBOM entries still ship. The build-time filter that removes the code as well shipped the same day — see [Exclude routes from the production build](items/route-exclusion-filter.md) — so this phase is now the fallback, used where Pokkum does not author the project's Vite config. ([Exclude prerendered routes from the packaged image](items/route-exclusion-output-filter.md))
- --telemetry is rejected outright for node, not silently ignored: the layered strategy's OTel bootstrap is a bun --preload mechanism with no Node equivalent. ([--runtime=node, the second runtime dimension](items/runtime-node.md))
- Correction to the source docs: Roadmap.md and Feature-list.md both still read, at the time of this migration, as if no automated boot smoke test existed for this runtime. That is stale — TestRuntimeSmoke_NodeRuntime_BootsAndServes (tests/integration/runtime_smoke_node_test.go) shipped in e918c52 and also asserts the *absence* of a Bun layer two independent ways, so it is real coverage, not a manual one-off. ([--runtime=node, the second runtime dimension](items/runtime-node.md))
- Node-core CVEs are unqueryable: distroless-node ships Node outside dpkg, invisible to the OS-package scanner, and the zero-dependency scanner has no Node-core ecosystem entry to query against OSV.dev. ([--runtime=node, the second runtime dimension](items/runtime-node.md))
- pokkum dev, pokkum resolve/apply, and standalone pokkum scan have zero runtime awareness — verified: no RuntimeNode reference anywhere in cmd/pokkum/dev.go, k8s.go, or scan.go. ([--runtime=node, the second runtime dimension](items/runtime-node.md))
- A registry without the OCI 1.1 Referrers API keeps the local archive only; there is no tag fallback. ([Source maps as an OCI referrer](items/source-maps-oci-referrer.md))
- No Sentry upload of its own: an error tracker or a CI step fetches the referrer by the image digest. ([Source maps as an OCI referrer](items/source-maps-oci-referrer.md))
- Conditional GET (If-None-Match -> 304) was missing until 61fd873 (finding 12) — every request re-downloaded the full body even when the client already held the current copy. ([--strategy=static](items/strategy-static.md))
- Had never worked in any prior release before 2026-08-19: both HTTP servers bound no Addr and silently fell back to port 80 (finding 2, fixed 8306d37); Preflight rejected every real adapter-static project because it hard-coded a bun/node adapter check (finding 3); real prerendered output nests under pages/dependencies/data while the code assumed a flat tree (finding 4); there was no <path>.html fallback so every non-root prerendered route 404'd (finding 7); and the embedded pokkum-static blob was gitignored and absent from every CI job and released binary until 5693980 (finding 6). All fixed in 1c33509/5693980, proven against a real @sveltejs/adapter-static fixture rather than the synthetic mock that had been encoding the same wrong flat-tree assumption. ([--strategy=static](items/strategy-static.md))
- Its own Cache-Control contract (immutable /_app/immutable, no-cache version.json/prerendered HTML) is genuinely tested here (server_test.go, integration_test.go) — see [Cache-Control contract, tested](items/cache-control-contract.md) for why the layered/exe strategies don't have the equivalent. ([--strategy=static](items/strategy-static.md))
- The `--tarball` and `--local` outputs remain annotation-free by design; the fix is a lossless alternative mode plus an honest warning on the lossy ones, not a change to the docker-save format, which has no annotations field to write into. ([Tarball output silently drops every OCI annotation](items/tarball-output-drops-annotations.md))
- `pokkum verify`'s rebuild-and-compare path for an `--asset-overlay` image can now engage against an OCI layout, since `pokkum.dev/asset-overlay-sources` survives there — but an image whose only output was `--tarball` still cannot be verified that way. ([Tarball output silently drops every OCI annotation](items/tarball-output-drops-annotations.md))
- A production dependency that is declared but never imported still has to be installed to pass. That is a manifest that overstates its needs rather than a false positive, and the fix — move it to devDependencies — is in the error message. ([Detect dependencies that will be missing at runtime](items/unresolved-import-guard.md))
- Scoped to the layered strategy, which is the only one with a runtime dependency tree. `exe` compiles a self-contained binary and `static` ships no JS runtime. ([Detect dependencies that will be missing at runtime](items/unresolved-import-guard.md))
- adapter-node 6 externalises `@opentelemetry/api` unconditionally, beyond `dependencies`. A project using it without declaring it would not be caught. ([Detect dependencies that will be missing at runtime](items/unresolved-import-guard.md))
- Build-time detection of a dependency that will be missing at runtime shipped separately on 2026-08-22 — see [Detect dependencies that will be missing at runtime](items/unresolved-import-guard.md). An earlier static-analysis attempt was reverted for failing correctly-configured builds; the shipped guard reads the manifest adapter-node externalises from instead of scanning the bundle. ([Ship production dependencies so images are self-contained](items/vendor-production-dependencies.md))
- `--runtime=node` images benefit automatically (they previously had no dependency store at all), but that combination has not been re-tested end to end against a real application since the fix. ([Ship production dependencies so images are self-contained](items/vendor-production-dependencies.md))
- Pinning the version name is necessary but not sufficient: prerendered HTML containing non-deterministic component IDs (`Math.random()` rather than Svelte's `$props.id()`) still differs between builds. That is a property of the user's source, not of Pokkum. ([Pin kit.version.name so correctly-configured projects build reproducibly](items/version-name-pin.md))
- The staged-config path is covered by unit tests driving `Prepare`, but has not been exercised end to end against a real single-command project — the project it was verified against is on the warn path. ([Pin kit.version.name so correctly-configured projects build reproducibly](items/version-name-pin.md))

### Developer Experience

- Presets are tried first, and only a value containing `/`, `.`, `:`, or `@` is parsed as a reference — this ordering is load-bearing, since `name.ParseReference` would otherwise accept a typo'd preset (e.g. `distrolss`) as valid Docker Hub shorthand instead of surfacing a clear "unknown preset" error. ([--base accepts a custom image reference](items/base-flag-custom-reference.md))
- A multi-container pod (e.g. with `--with-otel-sidecar`) requires `--container`. There is deliberately no first-container heuristic: it would be a coin flip between the application and the collector. ([pokkum dev --cluster](items/cluster-dev-loop.md))
- Deletions are not propagated: a file removed from the local build stays in the pod until the pod is replaced. Only `/app/server` and `/app/client` are synced — a change to production dependencies, prerendered pages, vendor or native trees still needs a real image build. ([pokkum dev --cluster](items/cluster-dev-loop.md))
- Extraction restores the owner write bit on the `/app` directories it writes into (the packager ships them `0555`) and leaves synced entries at `0755`/`0644`, so a dev-synced pod is no longer byte-identical to its image. The container user must own the `/app` tree; if it does not, the sync fails rather than half-completing. ([pokkum dev --cluster](items/cluster-dev-loop.md))
- If the target container sets `POKKUM_ATTESTATION_DIGEST`, the pod will fail its *next* start with exit 125, because startup attestation re-derives the digest of the very `/app` tree this loop rewrote. The running pod is unaffected — attestation runs once, at supervisor startup — but an eviction or reschedule turns into a crash loop. A `Warn` says so when the target has it set. ([pokkum dev --cluster](items/cluster-dev-loop.md))
- Layered images only. An `exe` or `static` image has no `/app/server`, and the extractor refuses to create a `--root` that does not exist rather than materialising a tree that would look synced and serve nothing. ([pokkum dev --cluster](items/cluster-dev-loop.md))
- Requires `POKKUM_DEV_MODE=1` on the target container. It is off by default, never set by the packager, and must never be set on a production workload: it makes the in-pod `__dev-sync` subcommand callable and turns SIGHUP into a process restart, both of which hand real power to anyone who can already exec into the pod. ([pokkum dev --cluster](items/cluster-dev-loop.md))
- Cannot confirm the credential is accepted or the application exists; both need a read-only endpoint with a verified contract, and neither platform offers one Pokkum has verified. ([pokkum deploy --check](items/deploy-check.md))
- The endpoint probe proves the host accepts a connection, not that the panel is running at that path. ([pokkum deploy --check](items/deploy-check.md))
- Applies to the unrecognised-2xx case only. A non-2xx status is still a failure with no poll. ([Dokploy: disambiguate an unrecognised 2xx by polling, instead of failing outright](items/dokploy-ambiguous-response-poll.md))
- SwiftWave is unchanged: its ambiguous response (`200 OK - No rebuild`) is already positively identifiable from its body, so there is nothing to disambiguate. ([Dokploy: disambiguate an unrecognised 2xx by polling, instead of failing outright](items/dokploy-ambiguous-response-poll.md))
- The CLI still has only three codes. Giving categories of failure distinct codes (config vs network vs policy) would be a behaviour change, not a documentation one, and is not attempted here. ([Documented CLI exit-code table](items/exit-code-reference.md))
- A `pokkum deploy init` picker would be Dokploy-only; SwiftWave's webhook method has no application-listing equivalent. ([A deployment section in pokkum init, and what pokkum deploy would need to earn it](items/init-deployment-section.md))
- A project defining both `kit.experimental` and a top-level `experimental` for vite-plugin-svelte would see the kit one win after flattening. Unusual, and preferable to dropping the config entirely. ([Adapter injection silently discarded the project's whole SvelteKit config](items/injection-discarded-svelte-config.md))
- `build`'s envelope carries the published ref's own digest, not per-platform manifest digests, and no warnings array: neither exists on `core.BuildResult`, and inventing them would have meant a pipeline change. Documented as absent rather than faked. ([Standardized machine-readable output (--output=json)](items/json-output-envelope.md))
- `dev` rejects `--output json` rather than supporting it — deliberate, since it has no single completion point to emit an envelope from. ([Standardized machine-readable output (--output=json)](items/json-output-envelope.md))
- `doctor`'s failure path still drops its per-check array — see item doctor-json-drops-per-check-detail. ([Standardized machine-readable output (--output=json)](items/json-output-envelope.md))
- No supervisor, no startup attestation, no health/readiness probes, no base image, and no non-root user — a single startup warning states this explicitly and the default remains full container-parity mode so nobody debugs a production discrepancy against a mode never meant to model it. ([pokkum dev --no-container](items/no-container-dev-mode.md))
- `--debug`, `--platform`, `--bun-version`, and `--bun-variant` are rejected outright rather than silently ignored, since each describes a property of an image that is never built. ([pokkum dev --no-container](items/no-container-dev-mode.md))
- `--port` and `--watch` warn (rather than reject) when explicitly set, since the dev server picks its own port and hot reload is inherent rather than opt-in. ([pokkum dev --no-container](items/no-container-dev-mode.md))
- SBOM, signature and attestation attachment still happen only for a registry push: they are separate manifests keyed to a pushed digest, and the layout carries the image alone. A layout build reports itself as unsigned rather than silently claiming otherwise. ([--to-oci-layout for daemonless cluster loading](items/oci-layout-dev-output.md))
- `--asset-overlay` auto-discovery still requires a registry push. The layout preserves the `pokkum.dev/predecessor` annotation, but walking a lineage backwards means fetching predecessors, which a directory on disk cannot serve. ([--to-oci-layout for daemonless cluster loading](items/oci-layout-dev-output.md))
- `docker load` does not accept an OCI image layout, so this mode does not replace `--tarball` — anyone piping into Docker still needs the docker-save format, which is exactly why the lossy mode was kept alongside rather than fixed in place. ([--to-oci-layout for daemonless cluster loading](items/oci-layout-dev-output.md))
- Only a registry push deploys. `--local`, `--tarball` and `--to-oci-layout` leave nothing a remote PaaS can pull, so auto-deploy is skipped with a warning naming the output mode. ([pokkum deploy (Dokploy, SwiftWave)](items/paas-deploy-targets.md))
- SwiftWave cannot be repointed at a new image reference: both its webhook and its `rebuildApplication` mutation rebuild the application's current deployment, so the application must be pinned to a mutable tag that Pokkum republishes. `update_image` is rejected for that target rather than silently ignored. ([pokkum deploy (Dokploy, SwiftWave)](items/paas-deploy-targets.md))
- The two platform contracts were verified against Dokploy's and SwiftWave's own source rather than their prose docs, but they are third-party APIs and can drift; the adapters fail closed on any response they cannot positively identify as a started rollout. ([pokkum deploy (Dokploy, SwiftWave)](items/paas-deploy-targets.md))
- Vercel and other edge/serverless platforms remain out of scope — they do not run OCI images, which is the existing non-goal stated in README.md. ([pokkum deploy (Dokploy, SwiftWave)](items/paas-deploy-targets.md))
- Cross-field rules are not encoded: the deploy target/method matrix and the runtime/strategy/base composition. Both need JSON Schema conditionals for constraints `pokkum config validate` already enforces; the field descriptions say the schema does not check them rather than implying it does. ([JSON Schema for .pokkum.yaml](items/pokkum-yaml-json-schema.md))
- The schema is not reachable from the CLI — see item config-schema-subcommand. ([JSON Schema for .pokkum.yaml](items/pokkum-yaml-json-schema.md))
- Does not implement SvelteKit's root `+server.js` non-HTML-response rule (prerender.js:539), which depends on the response value rather than on the file's shape. ([pokkum build preflight for strategy: static](items/static-strategy-preflight.md))
- Dynamic route segments are still not reported; adapter-static cannot crawl an unlinked `[slug]`, and detecting that needs link analysis rather than a per-file scan. ([pokkum build preflight for strategy: static](items/static-strategy-preflight.md))
- Source-text heuristic, not a SvelteKit build. It cannot see a handler assembled dynamically, re-exported from another module, or generated at build time. ([pokkum build preflight for strategy: static](items/static-strategy-preflight.md))
- A sound negative only. `viable` means nothing found rules static out, never that a static build will succeed. ([Static-viability analysis (does this project need a server?)](items/static-viability-analyzer.md))
- Advisory only. `pokkum build` does not yet refuse `strategy: static` on a project this scan calls blocked — see item static-strategy-preflight. ([Static-viability analysis (does this project need a server?)](items/static-viability-analyzer.md))
- Dynamic routes are reported as caveats, not blockers: a route without an `entries()` export is prerendered only if the crawler reaches it, and whether it is linked cannot be determined from source. The caveat is suppressed when the project sets `prerender.handleUnseenRoutes` to `warn` or `ignore`. ([Static-viability analysis (does this project need a server?)](items/static-viability-analyzer.md))

### Kubernetes & Operations

- Handles raw-YAML `pokkum://` references only. Most teams template with Helm or Kustomize and will never reach this path today — see [Helm post-renderer and Kustomize KRM function](items/helm-kustomize-integration.md). ([pokkum resolve](items/k8s-uri-resolution.md))
- Operating on a static, untouched manifest file cannot accumulate multi-generation rollback history across independent CLI runs unless intermediate annotations are committed or seeded from live cluster state. ([pokkum resolve](items/k8s-uri-resolution.md))
- History accumulation depends on the annotation surviving across independent CLI runs — a static, untouched manifest template with no live cluster query has no other source for it. `pokkum apply`'s pre-flight cluster inspection closes this for the deploy path; a bare `pokkum resolve` run does not. ([pokkum rollback](items/multi-generation-rollback.md))

### Observability

- A `paths.base` that is not a string literal (e.g. read from `process.env`) cannot be evaluated at build time. Auto-detection then steps aside with a warning, and `image.ready_path` must give the full path. ([App-controlled readiness (/readyz follows the app's own endpoint)](items/app-readiness-endpoint.md))
- Static images (pokkum-static) have no application to ask, so they never use a readiness path. ([App-controlled readiness (/readyz follows the app's own endpoint)](items/app-readiness-endpoint.md))
- No automatic HTTP/framework instrumentation: `@opentelemetry/auto-instrumentations-node`'s module-patching approach does not take effect under Bun's runtime. Real spans require the documented `hooks.server.ts` snippet, never auto-injected. ([OpenTelemetry SDK bootstrap (--telemetry)](items/otel-sdk-bootstrap.md))
- Rejected outright for `--runtime=node` — the layered bootstrap's `bun --preload` mechanism is Bun-specific with no Node equivalent yet. ([OpenTelemetry SDK bootstrap (--telemetry)](items/otel-sdk-bootstrap.md))
- `--metrics-only` is non-functional: combining an OTLP metrics exporter with the SDK crashes once compiled via `bun build --compile` — a real Bun bundler bug, not a Pokkum bug. It warns at runtime rather than silently doing nothing. ([OpenTelemetry SDK bootstrap (--telemetry)](items/otel-sdk-bootstrap.md))

### Supply Chain & Attestation

- Fails closed on an incomplete vulnerability database lookup by default (`--allow-incomplete` opts out) rather than silently reporting a clean scan. ([Base image CVE build gate](items/base-image-cve-gate.md))
- Escrow-mirror pulls are digest-pinned against pokkum.lock's recorded digest; a mirror tag retargeted to different content fails closed rather than silently serving stale-pin content. ([Base image escrow / mirroring](items/base-image-escrow-mirroring.md))
- Every custom `--base` reference currently shares one lockfile slot rather than getting its own — see [Per-ref pokkum.lock slot for custom --base images](items/custom-base-lock-slot.md). ([Base image lockfile (pokkum.lock) and audit (pokkum base check)](items/base-image-lockfile.md))
- Keyless verification requires the operator to supply `--keyless-identity`/`--keyless-issuer` explicitly and refuses outright before any network I/O if keyless material is present with no configured identity — it does not trust anything derived from the certificate under verification (a prior version did, and that path was dead code). ([Base image signature verification](items/base-image-signature-verification.md))
- An existing lockfile keeps its old `chainguard` entry; a static project re-pins under `chainguard-static` on its next build (one registry resolve, no manual step). ([Dedicated chainguard-static base image preset](items/chainguard-static-preset.md))
- Deleting the implicit defaults exposed two latent fail-opens in provenance verification (see [Remove shared placeholder trust-anchor fallback](items/placeholder-pubkey-fallback-removed.md)) that were previously unreachable, not previously safe. ([Composition-root refactor for verifier injection](items/composition-root-verifier-injection.md))
- The bug was an interop assumption about cosign's own wire format encoded in a code comment and never checked against cosign's actual source — the attestation layer now writes `dev.cosignproject.cosign/signature: ""` to match cosign's convention exactly. ([cosign verify-attestation interop fix](items/cosign-attestation-interop.md))
- An SBOM failure that lands after publish completed still fails the build, but the image is already published (and for a push, without its SBOM attached). ([CVE gate counts only fixable findings; base-image scans can be reused locally](items/cve-gate-fixable-only-and-scan-reuse.md))
- Reuse is keyed by base digest, so `--update-base` with an unchanged digest keeps the record; any other re-pin drops it. ([CVE gate counts only fixable findings; base-image scans can be reused locally](items/cve-gate-fixable-only-and-scan-reuse.md))
- The fixable/unfixed split is written by a second lock write (`ScanRecordStore`), not by `RecordScanResult`; if that write fails, the next offline build falls back to the strict gate. ([CVE gate counts only fixable findings; base-image scans can be reused locally](items/cve-gate-fixable-only-and-scan-reuse.md))
- The two embedded blobs are gitignored build artifacts (only `.gitkeep` is tracked), so `make check-embedded-blobs` guards local working-tree staleness specifically — CI itself is structurally safe since it always rebuilds both blobs from the checked-out commit before any test runs. ([Embedded PID-1 binaries brought under CI attestation](items/embedded-pid1-attestation-coverage.md))
- This closes the gap described in the finding, not a hypothetical: for a supply-chain tool, the one component that had been running as PID 1 in every produced image, outside the CLI's own SLSA-attested build, was the sharpest edge found during that run. ([Embedded PID-1 binaries brought under CI attestation](items/embedded-pid1-attestation-coverage.md))
- The `bun build --compile` gap in this list is now closed: `tests/integration/exe_secret_scan_real_bun_test.go` runs a real exe-strategy `core.Build` with the real compiler and the real secretguard adapter — a combination no prior test wired together — planting the secret via a Vite `define` so the source tree on disk is genuinely clean and only the bun-produced bundle carries it. A precision mirror proves an unmodified fixture still publishes. ([`--strategy=exe` secret-scanning gap](items/exe-secret-scan-gap.md))
- The rejection of scanning the compiled binary is now empirically confirmed rather than assumed: a third test drives the real `bun build --compile`, verifies the secret's literal bytes DO survive into the 94MB binary, then runs `ScanDirectory` against it and gets `Passed=true, findings=0` — the NUL-byte sniff skips binary content, so that approach is a silent no-op, exactly as the decision above predicted. ([`--strategy=exe` secret-scanning gap](items/exe-secret-scan-gap.md))
- exe is **not** at parity with layered/static: a secret injected by the `bun build --compile` step itself — a `bunfig.toml` preload plugin, a `with { type: "macro" }` import — is present in neither scanned tree. ([`--strategy=exe` secret-scanning gap](items/exe-secret-scan-gap.md))
- Breaking change: CI using `--expect-source` on unsigned images now fails until it signs or passes `--allow-unverified-source`. ([`--expect-source` requires verified provenance](items/expect-source-verified.md))
- A quoted key is still not matched: `"apiKey": "…"` fails because the closing quote sits between the keyword and the `[:=]` anchor. This is pre-existing and unchanged by the widening — the old word-anchored rule missed it too — but it means JSON and JSONC config files get no generic-rule coverage at all. ([The generic secret rule misses camelCase and suffixed key names](items/generic-secret-rule-key-coverage.md))
- An identifier that legitimately ends in `Token`/`Secret`/`Password`/`ApiKey` without being a credential still matches — measured at 24 occurrences of one such class (Vite's bundled `js-tokens` lexer) across 105.6 MiB of real JS. Nothing structural separates `lastSignificantToken` from `accessToken`, and naming the specific identifiers in a stop-word list was rejected as a decaying allowlist. Unreachable today because `node_modules` is never walked, but a vendored or re-bundled copy inside build output would be flagged. ([The generic secret rule misses camelCase and suffixed key names](items/generic-secret-rule-key-coverage.md))
- Kebab-case `api-key` is not matched; `api_?key` folds only the underscore spelling. ([The generic secret rule misses camelCase and suffixed key names](items/generic-secret-rule-key-coverage.md))
- Keyword-as-prefix identifiers (`passwordHash`, `tokenStore`) are deliberately excluded. The rule claims to catch identifiers that ARE a credential, not every identifier that mentions one. ([The generic secret rule misses camelCase and suffixed key names](items/generic-secret-rule-key-coverage.md))
- The generic rule's key list was word-boundary anchored, so camelCase (`apiKey`) and suffixed (`dbPassword`) identifiers were not matched. Widening it belonged in its own change, alongside the false-positive budget that widening would spend — since closed by [The generic secret rule misses camelCase and suffixed key names](items/generic-secret-rule-key-coverage.md), which measured that cost at zero on real build output. ([The generic secret rule fired on minified code](items/generic-secret-rule-matched-minified-code.md))
- Static-key signing only — there is no keyless (Fulcio/OIDC) signing path. Keyless Sigstore exists only on the verification side (base images, `pokkum verify`). ([Image signing with Cosign/DSSE](items/image-signing.md))
- The placeholder trust-anchor fallback was removed; an unconfigured key now hard-fails instead of silently no-op signing (a breaking change for anyone who relied on the old default). ([Image signing with Cosign/DSSE](items/image-signing.md))
- Interop with `cosign verify-attestation` in tag-fallback mode required a follow-up fix (see [cosign verify-attestation interop fix](items/cosign-attestation-interop.md)) — dual-publish alone did not guarantee third-party tool agreement. ([Multi-arch signature/attestation subject (dual-publish)](items/multi-arch-attestation-subject.md))
- An unjustified or already-expired exemption entry is rejected outright at config-parse time, not silently honored — this was flagged externally as a gap (both reviewers named missing VEX support as a top-tier concern) before this shipped. ([OpenVEX exemptions for the CVE gate](items/openvex-exemptions.md))
- Diff mode ("N new vulnerabilities since last build") from the original CVE-scanning concept remains unbuilt; this item covers exemption consumption only, not vulnerability-diffing. ([OpenVEX exemptions for the CVE gate](items/openvex-exemptions.md))
- Breaking change: static-key verification now requires an explicitly configured key rather than silently trusting an undocumented shared fallback that nobody's private key ever matched. ([Remove shared placeholder trust-anchor fallback](items/placeholder-pubkey-fallback-removed.md))
- The fallback removal exposed two latent fail-opens in `internal/adapters/provenance/resolver.go` (a nil-tolerant signer check and a bare `false` for a nil DSSE signer) — both now refuse via `ErrVerifierNotInjected` instead of silently skipping verification. ([Remove shared placeholder trust-anchor fallback](items/placeholder-pubkey-fallback-removed.md))
- 49 of the 50 remaining listed-but-not-shipped npm packages are cross-platform optional stubs (@esbuild/darwin-x64 and similar). Narrowing them to the host's GOOS/GOARCH would make the SBOM's content depend on which machine ran the build, violating bit-for-bit reproducibility to fix a reporting nit — a deliberate trade-off, not an oversight. ([SBOM coverage for base-image OS packages](items/sbom-os-package-coverage.md))
- Dependency scope is undeterminable for pnpm lockfiles and for a bun.lock with no workspaces object; those projects keep the pre-existing behaviour of listing every package. ([SBOM coverage for base-image OS packages](items/sbom-os-package-coverage.md))
- OS-package purls assume one distro identity per build (the resolved base image's own os-release, or a debian/alpine fallback); a hypothetical base whose platforms genuinely disagree on distro would have the first-encountered platform's distro win for namespacing every OS purl, not per-platform namespaces. ([SBOM coverage for base-image OS packages](items/sbom-os-package-coverage.md))
- Each distinct advisory costs one extra OSV request per process (eight in parallel); a failed fetch marks the scan incomplete. ([Image scanner finds Debian/Alpine library CVEs and rates them](items/scanner-distro-source-packages.md))
- Records carrying only CVSS v2 or v4 vectors fall back to a `medium` rating. ([Image scanner finds Debian/Alpine library CVEs and rates them](items/scanner-distro-source-packages.md))
- Where Debian has not assigned an urgency, severity comes from the record's CVSS v3 vector (NVD-style), which can rank unfixed glibc/openssl CVEs HIGH or CRITICAL where trivy's vendor consensus says LOW/MEDIUM — so an opt-in `--fail-on-cve` gate on a Debian base is stricter than trivy. ([Image scanner finds Debian/Alpine library CVEs and rates them](items/scanner-distro-source-packages.md))
- A file too large or unreadable to scan fails the build (ErrSecretScanIncomplete) rather than silently reporting a clean pass. ([Secret-inlining guard (secretguard)](items/secret-inlining-guard.md))
- Five fixed regex patterns only (private key headers, AWS access keys, GitHub PATs, Google API keys, generic password/secret/token assignments) — not Shannon-entropy analysis. An entropy-based scan for arbitrary high-randomness strings was the original design language but was never built. ([Secret-inlining guard (secretguard)](items/secret-inlining-guard.md))
- See [--strategy=exe secret-scanning gap](items/exe-secret-scan-gap.md) for the one strategy this does not cover. ([Secret-inlining guard (secretguard)](items/secret-inlining-guard.md))
- An explicit `--sigstore-trusted-root` always wins and skips the refresh branch entirely; `pokkum base update`/`base check` never set `VerifySignature`, so the flag is deliberately absent there. ([Sigstore TUF trust-root refresh](items/sigstore-tuf-refresh.md))
- The embedded snapshot was not merely stale when found — it was already actively rejecting valid signatures on the `log2025-1` Rekor shard (live since 2025-09-23) as forgeries, indistinguishable from a real attack from the verifier's own error text. ([Sigstore TUF trust-root refresh](items/sigstore-tuf-refresh.md))
- `--sigstore-tuf-refresh`'s `Offline` mode is bound to `--hermetic` on `pokkum build`; `pokkum verify` has no hermetic concept, so it always allows the refresh attempt and falls back to the embedded snapshot with a warning on failure. ([Sigstore TUF trust-root refresh](items/sigstore-tuf-refresh.md))
- Node-core CVEs remain unqueryable: distroless ships Node outside dpkg, invisible to both the OS-package scanner and the zero-dependency toolchain scanner, which has no Node-core ecosystem entry. Tracked as an open decision — see [Node-core CVE lookup](items/node-cve-lookup.md). ([Toolchain (Bun) CVE awareness](items/toolchain-cve-awareness.md))

### Testing & Infrastructure

- Found and fixed on first run: POKKUM_LOG_LEVEL (read by both PID-1 binaries) was undocumented, --write-config on adopt was undocumented, and Vocabulary.md claimed a verify --rebuild flag that does not exist (the real behavior is rebuild-by-default with --no-rebuild to opt out). ([CLI/docs drift as a mechanical test failure](items/cli-docs-invariant-tests.md))
- The same commit closed six merged-but-unvalidated .pokkum.yaml config fields, including profiles.<name>.output, which nothing had validated before. ([CLI/docs drift as a mechanical test failure](items/cli-docs-invariant-tests.md))
- Deliberately not added to the PR-gate CI job — CI always rebuilds both blobs from the checked-out commit before any test runs, so this specific staleness is structurally impossible there. It exists for the local working-tree hazard, which is exactly where it was first found live (concurrent commits had moved HEAD past the last local rebuild). ([Embedded PID-1 binary freshness guard](items/embedded-blob-freshness-guard.md))
- Must run with -count=1: go test's result cache cannot see through an exec'd go build into another package's source, so a stale cached result would otherwise report clean. ([Embedded PID-1 binary freshness guard](items/embedded-blob-freshness-guard.md))
- Read-only tests were deliberately left untouched, but only after confirming — by reading the actual production code, not assuming — that nothing in their dependency chain (sbom.Generator, packager.Packager, mockCompiler's StrategyExe branch) ever calls os.WriteFile/os.MkdirAll against ProjectDir. ([Real-build tests copy their fixture into t.TempDir() first](items/fixture-isolation.md))
- Stale-claim correction: overnight-findings.md's finding 11 recorded this as 'not fixed — deliberately,' calling it a broader test-hygiene change than belonged at the end of that queue. It was, in fact, done the same day. Serena's mem:state, as read at the start of this migration, still described it as 'known fragility, deliberately not fixed yet' — also stale. Commit 20ba1ec generalized the t.TempDir()-copy pattern tests/integration/runtime_smoke_test.go had already established to all five affected real-build tests, moved the shared helper into harness_test.go, and proved order-independence empirically rather than asserting it. ([Real-build tests copy their fixture into t.TempDir() first](items/fixture-isolation.md))
- bunexec cannot import the tests/integration helper (a separate package, and adapter-to-adapter imports are architecturally forbidden), so it carries a small, deliberate duplicate that — unlike the shared helper — does not skip .svelte-kit, since that test's precondition is a pre-prepared fixture. ([Real-build tests copy their fixture into t.TempDir() first](items/fixture-isolation.md))
- Fork PRs execute code in a privileged container. Revisit if: (a) any secret or credential is ever added to the e2e-real-build job, (b) a self-hosted runner becomes available that can grant the mount capability without --privileged, or (c) GitHub runners ever permit unprivileged-userns bind-mounts. ([Hermetic Mount Isolation tests in privileged CI container](items/hermetic-privileged-ci-step.md))
- The sysctl kernel.apparmor_restrict_unprivileged_userns=0 was diagnosed as the blocker and attempted; it did not help, which is documented in the commit message to save future investigation of the same dead end. ([Hermetic Mount Isolation tests in privileged CI container](items/hermetic-privileged-ci-step.md))
- A typed bun.lock decode was built four ways, measured slower than the map[string]any code it would replace every time, and reverted; the measurements live in a doc comment on ParseBunLock so the next attempt does not repeat them. ([A benchmark harness, and the optimisation pass it made possible](items/performance-benchmark-harness.md))
- One request shape regressed deliberately: a conditional 304 went 23.8us to 27.4us, because the ETag is now taken from the open handle that is actually served, which is what closes the TOCTOU window the old resolve-then-stat-then-open path had. Documented at the benchmark case. ([A benchmark harness, and the optimisation pass it made possible](items/performance-benchmark-harness.md))
- The large-tree layer benchmark is too noisy on a loaded machine to support a timing claim (a 1.9x spread was observed across runs of identical code); allocations are the reliable signal there, and the multi-platform variant is what actually demonstrates the per-build memo. ([A benchmark harness, and the optimisation pass it made possible](items/performance-benchmark-harness.md))
- Two bugs were found only because something finally counted: the remote build cache could never hit on any project since it shipped (pokkum.lock was hashed as source while the build stamps time.Now() into it beforehand), and a credential cache stored only its successes so every registry without a stored credential re-spawned the helper subprocess forever. Both are invisible to correctness tests — a cache that never hits behaves exactly like one that correctly misses. See Lessons.md 2026-09-05 and mem:self_review_checklist rows 62 and 63. ([A benchmark harness, and the optimisation pass it made possible](items/performance-benchmark-harness.md))
- -race is deliberately scoped to registry/core/packager/supervisor rather than the full ./... tree, to keep the added CI cost (~6s) proportionate to where concurrency actually lives. ([Race detector + enforced coverage floor](items/race-detector-and-coverage-floor.md))
- Landed in the same change as fixing a structural CI blind spot: CI never installed Bun before this, so every genuinely-real-build e2e test silently skipped and CI's 'e2e' job was entirely mock-compiler. A separate e2e-real-build job now installs Bun, kept apart so the fast hermetic gate stays fast. ([Race detector + enforced coverage floor](items/race-detector-and-coverage-floor.md))
- --strategy=static has its own separate fixture-driven boot test rather than this harness — see [Real @sveltejs/adapter-static test fixture](items/static-strategy-real-fixture.md). ([Real Docker boot smoke tests](items/runtime-boot-smoke-tests.md))
- Every existing layer-structure/determinism/golden-manifest test had proven the packaged bytes were correct and stable, never that the result actually runs — that gap is exactly what let every layered image ship without a working entrypoint for this codebase's entire prior history (see Lessons.md's 2026-08-18 entry on the missing /app/server/index.js). ([Real Docker boot smoke tests](items/runtime-boot-smoke-tests.md))
- Gated on -short/bun/docker/network, each skipping cleanly rather than failing when unavailable. ([Real Docker boot smoke tests](items/runtime-boot-smoke-tests.md))
- This is the sharpest instance of a recurring lesson in this codebase: a mock encoding the same wrong assumption as the code it tests can never detect the mismatch. TestFixtureDrivenE2E_Static had passed throughout, because both the mock and the production code shared the same incorrect belief that prerendered output is a flat tree — see [--strategy=static](items/strategy-static.md) in build-packaging.yaml for the bugs this found (findings 2, 3, 4, 6, 7). ([Real @sveltejs/adapter-static test fixture replaces a fictional mock](items/static-strategy-real-fixture.md))
- **G122's analysis is intraprocedural, so "armed and 0 issues" means no walk callback performs a direct unscoped filesystem operation — not that no walk callback can be TOCTOU'd.** All 15 Walk/WalkDir callbacks were enumerated; the 12 unflagged ones hand the walked path to a helper (`striputils.StripELFFile`, `precompressutils.PrecompressFile`, `sveltekitutils.ReadPackageJSON`) which performs the operation internally. Same class, structurally invisible to the linter — tracked as [Helper-delegated walk callbacks are outside G122's reach](items/walk-callback-helper-delegation-toctou.md). ([Root-scoped filesystem APIs in filepath.Walk callbacks (gosec G122)](items/walk-callback-symlink-toctou.md))
- One deliberate behaviour change: `os.Root` refuses an **absolute** symlink target even when it names a path inside the root, because openat-based resolution cannot prove it. Relative in-root symlinks are unaffected. Impact is nil for the attest site (symlinks are filtered before the read) and negligible for the other two, and it is pinned by a test rather than left to be rediscovered as a bug. ([Root-scoped filesystem APIs in filepath.Walk callbacks (gosec G122)](items/walk-callback-symlink-toctou.md))
- Second, smaller change: `sbom.scanProject` now errors when `ProjectDir` is not a directory (`OpenRoot` returns ENOTDIR) where it previously produced an empty package list. Unreachable from `pokkum build`. ([Root-scoped filesystem APIs in filepath.Walk callbacks (gosec G122)](items/walk-callback-symlink-toctou.md))

