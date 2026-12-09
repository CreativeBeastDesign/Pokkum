# Changelog

All notable changes to Pokkum are documented here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [v1.5.1] — 2026-12-09

### Fixed

- **SvelteKit 3 apps on a released `@sveltejs/adapter-node` 6.0.x build again.** v1.4.0 through
  v1.5.0 failed every such build in the SvelteKit build step with "has no recognizable
  prerendered or client path pattern". The SvelteKit 3 support in those releases was written
  against an adapter-node 6 release candidate; 6.0.x forwards `build/handler.js` through two
  re-export modules (`export * from`) and writes the client and prerendered paths as template
  literals. Pokkum now follows the handler's re-exports through any number of modules (up to 8,
  only to files inside the build output) and recognises the template-literal and concatenated
  path forms as well as `path.join`. adapter-node 5 and the 6.0 release candidates keep working.
- **`read()` from `$app/server` finds client assets in adapter-node 5 images.** adapter-node 5
  resolves the directory `read()` reads from as a template literal, which the patch did not
  rewrite, so it looked in `/app/server/client`. It now reads `POKKUM_CLIENT_DIR` like the asset
  handler does.
- **The error is specific when the handler still cannot be patched.** It lists each module
  reached from `handler.js`, the re-export statements found in it, and why any was not followed,
  so a future adapter change can be diagnosed from the build log.

### Security

- **Built with Go 1.27.4** (from 1.27.3), which fixes GO-2026-6859 in `net/http`, and with
  OpenTelemetry Go 1.47.0 (from 1.45.0), which fixes GO-2026-6974. Both were reachable from
  Pokkum's code, and the v1.5.0 binaries were built before the fixes.

## [v1.5.0] — 2026-12-06

Smaller images, cheaper deploys, and a vulnerability scanner that now sees what trivy sees.

### Changed

- **Default Bun runtime raised to 1.4.5** (from 1.4.4), which fixes GHSA-p268-p2w7-qr8x, a HIGH
  use-after-free in Bun's bundled HTTP/3 stack. Images built without `--bun-version` get a new
  Bun layer. 1.4.5's checksums are pinned and were GPG-verified.
