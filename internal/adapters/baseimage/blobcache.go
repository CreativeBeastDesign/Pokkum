package baseimage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/blobcacheutils"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/registryutils"
)

// This file backs the go-containerregistry objects Resolve hands out with the
// shared on-disk blob store (blobcacheutils), so a warm build reads base-image
// manifests, config files and layers from disk instead of the registry.
//
// Everything here is keyed by a content digest the image itself names: the
// top-level digest comes from a digest-pinned reference (pokkum.lock's
// PinnedRef) or from the manifest GET that resolved a tag; child manifests,
// config and layers come from the verified manifest bytes. A tag is never a
// cache key, so a moved tag can never be answered from the cache.
//
// The bytes are exactly the registry's bytes, so the images built from them
// are the images go-containerregistry's remote package would have built:
//   - Compressed() is the stored blob (verified on read).
//   - Uncompressed() is derived from Compressed() by partial.CompressedToLayer,
//     the same code the remote layer uses.
//   - DiffID() comes from the (verified) config file via partial.BlobToDiffID,
//     exactly as remoteImageLayer.DiffID does.
//   - Layers are wrapped in remote.MountableLayer with the source repository,
//     so a push to the same registry still cross-repo mounts them.
// TestBlobCache_ImageBytesIdenticalWithAndWithoutCache pins that equivalence.

// maxManifestBytes bounds how much of a cached manifest or config is read into
// memory; anything larger cannot be a sane document and is treated as corrupt.
const maxManifestBytes = 32 << 20

// cacheableManifest reports whether mt is a manifest type this file knows how
// to rebuild from bytes. Anything else (schema 1, artifacts) keeps the
// uncached remote path.
func cacheableManifest(mt types.MediaType) (isIndex, ok bool) {
	switch mt {
	case types.OCIImageIndex, types.DockerManifestList:
		return true, true
	case types.OCIManifestSchema1, types.DockerManifestSchema2:
		return false, true
	}
	return false, false
}

