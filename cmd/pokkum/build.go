package main

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/assetoverlay"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/baseimage"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/blobcacheutils"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/bunexec"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/bunruntime"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/config"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/cosign"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/dsse"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/envbake"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/jsonutils"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/keymaterialutils"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/nativeinspect"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/packager"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/provenance"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/registry"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/remotecacheutils"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/routefilter"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/sbom"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/scanner"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/secretguard"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/sigstore"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/slsa"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/staticserver"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/staticviability"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/supervisor"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/sveltekitutils"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/vexutils"
	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// buildFlags holds all command-line flags for the build command.
type buildFlags struct {
	platforms   []string
	base        string
	hardened    bool
	sbom        string
	sbomAttach  string
	local       bool
	tarball     string
	toOCILayout string
	dryRun      bool
	// noDeploy suppresses the automatic post-push deploy configured under
	// deploy: in .pokkum.yaml. It never enables one.
	noDeploy      bool
	printManifest bool
	logLevel      string
	logFormat     string
	updateBase    bool
	offline       bool

	// Telemetry flags
	telemetry       bool
	noTelemetry     bool
	otelExport      string
	telemetryEnv    string
	traceSampleRate float64
	metricsOnly     bool
	withOtelSidecar bool

	// Signing flags
	sign          bool
	noSign        bool
	signingKey    string
	requireSigned bool

	// Injection flags
	inject   bool
	noInject bool

	// noInstall opts out of the automatic `bun install` Prepare runs when the
	// project has no node_modules (a fresh CI checkout); with it set, that
	// state fails fast instead.
	noInstall bool

	// Bun runtime & strategy flags
	bunBinary  string
	bunVariant string
	bunVersion string
	runtime    string
	// runtimeExplicit records whether --runtime was actually passed on the
	// command line (vs. sitting at its "bun" default), so config/profile
	// values can fill in only when the flag was untouched — the same
	// pattern as strategyExplicit below.
	runtimeExplicit bool
	// explicitBunFlags lists which of the embedded-Bun-selection flags
	// (bun-version, bun-variant, bun-binary, stub-launcher) were explicitly
	// passed on the command line — needed to reject their use with an
	// effective --runtime=node (from flag OR config), since silently
	// ignoring an explicitly-passed flag is checklist row 16's exact
	// failure mode, and two of them (--bun-version/--bun-variant) have
	// non-empty normalized defaults core's Validate cannot tell apart from
	// an explicit choice.
	explicitBunFlags []string
	strategy         string
	// strategyExplicit records whether --strategy was actually passed on the
	// command line, as opposed to sitting at its "layered" default — needed
	// to detect a genuine --strategy=layered --static conflict, since
	// "layered" can't be distinguished from "unset" by value alone.
	strategyExplicit bool
	static           bool
	compression      string
	sourcemap        bool

	imageLabels []string

	tags []string

	profile              string
	platformExplicit     bool
	baseExplicit         bool
	sbomExplicit         bool
	sbomAttachExplicit   bool
	sourcemapExplicit    bool
	stubLauncherExplicit bool
	tagsExplicit         bool

	// output holds the effective --output value (text or json), copied from
	// the persistent root flag in RunE below. Like doctor.go and verify.go,
	// build never registers its own --output flag -- registering one here
	// would need a matching Vocabulary.md entry and would shadow the
	// already-documented persistent flag with a second definition of the
	// same name, so it is read lazily via cmd.Flags().GetString("output")
	// instead.
	output string

	noVerifyBase           bool
	baseVerifyMode         string
	baseKeylessIdentity    string
	baseKeylessIssuer      string
	sigstoreTrustedRoot    string
	allowSecretPatterns    []string
	excludeRoutes          []string
	showSecretValues       bool
	hermetic               bool
	hermeticMountIsolation bool
	registryConfig         string
	pushConcurrency        int
	requireEnv             []string

	// adapter-node reverse-proxy contract flags (see ports.EnvOrigin's doc
	// comment for the full rationale)
	origin         string
	protocolHeader string
	hostHeader     string
	addressHeader  string
	xffDepth       int
	bodySizeLimit  string
	readyPath      string

	failOnCVE               string
	failOnUnfixed           bool
	reuseScan               bool
	rescan                  bool
	allowIncomplete         bool
	allowServerCodeInStatic bool
	vexOutput               string
	noPrune                 bool
	noBaseCache             bool
	keepVendor              []string
	noPrecompress           bool
	precompressZstd         bool
	noPruneUnreachable      bool
	noStrip                 bool
	noCache                 bool
	stubLauncher            bool
	assetOverlay            int
	assetOverlayFrom        []string

	// Cache verification flags
	noCacheVerify        bool
	cacheVerifyMode      string
	cacheVerifyKey       string
	cacheKeylessIdentity string
	cacheKeylessIssuer   string
	cacheVerifyStrict    bool
	sigstoreTUFRefresh   bool
}