- **Leaner default base for Bun builds.** When `base` is unset and nothing in your dependency
  trees needs a library beyond glibc, Pokkum now builds on `distroless/base-nossl-debian12`
  (about 9 MB smaller, and without OpenSSL, the source of the default base's only HIGH CVE).
  Pokkum checks your production dependencies before the build and the actual build output
  after it. If a native addon needs `libstdc++` or another library, the build fails and names
  it; set `base: distroless` to keep `cc-debian12`. Offline and hermetic builds keep the base
  they have pinned. `pokkum init` no longer writes `base: distroless`
  into new configs, so new projects get this default.
- **Dependency layers are stable across commits.** `node_modules`, `vendor` and `native` no
  longer take the commit time as their timestamp, so a commit that only changes app code
  re-uploads and re-pulls only the app layers.
- **Smaller cached layers.** The Bun, `pokkum-init` and `pokkum-static` layers are compressed
  harder, about 5 MB less to pull per platform. The first build after upgrading recompresses
  the Bun layer once. `pokkum-init` and `pokkum-static` are built without HTTP/2 support,
  which they never used (about 0.5 MB each).
- **`--strategy=static` writes `.zst` sidecars only on request** (`--precompress-zstd`).
  `pokkum-static` prefers Brotli or gzip, so they were almost never served; leaving them out
  shrinks the asset layer by about 25%.
- **Unreachable `node_modules` JavaScript is left out.** For packages with an `exports` map,
  files nothing can load (CDN/UMD bundles, alternate builds, tests) are no longer shipped;
  packages without `exports` or with a computed `require()` stay whole. `--no-prune-unreachable`
  keeps everything.
- **Server source maps leave the image.** Layered images no longer ship adapter-node's `*.map`
  files unless `--sourcemap` is set; they are kept in `.pokkum/sourcemaps/` and, on push,
  attached to the image as an OCI referrer. Together with the pruning above: 150.4 → 143.9 MB
  on the benchmark app.
- **Layers are ordered by how often they change**: dependencies before app code, so an
  app-only deploy reuses more of what nodes already have.
- **Precompressed copies only when worth it**: a `.gz`/`.br` is written only if it saves at
  least 1 KB and 10%. `.zst` sidecars for `--strategy=static` are back as an opt-in
  (`--precompress-zstd`).
- **`--base chainguard` checks your native addons** against what `glibc-dynamic` provides
  (it has `libstdc++`, but no `libssl` or `libgomp`) and fails the build naming the library,
  instead of shipping an image that cannot start.
- **Faster readiness and 304s.** `pokkum-init` probes the app every 150 ms until it is first
  ready; `pokkum-static` answers a matching `If-None-Match` without touching the file.
- **The GitHub Action caches the CLI archive** per version; it is still verified against the
  release checksums on every run.
- **`--fail-on-cve` gates on fixable findings.** A finding with no fixed version no longer
  fails the build; it is reported, and `--fail-on-unfixed` (`security.fail_on_unfixed`,
  `POKKUM_FAIL_ON_UNFIXED`) restores the strict gate. `pokkum doctor` applies the same
  policy, and `pokkum base check` shows the fixable maximum and unfixed findings separately.
- **Unchanged builds can reuse the last scan.** When the base digest, platforms, Bun version,
  scanner and advisory data, VEX exemptions and gate policy are all unchanged and the scan is under 24 hours old,
  Pokkum offers to reuse it (`[Y/n]` on a terminal). Push builds always rescan. `--rescan`
  forces a scan; `--reuse-scan` / `POKKUM_REUSE_SCAN=1` accepts reuse without asking.
- **Faster builds**: the vulnerability scan runs alongside preparation, the SBOM alongside
  publishing, and base-image layers are kept in a verified local blob cache, so a warm locked
  build makes no registry requests for the base (18.0 s → 11.0 s on the benchmark app).
  `--no-base-cache` / `POKKUM_NO_BASE_CACHE` turns it off; `POKKUM_BASE_CACHE_MAX_MB` caps it
  (default 2 GiB).

### Fixed

- **`pokkum base update` could move static builds onto a glibc base.** Static builds and
  `--hardened` builds shared one `pokkum.lock` entry, so updating it switched later static
  builds from `chainguard/static` (8 MB) to `glibc-dynamic` (16 MB) without warning. Static
  builds now have their own `chainguard-static` preset. A lock entry for a different image is
  no longer trusted for any preset.
- **The image scanner missed Debian library CVEs and rated every Debian finding "medium".**
  It looked up binary packages (`libssl3`) where the vulnerability database lists source
  packages (`openssl`), and never read the severity or fix version of a match. It now reports
  the same findings as trivy on distroless bases, with real severities and fixed versions.
  **If you use `--fail-on-cve` with a Debian base, expect it to fail where it passed before:**
  the scanner now sees CVEs it previously missed. Where Debian has not yet rated a CVE, Pokkum
  uses its CVSS score, which can be higher than trivy's rating.
- The layer cache now includes the compressor version and settings in its key, so an upgrade
  can no longer reuse layers compressed by the old one.

### Security

- Refreshed the embedded advisory snapshot (6 new SvelteKit and Bun advisories).

## [v1.4.0] — 2026-10-26

Apps can now decide when their container is ready, and `pokkum upgrade` tells you what to run
when it cannot replace itself.

### Added

- **App-controlled readiness.** Add a `src/routes/api/ready/+server.ts` route and `/readyz`
  follows it: `pokkum-init` sends it a GET once a second, and the pod is ready only while it
  answers 2xx. Use it to hold traffic until migrations finish or a database is reachable.
  `pokkum build` detects the route and bakes `POKKUM_READY_PATH` into the image;
  `image.ready_path` / `--ready-path` choose another path, and `off` opts out. **Projects without
  the route are unaffected**: nothing is written, and `/readyz` remains a check that the app port
  is open. `/healthz` is unchanged. `pokkum guide readiness` covers when to use it and when not to.

### Fixed

- **`pokkum upgrade` failed with a bare "permission denied" on a root-owned install.** An
  `install.sh` install into `/usr/local/bin` with `sudo` is owned by root, and the upgrade
  failed only after downloading the release. It now checks the install directory first and
  says to run `sudo pokkum upgrade`. A Homebrew or npm install is now pointed at
  `brew upgrade pokkum` / `npm install -g @pokkum/cli@latest` instead of being overwritten
  in place, which left the package manager recording the old version.

## [v1.3.1] — 2026-10-25

The `v1.3.0` tag exists but was never released: its release pipeline failed while signing,
before anything was published (see Fixed below). v1.3.1 is that release.

A security and maintenance release. `pokkum build` now works on a fresh CI checkout, the
default Bun runtime moves to 1.4.4, and the vulnerability scanner checks real advisories
against the Bun version an image actually ships. **Every image rebuilt with this release
gets a new digest**, from the new Bun layer and the rebuilt PID-1 binaries.

### Security

- **The scanner's offline toolchain advisories were placeholders, not real advisories.** The two
  built-in entries (`GHSA-bun-1.1.0`, `GHSA-sveltekit-2.3.0`) had IDs no advisory database ever
  issued. They are replaced by a snapshot of 24 real, published advisories for Bun and
  `@sveltejs/kit` from OSV.dev and GitHub's `oven-sh/bun` advisories, regenerated with
  `make advisories`. This is also the only place Pokkum finds Bun runtime advisories online,
  since most are not in OSV. Expect findings that were not reported before: for example, Bun
  below 1.4.4 now reports three real high-severity advisories.
- **The Bun the image ships was never checked.** `pokkum scan` checked the default Bun even when
  the build used another `--bun-version`, and the build's `--fail-on-cve` gate only scanned the
  base image, which does not contain Bun at all. `pokkum scan --bun-version` now names the
  version to check, and the build gate checks the Bun version it embeds. A `--bun-binary` is not
  checked, since Pokkum cannot know its version.

### Changed

- **Default Bun runtime raised from 1.2.2 to 1.4.4.** Images built without `--bun-version`
  now embed Bun 1.4.4, so their Bun layer — and therefore their digest — changes. To keep the
  previous runtime, pass `--bun-version 1.2.2`; it stays in the statically pinned checksum
  table, which now also covers 1.4.0–1.4.4 (each GPG-verified against Bun's signed release
  manifest before being pinned).
- **Go toolchain raised to 1.27.3** (Go security patch releases), and the embedded
  `pokkum-init`/`pokkum-static` PID-1 binaries rebuilt with it. Their layers get new bytes, so
  every image rebuilt after this release gets a new digest.
- **Vulnerable indirect dependencies updated:** `golang.org/x/net` 0.61.0 and
  `google.golang.org/grpc` 1.84.0 fix six reachable HTTP/2 advisories (GO-2026-6348, -6603,
  -6610, -6611, -6612, -6617).
- Dependency updates: `go-containerregistry` 0.22.1, `klauspost/compress` 1.20.3,
  `docker/cli` 29.9.2, `moby/moby/client` 0.6.2, `ProtonMail/go-crypto` 1.5.2,
  `sigstore/protobuf-specs` 0.5.2 and smaller bumps. Release tooling: cosign 3.1.4,
  golangci-lint 2.15.0, `slsa-github-generator` 2.1.0.

### Fixed

- **Release signing failed with cosign 3.1.4.** The signing script checked for
  `--use-signing-config` by searching cosign's `--help`, and 3.1.4 hides that deprecated flag
  while still accepting it. The script now asks cosign to parse the flag instead.
- **`pokkum build` failed on every fresh CI checkout.** The SvelteKit build relied on the
  project's `node_modules` already existing, which is always true on a developer machine and
  never true after `actions/checkout` — so a real project following the GitHub Action
  Quickstart exactly failed on its first run with `Could not resolve '@sveltejs/kit/vite'`.
  `--dry-run` did not catch it (it returns before the build), and neither did the test suite
  (no test ran a build against a project without `node_modules`).

  `pokkum build` now installs the project's own dependencies when `node_modules` is absent —
  `bun install --no-save`, with `--frozen-lockfile` when a lockfile is present — before the
  SvelteKit build. An existing `node_modules` is never touched; `--hermetic` never installs
  (a missing tree is still refused at preflight, unchanged); and a failed install is reported
  as Pokkum's own attempt with bun's diagnosis attached, not as a build failure.

### Added

- `pokkum build --no-install`: opt out of the automatic install and fail fast when
  `node_modules` is missing, for pipelines that manage their own install step.

## [v1.2.1] — 2026-09-09

A patch release for one user-facing defect: a Dokploy deploy that worked could be reported as
having failed.

### Fixed

- **A Dokploy deploy that succeeded could be reported as failed.** Dokploy answers
  `application.deploy` with HTTP 200 and an empty body. Pokkum could not positively identify
  that as a started rollout and so treated it as a failure — on an image that had already been
  pushed, so the non-zero exit said nothing about the actual state. Observed against a live
  instance whose rollout completed in about four seconds while the command reported failure.

  An unrecognised 2xx is now resolved rather than assumed: Pokkum reads the application back
  and looks for the deployment carrying that exact image reference. Started or finished is
  reported as the success it is; a rollout the platform recorded as failed is reported with the
  platform's **own** error message, which an operator can act on; and anything not positively
  observed still fails. The strict body classifier remains the fast path, so a response Dokploy
  positively confirms costs no extra request.

  Only `application.one` is read, and only for this case. It was verified against Dokploy's own
  router source to be a read-only tRPC query before being called, so confirming a rollout
  cannot itself deploy, restart or change anything.

### Internal

- A vendor-cancellation test raced a fixed-duration fake install against cancellation
  propagation, so it could fail on a loaded runner with the code working correctly. It now
  asserts the teardown signal directly. No behaviour change.

## [v1.2.0] — 2026-09-09

Four areas: a third `pokkum dev` mode that syncs into a running cluster, static-build
viability analysis wired into both `init` and `build`, a dry-run for deploy configuration,
and an agent-facing surface built around a manual that ships inside the binary.

### Added

- **`pokkum guide`** — the operating manual for using Pokkum inside a SvelteKit project,
  printed by the binary. Fourteen addressable topics (`pokkum guide topics` lists them,
  `pokkum guide <topic>` prints one): the invariants that constrain application code, the
  complete `.pokkum.yaml` field reference, build strategies, output modes, deployment
  recipes for Kubernetes/Dokploy/SwiftWave/plain registry pulls, verification, the failure
  taxonomy, exit codes, and what Pokkum will not do.

  It lives in the binary rather than in a repository file because the failure it exists to
  prevent is version skew — a Homebrew-installed 1.0.6 ships a README that does not mention
  `pokkum deploy` at all. Text compiled into the binary cannot describe a different version
  than the one printing it. `pokkum --help` now points at it.

- **`pokkum dev --cluster`** — a third dev mode alongside the container loop and
  `--no-container`, syncing the built application tree into a running pod and restarting the
  process in place. `--namespace`, `--selector` and `--container` select the target;
  `--cluster-inspect`/`--no-cluster-inspect` control the pre-flight pod inspection.

- **Static-build viability analysis.** `pokkum init` reads every route source before it asks
  anything and reports whether `strategy: static` is possible at all, with the specific file
  and finding for each blocker. The rules are SvelteKit's own, read from `@sveltejs/kit`'s
  source rather than inferred. It is a sound negative only: "nothing found" means nothing in
  the source needs a server, never that a static build is guaranteed to succeed.

- **Runtime detection.** `pokkum init` infers `runtime: bun` vs `runtime: node` from the
  project's own toolchain — `packageManager`, then lockfiles, then `engines` — and refuses to
  pick a side on contradictory evidence rather than guessing.

- **`pokkum deploy --check`** — validates the `deploy:` block and reports what would happen
  without deploying anything. `--offline` additionally skips the endpoint reachability probe.

- **`schema/pokkum.schema.json`** — a JSON Schema (draft 2020-12) for `.pokkum.yaml`,
  generated by reflection over the real config structs so editors can offer inline validation
  and completion. `make schema` regenerates it; a freshness guard in `make verify` asserts
  regeneration is a no-op.

- **`pokkum config schema`** — writes the JSON Schema for `.pokkum.yaml` to stdout, embedded
  at build time so it describes the configuration *this* binary accepts. Redirect it for an
  editor or a CI validator: `pokkum config schema > .pokkum.schema.json`.

- **A documented CLI exit-code table** (`Vocabulary.md` §18d and `pokkum guide exit-codes`).
  It records a distinction that already existed and was documented nowhere: `pokkum verify`
  exits `2` when verification **could not be performed** and `1` when it **ran and produced a
  negative verdict**. A CI gate that treats every non-zero alike cannot tell a broken verifier
  from a tampered image.

### Changed

- **`--output json` now exits non-zero when the command fails.** Thirteen call sites across
  `adopt`, `explain`, `history`, `config`, `init`, `deploy` and `doctor` printed
  `status: "error"` with a specific error code and then exited **0**, while the same input in
  text mode exited 1. A `set -e` step or a `&&` chain reads only the exit status, so a CI gate
  on any of those commands passed while the command was failing.

  If you have a pipeline that ran one of these in JSON mode and relied on it always
  succeeding, it will now fail — correctly. Gate on the exit status, or on the envelope's
  `status` field, or both; they now agree.

- **`pokkum dev` rejects `--output json`** instead of silently ignoring it. `dev` streams
  container logs, an interactive `--debug` shell, or an unbounded `--cluster` watch, so there
  is no point at which a single envelope could be emitted.

- **`pokkum build` refuses a `strategy: static` build containing code SvelteKit cannot
  prerender**, rather than proceeding to a failure further along. `--allow-server-code-in-static`
  (or `build.allow_server_code_in_static`) overrides it.

- **`pokkum doctor` now checks the effective SvelteKit adapter.** A fresh `sv create` scaffold
  on `@sveltejs/adapter-auto` previously passed `doctor` cleanly and was refused by `build`
  moments later. Doctor and the build preflight now answer from the same function, so they
  cannot disagree. Projects that passed `doctor` before and cannot actually build will now
  fail it — which is the point.

- **`pokkum init` writes `runtime`, `strategy` and `base` as a composition, not three
  independent choices.** `runtime: node` requires `strategy: layered` and a Node-carrying
  base, so init upgrades the base alongside it and never writes `runtime` next to
  `strategy: static`, which ships no JavaScript runtime.

- **`pokkum doctor --output json` carries the full per-check array on failure**, not only on
  success. It previously emitted structured detail exactly when everything passed and an
  opaque summary in the one case a consumer needed to know which check was red.

- **`pokkum build --help` states that `/app` ships read-only** (mode `0555`, no opt-out) and
  that runtime writes must target the OS temp directory. This was previously discoverable only
  from a comment in the packager, and was found the expensive way — as a production failure.

### Fixed

- Two false positives in the static-viability classifier, and a third site fooled by a
  commented-out directive. Comment and string-literal stripping now goes through one shared
  scanner rather than three independent implementations.
- `pokkum init`'s prompt numbering was non-contiguous, and it reported "1 route sources".
- Dynamic routes with no `entries()` export are reported as a static-build caveat rather than
  passed over in silence.
- Three constants mirrored across the CLI/supervisor boundary are now guarded against drift.

## [v1.1.2] — 2026-09-06

**The first release published to npm since 1.0.6.** The compiler itself is
unchanged from v1.1.1 — same behaviour, same fixes, only the version string
differs. This tag exists because the npm publishing method changed, and a
tag-triggered workflow runs the workflow file as it existed at that tag, so
v1.1.1 could not be re-run with it.

### Changed

- **npm publishing now uses OIDC trusted publishing instead of a token.** v1.1.1
  failed with `EOTP: This operation requires a one-time password` — the token
  authenticated fine, but the account requires 2FA for writes and a token cannot
  answer an OTP challenge from CI. There is now no npm token in the release
  pipeline at all, and packages are published with `--provenance`.

  The non-obvious part, recorded because it is the usual way this setup fails:
  removing the token environment variable is not sufficient. `actions/setup-node`
  writes an `_authToken=` line into `.npmrc` regardless; with no token it expands
  to empty, npm concludes credentials are configured, and never performs the OIDC
  exchange — surfacing as a misleading `ENEEDAUTH` or `404`. The line itself has
  to be removed, and the workflow now fails loudly if it survives.

## [v1.1.1] — 2026-09-06

Everything v1.1.0 contains, plus the release pipeline fix that v1.1.0 needed
and did not have. **This is the release to install** — v1.1.0 reached Homebrew
and GitHub Releases but never reached npm, and could not be repaired in place.

### Fixed

- **Pokkum's own release binaries are now reproducible.** They embedded
  `{{.Date}}`, the wall clock at build time, so two builds of the same tag
  produced different bytes — an awkward property for a tool whose premise is
  bit-for-bit reproducible images. The embedded date now comes from the commit,
  and the binary's mtime and the files archived beside it are pinned the same
  way.

  This was not cosmetic. It is why v1.1.0 could not be completed: when the npm
  publish failed on an expired token, re-running the job rebuilt the binaries,
  GitHub refused to re-upload them (`422 already_exists`), and deleting the
  originals first would have broken both the Homebrew formula's pinned `sha256`
  values and the SLSA provenance attesting the originals. A release whose
  artifacts are not reproducible cannot be resumed after a partial failure, and
  the steps most likely to fail are the last ones.
- **The `v1` tag now exists**, so the `uses: CreativeBeastDesign/pokkum@v1`
  form that the README and `docs/GITHUB_ACTION.md` have always documented
  resolves. It was created by a release-pipeline job that had been skipped
  whenever the release job failed.

### Changed

- **Generated release notes are readable.** They were sorted alphabetically by
  commit message — `sort: asc` sorts the rendered lines, not the history — and
  printed full 40-character SHAs. They now follow git's own order with short
  SHAs.

## [v1.1.0] — 2026-09-06

A performance release, and two bugs that only became visible once something
finally measured. Nothing in the CLI surface changed: no flag was added,
removed or renamed, and no configuration file needs editing.

### Fixed

- **The remote build cache could never hit.** Not rarely — never, on any
  project, since the feature shipped. `pokkum.lock` was hashed as project
  source, but the build writes that file twice (a lockfile save and a scan
  record, both stamping the wall clock) *before* the composite input hash is
  computed, so every build hashed a file it had just rewritten. It went
  unnoticed because a cache that never hits is indistinguishable from one that
  correctly misses: right image, passing tests, no error, just slow. The
  lockfile is now excluded from the source-tree hash; its only build-relevant
  content, the resolved base digest, was already a first-class cache input.
  **Your first build after upgrading will miss once, by design**, since the
  hash's meaning changed.
- **`--strategy=layered` builds under a strict native-inspection wiring
  reported every minified bundle as free of dynamic imports.** The scan used a
  `bufio.Scanner` whose default 64 KiB token limit a minified bundle exceeds on
  line one; the resulting error was discarded, so the file was reported clean.
  The check now reads whole files under an explicit ceiling and reports what it
  could not read, rather than treating unread as clean.
- **The Bun runtime download had no timeout**, so a stalled connection could
  hang a build indefinitely. Dial, TLS and response-header timeouts now bound
  it, with a generous total backstop that cannot abort a legitimate download.
- **A shared build directory could be rewritten while another platform read
  it.** ELF stripping mutated the vendor and native trees in place, once per
  platform, with no synchronisation, while a concurrent platform was already
  archiving them — a latent reproducibility hazard. That work now happens once
  per build.
- **Credential helpers were re-executed on every registry operation** — the
  keychain cached only its successes, so any registry without a stored
  credential re-spawned the helper subprocess for the life of the process.

### Changed

- **Readiness probes in generated Kubernetes manifests** no longer carry a
  5-second `initialDelaySeconds`, and poll every 3 seconds instead of 10. The
  startup probe already gates readiness, so the delay postponed `Ready` without
  protecting anything — worth roughly 5–13 seconds per pod per rollout. The
  startup probe's 60-second grace is unchanged.
- **`pokkum-static` now always sends `Accept-Ranges: bytes`** (range support
  was fully implemented but never advertised) and sets `Vary: Accept-Encoding`
  on every response for a compressible file type, not only when a compressed
  sidecar was chosen. Without that, a shared cache could serve the identity
  copy to a client that would have taken Brotli, turning a 304 into a full 200.
- **`pokkum-static` serves through kernel-enforced root containment.** Two
  behaviours are stricter as a result, and neither is reachable in an image
  Pokkum builds, which archives regular files only: an absolute symlink inside
  a served root is no longer followed, and a hand-placed sidecar for a
  non-compressible extension is no longer served.
- **A file whose name contains a percent-escape is served instead of rejected.**
  The request path was being percent-decoded a second time, so a file literally
  named `a%2e.js` decoded to `a..js` and returned 400. All traversal checks are
  unchanged.
- **Go toolchain raised to 1.27.1.** Images rebuilt after this release get new
  digests even where their contents are identical, because the base image
  descriptor moves; Pokkum's own layer bytes are unaffected.

### Performance

Measured against a benchmark harness added in this release; there was none
before, and its absence is why the two cache bugs above survived.

- Layer cache hit **24.3 ms → 33 µs**; the Bun runtime layer's cache hit
  **157 ms → 37 µs**. Both were fully decompressing and re-hashing a blob on
  every hit.
- Secret scanning **4.5 → 92.6 MB/s** over a directory and **4.2 → 180.7 MB/s**
  over a large bundle, with no change to what it detects.
- Multi-platform builds no longer rebuild byte-identical layers once per
  platform; that work is now flat in platform count rather than linear.
- A signed two-platform push opens roughly **8 registry auth sessions instead
  of 26**, and no longer scales with tag or attachment count.
- Container startup attestation **648 ms → 387 ms** on a 10,000-file tree,
  using 89% less memory. Static serving improved on five of six request shapes,
  with 404s **14× faster**; a conditional 304 is marginally slower, a
  deliberate trade for closing a TOCTOU window.
- Precompression peak allocation **16.3 GB → 1.8 GB**.

### Added

- **Bun/supervisor layer diffID stability** — immutable-binary layers (Bun, `pokkum-init`, `pokkum-static`) now use a fixed epoch and disable Go's VCS stamping so their digest stops churning on every commit
- **Bun release checksum verification** — every downloaded Bun release archive is checksum-verified before extraction
- **Hermetic build mode** (`--hermetic`) — enforces real Linux network-namespace isolation during builds
- **Layered-strategy runtime hardening** — compiled entrypoint launcher and startup attestation for `--strategy=layered`
- **Zero-dependency multi-arch OCI compilation** — compiles SvelteKit projects directly to linux/amd64 and linux/arm64 OCI images without Docker daemon
- **Registry push throughput & composite remote-cache** — parallel HTTP/2 layer uploads, cross-repo blob mounting, `--tag` support
- **Rolling-deploy asset overlay** (`--asset-overlay`) — merges previous generations' immutable client assets into a separate registry-side overlay layer
- **Node runtime support** (`--runtime=node`) — targets `distroless-node` base with adapter-node output under `/nodejs/bin/node`
- **Static strategy** (`--strategy=static`) — compiles pure static SvelteKit sites onto `chainguard/static` with embedded pokkum-static file server as PID 1
- **pokkum adopt** — migrates SvelteKit projects off legacy adapters and Dockerfiles
- **pokkum config** — validates `.pokkum.yaml` schema and applies named build profiles
- **pokkum dev (container-parity mode)** — builds image, loads into Docker/Podman, rebuilds on source changes
- **pokkum dev --no-container** — runs project dev server directly on host for fastest iteration
- **pokkum doctor** — audits local Bun runtime, SvelteKit compatibility, `.pokkumignore`, registry credentials
- **Standard machine-readable output** (`--output=json`) — versioned JSON envelope across all commands
- **pokkum explain** — reads OCI image and reports per-layer digests, sizes, file origins; supports layer diffing
- **pokkum upgrade** — checks for new releases and verifies binary signature via Cosign
- **pokkum init** — guided interactive setup for `.pokkum.yaml` and `.pokkumignore`
- **Kubernetes cluster hardening** — injects secure `securityContext`, resource limits, `NetworkPolicy`, `PodDisruptionBudget`
- **pokkum resolve** — resolves `pokkum://` image URIs in Kubernetes YAML to immutable digest references
- **pokkum apply** — resolves manifests and applies directly to cluster via `kubectl apply -f -`
- **pokkum rollback** — rolls back image references using `pokkum.dev/image-history` annotations
- **Multi-registry authentication** (`--registry-config`) — shells out to `docker-credential-*` binaries with in-memory caching
- **Monorepo affected-detection** (`--since`) — diffs project tree against git ref, skips builds if unchanged with known prior digest
- **Kubernetes OTel Collector sidecar injection** (`--with-otel-sidecar`) — injects OTel Collector sidecar spec into workloads
- **OpenTelemetry SDK bootstrap** (`--telemetry`) — starts OTel NodeSDK + OTLP trace exporter before app runs
- **Base image CVE build gate** (`--fail-on-cve`) — queries OSV.dev against locked base digest, can break build on CVEs
- **Base image escrow/mirroring** (`--mirror-registry`) — mirrors base images and signatures to project-controlled registries
- **Base image lockfile** (`pokkum.lock`) — pins base image digests across multi-platform indexes, tracks scan metadata
- **Base image signature verification** — keyless Sigstore for stock bases (distroless, chainguard), static-key Cosign for custom
- **Composition-root verifier injection** — verifiers injected at construction sites, closing adapter-to-adapter import allowlist
- **Image signing with Cosign/DSSE** — builds signed via Cosign with fetch-back-and-reverify before reporting success
- **Multi-arch signature/attestation (dual-publish)** — signatures attach to both index and per-platform manifests
- **OpenVEX exemptions** — `.pokkum.yaml` vex_exemptions bypass `--fail-on-cve` threshold with real OpenVEX justification
- **Secret-inlining guard** — regex-based scan over pre-build source and packaged output for credential patterns
- **Sigstore TUF trust-root refresh** — embedded trust root regenerated from TUF-verified fetch, live refresh support
- **Toolchain (Bun) CVE awareness** — queries OSV.dev for advisories against exact embedded Bun version in SLSA provenance

### Fixed

- **First build of a project no longer differs from every later one** — `org.opencontainers.image.base.name` was recorded from the base reference *as resolved*, which the resolver rebinds to the lockfile's pinned digest once `pokkum.lock` exists and to the mirror tag when an escrow mirror is used. That annotation lives in the image config, so the first build of a project (before `pokkum.lock` existed) produced a different image digest from every build after it, for identical source — and a build through an escrow mirror differed from one without. It now records the invariant upstream reference; `org.opencontainers.image.base.digest` continues to carry the digest.

  > **Breaking:** this changes `base.name` from the pinned digest form back to the upstream tag for builds that had a lockfile, so **every image digest moves once**. Rebuild and re-pin any digest you have recorded; `pokkum verify` against an image built before this change will report a mismatch it is correct to report.

- **--base accepts custom image reference** — `--base` now accepts free-form custom image references
- **cosign verify-attestation interop** — fixed missing annotation for compatibility with real cosign v3
- **pokkum-static If-None-Match handling** — now answers 304 Not Modified instead of resending full body on repeated requests

### Changed

- **Removed pokkum metrics** — `pokkum metrics` command removed; it never listened on advertised port

## [v1.0.1] — 2026-08-12

### Fixed

- **GoReleaser v2 compatibility** — updated `.goreleaser.yaml` to use `folder` → `directory` for GoReleaser v2

## [v1.0.0] — 2026-08-12

Pokkum v1.0 is the first public release.

### Core Features

- Zero-dependency OCI container image compiler for SvelteKit applications
- Multi-architecture (linux/amd64, linux/arm64) builds without Docker daemon
- Bit-for-bit reproducible builds via SOURCE_DATE_EPOCH
- SLSA 3 provenance generation and verification
- Cosign image signing and DSSE attestations
- SvelteKit build sandbox (zero mutation of user source files)
- Base image signature verification (Sigstore keyless + Cosign static-key)
- Hardened Kubernetes manifest generation
- Supply-chain CVE scanning and remediation
- Build-time secret leak detection
- OpenTelemetry instrumentation bootstrap

---

## Notes

- Pokkum is pre-2.0. See `docs/Roadmap.md` for planned features and `docs/Features.md` for known limitations.
- Features marked "shipped" in `docs/Shipped.md` are included in the current development version ([Unreleased]).
- See `paranoid-testing-guide.md` for step-by-step verification of core supply-chain claims.
