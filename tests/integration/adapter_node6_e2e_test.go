package integration

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/baseimage"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/bunexec"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/bunruntime"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/cosign"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/nativeinspect"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/packager"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/registry"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/sigstore"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/supervisor"
	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// adapterNode6Fixture is a SvelteKit 3.1 project on the released
// @sveltejs/adapter-node 6.0.7. Pokkum v1.4.0–v1.5.0 failed every such build
// at the handler patch ("no recognizable prerendered or client path
// pattern"): 6.0.x forwards build/handler.js through two re-export barrels
// (`export *`, then `export { t as handler } from`) and writes the client and
// prerendered paths as template literals. See the fixture's README.
const adapterNode6Fixture = "sveltekit-kit3-adapter-node6"

// adapterNode6ImplPath is where adapter-node 6.x's handler implementation
// lands in a layered image (build/ is packaged as /app/server).
const adapterNode6ImplPath = "app/server/server/adapter-node-handler.js"

func adapterNode6FixtureDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", adapterNode6Fixture))
	if err != nil {
		t.Fatalf("Abs fixture path: %v", err)
	}
	return dir
}

// TestRealBuild_StrategyLayered_AdapterNode6 runs the real bunexec.Compiler
// over the adapter-node 6.0.7 fixture and checks the packaged layers: the
// implementation module consults both variables, the barrels are untouched,
// and the client and prerendered trees are in their own layers where the
// variables point.
func TestRealBuild_StrategyLayered_AdapterNode6(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real bun adapter-node 6 build in short mode")
	}
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip("bun not found on PATH")
	}
	fixtureDir := adapterNode6FixtureDir(t)
	if _, err := os.Stat(filepath.Join(fixtureDir, "node_modules")); err != nil {
		t.Skipf("fixture dependencies not installed (run `bun install` in %s): %v", fixtureDir, err)
	}
	projectDir := copyFixtureProject(t, fixtureDir)

	tarballPath := filepath.Join(t.TempDir(), "image.tar")
	deps := core.Deps{
		Compiler:        bunexec.NewCompiler(testLogger()),
		BaseImages:      &mockBaseResolver{t: t},
		Supervisor:      &mockSupervisorProvider{},
		Packager:        packager.NewPackager(testLogger()),
		BunRuntime:      bunruntime.NewResolver("", nil),
		Tarballs:        registry.NewAdapter(testLogger()),
		NativeInspector: nativeinspect.NewClosuredAdapter(),
		Logger:          testLogger(),
		Version:         "0.1.0-adapter-node6-test",
	}
	req := core.BuildRequest{
		ProjectDir:      projectDir,
		Platforms:       []ports.Platform{ports.LinuxAMD64},
		Compile:         core.CompileOptions{Strategy: core.StrategyLayered},
		Output:          core.OutputOptions{Mode: core.OutputTarball, TarballPath: tarballPath},
		SBOM:            core.SBOMOptions{Format: ports.SBOMFormatNone},
		SourceDateEpoch: testEpoch,
	}
	if _, err := core.Build(context.Background(), deps, req, core.BuildOptions{}); err != nil {
		if strings.Contains(err.Error(), "bunruntime:") && strings.Contains(err.Error(), "checksum mismatch") {
			t.Skipf("bun runtime checksum pin appears stale, unrelated to this test: %v", err)
		}
		t.Fatalf("core.Build failed for SvelteKit 3.1 + adapter-node 6.0.7 with --strategy=layered: %v", err)
	}

	img, err := tarball.ImageFromPath(tarballPath, nil)
	if err != nil {
		t.Fatalf("tarball.ImageFromPath: %v", err)
	}
	layers, err := img.Layers()
	if err != nil {
		t.Fatalf("Layers: %v", err)
	}
	files := map[string]string{}
	for _, layer := range layers {
		for name, content := range tarEntries(t, layer) {
			files[name] = content
		}
	}

	impl, ok := files[adapterNode6ImplPath]
	if !ok {
		t.Fatalf("%s not in the image; the adapter-node 6 layout changed", adapterNode6ImplPath)
	}
	for _, want := range []string{
		"${(process.env.POKKUM_CLIENT_DIR || `${dir}/client`)}${base}",
		"${(process.env.POKKUM_PRERENDERED_DIR || `${dir}/prerendered`)}${base}",
	} {
		if !strings.Contains(impl, want) {
			t.Errorf("packaged handler implementation does not contain %q", want)
		}
	}
	// Every remaining ${dir}/... must be the default inside a wrap.
	rest := strings.NewReplacer("`${dir}/client`", "", "`${dir}/prerendered`", "").Replace(impl)
	if strings.Contains(rest, "${dir}/client") || strings.Contains(rest, "${dir}/prerendered") {
		t.Error("packaged handler implementation still resolves a tree from ${dir} unpatched")
	}
	if got := strings.TrimSpace(files["app/server/handler.js"]); got != `export * from './server/handler.js';` {
		t.Errorf("app/server/handler.js should be the untouched export-star barrel, got %q", got)
	}

	// The variables must point at trees that exist in the image.
	for _, want := range []string{"app/prerendered/about.html", "app/client/favicon.svg"} {
		if _, ok := files[want]; !ok {
			t.Errorf("%s not in the image", want)
		}
	}
	for name := range files {
		if strings.HasPrefix(name, "app/server/client/") || strings.HasPrefix(name, "app/server/prerendered/") {
			t.Errorf("%s: client/prerendered content duplicated into the server layer", name)
			break
		}
	}
}

