package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// SourceMapsArtifactType is the OCI artifactType (and layer media type) of the
// server source maps Pokkum keeps out of the image and attaches to it instead.
const SourceMapsArtifactType = "application/vnd.pokkum.sourcemaps.v1.tar+gzip"

// SourceMapsArchiveName is where a build leaves the stripped server source
// maps, relative to the project: one deterministic tar.gz per build.
var SourceMapsArchiveName = filepath.Join(".pokkum", "sourcemaps", "server-sourcemaps.tar.gz")

// serverMapExcludedDirs are the top-level output subtrees the packager ships
// in their own layers (see the server layer's ExcludeDirs); their maps are
// not server maps.
var serverMapExcludedDirs = []string{"client", "vendor", "native", "prerendered"}

// serverSourceMapsArchive packs every *.map file of the layered server output
// into a reproducible tar.gz (sorted entries, zeroed times and owners, a gzip
// header with no name or time). It returns nil when there are none.
func serverSourceMapsArchive(outputDir string) ([]byte, int, error) {
	var files []string
	err := filepath.WalkDir(outputDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(outputDir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if slices.Contains(serverMapExcludedDirs, rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && strings.HasSuffix(rel, ".map") {
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("core: collect server source maps: %w", err)
	}
	if len(files) == 0 {
		return nil, 0, nil
	}
	slices.Sort(files)
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	tw := tar.NewWriter(gz)
	for _, rel := range files {
		body, err := os.ReadFile(filepath.Join(outputDir, filepath.FromSlash(rel)))
		if err != nil {
			return nil, 0, fmt.Errorf("core: read source map %s: %w", rel, err)
		}
		hdr := &tar.Header{Name: "server/" + rel, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, 0, err
		}
		if _, err := tw.Write(body); err != nil {
			return nil, 0, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, 0, err
	}
	if err := gz.Close(); err != nil {
		return nil, 0, err
	}
	return buf.Bytes(), len(files), nil
}

// keepServerSourceMaps runs after publish for a layered build without
// --sourcemap, whose image ships no server maps: it writes them to
// SourceMapsArchiveName and, for a push, attaches them to the pushed digest
// as an OCI 1.1 referrer, where an error tracker can fetch them by digest.
// Neither step can fail the build: the image is already published, and the
// maps are a debugging aid. A registry without the Referrers API keeps the
// local archive only.
func keepServerSourceMaps(ctx context.Context, deps Deps, req BuildRequest, outputDir string, pub ports.PublishResult, log *slog.Logger) {
	if req.Compile.Strategy != StrategyLayered || req.Compile.Sourcemap || outputDir == "" {
		return
	}
	archive, n, err := serverSourceMapsArchive(outputDir)
	if err != nil {
		log.Warn("server source maps were left out of the image but could not be archived", "err", err)
		return
	}
	if archive == nil {
		return
	}
	dst := filepath.Join(req.ProjectDir, SourceMapsArchiveName)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
		err = os.WriteFile(dst, archive, 0o644)
		if err != nil {
			log.Warn("could not write the server source-map archive", "path", dst, "err", err)
		}
	}
	if req.Output.Mode != OutputPush || deps.Registry == nil {
		log.Info("server source maps left out of the image; kept locally", "maps", n, "path", dst, "keep_in_image", "--sourcemap")
		return
	}
	att, err := deps.Registry.AttachReferrer(ctx, ports.AttachReferrerRequest{
		Repo:               req.Repo,
		Subject:            pub.Digest,
		ArtifactType:       SourceMapsArtifactType,
		MediaType:          SourceMapsArtifactType,
		Content:            archive,
		Insecure:           req.Insecure,
		RegistryConfigPath: req.RegistryConfigPath,
	})
	if err != nil {
		log.Warn("server source maps left out of the image; attaching them as an OCI referrer failed, kept locally", "maps", n, "path", dst, "err", err)
		return
	}
	log.Info("server source maps left out of the image and attached as an OCI referrer", "maps", n, "ref", att.Ref, "artifact_type", SourceMapsArtifactType)
}