func newBuildCommand(ctx context.Context, logger *slog.Logger) *cobra.Command {
	flags := &buildFlags{}

	cmd := &cobra.Command{
		Use:   "build [dir]",
		Short: "Build a SvelteKit application into a container image",
		Long: `Build compiles a SvelteKit application and assembles it into a reproducible
container image with a hardened base. It handles multi-platform builds, SBOM generation,
and multiple output modes (push to registry, load into Docker daemon, export to a docker-save
tarball, or export to an OCI image layout directory).

The project directory defaults to the current working directory.

The produced image ships /app read-only, with no opt-out: any runtime code path that writes
to a project-relative path will build successfully and then fail at container startup. Write
to the OS temp directory instead (os.tmpdir() from node:os, or $TMPDIR).`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			outFlag, _ := cmd.Flags().GetString("output")
			if outFlag != "" {
				flags.output = outFlag
			}
			flags.strategyExplicit = cmd.Flags().Changed("strategy")
			flags.runtimeExplicit = cmd.Flags().Changed("runtime")
			for _, bunFlag := range []string{"bun-version", "bun-variant", "bun-binary", "stub-launcher"} {
				if cmd.Flags().Changed(bunFlag) {
					flags.explicitBunFlags = append(flags.explicitBunFlags, bunFlag)
				}
			}
			flags.platformExplicit = cmd.Flags().Changed("platform")
			flags.baseExplicit = cmd.Flags().Changed("base")
			flags.sbomExplicit = cmd.Flags().Changed("sbom")
			flags.sbomAttachExplicit = cmd.Flags().Changed("sbom-attach")
			flags.sourcemapExplicit = cmd.Flags().Changed("sourcemap")
			flags.stubLauncherExplicit = cmd.Flags().Changed("stub-launcher")
			flags.tagsExplicit = cmd.Flags().Changed("tag")
			return runBuild(ctx, logger, flags, args)
		},
	}

	// Flag definitions with defaults from spec
	cmd.Flags().StringVarP(&flags.profile, "profile", "P", "",
		"Activate a named build profile defined in .pokkum.yaml (e.g. --profile local or --profile production)")
	cmd.Flags().StringSliceVarP(&flags.platforms, "platform", "p", []string{"linux/amd64", "linux/arm64"},
		"Target platform(s); repeatable, e.g. --platform linux/amd64 --platform linux/arm64. Use 'all' for all supported platforms")
	cmd.Flags().StringSliceVarP(&flags.tags, "tag", "t", nil,
		"Image tag(s) to apply, without the repository prefix; repeatable or comma-separated, e.g. --tag v1.2.3 --tag latest. Defaults to \"latest\" if unset here, in POKKUM_DOCKER_TAGS, and in docker.tags")
	cmd.Flags().StringVar(&flags.base, "base", "",
		"Base image preset (distroless [default], chainguard, distroless-node) or a full custom image reference (e.g. registry/repo:tag or repo@sha256:...); a custom reference defaults to static-key signature verification and requires POKKUM_BASE_IMAGE_PUBKEY/--base-verify-mode or --no-verify-base")
	cmd.Flags().BoolVar(&flags.hardened, "hardened", false,
		"Select the Chainguard base preset (shorthand for --base chainguard)")
	cmd.Flags().StringVar(&flags.sbom, "sbom", "spdx-json",
		"SBOM format (spdx-json [default], cyclonedx-json, or none)")
	cmd.Flags().StringVar(&flags.sbomAttach, "sbom-attach", "auto",
		"SBOM attachment mode: auto [default] probes OCI 1.1 referrers support and falls back to tag mode if unsupported (ECR, older Harbor/Artifactory), referrer forces OCI 1.1 with no fallback, tag always uses the legacy .sbom tag convention")
	cmd.Flags().BoolVar(&flags.local, "local", false,
		"Load the image into the local Docker daemon instead of pushing to a registry")
	cmd.Flags().StringVar(&flags.tarball, "tarball", "",
		"Export the image as a docker-save archive to the specified path (e.g., image.tar). Loadable with docker load, but the format has no annotations field and cannot hold a multi-platform index — use --to-oci-layout to keep either")
	cmd.Flags().StringVar(&flags.toOCILayout, "to-oci-layout", "",
		"Export the image as an OCI image layout into the specified directory (e.g., ./oci-out). Daemonless: needs no Docker/Podman, and unlike --tarball it preserves every OCI annotation and the full multi-platform index, so it can be imported straight into kind/k3d/minikube or read by crane/skopeo")
	cmd.Flags().BoolVar(&flags.dryRun, "dry-run", false,
		"Resolve everything and report what would be built and pushed, but perform no writes")
	cmd.Flags().BoolVar(&flags.noDeploy, "no-deploy", false,
		"Skip the automatic deploy configured under deploy: in .pokkum.yaml for this build")
	cmd.Flags().BoolVar(&flags.printManifest, "print-manifest", false,
		"Emit the computed OCI manifest/config without pushing")
	cmd.Flags().StringVar(&flags.logLevel, "log-level", "INFO",
		"Log level (DEBUG, INFO, WARN, ERROR)")
	cmd.Flags().StringVar(&flags.logFormat, "log-format", "auto",
		"Log format: auto (human-readable on a terminal, text otherwise), console, text, or json")

	// Telemetry flags
	cmd.Flags().BoolVar(&flags.telemetry, "telemetry", false,
		"Enable OpenTelemetry auto-instrumentation and metrics export")
	cmd.Flags().BoolVar(&flags.noTelemetry, "no-telemetry", false,
		"Explicitly disable OpenTelemetry auto-instrumentation and metrics export")
	cmd.Flags().StringVar(&flags.otelExport, "otel-export", "",
		"Override OTLP exporter endpoint URL (e.g. http://collector:4318)")
	cmd.Flags().StringVar(&flags.telemetryEnv, "telemetry-env", "",
		"Target environment for telemetry (dev, preview, production)")
	cmd.Flags().Float64Var(&flags.traceSampleRate, "trace-sample-rate", 1.0,
		"Sampling ratio for trace spans (0.0 to 1.0)")
	cmd.Flags().BoolVar(&flags.metricsOnly, "metrics-only", false,
		"Disable trace span generation while keeping OTEL metrics active")
	cmd.Flags().BoolVar(&flags.withOtelSidecar, "with-otel-sidecar", false,
		"Inject OTEL Collector sidecar spec into Kubernetes manifests")

	// Signing flags
	cmd.Flags().BoolVar(&flags.sign, "sign", true,
		"Enable SLSA, Cosign, and DSSE signing (default true)")
	cmd.Flags().BoolVar(&flags.noSign, "no-sign", false,
		"Explicitly disable signing")
	cmd.Flags().StringVar(&flags.signingKey, "signing-key", "",
		"Private signing key (ECDSA P-256 or Ed25519): a path to a PEM file, or the PEM text itself. Defaults to POKKUM_SIGNING_KEY. Without a key, a signing-enabled build pushes UNSIGNED with a loud warning")
	cmd.Flags().BoolVar(&flags.requireSigned, "require-signed", false,
		"Fail the build unless the pushed image is signed, attested, and self-verified against the registry (CI gate; requires a signing key and push output)")

	cmd.Flags().BoolVar(&flags.updateBase, "update-base", false,
		"Force re-resolving base image tags against remote registry and update pokkum.lock")
	cmd.Flags().BoolVar(&flags.offline, "offline", false,
		"Strictly enforce using pokkum.lock and local cache without remote registry calls")

	// Injection flags
	cmd.Flags().BoolVar(&flags.inject, "inject", true,
		"Enable zero-config auto-injection for svelte.config.js (default true)")
	cmd.Flags().BoolVar(&flags.noInject, "no-inject", false,
		"Explicitly disable auto-injection")
	cmd.Flags().BoolVar(&flags.noInstall, "no-install", false,
		"Do not run `bun install --frozen-lockfile` when the project has no node_modules; fail fast instead (for pipelines that manage their own install step). Hermetic builds never install")

	// Bun runtime & strategy flags
	cmd.Flags().StringVar(&flags.bunBinary, "bun-binary", "",
		"Local path to a bun executable escape hatch (skips download/resolution)")
	cmd.Flags().StringVar(&flags.bunVariant, "bun-variant", "standard",
		"Bun CPU variant (standard [AVX2 required on x86-64] or baseline)")
	cmd.Flags().StringVar(&flags.bunVersion, "bun-version", "",
		"Bun release version to embed (default: the pinned "+core.DefaultBunVersion+"). Any version is checksum-verified against Bun's GPG-signed release manifest before use")
	cmd.Flags().BoolVar(&flags.stubLauncher, "stub-launcher", false,
		"Compile a minimal entrypoint launcher stub instead of embedding stock Bun runtime (layered strategy hardening)")
	cmd.Flags().StringVar(&flags.runtime, "runtime", "bun",
		"Application runtime the built image executes under: bun (default, embedded and checksum-pinned) or node (provided by the base image; defaults the base to the distroless-node preset, keyless-verified like distroless). node supports --strategy=layered only")
	cmd.Flags().StringVar(&flags.strategy, "strategy", "layered",
		"Packaging strategy: layered (multi-layer arch-independent layout [default] — see 'pokkum explain' for a given build's real breakdown), exe (single executable, deprecated), or static (purely static site served by an embedded Go file server, no Bun runtime)")
	cmd.Flags().BoolVar(&flags.static, "static", false,
		"Shorthand for --strategy=static: compile a purely static site onto a minimal libc-free base image, served by an embedded Go file server (ETag/Range/Content-Encoding). Cannot be combined with --strategy.")
	cmd.Flags().StringVar(&flags.compression, "compression", "gzip",
		"Layer compression algorithm: gzip (default) or zstd")
	cmd.Flags().StringSliceVar(&flags.imageLabels, "image-label", nil,
		"Custom image labels (key=value), repeatable")

	cmd.Flags().BoolVar(&flags.noVerifyBase, "no-verify-base", false,
		"Suppress Cosign signature verification on upstream base images")
	cmd.Flags().StringVar(&flags.baseVerifyMode, "base-verify-mode", "",
		"Base image signature verification mode: auto (preset decides), keyless (Fulcio/Rekor, the default for distroless/chainguard), or static-key (Cosign key-based verification)")
	cmd.Flags().StringVar(&flags.baseKeylessIdentity, "base-keyless-identity", "",
		"Expected Fulcio certificate Subject Alternative Name for keyless base image verification (overrides the preset default)")
	cmd.Flags().StringVar(&flags.baseKeylessIssuer, "base-keyless-issuer", "",
		"Expected OIDC issuer for keyless base image verification (overrides the preset default)")
	cmd.Flags().StringVar(&flags.sigstoreTrustedRoot, "sigstore-trusted-root", "",
		"Path to a Sigstore trusted-root JSON file overriding the embedded public-good default")
	cmd.Flags().StringSliceVar(&flags.allowSecretPatterns, "allow-secret-pattern", nil,
		"Regex pattern to ignore during build-time secret scanning, repeatable")
	cmd.Flags().StringSliceVar(&flags.excludeRoutes, "exclude-route", nil,
		"Keep a route out of the image, repeatable (e.g. --exclude-route=/dev). A bare path covers its subtree; '*' matches within a segment, '**' across segments, and route groups are transparent. Merged with build.exclude_routes in .pokkum.yaml. Where Pokkum authors the project's Vite config it points kit.files.routes at a filtered mirror, so the route's code is absent from the image entirely; otherwise it removes the route's prerendered output only (the code still ships) and warns which applied")
	cmd.Flags().BoolVar(&flags.showSecretValues, "show-secret-values", false,
		"Reveal the matched text of secret-guard findings instead of redacting it. For local triage of a false positive in minified output; never set this in CI, where it would copy real credentials into build logs")

	cmd.Flags().BoolVar(&flags.hermetic, "hermetic", false,
		"Enforce strict hermetic build mode (zero network egress, cached base images and node_modules required)")
	cmd.Flags().BoolVar(&flags.hermeticMountIsolation, "hermetic-mount-isolation", false,
		"With --hermetic on Linux, additionally block path-based Unix domain socket access (e.g. a bind-mounted /var/run/docker.sock) for the build subprocess. Opt-in: new raw-syscall code, ignored (with a warning) on non-Linux hosts or without --hermetic")
	cmd.Flags().StringVar(&flags.registryConfig, "registry-config", "",
		"Path to custom OCI registry auth config file (config.json)")
	cmd.Flags().IntVar(&flags.pushConcurrency, "push-concurrency", 0,
		"Number of concurrent layer uploads during registry push (0 = registry adapter's default)")
	cmd.Flags().StringSliceVar(&flags.requireEnv, "require-env", nil,
		"Declare required runtime environment variables (comma-separated or repeatable)")
	cmd.Flags().StringVar(&flags.origin, "origin", "",
		"Canonical origin (e.g. https://example.com) written to ORIGIN, adapter-node's reverse-proxy contract. Strongly recommended for any deployment behind an ingress/reverse proxy — without it, form-action POSTs fail with \"403 Cross-site POST form submissions are forbidden\"")
	cmd.Flags().StringVar(&flags.protocolHeader, "protocol-header", "",
		"Proxy header adapter-node trusts for the original request protocol (e.g. x-forwarded-proto), written to PROTOCOL_HEADER")
	cmd.Flags().StringVar(&flags.hostHeader, "host-header", "",
		"Proxy header adapter-node trusts for the original request host (e.g. x-forwarded-host), written to HOST_HEADER")
	cmd.Flags().StringVar(&flags.addressHeader, "address-header", "",
		"Proxy header adapter-node trusts for the real client IP (e.g. x-forwarded-for), written to ADDRESS_HEADER")
	cmd.Flags().IntVar(&flags.xffDepth, "xff-depth", 0,
		"Number of trusted proxy hops when parsing --address-header (0 = adapter-node's own default of 1), written to XFF_DEPTH")
	cmd.Flags().StringVar(&flags.bodySizeLimit, "body-size-limit", "",
		"Request body size cap in adapter-node's size-string format (e.g. 512K, 10M, Infinity; empty = adapter-node's own default of 512K), written to BODY_SIZE_LIMIT")
	cmd.Flags().StringVar(&flags.readyPath, "ready-path", "",
		"The app's own readiness endpoint (e.g. /api/ready), polled by pokkum-init to answer /readyz; written to POKKUM_READY_PATH. "+
			"Default: auto-detected from a src/routes/api/ready/+server.(ts|js) route, else readiness stays a TCP connect to the app port. 'off' disables auto-detection")
	cmd.Flags().StringVar(&flags.failOnCVE, "fail-on-cve", "",
		"Fail build if base image vulnerabilities exceed threshold (low, medium, high, critical; default warn-only). Only findings that have a fix count unless --fail-on-unfixed is set")
	registerScanPolicyFlags(cmd, flags)
	cmd.Flags().BoolVar(&flags.allowServerCodeInStatic, "allow-server-code-in-static", false,
		"Proceed with --strategy=static even when the project contains code SvelteKit cannot prerender "+
			"(an escape hatch for a false positive in that check; the build will still fail inside SvelteKit if the check was right)")
	cmd.Flags().BoolVar(&flags.allowIncomplete, "allow-incomplete", false,
		"Allow build to succeed even if base image vulnerability database lookups fail (default: fail closed when --fail-on-cve is active)")
	cmd.Flags().StringVar(&flags.vexOutput, "vex-output", "",
		"Write a real OpenVEX document (https://openvex.dev) covering this build's active security.vex_exemptions (.pokkum.yaml) to the given path. No-op if there are no active exemptions.")
	cmd.Flags().BoolVar(&flags.noBaseCache, "no-base-cache", false,
		"Bypass the shared, digest-verified on-disk base-image blob cache for this build (same as POKKUM_NO_BASE_CACHE=1); image bytes are identical either way")
	cmd.Flags().BoolVar(&flags.noPrune, "no-prune", false,
		"Disable build-time stripping of non-runtime files (*.d.ts, *.map, tests, docs) from the vendor layer")
	cmd.Flags().StringSliceVar(&flags.keepVendor, "keep-vendor", nil,
		"Custom glob pattern(s) of vendor files to preserve during pruning, repeatable (e.g. --keep-vendor='*.md')")
	cmd.Flags().IntVar(&flags.assetOverlay, "asset-overlay", 0,
		"Rolling-deploy asset overlay: merge up to <n> prior generations' immutable client assets into a new layer, so browsers holding stale HTML can still fetch old hashed chunks during a rolling update. 0 (default) disables the feature. Auto-discovers predecessors via the pushed image's own lineage annotation (registry pushes only, i.e. not --local/--tarball/--to-oci-layout); use --asset-overlay-from to override")
	cmd.Flags().StringSliceVar(&flags.assetOverlayFrom, "asset-overlay-from", nil,
		"Explicit image ref(s) to pull --asset-overlay content from instead of auto-discovering the predecessor chain, repeatable. Truncated to --asset-overlay's <n> if longer. Ignored unless --asset-overlay is also set")
	cmd.Flags().BoolVar(&flags.noPrecompress, "no-precompress", false,
		"Disable build-time static asset pre-compression (.gz, .br)")
	cmd.Flags().BoolVar(&flags.precompressZstd, "precompress-zstd", false,
		"Also write .zst copies of static assets (--strategy=static). Off by default: pokkum-static prefers br and gzip, so .zst is served only to clients that refuse both (env: POKKUM_PRECOMPRESS_ZSTD)")
	cmd.Flags().BoolVar(&flags.noPruneUnreachable, "no-prune-unreachable", false,
		"Keep node_modules JavaScript files that no entry point, import or file-name mention can reach (pruned by default; env: POKKUM_NO_PRUNE_UNREACHABLE)")
	cmd.Flags().BoolVar(&flags.noStrip, "no-strip", false,
		"Disable build-time stripping of unneeded debug symbols from native .node ELF addons")
	cmd.Flags().BoolVar(&flags.noCache, "no-cache", false,
		"Disable remote OCI composite input caching and force full rebuild")
	cmd.Flags().BoolVar(&flags.sourcemap, "sourcemap", false,
		"Generate and preserve source maps in compiled bundles and vendor layers")

	// Cache verification flags
	cmd.Flags().BoolVar(&flags.noCacheVerify, "no-cache-verify", false,
		"Disable cryptographic signature verification on remote cache-hit images")
	cmd.Flags().StringVar(&flags.cacheVerifyMode, "cache-verify-mode", "",
		"Cache image signature verification mode: auto (default), static-key, or keyless")
	cmd.Flags().StringVar(&flags.cacheVerifyKey, "cache-verify-key", "",
		"Path or PEM string for static Cosign public key to verify remote cache hits")
	cmd.Flags().StringVar(&flags.cacheKeylessIdentity, "cache-keyless-identity", "",
		"Expected Fulcio certificate Subject Alternative Name for keyless cache verification")
	cmd.Flags().StringVar(&flags.cacheKeylessIssuer, "cache-keyless-issuer", "",
		"Expected OIDC issuer for keyless cache verification")
	cmd.Flags().BoolVar(&flags.cacheVerifyStrict, "cache-verify-strict", false,
		"Strict cache verification: fail build if candidate cache tag has invalid signature")
	cmd.Flags().BoolVar(&flags.sigstoreTUFRefresh, "sigstore-tuf-refresh", false,
		"Opt-in: refresh the Sigstore trust root from the live TUF repository for cache-signature verification, falling back to the snapshot embedded in this binary (with a warning) if the refresh fails. Ignored when --sigstore-trusted-root is set, which always wins. Bound to --hermetic: a hermetic build never attempts this network fetch and uses the embedded snapshot instead, so hermetic builds cannot reach the network even with this flag set")

	return cmd
}

