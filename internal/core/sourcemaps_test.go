package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

func TestServerSourceMapsArchive(t *testing.T) {
	dir := t.TempDir()
	for rel, body := range map[string]string{
		"index.js.map":                `{"a":1}`,
		"server/chunks/x.js.map":      `{"b":2}`,
		"server/chunks/x.js":          `x`,
		"client/_app/immutable/y.map": `client maps ship in their own layer`,
		"vendor/v.js.map":             `vendor`,
	} {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a, n, err := serverSourceMapsArchive(dir)
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v, want the 2 server maps", n, err)
	}
	b, _, _ := serverSourceMapsArchive(dir)
	if !bytes.Equal(a, b) {
		t.Fatal("archive is not reproducible")
	}
	gz, err := gzip.NewReader(bytes.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	if len(names) != 2 || names[0] != "server/index.js.map" || names[1] != "server/server/chunks/x.js.map" {
		t.Fatalf("entries %v", names)
	}
}

type referrerRecorder struct {
	ports.Registry // only AttachReferrer is called
	got            *ports.AttachReferrerRequest
}

func (r *referrerRecorder) AttachReferrer(_ context.Context, req ports.AttachReferrerRequest) (ports.PublishResult, error) {
	r.got = &req
	return ports.PublishResult{Ref: "r@sha256:00"}, nil
}

func TestKeepServerSourceMaps_AttachesOnPushOnly(t *testing.T) {
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "index.js.map"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	subject := v1.Hash{Algorithm: "sha256", Hex: "ab"}
	for _, mode := range []OutputMode{OutputPush, OutputLocal} {
		req := BuildRequest{ProjectDir: t.TempDir(), Repo: "example.test/app"}
		req.Compile.Strategy = StrategyLayered
		req.Output.Mode = mode
		rec := &referrerRecorder{}
		keepServerSourceMaps(context.Background(), Deps{Registry: rec}, req, out, ports.PublishResult{Digest: subject}, quietLog)
		if _, err := os.Stat(filepath.Join(req.ProjectDir, SourceMapsArchiveName)); err != nil {
			t.Errorf("%s: local archive not written: %v", mode, err)
		}
		if attached := rec.got != nil; attached != (mode == OutputPush) {
			t.Errorf("%s: attached=%v", mode, attached)
		}
		if rec.got != nil && (rec.got.Subject != subject || rec.got.ArtifactType != SourceMapsArtifactType) {
			t.Errorf("attached %+v", rec.got)
		}
	}
	req := BuildRequest{ProjectDir: t.TempDir()}
	req.Compile.Strategy = StrategyLayered
	req.Compile.Sourcemap = true
	keepServerSourceMaps(context.Background(), Deps{}, req, out, ports.PublishResult{}, quietLog)
	if _, err := os.Stat(filepath.Join(req.ProjectDir, SourceMapsArchiveName)); err == nil {
		t.Error("--sourcemap ships the maps in the image; nothing to archive")
	}
}
