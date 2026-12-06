package core

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

type fakeSharedLibs struct {
	findings []string
	foreign  []string
	err      error
	calls    [][]string
}

func (f *fakeSharedLibs) ForeignNativeBinaries(_ context.Context, _ []string) ([]string, error) {
	return f.foreign, nil
}

func (f *fakeSharedLibs) UnsatisfiedLibraries(_ context.Context, roots []string, provided map[string]bool) ([]string, error) {
	f.calls = append(f.calls, roots)
	if provided["libstdc++.so.6"] || provided["libssl.so.3"] {
		return nil, errors.New("checked against the wrong library set")
	}
	return f.findings, f.err
}

func leanTestRequest(t *testing.T) BuildRequest {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"app"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	r := BuildRequest{ProjectDir: dir}
	r.Compile.Strategy = StrategyLayered
	r.AppRuntime = ports.RuntimeBun
	r.BunRuntime.Version = DefaultBunVersion
	r.BaseImage.Preset = BaseImageDistroless
	r.BaseImage.Ref = ports.DistrolessBaseRef
	r.BaseImage.PresetDefaulted = true
	return r
}

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestSelectLeanBase(t *testing.T) {
	ctx := context.Background()

	t.Run("implicit default with a glibc-only node_modules goes lean", func(t *testing.T) {
		req := leanTestRequest(t)
		selectLeanBase(ctx, Deps{SharedLibs: &fakeSharedLibs{}}, &req, quietLog)
		if req.BaseImage.Preset != BaseImageDistrolessNoSSL || req.BaseImage.Ref != ports.DistrolessNoSSLBaseRef || !req.BaseImage.LeanSelected {
			t.Fatalf("base = %+v, want distroless-nossl selected", req.BaseImage)
		}
	})

	for name, mutate := range map[string]func(*BuildRequest, *Deps){
		"explicit base: distroless is the opt-out": func(r *BuildRequest, _ *Deps) { r.BaseImage.PresetDefaulted = false },
		"a dependency needs libstdc++": func(_ *BuildRequest, d *Deps) {
			d.SharedLibs = &fakeSharedLibs{findings: []string{"x.node needs libstdc++.so.6"}}
		},
		"the check itself failed":                      func(_ *BuildRequest, d *Deps) { d.SharedLibs = &fakeSharedLibs{err: errors.New("boom")} },
		"no checker wired":                             func(_ *BuildRequest, d *Deps) { d.SharedLibs = nil },
		"no node_modules to prove it with":             func(r *BuildRequest, _ *Deps) { _ = os.Remove(filepath.Join(r.ProjectDir, "node_modules")) },
		"a non-default Bun version":                    func(r *BuildRequest, _ *Deps) { r.BunRuntime.Version = "1.1.0" },
		"a custom Bun binary":                          func(r *BuildRequest, _ *Deps) { r.BunRuntime.CustomBinaryPath = "/opt/bun" },
		"the node runtime":                             func(r *BuildRequest, _ *Deps) { r.AppRuntime = ports.RuntimeNode },
		"the exe strategy":                             func(r *BuildRequest, _ *Deps) { r.Compile.Strategy = StrategyExe },
		"an offline build (lock pins distroless only)": func(r *BuildRequest, _ *Deps) { r.BaseImage.Offline = true },
		"no package.json to find the production set":   func(r *BuildRequest, _ *Deps) { _ = os.Remove(filepath.Join(r.ProjectDir, "package.json")) },
		"a hermetic build":                             func(r *BuildRequest, _ *Deps) { r.Hermetic = true },
		"a macOS host's prebuilds hide the Linux needs": func(_ *BuildRequest, d *Deps) {
			d.SharedLibs = &fakeSharedLibs{foreign: []string{"node_modules/@img/sharp-darwin-arm64/lib/sharp.node"}}
		},
	} {
		t.Run(name+" keeps cc", func(t *testing.T) {
			req := leanTestRequest(t)
			deps := Deps{SharedLibs: &fakeSharedLibs{}}
			mutate(&req, &deps)
			selectLeanBase(ctx, deps, &req, quietLog)
			if req.BaseImage.Preset == BaseImageDistrolessNoSSL || req.BaseImage.LeanSelected {
				t.Fatalf("lean base selected although %s", name)
			}
		})
	}
}

func TestVerifyLeanBase(t *testing.T) {
	ctx := context.Background()
	req := leanTestRequest(t)
	req.BaseImage.LeanSelected = true
	shipped := filepath.Join(req.ProjectDir, "node_modules")

	if err := verifyLeanBase(ctx, Deps{SharedLibs: &fakeSharedLibs{}}, req, []string{shipped}); err != nil {
		t.Fatalf("clean shipped tree: %v", err)
	}
	err := verifyLeanBase(ctx, Deps{SharedLibs: &fakeSharedLibs{findings: []string{"vendor/sharp.node needs libstdc++.so.6"}}}, req, []string{shipped})
	if !errors.Is(err, ErrBaseImageIncompatible) || !strings.Contains(err.Error(), "base: distroless") || !strings.Contains(err.Error(), "sharp.node") {
		t.Fatalf("err = %v; want ErrBaseImageIncompatible naming the file and the opt-out", err)
	}
	if err := verifyLeanBase(ctx, Deps{}, req, nil); !errors.Is(err, ErrBaseImageIncompatible) {
		t.Fatalf("lean base without a checker must fail closed, got %v", err)
	}
	req.BaseImage.LeanSelected = false
	req.BaseImage.Preset = BaseImageDistroless
	if err := verifyLeanBase(ctx, Deps{SharedLibs: &fakeSharedLibs{findings: []string{"x"}}}, req, nil); err != nil {
		t.Fatalf("not lean: nothing to verify, got %v", err)
	}
	// Chosen explicitly, nossl is checked the same way: its libraries do not
	// depend on who picked it.
	req.BaseImage.Preset = BaseImageDistrolessNoSSL
	if err := verifyLeanBase(ctx, Deps{SharedLibs: &fakeSharedLibs{findings: []string{"vendor/sharp.node needs libstdc++.so.6"}}}, req, []string{shipped}); !errors.Is(err, ErrBaseImageIncompatible) {
		t.Fatalf("explicit distroless-nossl with a libstdc++ addon: err = %v, want ErrBaseImageIncompatible", err)
	}
}

