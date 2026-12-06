package registry

import (
	"context"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

const testMapsType = "application/vnd.pokkum.sourcemaps.v1.tar+gzip"

// TestAttachReferrer_ListedUnderSubject: the artifact is discoverable through
// the subject's referrers list with its artifactType, which is how an error
// tracker finds a build's source maps from the image digest alone.
func TestAttachReferrer_ListedUnderSubject(t *testing.T) {
	s, _ := newTestRegistryWithReferrers(t)
	repo := registryRepo(t, s, "app/maps")
	subject := v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("d", 64)}
	res, err := NewAdapter(nil).AttachReferrer(context.Background(), ports.AttachReferrerRequest{
		Repo: repo, Subject: subject, ArtifactType: testMapsType, MediaType: testMapsType, Content: []byte("maps"),
	})
	if err != nil {
		t.Fatalf("AttachReferrer: %v", err)
	}
	r, err := name.NewRepository(repo)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := remote.Referrers(r.Digest(subject.String()))
	if err != nil {
		t.Fatalf("Referrers: %v", err)
	}
	m, err := idx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Manifests) != 1 || m.Manifests[0].ArtifactType != testMapsType || m.Manifests[0].Digest != res.Digest {
		t.Fatalf("referrers of the subject = %+v, want one %s artifact %s", m.Manifests, testMapsType, res.Digest)
	}
}

// TestAttachReferrer_NoTagFallback: a registry without the Referrers API
// gets an error, never ggcr's fallback tag.
func TestAttachReferrer_NoTagFallback(t *testing.T) {
	s, _ := newTestRegistry(t)
	repo := registryRepo(t, s, "app/maps")
	_, err := NewAdapter(nil).AttachReferrer(context.Background(), ports.AttachReferrerRequest{
		Repo: repo, Subject: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("e", 64)},
		ArtifactType: testMapsType, MediaType: testMapsType, Content: []byte("maps"),
	})
	if err == nil {
		t.Fatal("AttachReferrer succeeded against a registry without the Referrers API")
	}
}

func TestAttachReferrer_IsAnOCIManifest(t *testing.T) {
	s, _ := newTestRegistryWithReferrers(t)
	repo := registryRepo(t, s, "app/maps")
	res, err := NewAdapter(nil).AttachReferrer(context.Background(), ports.AttachReferrerRequest{
		Repo: repo, Subject: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("f", 64)},
		ArtifactType: testMapsType, MediaType: testMapsType, Content: []byte("maps"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := name.ParseReference(res.Ref)
	desc, err := remote.Get(ref)
	if err != nil {
		t.Fatal(err)
	}
	if desc.MediaType != "application/vnd.oci.image.manifest.v1+json" {
		t.Fatalf("referrer manifest media type %s, want OCI", desc.MediaType)
	}
}