func runBuild(ctx context.Context, logger *slog.Logger, flags *buildFlags, args []string) error {
	// Determine project directory
	projectDir := "."
	if len(args) > 0 {
		projectDir = args[0]
	}

	logger.Debug("build command started", "project_dir", projectDir)

	// The base-image resolver reads POKKUM_NO_BASE_CACHE per resolve (see
	// blobcacheutils.Disabled), so the flag is applied through the same
	// switch instead of threading a field through ports and core.
	if flags.noBaseCache {
		if err := os.Setenv(blobcacheutils.EnvDisable, "1"); err != nil {
			return fmt.Errorf("--no-base-cache: %w", err)
		}
	}

	// outputFormat gates every stdout-shaped decision below: whether
	// core.Build's own raw-ref stdout line is suppressed, whether a failure
	// gets a JSON error envelope in addition to the returned error, and
	// whether a success gets a JSON envelope instead of (never in addition
	// to -- see buildDeps(logger, buildStdout) below) the plain human
	// summary. flags.output defaults to "" when runBuild is called directly
	// (e.g. in tests, bypassing RunE's flag copy), which compares unequal to
	// FormatJSON and therefore behaves exactly like "text" -- the same
	// default-safe fallback doctor.go and verify.go rely on.
	outputFormat := ports.OutputFormat(flags.output)

	// Resolved once here and threaded through both consumers — the build
	// request and the post-push deploy — so a deploy can never target a
	// different profile than the build it followed.
	cfgMgr, projCfg, activeProfile, err := resolveProjectConfig(logger, projectDir, flags.profile, flags.local)
	if err != nil {
		return buildFail(os.Stdout, outputFormat, err)
	}

	req, err := buildRequestFromResolvedConfig(ctx, logger, flags, projectDir, cfgMgr, projCfg, activeProfile)
	if err != nil {
		return buildFail(os.Stdout, outputFormat, err)
	}

	// Execution-mode switches. They are not part of the request — both
	// describe how far to get, not what to build — so they travel alongside it
	// as core.BuildOptions.
	if flags.dryRun && flags.printManifest {
		return buildFail(os.Stdout, outputFormat, fmt.Errorf("cannot specify both --dry-run and --print-manifest"))
	}
	opts := core.BuildOptions{
		DryRun:        flags.dryRun,
		PrintManifest: flags.printManifest,
	}
	if flags.reuseScan && flags.rescan {
		return buildFail(os.Stdout, outputFormat, fmt.Errorf("cannot specify both --reuse-scan and --rescan"))
	}

	// Normalize and validate here as well as inside core.Build, so that a bad
	// flag combination is reported before the composition root builds
	// anything. core.Build repeats both; they are idempotent.
	req.Normalize()
	if err := req.Validate(); err != nil {
		return buildFail(os.Stdout, outputFormat, fmt.Errorf("validation failed: %w", err))
	}
	opts.ScanReuse, opts.ConfirmScanReuse = scanReuseOptions(flags, req.Output.Mode, outputFormat, os.Stdin, os.Stderr)

	// The result carries the full summary, and in text mode the reference has
	// already gone to stdout by the time Build returns (core.Build's own
	// stage 11 write, see pipeline.go), so everything after is a log line.
	// In JSON mode that raw "repo@sha256:…" line would print ahead of, and
	// outside, the JSON envelope below, so it is suppressed by passing a nil
	// Stdout instead -- buildDeps/pipeline.go already treat nil as
	// "discard", the same mechanism k8s.go uses to keep a nested build's own
	// ref line off a caller's stdout.
	var buildStdout io.Writer = os.Stdout
	if outputFormat == ports.FormatJSON {
		buildStdout = nil
	}
	res, err := runCoreBuild(ctx, buildDeps(logger, buildStdout), *req, opts)
	if err != nil {
		return buildFail(os.Stdout, outputFormat, err)
	}

	if flags.vexOutput != "" {
		if err := writeVEXDocument(flags.vexOutput, req.VEXExemptions, res.Image.Ref); err != nil {
			return buildFail(os.Stdout, outputFormat, fmt.Errorf("write vex document: %w", err))
		}
	}

	logger.Info("build finished",
		"ref", res.Image.Ref,
		"digest", res.Image.Digest.String(),
		"platforms", core.PlatformList(res.Image.Platforms),
		"base", res.BaseImage.PinnedRef,
		"duration", res.Duration.String())

	// Deploy last, and only for a build that actually published something. A
	// deploy is a side effect against a live system, so every veto lives in
	// core.ShouldAutoDeploy rather than being spread across this function.
	deployRes, deployErr := maybeAutoDeploy(ctx, logger, flags, projCfg, req, opts, res)
	if deployErr != nil {
		return buildFail(os.Stdout, outputFormat, deployErr)
	}
	if deployRes != nil && outputFormat != ports.FormatJSON {
		fmt.Printf("✓ Deployed to %s: %s\n", deployRes.Target, describeDeployResult(*deployRes))
	}

	if outputFormat == ports.FormatJSON {
		if err := jsonutils.WriteSuccess(os.Stdout, "build", newBuildJSONOutput(res, deployRes)); err != nil {
			return err
		}
	}

	return nil
}