// manifestMediaType recovers the media type of cached manifest bytes, which
// carry no Content-Type. The manifest's own mediaType field wins; Docker v2
// manifests always carry it, so an absent field means OCI, and the shape
// (manifests vs layers) says which OCI type. fallback (e.g. the media type an
// index declares for this child) is used when the field is absent.
func manifestMediaType(raw []byte, fallback types.MediaType) types.MediaType {
	var probe struct {
		MediaType types.MediaType `json:"mediaType"`
		Manifests json.RawMessage `json:"manifests"`
		Layers    json.RawMessage `json:"layers"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return fallback
	}
	if probe.MediaType != "" {
		return probe.MediaType
	}
	if fallback != "" {
		return fallback
	}
	if probe.Manifests != nil {
		return types.OCIImageIndex
	}
	return types.OCIManifestSchema1
}

// blobSource fetches manifests and blobs of one repository through the
// resolver's shared session, filling the store as it goes. ctx is bound at
// construction, with the same caveat Resolver's package doc describes for
// go-containerregistry's own lazy objects.
type blobSource struct {
	ctx   context.Context
	sess  *registryutils.Session
	repo  name.Repository
	store *blobcacheutils.Store
	log   func(msg string, args ...any)
}

// manifest returns the verified bytes of manifest h, from the store or the
// registry, plus the media type the registry declared (empty on a cache hit).
func (s *blobSource) manifest(h v1.Hash) ([]byte, types.MediaType, error) {
	if b, ok, err := s.store.ReadAll(h, maxManifestBytes); err == nil && ok {
		return b, "", nil
	}
	desc, err := s.sess.Get(s.ctx, s.repo.Digest(h.String()))
	if err != nil {
		return nil, "", err
	}
	if desc.Digest != h {
		return nil, "", fmt.Errorf("baseimage: registry served manifest %s for %s: %w", desc.Digest, h, blobcacheutils.ErrDigestMismatch)
	}
	if perr := s.store.PutBytes(h, desc.Manifest); perr != nil {
		s.log("could not cache base image manifest", "digest", h.String(), "err", perr)
	}
	return desc.Manifest, desc.MediaType, nil
}

// blob returns a verified reader for blob h of the given size.
func (s *blobSource) blob(h v1.Hash, size int64) (io.ReadCloser, error) {
	return s.store.OpenOrFill(h, size, func() (io.ReadCloser, error) {
		p, err := s.sess.Puller()
		if err != nil {
			return nil, err
		}
		l, err := p.Layer(s.ctx, s.repo.Digest(h.String()))
		if err != nil {
			return nil, err
		}
		// remote's blob reader verifies the digest itself; the store verifies
		// again before anything is renamed into place.
		return l.Compressed()
	})
}

// newCachedManifest builds the index or image object for manifest bytes raw
// (already verified to hash to digest). desc, when non-nil, is the descriptor
// the parent index lists for it, kept so partial.Descriptor reports the same
// platform the remote object would.
func (s *blobSource) newCachedManifest(digest v1.Hash, raw []byte, mt types.MediaType, desc *v1.Descriptor) (*pulledManifest, error) {
	isIndex, ok := cacheableManifest(mt)
	if !ok {
		return nil, fmt.Errorf("baseimage: manifest %s has uncacheable media type %q", digest, mt)
	}
	d := v1.Descriptor{MediaType: mt, Size: int64(len(raw)), Digest: digest}
	if desc != nil {
		d = *desc
		d.MediaType = mt
	}
	if isIndex {
		im, err := v1.ParseIndexManifest(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		return &pulledManifest{digest: digest, isIndex: true, index: &cachedIndex{src: s, raw: raw, mt: mt, digest: digest, desc: d, im: im}}, nil
	}
	m, err := v1.ParseManifest(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	core := &cachedImage{src: s, raw: raw, mt: mt, digest: digest, desc: d, m: m}
	img, err := partial.CompressedToImage(core)
	if err != nil {
		return nil, err
	}
	return &pulledManifest{digest: digest, image: &mountableImage{Image: img, ref: s.repo.Digest(digest.String())}}, nil
}

// --- index ---------------------------------------------------------------

type cachedIndex struct {
	src    *blobSource
	raw    []byte
	mt     types.MediaType
	digest v1.Hash
	desc   v1.Descriptor
	im     *v1.IndexManifest
}

var _ v1.ImageIndex = (*cachedIndex)(nil)

func (i *cachedIndex) MediaType() (types.MediaType, error) { return i.mt, nil }
func (i *cachedIndex) Digest() (v1.Hash, error)            { return i.digest, nil }
func (i *cachedIndex) Size() (int64, error)                { return int64(len(i.raw)), nil }
func (i *cachedIndex) RawManifest() ([]byte, error)        { return i.raw, nil }
func (i *cachedIndex) Descriptor() (*v1.Descriptor, error) { d := i.desc; return &d, nil }
func (i *cachedIndex) IndexManifest() (*v1.IndexManifest, error) {
	return i.im.DeepCopy(), nil
}

func (i *cachedIndex) child(h v1.Hash) (*pulledManifest, error) {
	var cd *v1.Descriptor
	for k := range i.im.Manifests {
		if i.im.Manifests[k].Digest == h {
			c := i.im.Manifests[k]
			cd = &c
			break
		}
	}
	if cd == nil {
		return nil, fmt.Errorf("baseimage: index %s has no child %s", i.digest, h)
	}
	raw, servedMT, err := i.src.manifest(h)
	if err != nil {
		return nil, err
	}
	mt := servedMT
	if mt == "" {
		mt = manifestMediaType(raw, cd.MediaType)
	}
	if _, ok := cacheableManifest(mt); !ok {
		// A child this file cannot rebuild from bytes (schema 1, an
		// artifact): hand back go-containerregistry's own remote object, as
		// the uncached path would have.
		return i.src.remoteChild(h)
	}
	return i.src.newCachedManifest(h, raw, mt, cd)
}

// remoteChild resolves manifest h through the registry with
// go-containerregistry's own objects, uncached.
func (s *blobSource) remoteChild(h v1.Hash) (*pulledManifest, error) {
	desc, err := s.sess.Get(s.ctx, s.repo.Digest(h.String()))
	if err != nil {
		return nil, err
	}
	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return nil, err
		}
		return &pulledManifest{digest: h, isIndex: true, index: idx}, nil
	}
	img, err := desc.Image()
	if err != nil {
		return nil, err
	}
	return &pulledManifest{digest: h, image: img}, nil
}

func (i *cachedIndex) Image(h v1.Hash) (v1.Image, error) {
	c, err := i.child(h)
	if err != nil {
		return nil, err
	}
	if c.isIndex {
		return nil, fmt.Errorf("baseimage: child %s of %s is an index, not an image", h, i.digest)
	}
	return c.image, nil
}

func (i *cachedIndex) ImageIndex(h v1.Hash) (v1.ImageIndex, error) {
	c, err := i.child(h)
	if err != nil {
		return nil, err
	}
	if !c.isIndex {
		return nil, fmt.Errorf("baseimage: child %s of %s is an image, not an index", h, i.digest)
	}
	return c.index, nil
}

// Layer serves a blob an index references directly (go-containerregistry's
// "#819 workaround", used when pushing such an index to an escrow mirror).
func (i *cachedIndex) Layer(h v1.Hash) (v1.Layer, error) {
	for _, d := range i.im.Manifests {
		if d.Digest == h {
			l, err := partial.CompressedToLayer(&cachedBlob{src: i.src, desc: d})
			if err != nil {
				return nil, err
			}
			return &remote.MountableLayer{Layer: l, Reference: i.src.repo.Digest(h.String())}, nil
		}
	}
	return nil, fmt.Errorf("baseimage: layer not found: %s", h)
}

// --- image ---------------------------------------------------------------

// cachedImage is the partial.CompressedImageCore behind one cached image.
type cachedImage struct {
	src    *blobSource
	raw    []byte
	mt     types.MediaType
	digest v1.Hash
	desc   v1.Descriptor
	m      *v1.Manifest

	cfgMu sync.Mutex
	cfg   []byte
}

var _ partial.CompressedImageCore = (*cachedImage)(nil)

func (c *cachedImage) MediaType() (types.MediaType, error) { return c.mt, nil }
func (c *cachedImage) RawManifest() ([]byte, error)        { return c.raw, nil }
func (c *cachedImage) Descriptor() (*v1.Descriptor, error) { d := c.desc; return &d, nil }
func (c *cachedImage) Manifest() (*v1.Manifest, error)     { return c.m.DeepCopy(), nil }

func (c *cachedImage) ConfigFile() (*v1.ConfigFile, error) { return partial.ConfigFile(c) }

// RawConfigFile returns the verified config blob. A successful read is
// memoised; a failed one is retried on the next call, like remoteImage.
func (c *cachedImage) RawConfigFile() ([]byte, error) {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	if c.cfg != nil {
		return c.cfg, nil
	}
	cd := c.m.Config
	if cd.Data != nil {
		// Embedded config: the manifest (already verified) carries it, but the
		// embedded bytes still have to match the digest they claim.
		if h, _, err := v1.SHA256(bytes.NewReader(cd.Data)); err != nil || h != cd.Digest {
			return nil, fmt.Errorf("baseimage: embedded config does not match %s: %w", cd.Digest, blobcacheutils.ErrDigestMismatch)
		}
		c.cfg = cd.Data
		return c.cfg, nil
	}
	if b, ok, err := c.src.store.ReadAll(cd.Digest, maxManifestBytes); err == nil && ok {
		c.cfg = b
		return c.cfg, nil
	}
	rc, err := c.src.blob(cd.Digest, cd.Size)
	if err != nil {
		return nil, err
	}
	defer rc.Close() //nolint:errcheck // read-only
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	c.cfg = b
	return c.cfg, nil
}

func (c *cachedImage) LayerByDigest(h v1.Hash) (partial.CompressedLayer, error) {
	if c.m.Config.Digest == h {
		return &cachedBlob{src: c.src, desc: c.m.Config}, nil
	}
	for _, l := range c.m.Layers {
		if l.Digest == h {
			return &cachedLayer{cachedBlob: cachedBlob{src: c.src, desc: l}, img: c}, nil
		}
	}
	return nil, fmt.Errorf("baseimage: image %s has no layer %s", c.digest, h)
}

// cachedBlob is one blob described by a manifest descriptor.
type cachedBlob struct {
	src  *blobSource
	desc v1.Descriptor
}

func (b *cachedBlob) Digest() (v1.Hash, error)            { return b.desc.Digest, nil }
func (b *cachedBlob) Size() (int64, error)                { return b.desc.Size, nil }
func (b *cachedBlob) MediaType() (types.MediaType, error) { return b.desc.MediaType, nil }
func (b *cachedBlob) Descriptor() (*v1.Descriptor, error) { d := b.desc; return &d, nil }
func (b *cachedBlob) Compressed() (io.ReadCloser, error) {
	return b.src.blob(b.desc.Digest, b.desc.Size)
}

// cachedLayer is an image layer: a blob whose DiffID the config declares.
type cachedLayer struct {
	cachedBlob
	img *cachedImage
}

// DiffID mirrors remoteImageLayer.DiffID: the config's rootfs entry at this
// layer's position, read from the verified config.
func (l *cachedLayer) DiffID() (v1.Hash, error) {
	return partial.BlobToDiffID(l.img, l.desc.Digest)
}

// --- mountable wrapper -----------------------------------------------------

// mountableImage mirrors remote's unexported mountableImage: it wraps every
// layer (and the config layer) in remote.MountableLayer naming the source
// repository, which is what lets remote.Write cross-repo mount base layers
// instead of uploading them when the target is on the same registry.
type mountableImage struct {
	v1.Image
	ref name.Reference
}

func (mi *mountableImage) Layers() ([]v1.Layer, error) {
	ls, err := mi.Image.Layers()
	if err != nil {
		return nil, err
	}
	out := make([]v1.Layer, 0, len(ls))
	for _, l := range ls {
		out = append(out, &remote.MountableLayer{Layer: l, Reference: mi.ref})
	}
	return out, nil
}

func (mi *mountableImage) LayerByDigest(d v1.Hash) (v1.Layer, error) {
	l, err := mi.Image.LayerByDigest(d)
	if err != nil {
		return nil, err
	}
	return &remote.MountableLayer{Layer: l, Reference: mi.ref}, nil
}

func (mi *mountableImage) LayerByDiffID(d v1.Hash) (v1.Layer, error) {
	l, err := mi.Image.LayerByDiffID(d)
	if err != nil {
		return nil, err
	}
	return &remote.MountableLayer{Layer: l, Reference: mi.ref}, nil
}

func (mi *mountableImage) Descriptor() (*v1.Descriptor, error) {
	return partial.Descriptor(mi.Image)
}

func (mi *mountableImage) ConfigLayer() (v1.Layer, error) {
	l, err := partial.ConfigLayer(mi.Image)
	if err != nil {
		return nil, err
	}
	return &remote.MountableLayer{Layer: l, Reference: mi.ref}, nil
}
