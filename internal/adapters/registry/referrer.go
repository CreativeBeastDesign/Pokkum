package registry

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// AttachReferrer implements ports.Registry: Content as one layer of an image
// whose config media type is req.ArtifactType, with req.Subject as its
// subject, pushed by digest through the Referrers API with ggcr's tag
// fallback disabled (see AttachSBOM for why that fallback is never wanted).
func (a *Adapter) AttachReferrer(ctx context.Context, req ports.AttachReferrerRequest) (ports.PublishResult, error) {
	if strings.TrimSpace(req.Repo) == "" {
		return ports.PublishResult{}, fmt.Errorf("registry: attach referrer: %w", core.ErrNoDockerRepo)
	}
	if req.Subject.Hex == "" || len(req.Content) == 0 || req.ArtifactType == "" || req.MediaType == "" {
		return ports.PublishResult{}, fmt.Errorf("registry: attach referrer %s: subject, content, artifact type and media type are required: %w", req.Repo, core.ErrPushFailed)
	}
	repo, err := name.NewRepository(req.Repo, nameOptions(req.Insecure)...)
	if err != nil {
		return ports.PublishResult{}, fmt.Errorf("registry: attach referrer: parse repository %q: %w: %w", req.Repo, err, core.ErrPushFailed)
	}
	img, err := mutate.AppendLayers(empty.Image, static.NewLayer(req.Content, types.MediaType(req.MediaType)))
	if err != nil {
		return ports.PublishResult{}, fmt.Errorf("registry: attach referrer %s: %w: %w", req.Repo, err, core.ErrPushFailed)
	}
	// OCI, not Docker v2: a subject and artifactType are OCI 1.1 fields.
	img = mutate.MediaType(img, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.MediaType(req.ArtifactType))
	img = mutate.Subject(img, v1.Descriptor{Digest: req.Subject}).(v1.Image)
	digest, err := img.Digest()
	if err != nil {
		return ports.PublishResult{}, fmt.Errorf("registry: attach referrer %s: %w: %w", req.Repo, err, core.ErrPushFailed)
	}
	sess, err := a.remoteSession(remoteConfig{Insecure: req.Insecure, RegistryConfigPath: req.RegistryConfigPath, NoReferrersTagFallback: true})
	if err != nil {
		return ports.PublishResult{}, err
	}
	ref := repo.Digest(digest.String())
	if err := sess.Push(ctx, ref, img); err != nil {
		return ports.PublishResult{}, classifyPushErr(req.Repo, err)
	}
	a.logger().Info("attached referrer", "repo", req.Repo, "subject", req.Subject.String(), "artifact_type", req.ArtifactType, "digest", digest.String())
	return ports.PublishResult{Ref: ref.Name(), Digest: digest}, nil
}