// buildFail is --output json's counterpart to returning err directly. In
// text mode it is a no-op passthrough — main.go's existing stderr error
// reporting is completely unchanged — but in JSON mode it additionally
// writes a JSON error envelope to w before the same err propagates for the
// process exit code, mirroring doctor.go's and verify.go's own JSON
// error-path shape: a script driving `pokkum build --output json` always
// gets a parseable response on stdout, success or failure, and the exit code
// still reflects the real outcome.
func buildFail(w io.Writer, format ports.OutputFormat, err error) error {
	if err != nil && format == ports.FormatJSON {
		_ = jsonutils.WriteError(w, "build", "ERR_BUILD_FAILED", err.Error(), "")
	}
	return err
}

// buildJSONOutput is the --output json data payload for `pokkum build`.
// Declared here rather than in internal/ports because wiring --output
// through build/dev is scoped entirely to these two command files; every
// field is something runBuild already has in hand at the point core.Build
// returns, with no pipeline plumbing added to get it.
//
// Two categories of information the task considered are deliberately absent
// rather than faked:
//   - Per-platform manifest digests. BuildResult/ImageResult carry only the
//     published Ref's own Digest — the index digest for a multi-platform
//     build (IsIndex true), not each platform manifest's own digest — so
//     there is nothing to report without a BuildResult field addition.
//   - Build warnings. The pipeline reports warnings through slog (stderr),
//     never into a field on BuildResult, so there is nothing to collect
//     here without the same kind of plumbing change.
type buildJSONOutput struct {
	Ref           string           `json:"ref"`
	Digest        string           `json:"digest"`
	Tags          []string         `json:"tags"`
	OutputMode    string           `json:"output_mode"`
	Platforms     []string         `json:"platforms"`
	IsIndex       bool             `json:"is_index"`
	Cached        bool             `json:"cached"`
	BaseImageRef  string           `json:"base_image_ref"`
	DurationSec   float64          `json:"duration_seconds"`
	TarballPath   string           `json:"tarball_path,omitempty"`
	OCILayoutPath string           `json:"oci_layout_path,omitempty"`
	Deploy        *buildJSONDeploy `json:"deploy,omitempty"`
}

// buildJSONDeploy mirrors the fields describeDeployResult renders for a
// human, structured instead of prose, for the post-push auto-deploy step
// (see maybeAutoDeploy). Nil when no deploy was configured or attempted.
type buildJSONDeploy struct {
	Target       string `json:"target"`
	Method       string `json:"method"`
	Application  string `json:"application,omitempty"`
	ImageRef     string `json:"image_ref,omitempty"`
	ImageUpdated bool   `json:"image_updated"`
	Triggered    bool   `json:"triggered"`
}

// newBuildJSONOutput builds the JSON success payload from what runBuild has
// on hand once core.Build (and, optionally, the auto-deploy step) returns.
// Pure and adapter-free by construction — it touches no port, no file, no
// network — so it is directly unit-testable with fabricated core.BuildResult
// values, without running any real build pipeline.
func newBuildJSONOutput(res core.BuildResult, deploy *ports.DeployResult) buildJSONOutput {
	platforms := make([]string, 0, len(res.Image.Platforms))
	for _, p := range res.Image.Platforms {
		platforms = append(platforms, p.String())
	}

	out := buildJSONOutput{
		Ref:           res.Image.Ref,
		Digest:        res.Image.Digest.String(),
		Tags:          res.Image.Tags,
		OutputMode:    res.Image.Mode.String(),
		Platforms:     platforms,
		IsIndex:       res.Image.IsIndex,
		Cached:        res.Cached,
		BaseImageRef:  res.BaseImage.PinnedRef,
		DurationSec:   res.Duration.Seconds(),
		TarballPath:   res.Image.TarballPath,
		OCILayoutPath: res.Image.OCILayoutPath,
	}
	if deploy != nil {
		out.Deploy = &buildJSONDeploy{
			Target:       string(deploy.Target),
			Method:       string(deploy.Method),
			Application:  deploy.Application,
			ImageRef:     deploy.ImageRef,
			ImageUpdated: deploy.ImageUpdated,
			Triggered:    deploy.Triggered,
		}
	}
	return out
}

// maybeAutoDeploy hands a just-published image to the configured PaaS, when
// configuration and build mode both allow it. It returns the deploy result
// (nil when nothing was configured/attempted) so the caller can decide how
// to report it — text mode prints it immediately as before, JSON mode folds
// it into the build envelope — rather than printing it itself, which used to
// make deploy reporting impossible to suppress for a machine-readable
// caller.
//
// A failed deploy fails the command. The image is already in the registry at
// that point and nothing rolls it back, but reporting success for a build whose
// configured deployment did not happen would make `pokkum build` a command whose
// exit code cannot be trusted in CI — which is the only place auto-deploy is
// worth having.
func maybeAutoDeploy(ctx context.Context, logger *slog.Logger, flags *buildFlags, projCfg *ports.ProjectConfig, req *core.BuildRequest, opts core.BuildOptions, res core.BuildResult) (*ports.DeployResult, error) {
	// projCfg is the config the build itself was resolved from, passed in
	// rather than re-read, so the deploy cannot address a different profile
	// than the build it is following.
	if projCfg == nil {
		return nil, nil
	}

	if !core.ShouldAutoDeploy(projCfg.Deploy, req.Output.Mode, opts.DryRun, opts.PrintManifest, flags.noDeploy) {
		// Say why nothing happened when the project clearly expected a
		// deploy, rather than exiting silently and leaving the operator to
		// wonder whether it ran. "Configured but skipped" and "not configured"
		// must not look the same.
		if strings.TrimSpace(projCfg.Deploy.Target) != "" && !flags.noDeploy && !opts.DryRun && !opts.PrintManifest {
			logger.Warn("skipping deploy: the configured target can only pull from a registry",
				"target", projCfg.Deploy.Target,
				"output_mode", req.Output.Mode.String())
		}
		return nil, nil
	}

	deployRes, err := executeDeploy(ctx, logger, projCfg.Deploy, res.Image.Ref, primaryTaggedRef(req.Repo, res.Image.Tags))
	if err != nil {
		return nil, fmt.Errorf("build succeeded and the image was pushed, but the deploy failed: %w", err)
	}

	return &deployRes, nil
}

// primaryTaggedRef renders repo:tag for the first tag a push wrote, or "" when
// the build produced none.
//
// SwiftWave's webhook matches on the image name in the posted body, so sending
// the tagged reference alongside the digest-pinned one materially raises the
// chance of a match; see the swiftwave adapter.
func primaryTaggedRef(repo string, tags []string) string {
	repo = strings.TrimSpace(repo)
	if repo == "" || len(tags) == 0 {
		return ""
	}
	tag := strings.TrimSpace(tags[0])
	if tag == "" {
		return ""
	}
	return repo + ":" + tag
}

