package core_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// scriptedSharedLibs answers UnsatisfiedLibraries from a per-call script, so a
// test can let the pre-resolution prediction pass and the post-Prepare check
// fail — the case verifyLeanBase exists for.
type scriptedSharedLibs struct {
	answers [][]string
	calls   [][]string
}

func (s *scriptedSharedLibs) UnsatisfiedLibraries(_ context.Context, roots []string, _ map[string]bool) ([]string, error) {
	s.calls = append(s.calls, roots)
	if i := len(s.calls) - 1; i < len(s.answers) {
		return s.answers[i], nil
	}
	return nil, nil
}

func (s *scriptedSharedLibs) ForeignNativeBinaries(context.Context, []string) ([]string, error) {
	return nil, nil
}

// TestBuild_LeanBaseVerifiedAfterPrepare guards the WIRING, which the unit
// tests of selectLeanBase/verifyLeanBase cannot: that core.Build runs the
// post-Prepare check over the output tree and the embedded Bun binary, and
// stops the build when it finds a library the nossl base lacks — both when
// Pokkum picked the base and when the user did.
func TestBuild_LeanBaseVerifiedAfterPrepare(t *testing.T) {
	for _, tc := range []struct {
		name     string
		preset   core.BaseImagePreset
		answers  [][]string // prediction (implicit only), then post-Prepare
		wantCall int
	}{
		{"implicit default, prediction clean, shipped tree is not", "", [][]string{nil, {"server/sharp.node needs libstdc++.so.6"}}, 2},
		{"explicit distroless-nossl", core.BaseImageDistrolessNoSSL, [][]string{{"server/sharp.node needs libstdc++.so.6"}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projectDir := t.TempDir()
			outputDir := t.TempDir()
			if err := os.Mkdir(filepath.Join(projectDir, "node_modules"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(projectDir, "package.json"), []byte(`{"name":"app"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			bunPath := filepath.Join(t.TempDir(), "bun")
			if err := os.WriteFile(bunPath, []byte("not really bun"), 0o755); err != nil {
				t.Fatal(err)
			}
			libs := &scriptedSharedLibs{answers: tc.answers}
			deps := newFullDeps(io.Discard)
			deps.SharedLibs = libs
			deps.BunRuntime = &mockBunRuntimeResolver{
				resolveFn: func(_ context.Context, r ports.BunResolverRequest) (ports.BunResolverResult, error) {
					return ports.BunResolverResult{BinaryPath: bunPath, Version: r.Version, Variant: ports.BunVariantStandard, Platform: r.Platform, SHA256: "x", Size: 1}, nil
				},
			}
			deps.Compiler = &mockCompiler{
				prepareFn: func(context.Context, ports.PrepareRequest) (ports.PrepareResult, error) {
					return ports.PrepareResult{EntrypointPath: filepath.Join(outputDir, "index.js"), OutputDir: outputDir}, nil
				},
			}
			req := postBuildScanTestRequest(t, projectDir)
			req.BaseImage.Preset = tc.preset

			_, err := core.Build(context.Background(), deps, req, core.BuildOptions{})
			if !errors.Is(err, core.ErrBaseImageIncompatible) {
				t.Fatalf("Build err = %v, want ErrBaseImageIncompatible from the post-Prepare check", err)
			}
			if len(libs.calls) != tc.wantCall {
				t.Fatalf("shared-library checker called %d times, want %d: %v", len(libs.calls), tc.wantCall, libs.calls)
			}
			last := libs.calls[len(libs.calls)-1]
			for _, want := range []string{outputDir, bunPath} {
				if !slices.Contains(last, want) {
					t.Errorf("post-Prepare check roots %v miss %s: that part of the image ships unchecked", last, want)
				}
			}
		})
	}
}