// TestRuntimeSmoke_LayeredStrategy_AdapterNode6_ServesAssets boots the
// adapter-node 6.0.7 fixture's image and requests what the handler patch
// redirects: a prerendered page and client assets. A build that patched the
// wrong thing boots, passes both probes and answers / with 200, so the probes
// and / alone prove nothing here (see client_patch_test.go).
//
// Gated exactly like TestRuntimeSmoke_LayeredStrategy_BootsAndServes (bun,
// fixture deps, a container runtime, network to gcr.io), through
// smokeGateSkipf so CI's POKKUM_REQUIRE_RUNTIME_SMOKE=1 turns a skip into a
// failure.
func TestRuntimeSmoke_LayeredStrategy_AdapterNode6_ServesAssets(t *testing.T) {
	if testing.Short() {
		smokeGateSkipf(t, "skipping real bun+docker runtime smoke test in short mode")
	}
	if _, err := exec.LookPath("bun"); err != nil {
		smokeGateSkipf(t, "bun not found on PATH: %v", err)
	}
	fixtureDir := adapterNode6FixtureDir(t)
	if _, err := os.Stat(filepath.Join(fixtureDir, "node_modules")); err != nil {
		smokeGateSkipf(t, "fixture dependencies not installed (run `bun install` in %s): %v", fixtureDir, err)
	}
	runtimeBin, ok := requireContainerRuntime(t)
	if !ok {
		return
	}
	requireNetworkPathTo(t, "gcr.io:443")

	projectDir := copyFixtureProject(t, fixtureDir)
	tarballPath := filepath.Join(t.TempDir(), "runtime-smoke-an6.tar")
	repo := "pokkum.local/runtime-smoke-an6"
	tag := uniqueName("smoke")
	imageRef := repo + ":" + tag

	logger := testLogger()
	deps := core.Deps{
		Compiler: bunexec.NewCompiler(logger),
		BaseImages: baseimage.NewResolver(logger,
			baseimage.WithCosignSigner(cosign.NewSigner(logger)),
			baseimage.WithKeylessVerifier(sigstore.NewVerifier(logger))),
		Supervisor:      supervisor.New(logger),
		Packager:        packager.NewPackager(logger),
		BunRuntime:      bunruntime.NewResolver("", nil),
		Tarballs:        registry.NewAdapter(logger),
		NativeInspector: nativeinspect.NewClosuredAdapter(),
		Logger:          logger,
		Version:         "0.1.0-runtime-smoke-an6",
	}
	req := core.BuildRequest{
		ProjectDir:      projectDir,
		Repo:            repo,
		Tags:            []string{tag},
		Platforms:       []ports.Platform{ports.LocalPlatform()},
		Compile:         core.CompileOptions{Strategy: core.StrategyLayered},
		Output:          core.OutputOptions{Mode: core.OutputTarball, TarballPath: tarballPath},
		SBOM:            core.SBOMOptions{Format: ports.SBOMFormatNone},
		BaseImage:       core.BaseImageOptions{NoVerifyBase: true},
		SourceDateEpoch: testEpoch,
	}
	if _, err := core.Build(context.Background(), deps, req, core.BuildOptions{}); err != nil {
		if strings.Contains(err.Error(), "bunruntime:") && strings.Contains(err.Error(), "checksum mismatch") {
			smokeGateSkipf(t, "bun runtime checksum pin appears stale, unrelated to this test: %v", err)
		}
		if isNetworkError(err) {
			smokeGateSkipf(t, "base image resolution could not reach the network: %v", err)
		}
		t.Fatalf("core.Build failed for SvelteKit 3.1 + adapter-node 6.0.7: %v", err)
	}

	loadImageIntoRuntime(t, runtimeBin, tarballPath, imageRef)
	// Asserts both probes and an SSR'd / carrying the fixture's homepage text.
	name := runContainerAndAssertServes(t, runtimeBin, imageRef)
	appPort := hostPortFor(t, runtimeBin, name, ports.DefaultPort)
	base := fmt.Sprintf("http://127.0.0.1:%d", appPort)
	const grace = 10 * time.Second

	if ok, body := pollHTTP200Body(base+"/about", grace); !ok {
		t.Errorf("prerendered /about did not answer 200: the handler does not read POKKUM_PRERENDERED_DIR")
	} else if !strings.Contains(body, "This page is prerendered at build time.") {
		t.Errorf("/about answered 200 without the prerendered page's text: %.200q", body)
	}
	if ok, body := pollHTTP200Body(base+"/favicon.svg", grace); !ok || !strings.Contains(body, "<svg") {
		t.Errorf("/favicon.svg (a client asset) was not served with its content: the handler does not read POKKUM_CLIENT_DIR (200=%v, body %.100q)", ok, body)
	}
	chunk, found := findImmutableChunk(projectDir)
	if !found {
		t.Fatalf("no immutable client chunk in %s's build output; cannot check hashed assets", projectDir)
	}
	want, err := os.ReadFile(filepath.Join(projectDir, ".svelte-kit", "output", "client", filepath.FromSlash(chunk)))
	if err != nil {
		t.Fatalf("read built chunk: %v", err)
	}
	resp, err := getWithHeader(base+"/"+chunk, "Accept-Encoding", "identity")
	if err != nil {
		t.Fatalf("GET /%s: %v", chunk, err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("GET /%s: read body: %v", chunk, err)
	}
	// Status alone is not enough: with the client tree unredirected,
	// adapter-node 6 answers its precomputed file map entries with 200 and an
	// empty body (observed while verifying this test against a broken patch).
	if resp.StatusCode != 200 || !bytes.Equal(body, want) {
		t.Errorf("GET /%s: status %d, %d bytes; want 200 and the %d built bytes", chunk, resp.StatusCode, len(body), len(want))
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("GET /%s: Cache-Control %q; hashed assets lost their immutable caching", chunk, cc)
	}
}