// writeVEXDocument writes a real OpenVEX document covering exemptions to
// path, or does nothing (not even creating an empty file) if there are no
// active exemptions — a --vex-output flag on a build with no
// security.vex_exemptions configured is a no-op, not an empty/misleading
// document.
func writeVEXDocument(path string, exemptions []core.VEXExemption, imageRef string) error {
	if len(exemptions) == 0 {
		return nil
	}
	now := time.Now()
	id := "https://pokkum.dev/vex/" + strings.ReplaceAll(imageRef, "/", "-")
	doc := vexutils.BuildDocument(exemptions, now, id, imageRef)

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal openvex document: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// runCoreBuild calls core.Build wrapped in a packager.NewBuildContext, so
// every intermediate layer temp file the packager adapter creates for this
// one build is removed deterministically once Build returns — success or
// error — rather than left for the packager's runtime.SetFinalizer backstop,
// which a normal process exit does not reliably run. This is the only place
// that call belongs: it is the one composition-root site that calls
// core.Build and therefore the one place that knows the entire build,
// including publish (registry push, daemon load, or tarball write), has
// finished — core.Build itself must not know about packager's temp files,
// and Packager.Build returning is not that point, since the returned
// v1.Image's layers still read from those files until publish drains them.
//
// Every cmd/pokkum call site that invokes core.Build must go through this
// wrapper rather than calling it directly, or its build leaks the packager's
// temp files exactly as before.
func runCoreBuild(ctx context.Context, deps core.Deps, req core.BuildRequest, opts core.BuildOptions) (core.BuildResult, error) {
	bctx, cleanup := packager.NewBuildContext(ctx)
	defer cleanup()
	return core.Build(bctx, deps, req, opts)
}

// buildDeps is the composition root: the one place in the program where the
// concrete adapters are named. core.Build sees only the ports, which is what
// keeps internal/core free of any adapter import.
//
// Every adapter is constructed unconditionally. They are all trivial value
// types holding a logger — the registry adapter does not open a connection and
// the supervisor provider does not touch its embedded binaries until asked —
// so there is nothing to gain from building them lazily per output mode, and
// something to lose in a branch that could get the mapping wrong.
//
// stdout is threaded through explicitly rather than hard-coded to os.Stdout:
// `pokkum build` wants the published reference on the real stdout, but
// resolve/apply reserve stdout for the rewritten manifest (piped into
// `kubectl apply -f -`) and must not let a nested build's own "repo@sha256:…"
// line leak onto it. Passing nil is deliberate there — Deps.Stdout documents
// nil as io.Discard.
func buildDeps(logger *slog.Logger, stdout io.Writer) core.Deps {
	reg := registry.NewAdapter(logger)
	return core.Deps{
		Compiler:     bunexec.NewCompiler(logger),
		BaseImages:   newBaseImageResolver(logger),
		Supervisor:   supervisor.New(logger),
		StaticServer: staticserver.New(logger),
		Packager:     packager.NewPackager(logger),
		BunRuntime:   bunruntime.NewResolver("", nil),

		Registry:   reg,
		Daemon:     reg,
		Tarballs:   reg,
		OCILayouts: reg,

		SBOM:                    sbom.NewGenerator(logger),
		NativeInspector:         nativeinspect.NewClosuredAdapter(),
		SharedLibs:              nativeinspect.NewSharedLibraryChecker(),
		SLSAGenerator:           slsa.NewGenerator(logger),
		CosignSigner:            cosign.NewSigner(logger),
		DSSESigner:              dsse.NewSigner(logger),
		Scanner:                 scanner.NewAdapter(logger),
		ScanRecords:             scanner.LockRecordStore{},
		SecretGuard:             secretguard.NewAdapter(),
		EnvBakeDetector:         envbake.NewAdapter(),
		StaticViabilityAnalyzer: staticviability.NewAdapter(),
		RouteFilter:             routefilter.NewAdapter(),
		RemoteCache: remotecacheutils.New(
			remotecacheutils.WithLogger(logger),
			remotecacheutils.WithCosignSigner(cosign.NewSigner(logger)),
			remotecacheutils.WithKeylessVerifier(sigstore.NewVerifier(logger)),
		),
		AssetOverlay: assetoverlay.NewResolver(),

		Logger:    logger,
		Stdout:    stdout,
		Version:   version,
		UserAgent: "pokkum/" + version,
	}
}

// newBaseImageResolver builds a fully-wired base-image resolver.
//
// It exists so there is exactly ONE place in the program that knows which
// concrete verifiers the base-image resolver needs. baseimage.NewResolver has
// no defaults on purpose — it used to construct cosign.NewSigner /
// sigstore.NewVerifier itself, which meant an adapter importing two of its
// peers — and an un-injected verifier makes the matching --base-verify-mode
// fail closed rather than silently skip verification. Every command that
// resolves base images therefore goes through here instead of calling
// baseimage.NewResolver directly, so adding a command cannot quietly produce a
// resolver that refuses to verify.
func newBaseImageResolver(logger *slog.Logger) *baseimage.Resolver {
	return baseimage.NewResolver(logger,
		baseimage.WithCosignSigner(cosign.NewSigner(logger)),
		baseimage.WithKeylessVerifier(sigstore.NewVerifier(logger)),
	)
}

// newProvenanceResolver builds a fully-wired provenance resolver, for the same
// reason and with the same discipline as newBaseImageResolver: provenance's
// three verifier dependencies have no defaults, and a missing one is refused
// with provenance.ErrVerifierNotInjected rather than reported as an unsigned or
// unverified image.
func newProvenanceResolver(logger *slog.Logger) *provenance.Resolver {
	return provenance.NewResolver(logger,
		provenance.WithCosignSigner(cosign.NewSigner(logger)),
		provenance.WithKeylessVerifier(sigstore.NewVerifier(logger)),
		provenance.WithDSSESigner(dsse.NewSigner(logger)),
	)
}

// sigstoreTUFOptionsFactory constructs the base TUFOptions for an opt-in
// --sigstore-tuf-refresh, before Offline is bound to --hermetic (build.go) or
// hardcoded false (verify.go, which has no hermetic mode of its own). A
// package-level var, mirroring exitFunc's pattern in verify.go, so a test can
// point it at a local request-counting server instead of the real Sigstore
// TUF CDN and prove that a hermetic build makes zero network attempts even
// with the refresh flag set -- something a struct-field assertion alone
// cannot distinguish from "attempted and silently fell back". The network
// safety guarantee itself (Offline refuses before any TUF client is even
// constructed) lives in and is already tested by internal/adapters/sigstore;
// this seam only proves this package's own wiring reaches it correctly.
var sigstoreTUFOptionsFactory = sigstore.DefaultTUFOptions

// resolveProjectConfig loads .pokkum.yaml for projectDir and applies the
// active profile.
//
// It is extracted rather than inlined because two consumers need the SAME
// resolved config: buildRequestFromConfigAndFlags, which turns it into a
// BuildRequest, and runBuild's post-push deploy step, which reads
// projCfg.Deploy. Two copies of the profile-resolution rules would drift the
// moment either changed, and a deploy resolved against the base config while
// the build ran against a profile would deploy the wrong environment — the
// parallel-path drift class in Lessons.md.
//
// preferLocal mirrors --local's behaviour of selecting a "local" profile when
// one exists and --profile was not given.
func resolveProjectConfig(logger *slog.Logger, projectDir, profileName string, preferLocal bool) (*config.Manager, *ports.ProjectConfig, string, error) {
	cfg, err := config.New(projectDir, logger)
	if err != nil {
		return nil, nil, "", fmt.Errorf("config loader: %w", err)
	}

	projCfg, err := cfg.Load(projectDir)
	if err != nil && !os.IsNotExist(err) {
		logger.Warn("failed to load .pokkum.yaml", "error", err)
	}

	// Active profile resolution: --profile takes precedence; if unset and
	// --local is set, look for a 'local' profile.
	activeProfile := strings.TrimSpace(profileName)
	if activeProfile != "" && projCfg == nil {
		return nil, nil, "", fmt.Errorf("profile %q requested but no %s found in project", activeProfile, config.ConfigFilename)
	}
	if activeProfile == "" && preferLocal && projCfg != nil {
		if _, ok := projCfg.Profiles["local"]; ok {
			activeProfile = "local"
		}
	}
	if activeProfile != "" && projCfg != nil {
		merged, err := cfg.ApplyProfile(projCfg, activeProfile)
		if err != nil {
			return nil, nil, "", fmt.Errorf("apply profile %q: %w", activeProfile, err)
		}
		projCfg = merged
	}
	return cfg, projCfg, activeProfile, nil
}

// buildRequestFromConfigAndFlags resolves the project config and turns it into
// a BuildRequest. It is the entry point for callers that do not otherwise need
// the resolved config; runBuild uses buildRequestFromResolvedConfig directly so
// that one build reads .pokkum.yaml exactly once (self-review checklist row 41
// — one input feeding several consumers must be read once).
func buildRequestFromConfigAndFlags(ctx context.Context, logger *slog.Logger, flags *buildFlags, projectDir string) (*core.BuildRequest, error) {
	cfg, projCfg, activeProfile, err := resolveProjectConfig(logger, projectDir, flags.profile, flags.local)
	if err != nil {
		return nil, err
	}
	return buildRequestFromResolvedConfig(ctx, logger, flags, projectDir, cfg, projCfg, activeProfile)
}

// buildRequestFromResolvedConfig builds the request from an already-resolved
// config, so the caller can reuse that same config for the post-push deploy
// rather than re-reading and re-merging it.
func buildRequestFromResolvedConfig(ctx context.Context, logger *slog.Logger, flags *buildFlags, projectDir string, cfg *config.Manager, projCfg *ports.ProjectConfig, activeProfile string) (*core.BuildRequest, error) {

	// Build the request from flags, config, and environment
	req := core.BuildRequest{
		ProjectDir: projectDir,
	}

	// Repo: from env, then project config / profile, then error if missing (for push mode)
	repo := os.Getenv("POKKUM_DOCKER_REPO")
	if repo == "" && projCfg != nil {
		repo = projCfg.Docker.Repo
	}
	req.Repo = repo

	// Tags: explicit CLI flag > POKKUM_DOCKER_TAGS env > project config /
	// profile > default (core.DefaultTag "latest", applied by
	// BuildRequest.Normalize). projCfg has already had any active profile's
	// docker.tags merged in above (cfg.ApplyProfile), so "profile" and
	// "project config" collapse into the single projCfg.Docker.Tags read
	// here, mirroring how Repo's own profile/project-config precedence works.
	var tagArgs []string
	switch {
	case flags.tagsExplicit:
		tagArgs = flags.tags
	case strings.TrimSpace(os.Getenv("POKKUM_DOCKER_TAGS")) != "":
		tagArgs = splitCommaSeparated(os.Getenv("POKKUM_DOCKER_TAGS"))
	case projCfg != nil && len(projCfg.Docker.Tags) > 0:
		tagArgs = projCfg.Docker.Tags
	}
	req.Tags = tagArgs

	// Platforms: explicit CLI flag > project config / profile > default flags
	platformArgs := flags.platforms
	if !flags.platformExplicit && projCfg != nil && len(projCfg.Platforms) > 0 {
		platformArgs = projCfg.Platforms
	}
	platforms, err := core.ParsePlatforms(platformArgs)
	if err != nil {
		return nil, fmt.Errorf("invalid platforms: %w", err)
	}
	req.Platforms = platforms

	// Base image options: explicit flag > hardened > project config / profile > default
	basePreset := flags.base
	if !flags.baseExplicit && basePreset == "" && projCfg != nil && projCfg.Base != "" {
		basePreset = projCfg.Base
	}
	if flags.hardened {
		basePreset = "chainguard"
	}
	if basePreset != "" {
		preset, ref, err := core.ParseBaseImageSpec(basePreset)
		if err != nil {
			return nil, fmt.Errorf("invalid base image: %w", err)
		}
		req.BaseImage.Preset = preset
		if ref != "" {
			req.BaseImage.Ref = ref
		}
	}
	req.BaseImage.UpdateBase = flags.updateBase
	req.BaseImage.Offline = flags.offline

	// Strategy: explicit flag / static > project config / profile > default
	strategy := flags.strategy
	if !flags.strategyExplicit && projCfg != nil && projCfg.Strategy != "" {
		strategy = projCfg.Strategy
	}

	// Runtime: explicit flag > project config / profile > default (bun, via
	// Normalize). projCfg has already had any active profile's runtime
	// merged in above (cfg.ApplyProfile), same as Strategy.
	runtimeSetting := flags.runtime
	if !flags.runtimeExplicit && projCfg != nil && projCfg.Runtime != "" {
		runtimeSetting = projCfg.Runtime
	}
	appRuntime, err := core.ParseAppRuntime(runtimeSetting)
	if err != nil {
		return nil, fmt.Errorf("invalid runtime: %w", err)
	}
	req.AppRuntime = appRuntime
	if appRuntime == core.RuntimeNode && len(flags.explicitBunFlags) > 0 {
		return nil, fmt.Errorf("--%s configures the embedded Bun runtime, which a --runtime=node image does not contain", flags.explicitBunFlags[0])
	}

	// SBOM format and attachment mode: explicit flag > project config / profile > default
	sbomFmtStr := flags.sbom
	if !flags.sbomExplicit && projCfg != nil && projCfg.SBOM.Format != "" {
		sbomFmtStr = projCfg.SBOM.Format
	}
	if sbomFmtStr != "" {
		sbomFmt, err := core.ParseSBOMFormat(sbomFmtStr)
		if err != nil {
			return nil, fmt.Errorf("invalid sbom format: %w", err)
		}
		req.SBOM.Format = sbomFmt
	}

	sbomAttachStr := flags.sbomAttach
	if !flags.sbomAttachExplicit && projCfg != nil && projCfg.SBOM.Attach != "" {
		sbomAttachStr = projCfg.SBOM.Attach
	}
	if sbomAttachStr != "" {
		sbomAttachMode, err := core.ParseSBOMAttachMode(sbomAttachStr)
		if err != nil {
			return nil, fmt.Errorf("invalid sbom attach mode: %w", err)
		}
		req.SBOM.AttachMode = sbomAttachMode
	}

	// Output mode: explicit flag > active profile output > default push.
	// The three destination flags are mutually exclusive — each names a
	// different place the finished image goes, and silently preferring one
	// would build something the user did not ask for.
	switch {
	case flags.local && flags.tarball != "":
		return nil, fmt.Errorf("cannot specify both --local and --tarball")
	case flags.local && flags.toOCILayout != "":
		return nil, fmt.Errorf("cannot specify both --local and --to-oci-layout")
	case flags.tarball != "" && flags.toOCILayout != "":
		return nil, fmt.Errorf("cannot specify both --tarball and --to-oci-layout")
	}
	if flags.local {
		req.Output.Mode = core.OutputLocal
	} else if flags.tarball != "" {
		req.Output.Mode = core.OutputTarball
		req.Output.TarballPath = flags.tarball
	} else if flags.toOCILayout != "" {
		req.Output.Mode = core.OutputOCILayout
		req.Output.OCILayoutPath = flags.toOCILayout
	} else if activeProfile != "" && projCfg != nil && projCfg.Profiles[activeProfile].Output != "" {
		outMode, err := core.ParseOutputMode(projCfg.Profiles[activeProfile].Output)
		if err != nil {
			return nil, fmt.Errorf("profile %q invalid output: %w", activeProfile, err)
		}
		req.Output.Mode = outMode
	} else {
		req.Output.Mode = core.OutputPush
	}

	// Reconcile the --static shorthand with an explicit --strategy flag. A
	// static build compiles a purely static site (no Bun runtime, no bundled
	// executable) onto a minimal libc-free base, served by the embedded
	// pokkum-static Go file server.
	if flags.static && flags.strategyExplicit && strategy != "static" {
		return nil, fmt.Errorf("--static cannot be combined with --strategy=%s (layered, static, or nothing must be used)", flags.strategy)
	}
	if flags.static {
		strategy = "static"
	}

	// Unless the user pinned an explicit base (--base/--hardened), a static
	// build gets a fully static, libc-free image: the whole point of the
	// strategy is a server with no dynamic dependencies, and pokkum-static is
	// built CGO_ENABLED=0 precisely so it needs none.
	//
	// This is keyed on the resolved STRATEGY, not on the --static flag. It used
	// to be inside the `if flags.static` branch above, so `--strategy=static`
	// — the documented spelling, and the one the strategy flag exists for —
	// silently fell through to the distroless/cc default and shipped libssl,
	// libstdc++ and libgomp that nothing in the image can even load. Measured on
	// a real project: 44.3MB, of which roughly 34MB was base the server never
	// touches, for a feature whose entire pitch is not shipping a runtime.
	if strategy == "static" && basePreset == "" {
		// Its own preset, because the preset is the pokkum.lock key. Keying it
		// "distroless" made a project with a distroless entry resolve back to
		// cc-debian12; keying it "chainguard" (until 2026-12-05) let
		// `pokkum base update` re-pin the slot to glibc-dynamic, so the next
		// static build silently shipped glibc. Both verified by doing it.
		req.BaseImage.Preset = core.BaseImageChainguardStatic
	}

	// Compile options
	if strategy == "exe" {
		logger.Warn("packaging strategy 'exe' is deprecated and will be removed in a future release; migrate to '--strategy=layered' (default)")
	}

	sourcemapSetting := flags.sourcemap
	if !flags.sourcemapExplicit {
		if envVal := os.Getenv("POKKUM_SOURCEMAP"); envVal != "" {
			sourcemapSetting = envVal == "1" || strings.EqualFold(envVal, "true") || strings.EqualFold(envVal, "yes")
		} else if activeProfile != "" && projCfg != nil && projCfg.Profiles[activeProfile].Sourcemap != nil {
			sourcemapSetting = *projCfg.Profiles[activeProfile].Sourcemap
		}
	}

	noCacheSetting := flags.noCache
	if !noCacheSetting && projCfg != nil && projCfg.Cache.Enabled != nil && !*projCfg.Cache.Enabled {
		noCacheSetting = true
	}

	req.Compile = core.CompileOptions{
		Strategy:      core.BuildStrategy(strategy),
		Compression:   core.CompressionAlgorithm(flags.compression),
		Sourcemap:     sourcemapSetting,
		NoInject:      flags.noInject || !flags.inject,
		NoInstall:     flags.noInstall,
		NoPrune:       flags.noPrune,
		KeepVendor:    flags.keepVendor,
		NoPrecompress: flags.noPrecompress,
		NoStrip:       flags.noStrip,
		NoCache:       noCacheSetting,

		PrecompressZstd:    flags.precompressZstd || envTruthy("POKKUM_PRECOMPRESS_ZSTD"),
		NoPruneUnreachable: flags.noPruneUnreachable || envTruthy("POKKUM_NO_PRUNE_UNREACHABLE"),

		AssetOverlayGenerations: flags.assetOverlay,
		AssetOverlayFrom:        flags.assetOverlayFrom,
	}

	// Runtime options
	if len(flags.requireEnv) > 0 {
		var reqEnvs []string
		for _, re := range flags.requireEnv {
			for _, part := range strings.Split(re, ",") {
				if p := strings.TrimSpace(part); p != "" {
					reqEnvs = append(reqEnvs, p)
				}
			}
		}
		req.Runtime.RequireEnv = reqEnvs
	}

	// Telemetry options
	withSidecar := flags.withOtelSidecar
	if !withSidecar && projCfg != nil && projCfg.OTel.Sidecar != nil {
		withSidecar = *projCfg.OTel.Sidecar
	}
	telemetryEnabled := flags.telemetry && !flags.noTelemetry
	if !flags.telemetry && !flags.noTelemetry && projCfg != nil {
		if (projCfg.OTel.Tracing != nil && *projCfg.OTel.Tracing) || (projCfg.OTel.Metrics != nil && *projCfg.OTel.Metrics) || (projCfg.OTel.Sidecar != nil && *projCfg.OTel.Sidecar) {
			telemetryEnabled = true
		}
	}
	metricsOnly := flags.metricsOnly
	if !metricsOnly && projCfg != nil && projCfg.OTel.Tracing != nil && !*projCfg.OTel.Tracing && projCfg.OTel.Metrics != nil && *projCfg.OTel.Metrics {
		metricsOnly = true
	}

	req.Telemetry = core.TelemetryOptions{
		Enabled:         telemetryEnabled,
		TracesEndpoint:  flags.otelExport,
		MetricsEndpoint: flags.otelExport,
		SampleRate:      flags.traceSampleRate,
		MetricsOnly:     metricsOnly,
		Environment:     flags.telemetryEnv,
		WithSidecar:     withSidecar,
	}

	// Signing options. The key is resolved here, at the composition root,
	// and never logged: --signing-key wins over POKKUM_SIGNING_KEY; either
	// may hold a file path or the PEM text itself (matching
	// --cache-verify-key's convention). The public half is derived from the
	// private key so the pipeline's post-push self-verification always
	// checks against exactly the key that signed.
	req.Sign = flags.sign && !flags.noSign
	keyPEM, err := resolveSigningKey(flags.signingKey)
	if err != nil {
		return nil, err
	}
	if len(keyPEM) > 0 {
		pubPEM, err := deriveSigningPublicKey(keyPEM)
		if err != nil {
			return nil, fmt.Errorf("signing key: %w", err)
		}
		req.Signing.KeyPEM = keyPEM
		req.Signing.PublicKeyPEM = pubPEM
	}
	req.Signing.Require = flags.requireSigned

	// Bun runtime options
	stubLauncherSetting := flags.stubLauncher
	if !flags.stubLauncherExplicit {
		if envVal := os.Getenv("POKKUM_STUB_LAUNCHER"); envVal != "" {
			stubLauncherSetting = envVal == "1" || strings.EqualFold(envVal, "true") || strings.EqualFold(envVal, "yes")
		} else if activeProfile != "" && projCfg != nil && projCfg.Profiles[activeProfile].StubLauncher != nil {
			stubLauncherSetting = *projCfg.Profiles[activeProfile].StubLauncher
		} else if projCfg != nil && projCfg.StubLauncher != nil {
			stubLauncherSetting = *projCfg.StubLauncher
		}
	}

	req.BunRuntime = core.BunRuntimeOptions{
		Version:          flags.bunVersion,
		CustomBinaryPath: flags.bunBinary,
		Variant:          core.BunVariant(flags.bunVariant),
		StubLauncher:     stubLauncherSetting,
	}

	// Resolve SOURCE_DATE_EPOCH before label discovery: the "created" label
	// must report exactly the timestamp the rest of the build actually uses
	// (layer mtimes, image config, history entries), not a second,
	// independently-resolved value that could disagree with it.
	timestamp, err := cfg.ResolveBuildTimestamp()
	if err != nil {
		return nil, fmt.Errorf("source date epoch: %w", err)
	}
	req.SourceDateEpoch = timestamp

	// Parse image labels
	if req.Labels == nil {
		req.Labels = make(map[string]string)
	}

	// Apply image metadata & runtime configuration from .pokkum.yaml
	if projCfg != nil {
		for k, v := range projCfg.Image.Labels {
			req.Labels[k] = v
		}
		if len(projCfg.Image.Annotations) > 0 {
			req.Annotations = make(map[string]string)
			for k, v := range projCfg.Image.Annotations {
				req.Annotations[k] = v
			}
		}
		if len(projCfg.Image.Env) > 0 {
			req.Runtime.Env = make(map[string]string)
			for k, v := range projCfg.Image.Env {
				req.Runtime.Env[k] = v
			}
		}
		if len(projCfg.Image.RequireEnv) > 0 {
			req.Runtime.RequireEnv = append(req.Runtime.RequireEnv, projCfg.Image.RequireEnv...)
		}
		if len(projCfg.Image.Ports) > 0 {
			req.Runtime.ExposedPorts = append(req.Runtime.ExposedPorts, projCfg.Image.Ports...)
		}
		if projCfg.Image.Port != 0 {
			req.Runtime.Port = projCfg.Image.Port
		}
		if projCfg.Image.ProbePort != 0 {
			req.Runtime.ProbePort = projCfg.Image.ProbePort
		}
		if projCfg.Image.User != "" {
			req.Runtime.User = projCfg.Image.User
		}
		if projCfg.Image.WorkingDir != "" {
			req.Runtime.WorkingDir = projCfg.Image.WorkingDir
		}
		if projCfg.Image.ShutdownTimeout != "" {
			d, err := time.ParseDuration(projCfg.Image.ShutdownTimeout)
			if err != nil {
				return nil, fmt.Errorf("invalid shutdown_timeout %q: %w", projCfg.Image.ShutdownTimeout, err)
			}
			req.Runtime.ShutdownTimeout = d
		}
		if projCfg.Image.Origin != "" {
			req.Runtime.Origin = projCfg.Image.Origin
		}
		if projCfg.Image.ProtocolHeader != "" {
			req.Runtime.ProtocolHeader = projCfg.Image.ProtocolHeader
		}
		if projCfg.Image.HostHeader != "" {
			req.Runtime.HostHeader = projCfg.Image.HostHeader
		}
		if projCfg.Image.AddressHeader != "" {
			req.Runtime.AddressHeader = projCfg.Image.AddressHeader
		}
		if projCfg.Image.XFFDepth != 0 {
			req.Runtime.XFFDepth = projCfg.Image.XFFDepth
		}
		if projCfg.Image.BodySizeLimit != "" {
			req.Runtime.BodySizeLimit = projCfg.Image.BodySizeLimit
		}
	}

	// CLI flags win over .pokkum.yaml, matching --image-label below and the
	// general flag-beats-config precedence used throughout this command.
	if flags.origin != "" {
		req.Runtime.Origin = flags.origin
	}
	if flags.protocolHeader != "" {
		req.Runtime.ProtocolHeader = flags.protocolHeader
	}
	if flags.hostHeader != "" {
		req.Runtime.HostHeader = flags.hostHeader
	}
	if flags.addressHeader != "" {
		req.Runtime.AddressHeader = flags.addressHeader
	}
	if flags.xffDepth != 0 {
		req.Runtime.XFFDepth = flags.xffDepth
	}
	if flags.bodySizeLimit != "" {
		req.Runtime.BodySizeLimit = flags.bodySizeLimit
	}

	configReadyPath := ""
	if projCfg != nil {
		configReadyPath = projCfg.Image.ReadyPath
	}
	readyPath, err := resolveReadyPath(logger, projectDir, strategy, flags.readyPath, configReadyPath)
	if err != nil {
		return nil, err
	}
	req.Runtime.ReadyPath = readyPath

	if len(flags.imageLabels) > 0 {
		for _, lbl := range flags.imageLabels {
			k, v, ok := strings.Cut(lbl, "=")
			if !ok {
				return nil, fmt.Errorf("invalid --image-label %q: expected key=value", lbl)
			}
			req.Labels[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	req.Labels = discoverGitMetadata(ctx, projectDir, req.Labels, timestamp)

	if !flags.noVerifyBase && projCfg != nil && projCfg.Security.VerifyBase != nil && !*projCfg.Security.VerifyBase {
		req.BaseImage.NoVerifyBase = true
	} else {
		req.BaseImage.NoVerifyBase = flags.noVerifyBase
	}

	if flags.baseVerifyMode != "" {
		verifyMode, err := core.ParseBaseImageVerifyMode(flags.baseVerifyMode)
		if err != nil {
			return nil, fmt.Errorf("invalid base verify mode: %w", err)
		}
		req.BaseImage.VerifyMode = verifyMode
	}
	if flags.baseKeylessIdentity != "" {
		req.BaseImage.KeylessSAN = flags.baseKeylessIdentity
	}
	if flags.baseKeylessIssuer != "" {
		req.BaseImage.KeylessIssuer = flags.baseKeylessIssuer
	}
	// --sigstore-trusted-root names a file, but every Sigstore trust-root
	// consumer inside Pokkum takes raw JSON bytes
	// (ports.BaseImageRequest.TrustedRootJSON, core.CacheVerifyOptions'
	// TrustedRootJSON, and sigstore.Verifier's own trustedRootJSON). Reading it
	// exactly once here, in the composition root, keeps the adapters off the
	// filesystem and guarantees both consumers verify against the same bytes.
	//
	// Fail closed on an unreadable file: silently degrading to the embedded
	// snapshot would verify against a different trust root than the operator
	// explicitly asked for, which is precisely the substitution they passed the
	// flag to avoid (`pokkum verify` has always handled this flag that way).
	// core.ErrBaseSignatureInvalid is carried over from when the base-image
	// resolver performed this read itself, so `errors.Is` on that sentinel
	// still matches.
	var explicitTrustedRootJSON []byte
	if flags.sigstoreTrustedRoot != "" {
		data, rerr := os.ReadFile(flags.sigstoreTrustedRoot)
		if rerr != nil {
			return nil, fmt.Errorf("read --sigstore-trusted-root %s: %w: %w", flags.sigstoreTrustedRoot, rerr, core.ErrBaseSignatureInvalid)
		}
		explicitTrustedRootJSON = data
		req.BaseImage.TrustedRootJSON = data
	}

	req.AllowSecretPatterns = flags.allowSecretPatterns
	req.ShowSecretValues = flags.showSecretValues
	if projCfg != nil && len(projCfg.Security.AllowSecretPatterns) > 0 {
		req.AllowSecretPatterns = append(req.AllowSecretPatterns, projCfg.Security.AllowSecretPatterns...)
	}

	req.ExcludeRoutes = flags.excludeRoutes
	if projCfg != nil && len(projCfg.Build.ExcludeRoutes) > 0 {
		req.ExcludeRoutes = append(req.ExcludeRoutes, projCfg.Build.ExcludeRoutes...)
	}

	req.Hermetic = flags.hermetic
	req.HermeticMountIsolation = flags.hermeticMountIsolation
	req.RegistryConfigPath = flags.registryConfig
	req.PushConcurrency = flags.pushConcurrency

	// FailOnCVE: flag > env > profile/config
	failOnCVESetting := flags.failOnCVE
	if failOnCVESetting == "" {
		failOnCVESetting = os.Getenv("POKKUM_FAIL_ON_CVE")
	}
	if failOnCVESetting == "" && projCfg != nil {
		failOnCVESetting = projCfg.Security.FailOnCVE
	}
	if failOnCVESetting != "" {
		if failOnCVESetting == "1" || strings.EqualFold(failOnCVESetting, "true") || strings.EqualFold(failOnCVESetting, "yes") {
			req.FailOnCVE = core.SeverityCritical
		} else {
			sev, err := core.ParseSeverity(failOnCVESetting)
			if err != nil {
				return nil, fmt.Errorf("invalid fail-on-cve severity %q: %w", failOnCVESetting, err)
			}
			req.FailOnCVE = sev
		}
	}

	// Flag OR config, matching --allow-incomplete: the flag turns it on, and
	// the config key turns it on for a project that sets `strategy: static`
	// there and would otherwise have to pass the flag on every build.
	if !flags.allowServerCodeInStatic && projCfg != nil && projCfg.Build.AllowServerCodeInStatic != nil && *projCfg.Build.AllowServerCodeInStatic {
		req.AllowServerCodeInStatic = true
	} else {
		req.AllowServerCodeInStatic = flags.allowServerCodeInStatic
	}
	req.FailOnUnfixed = resolveFailOnUnfixed(flags.failOnUnfixed, projCfg)
	if !flags.allowIncomplete && projCfg != nil && projCfg.Security.AllowIncompleteScans != nil && *projCfg.Security.AllowIncompleteScans {
		req.AllowIncompleteScan = true
	} else {
		req.AllowIncompleteScan = flags.allowIncomplete
	}

	if projCfg != nil && len(projCfg.Security.VEXExemptions) > 0 {
		exemptions, err := core.ParseVEXExemptions(projCfg.Security.VEXExemptions, time.Now())
		if err != nil {
			return nil, fmt.Errorf(".pokkum.yaml security.vex_exemptions: %w", err)
		}
		req.VEXExemptions = exemptions
	}

	// Cache verification configuration
	if flags.noCacheVerify {
		req.CacheVerify.VerifyMode = core.CacheVerifyNone
		req.CacheVerify.VerifySignature = false
	} else {
		req.CacheVerify.VerifySignature = true
		verifyModeSetting := flags.cacheVerifyMode
		if verifyModeSetting == "" {
			verifyModeSetting = os.Getenv("POKKUM_CACHE_VERIFY_MODE")
		}
		if verifyModeSetting == "" && projCfg != nil {
			verifyModeSetting = projCfg.Cache.VerifyMode
		}
		if verifyModeSetting != "" {
			mode, err := core.ParseCacheVerifyMode(verifyModeSetting)
			if err != nil {
				return nil, fmt.Errorf("invalid cache verify mode: %w", err)
			}
			req.CacheVerify.VerifyMode = mode
		}
	}

	verifyKeySetting := flags.cacheVerifyKey
	if verifyKeySetting == "" {
		verifyKeySetting = os.Getenv("POKKUM_CACHE_PUBKEY")
	}
	if verifyKeySetting == "" && projCfg != nil {
		verifyKeySetting = projCfg.Cache.Pubkey
	}
	if verifyKeySetting != "" {
		// Resolved through the shared helper so --cache-verify-key,
		// POKKUM_CACHE_PUBKEY and .pokkum.yaml's cache.pubkey mean exactly
		// what the same values mean inside the adapters. This used to be a
		// local "try ReadFile, else treat the string as PEM", which turned a
		// mistyped path into nonsense key bytes and surfaced it as "signature
		// verification failed" rather than as a missing file.
		data, err := keymaterialutils.Resolve(verifyKeySetting, "--cache-verify-key/POKKUM_CACHE_PUBKEY")
		if err != nil {
			return nil, err
		}
		req.CacheVerify.PublicKeyPEM = data
	}

	keylessSANSetting := flags.cacheKeylessIdentity
	if keylessSANSetting == "" {
		keylessSANSetting = os.Getenv("POKKUM_CACHE_KEYLESS_IDENTITY")
	}
	if keylessSANSetting == "" && projCfg != nil {
		keylessSANSetting = projCfg.Cache.KeylessIdentity
	}
	if keylessSANSetting != "" {
		req.CacheVerify.KeylessIdentity.SAN = keylessSANSetting
	}

	keylessIssuerSetting := flags.cacheKeylessIssuer
	if keylessIssuerSetting == "" {
		keylessIssuerSetting = os.Getenv("POKKUM_CACHE_KEYLESS_ISSUER")
	}
	if keylessIssuerSetting == "" && projCfg != nil {
		keylessIssuerSetting = projCfg.Cache.KeylessIssuer
	}
	if keylessIssuerSetting != "" {
		req.CacheVerify.KeylessIdentity.Issuer = keylessIssuerSetting
	}

	req.CacheVerify.Strict = flags.cacheVerifyStrict
	if flags.sigstoreTrustedRoot != "" {
		// Same bytes the base-image resolver gets, read once above. This used
		// to re-read the file and swallow the error (`if err == nil`), silently
		// falling back to the embedded snapshot for cache verification while
		// the operator believed their explicit trust root was in force.
		req.CacheVerify.TrustedRootJSON = explicitTrustedRootJSON
	} else if flags.sigstoreTUFRefresh {
		// Only reached when --sigstore-trusted-root was not given, so the
		// explicit file always wins over the refresh flag. Offline is bound
		// to the same value as --hermetic (req.Hermetic, set just above from
		// flags.hermetic): a hermetic build must never reach the network for
		// this either, so FetchTrustedRootJSON refuses before constructing a
		// TUF client and ResolveTrustedRootJSON goes straight to the
		// embedded snapshot. A live TUF fetch failure never fails the
		// build; it only warns and falls back to the embedded snapshot.
		tufOpts := sigstoreTUFOptionsFactory()
		tufOpts.Offline = flags.hermetic
		data, origin, err := sigstore.ResolveTrustedRootJSON(ctx, logger, tufOpts, time.Now())
		if err != nil {
			// Only fails if the embedded snapshot itself cannot be assessed,
			// meaning this binary was built wrong -- fail closed rather than
			// build against material that could not be characterized.
			return nil, fmt.Errorf("resolve sigstore trust root for cache verification: %w", err)
		}
		req.CacheVerify.TrustedRootJSON = data
		logger.Info("resolved Sigstore trust root for cache-signature verification", "origin", string(origin))
	}

	return &req, nil
}

// splitCommaSeparated splits a comma-separated environment variable value
// into trimmed, non-empty tokens, mirroring pflag's StringSlice
// comma-splitting behavior for repeatable CLI flags (e.g. --tag, --platform)
// so POKKUM_DOCKER_TAGS="v1.2.3, latest" behaves the same as
// --tag v1.2.3 --tag latest.
func splitCommaSeparated(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// resolveSigningKey resolves the private signing key: --signing-key wins,
// then POKKUM_SIGNING_KEY. The value may be a filesystem path or the PEM
// text itself. Returns nil (no error) when no key is configured — that is a
// legal state the pipeline warns about, not a CLI error. Error messages
// never echo the value, since it may be key material.
func resolveSigningKey(flagValue string) ([]byte, error) {
	v := strings.TrimSpace(flagValue)
	if v == "" {
		v = strings.TrimSpace(os.Getenv("POKKUM_SIGNING_KEY"))
	}
	if v == "" {
		return nil, nil
	}
	if strings.Contains(v, "-----BEGIN") {
		return []byte(v), nil
	}
	data, err := os.ReadFile(v)
	if err != nil {
		return nil, fmt.Errorf("signing key (--signing-key/POKKUM_SIGNING_KEY) is neither PEM text nor a readable file: %w", err)
	}
	return data, nil
}

// deriveSigningPublicKey derives the PEM-encoded public half of a private
// signing key. Only the key types the cosign/dsse signers can actually sign
// with are accepted (ECDSA and Ed25519) — rejecting anything else here means
// an unusable key fails at flag time, not after a two-minute build.
func deriveSigningPublicKey(privPEM []byte) ([]byte, error) {
	block, _ := pem.Decode(privPEM)
	if block == nil {
		return nil, errors.New("no PEM block found in signing key")
	}

	var priv any
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		priv = k
	} else if k, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		priv = k
	} else {
		return nil, errors.New("unsupported signing key format (PKCS#8 or SEC1; ECDSA P-256 or Ed25519)")
	}

	var pub crypto.PublicKey
	switch k := priv.(type) {
	case *ecdsa.PrivateKey:
		pub = k.Public()
	case ed25519.PrivateKey:
		pub = k.Public()
	default:
		return nil, fmt.Errorf("unsupported signing key type %T (ECDSA P-256 or Ed25519 required)", priv)
	}

	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("marshal signing public key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// buildRequestForPath constructs a push-mode BuildRequest for a SvelteKit
// project referenced by a pokkum:// manifest entry. Unlike runBuild, it has
// no CLI flags to layer on top — resolve and apply expose no per-project
// build flags, only --security-context — so every optional field is left at
// its documented Normalize default: multi-platform, distroless base,
// SPDX-JSON SBOM. The only inputs that vary per reference are the project
// directory (resolved from the pokkum:// path against the manifest's base
// directory) and the destination repository (derived from
// POKKUM_DOCKER_REPO; see deriveRepo in k8s.go).
func buildRequestForPath(projectDir, repo string, logger *slog.Logger) (core.BuildRequest, error) {
	cfg, err := config.New(projectDir, logger)
	if err != nil {
		return core.BuildRequest{}, fmt.Errorf("config loader for %s: %w", projectDir, err)
	}

	req := core.BuildRequest{
		ProjectDir: projectDir,
		Repo:       repo,
	}

	timestamp, err := cfg.ResolveBuildTimestamp()
	if err != nil {
		return core.BuildRequest{}, fmt.Errorf("source date epoch for %s: %w", projectDir, err)
	}
	req.SourceDateEpoch = timestamp

	// No .pokkum.yaml is read on this path, so only auto-detection applies.
	readyPath, err := resolveReadyPath(logger, projectDir, string(core.DefaultBuildStrategy), "", "")
	if err != nil {
		return core.BuildRequest{}, fmt.Errorf("%s: %w", projectDir, err)
	}
	req.Runtime.ReadyPath = readyPath

	req.Normalize()
	if err := req.Validate(); err != nil {
		return core.BuildRequest{}, fmt.Errorf("validation failed for %s: %w", projectDir, err)
	}
	return req, nil
}

// resolveReadyPath decides the application readiness path baked into the
// image as POKKUM_READY_PATH: an explicit --ready-path wins over the config's
// image.ready_path, and with neither the project's api/ready route is used if
// it has one. "off" (either source) disables auto-detection. An empty result
// leaves readiness at a TCP connect to the app port, and leaves the image
// byte-identical to one built before readiness paths existed.
//
// Static images are served by pokkum-static, which has no application to ask,
// so a path is never baked into them.
func resolveReadyPath(logger *slog.Logger, projectDir, strategy, flagValue, configValue string) (string, error) {
	explicit, source := strings.TrimSpace(flagValue), "--ready-path"
	if explicit == "" {
		explicit, source = strings.TrimSpace(configValue), "image.ready_path"
	}
	if explicit == ports.ReadyPathOff {
		return "", nil
	}
	if explicit != "" {
		if !ports.ValidReadyPath(explicit) {
			return "", fmt.Errorf("invalid %s %q: want an absolute path such as /api/ready, or %q: %w", source, explicit, ports.ReadyPathOff, core.ErrInvalidRequest)
		}
		if strategy == string(core.StrategyStatic) {
			logger.Warn("ignoring "+source+": a static image is served by pokkum-static, which has no application to ask", "ready_path", explicit)
			return "", nil
		}
		return explicit, nil
	}

	if strategy == string(core.StrategyStatic) {
		return "", nil
	}
	route, err := sveltekitutils.DetectReadyRoute(projectDir)
	if err != nil {
		// Detection is a convenience; failing to look must not fail the build,
		// and must not silently change readiness either: it stays TCP.
		logger.Warn("could not look for an api/ready route; readiness stays a TCP connect to the app port", "error", err)
		return "", nil
	}
	switch {
	case !route.Found:
		return "", nil
	case route.URLPath == "":
		logger.Warn("found "+route.File+" but not using it for readiness: "+route.Reason+"; set image.ready_path (or --ready-path) to the full path", "file", route.File)
		return "", nil
	default:
		logger.Info("readiness: /readyz will follow the app's own endpoint", "path", route.URLPath, "file", route.File)
		return route.URLPath, nil
	}
}

// envTruthy reports whether the environment variable is set to 1, true or yes.
func envTruthy(name string) bool {
	v := strings.TrimSpace(os.Getenv(name))
	return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
}