func TestNormalize_PresetDefaultedOnlyWhenImplicit(t *testing.T) {
	implicit := BuildRequest{}
	implicit.Normalize()
	if !implicit.BaseImage.PresetDefaulted || implicit.BaseImage.Preset != BaseImageDistroless {
		t.Errorf("implicit base: %+v, want distroless with PresetDefaulted", implicit.BaseImage)
	}
	explicit := BuildRequest{}
	explicit.BaseImage.Preset = BaseImageDistroless
	explicit.Normalize()
	if explicit.BaseImage.PresetDefaulted {
		t.Errorf("explicit `--base distroless` marked as defaulted: the opt-out would be ignored")
	}
}

// TestProductionPackageDirs pins what the lean-base prediction inspects: the
// production closure only (a Mac's dev-only @rollup/rollup-darwin-arm64 must
// not block the lean base), resolved the way Node resolves, with a missing
// optional dependency skipped and a missing regular one refused.
func TestProductionPackageDirs(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel, "package.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".", `{"dependencies":{"sharp":"1"},"devDependencies":{"vite":"1"}}`)
	write("node_modules/sharp", `{"dependencies":{"color":"1"},"optionalDependencies":{"@img/sharp-darwin-arm64":"1","@img/sharp-linux-x64":"1"}}`)
	write("node_modules/sharp/node_modules/color", `{}`)
	write("node_modules/@img/sharp-darwin-arm64", `{}`)
	write("node_modules/vite", `{"dependencies":{"rollup":"1"}}`)
	write("node_modules/rollup", `{"optionalDependencies":{"@rollup/rollup-darwin-arm64":"1"}}`)
	write("node_modules/@rollup/rollup-darwin-arm64", `{}`)

	got, err := productionPackageDirs(dir)
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for _, p := range got {
		r, _ := filepath.Rel(dir, p)
		rels = append(rels, filepath.ToSlash(r))
	}
	want := "node_modules/@img/sharp-darwin-arm64\nnode_modules/sharp\nnode_modules/sharp/node_modules/color"
	if strings.Join(rels, "\n") != want {
		t.Fatalf("production dirs:\n%s\nwant:\n%s", strings.Join(rels, "\n"), want)
	}

	write(".", `{"dependencies":{"sharp":"1","missing":"1"}}`)
	if _, err := productionPackageDirs(dir); err == nil {
		t.Fatal("a missing regular dependency must be refused: the host tree proves nothing")
	}
}

// TestVerifyLeanBase_Chainguard: --base chainguard (glibc-dynamic) gets the
// same post-build check against its own library set: libstdc++ passes, libssl
// fails the build naming the opt-out.
func TestVerifyLeanBase_Chainguard(t *testing.T) {
	ctx := context.Background()
	req := leanTestRequest(t)
	req.BaseImage.Preset = BaseImageChainguard
	req.BaseImage.Ref = ports.ChainguardBaseRef
	req.BaseImage.PresetDefaulted = false
	if !needsLeanVerification(req) {
		t.Fatal("chainguard base is not verified")
	}
	provided, _ := baseSharedLibs(req)
	if !provided["libstdc++.so.6"] || !provided["libgcc_s.so.1"] || provided["libssl.so.3"] {
		t.Fatalf("chainguard library set wrong: %v", provided)
	}
	checker := &recordingLibs{findings: []string{"vendor/x.node needs libssl.so.3"}}
	err := verifyLeanBase(ctx, Deps{SharedLibs: checker}, req, []string{req.ProjectDir})
	if !errors.Is(err, ErrBaseImageIncompatible) || !strings.Contains(err.Error(), "glibc-dynamic") || !strings.Contains(err.Error(), "base: distroless") {
		t.Fatalf("err = %v, want ErrBaseImageIncompatible naming the chainguard base and the opt-out", err)
	}
	if !checker.sawLibstdcxx {
		t.Error("checked against a set without libstdc++: chainguard provides it")
	}
	req.Compile.Strategy = StrategyStatic
	if needsLeanVerification(req) {
		t.Error("static strategy has no ELF to check against glibc-dynamic")
	}
}

type recordingLibs struct {
	findings     []string
	sawLibstdcxx bool
}

func (r *recordingLibs) ForeignNativeBinaries(context.Context, []string) ([]string, error) {
	return nil, nil
}

func (r *recordingLibs) UnsatisfiedLibraries(_ context.Context, _ []string, provided map[string]bool) ([]string, error) {
	r.sawLibstdcxx = provided["libstdc++.so.6"]
	return r.findings, nil
}
