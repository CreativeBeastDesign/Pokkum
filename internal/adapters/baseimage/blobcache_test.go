package baseimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/blobcacheutils"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// requestLog records every request the test registry serves, classified, so
// tests can assert exactly which round-trips a warm build still makes.
type requestLog struct {
	inner http.Handler
	mu    sync.Mutex
	reqs  []string
}

func (l *requestLog) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	l.mu.Lock()
	l.reqs = append(l.reqs, req.Method+" "+req.URL.Path+"?"+req.URL.RawQuery)
	l.mu.Unlock()
	l.inner.ServeHTTP(w, req)
}

func (l *requestLog) reset() {
	l.mu.Lock()
	l.reqs = nil
	l.mu.Unlock()
}

// counts returns (manifest requests, blob GETs, everything else).
func (l *requestLog) counts() (manifests, blobGets, other int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.reqs {
		switch {
		case strings.Contains(r, "/manifests/"):
			manifests++
		case strings.HasPrefix(r, "GET ") && strings.Contains(r, "/blobs/sha256:"):
			blobGets++
		default:
			other++
		}
	}
	return
}

func (l *requestLog) total() int {
	m, b, o := l.counts()
	return m + b + o
}

func newLoggedRegistry(t *testing.T) (*httptest.Server, *requestLog) {
	t.Helper()
	l := &requestLog{inner: registry.New()}
	s := httptest.NewServer(l)
	t.Cleanup(s.Close)
	return s, l
}

// pushMultiLayerIndex pushes a two-platform index whose children have three
// layers each, so per-layer cache behaviour has something to distinguish.
func pushMultiLayerIndex(t *testing.T, s *httptest.Server, repoTag string) string {
	t.Helper()
	ref := registryRef(t, s, repoTag)
	var addenda []mutate.IndexAddendum
	for _, p := range []ports.Platform{ports.LinuxAMD64, ports.LinuxARM64} {
		img, err := random.Image(2048, 3)
		if err != nil {
			t.Fatalf("random.Image: %v", err)
		}
		cf, err := img.ConfigFile()
		if err != nil {
			t.Fatalf("ConfigFile: %v", err)
		}
		cf = cf.DeepCopy()
		cf.OS, cf.Architecture = p.OS, p.Arch
		img, err = mutate.ConfigFile(img, cf)
		if err != nil {
			t.Fatalf("mutate.ConfigFile: %v", err)
		}
		addenda = append(addenda, mutate.IndexAddendum{
			Add:        img,
			Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: p.OS, Architecture: p.Arch}},
		})
	}
	idx := mutate.AppendManifests(empty.Index, addenda...)
	tag, err := name.NewTag(ref, name.WeakValidation)
	if err != nil {
		t.Fatalf("NewTag: %v", err)
	}
	if err := remote.WriteIndex(tag, idx); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	return ref
}

var bothPlatforms = []ports.Platform{ports.LinuxAMD64, ports.LinuxARM64}

// consume touches every byte a build can need from a base image: config,
// manifest, and each layer's compressed bytes, uncompressed bytes and DiffID.
// It returns a fingerprint of all of it.
func consume(t *testing.T, img v1.Image) string {
	t.Helper()
	h := sha256.New()
	raw, err := img.RawManifest()
	if err != nil {
		t.Fatalf("RawManifest: %v", err)
	}
	h.Write(raw)
	cfg, err := img.RawConfigFile()
	if err != nil {
		t.Fatalf("RawConfigFile: %v", err)
	}
	h.Write(cfg)
	layers, err := img.Layers()
	if err != nil {
		t.Fatalf("Layers: %v", err)
	}
	for _, l := range layers {
		for _, open := range []func() (io.ReadCloser, error){l.Compressed, l.Uncompressed} {
			rc, err := open()
			if err != nil {
				t.Fatalf("open layer: %v", err)
			}
			if _, err := io.Copy(h, rc); err != nil {
				t.Fatalf("read layer: %v", err)
			}
			_ = rc.Close()
		}
		d, err := l.DiffID()
		if err != nil {
			t.Fatalf("DiffID: %v", err)
		}
		h.Write([]byte(d.String()))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func resolveAndConsume(t *testing.T, r *Resolver, req ports.BaseImageRequest) (*ports.BaseImage, map[ports.Platform]string) {
	t.Helper()
	got, err := r.Resolve(context.Background(), req)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	prints := map[ports.Platform]string{}
	for _, p := range req.Platforms {
		prints[p] = consume(t, got.Images[p])
	}
	return got, prints
}

// TestBlobCache_WarmLockedBuildMakesZeroRegistryRequests is the F1/F4
// measurement: a second build (fresh Resolver, i.e. a new process) against an
// unchanged pokkum.lock makes no registry round-trip at all once the cache is
// warm, where without the cache it re-fetches every manifest and blob.
func TestBlobCache_WarmLockedBuildMakesZeroRegistryRequests(t *testing.T) {
	s, log := newLoggedRegistry(t)
	ref := pushMultiLayerIndex(t, s, "base/warm:v1")

	run := func(t *testing.T, cacheDir string) (cold, warm [3]int, prints [2]map[ports.Platform]string) {
		lock := filepath.Join(t.TempDir(), "pokkum.lock")
		req := ports.BaseImageRequest{Preset: ports.BaseImageCustom, Ref: ref, Platforms: bothPlatforms, LockfilePath: lock}

		log.reset()
		_, prints[0] = resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(cacheDir)), req)
		cold[0], cold[1], cold[2] = log.counts()

		log.reset()
		_, prints[1] = resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(cacheDir)), req)
		warm[0], warm[1], warm[2] = log.counts()
		return
	}

	before, beforeWarm, p0 := run(t, "")
	after, afterWarm, p1 := run(t, t.TempDir())
	t.Logf("no cache:   cold build manifests=%d blobs=%d other=%d; warm build manifests=%d blobs=%d other=%d",
		before[0], before[1], before[2], beforeWarm[0], beforeWarm[1], beforeWarm[2])
	t.Logf("with cache: cold build manifests=%d blobs=%d other=%d; warm build manifests=%d blobs=%d other=%d",
		after[0], after[1], after[2], afterWarm[0], afterWarm[1], afterWarm[2])

	if beforeWarm[0] == 0 || beforeWarm[1] == 0 {
		t.Fatalf("without the cache a warm build should still fetch manifests and blobs (got %v); the measurement is not measuring anything", beforeWarm)
	}
	if afterWarm != [3]int{} {
		t.Fatalf("warm locked build with cache made registry requests: manifests=%d blobs=%d other=%d, want 0", afterWarm[0], afterWarm[1], afterWarm[2])
	}
	for _, p := range bothPlatforms {
		if p0[0][p] != p1[1][p] || p0[0][p] != p0[1][p] || p1[0][p] != p1[1][p] {
			t.Errorf("%s: base image content differs between cached and uncached builds", p)
		}
	}
}

// TestBlobCache_TagRefStillAsksTheRegistry: a tag is never answered from the
// cache — the registry is the only authority on what it points at — but once
// the manifest GET has named a digest, the children and blobs are served
// locally.
func TestBlobCache_TagRefStillAsksTheRegistry(t *testing.T) {
	s, log := newLoggedRegistry(t)
	ref := pushMultiLayerIndex(t, s, "base/tag:v1")
	dir := t.TempDir()
	req := ports.BaseImageRequest{Preset: ports.BaseImageCustom, Ref: ref, Platforms: bothPlatforms}

	resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(dir)), req)
	log.reset()
	resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(dir)), req)
	m, b, o := log.counts()
	t.Logf("warm tag build: manifests=%d blobs=%d other=%d", m, b, o)
	if m != 1 || b != 0 {
		t.Fatalf("warm tag build: manifests=%d blobs=%d, want exactly the one tag manifest GET and no blob GETs", m, b)
	}

	// Move the tag: the next resolve must see the new image, not the cached one.
	moved := pushMultiLayerIndex(t, s, "base/tag:v1")
	got, err := NewResolver(nil, WithBlobCacheDir(dir)).Resolve(context.Background(), ports.BaseImageRequest{Preset: ports.BaseImageCustom, Ref: moved, Platforms: bothPlatforms})
	if err != nil {
		t.Fatalf("Resolve after tag move: %v", err)
	}
	want, err := remote.Head(mustRef(t, moved))
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	if got.Digest != want.Digest {
		t.Fatalf("after the tag moved, resolved %s, want %s", got.Digest, want.Digest)
	}
}

func mustRef(t *testing.T, ref string) name.Reference {
	t.Helper()
	r, err := name.ParseReference(ref, name.WeakValidation)
	if err != nil {
		t.Fatalf("ParseReference: %v", err)
	}
	return r
}

// TestBlobCache_CorruptedBlobIsRefetchedNotServed is the verify-on-read
// guard: a tampered layer and a truncated config in the shared cache must
// each be detected, deleted, re-fetched from the registry, and never served.
func TestBlobCache_CorruptedBlobIsRefetchedNotServed(t *testing.T) {
	s, log := newLoggedRegistry(t)
	ref := pushMultiLayerIndex(t, s, "base/corrupt:v1")
	dir := t.TempDir()
	req := ports.BaseImageRequest{Preset: ports.BaseImageCustom, Ref: ref, Platforms: []ports.Platform{ports.LinuxAMD64}}

	got, want := resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(dir)), req)
	img := got.Images[ports.LinuxAMD64]
	m, err := img.Manifest()
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	blobPath := func(h v1.Hash) string { return filepath.Join(dir, "sha256", h.Hex) }

	// Flip one byte in the middle of a layer (same size: a size check alone
	// would not catch it) and truncate the config.
	layerFile := blobPath(m.Layers[1].Digest)
	b, err := os.ReadFile(layerFile)
	if err != nil {
		t.Fatalf("cached layer missing: %v", err)
	}
	b[len(b)/2] ^= 0xff
	if err := os.WriteFile(layerFile, b, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgFile := blobPath(m.Config.Digest)
	if err := os.Truncate(cfgFile, 10); err != nil {
		t.Fatal(err)
	}

	log.reset()
	_, again := resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(dir)), req)
	if again[ports.LinuxAMD64] != want[ports.LinuxAMD64] {
		t.Fatalf("served content differs from the registry's after cache corruption")
	}
	_, blobs, _ := log.counts()
	if blobs != 2 {
		t.Fatalf("blob GETs after corrupting 2 cache entries = %d, want 2 (each re-fetched once)", blobs)
	}
	st, err := blobcacheutils.Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []v1.Hash{m.Layers[1].Digest, m.Config.Digest} {
		rc, _, ok, err := st.Open(h)
		if err != nil || !ok {
			t.Fatalf("%s was not repaired in the cache (ok=%v err=%v)", h, ok, err)
		}
		_ = rc.Close()
	}
}

// TestBlobCache_ImageBytesIdenticalWithAndWithoutCache builds an app image on
// top of the base three ways — no cache, cold cache, warm cache — and requires
// the image digest, manifest, config and full docker-tarball bytes to agree.
func TestBlobCache_ImageBytesIdenticalWithAndWithoutCache(t *testing.T) {
	s, _ := newLoggedRegistry(t)
	ref := pushMultiLayerIndex(t, s, "base/equal:v1")
	dir := t.TempDir()
	lock := filepath.Join(t.TempDir(), "pokkum.lock")
	req := ports.BaseImageRequest{Preset: ports.BaseImageCustom, Ref: ref, Platforms: bothPlatforms, LockfilePath: lock}
	appLayer := static.NewLayer([]byte("app layer bytes"), types.OCILayer)

	type result struct {
		baseDigest string
		perPlat    map[ports.Platform]string
	}
	build := func(r *Resolver) result {
		got, err := r.Resolve(context.Background(), req)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		out := result{baseDigest: got.Digest.String(), perPlat: map[ports.Platform]string{}}
		for _, p := range bothPlatforms {
			img, err := mutate.Append(got.Images[p], mutate.Addendum{Layer: appLayer})
			if err != nil {
				t.Fatalf("mutate.Append: %v", err)
			}
			d, err := img.Digest()
			if err != nil {
				t.Fatalf("Digest: %v", err)
			}
			cfg, _ := img.RawConfigFile()
			raw, _ := img.RawManifest()
			var tb bytes.Buffer
			tag, _ := name.NewTag("example.com/app:latest")
			if err := tarball.Write(tag, img, &tb); err != nil {
				t.Fatalf("tarball.Write: %v", err)
			}
			tsum := sha256.Sum256(tb.Bytes())
			out.perPlat[p] = d.String() + "|" + hex.EncodeToString(tsum[:]) + "|" + string(cfg) + "|" + string(raw)
		}
		return out
	}

	none := build(NewResolver(nil, WithBlobCacheDir("")))
	cold := build(NewResolver(nil, WithBlobCacheDir(dir)))
	warm := build(NewResolver(nil, WithBlobCacheDir(dir)))
	if none.baseDigest != cold.baseDigest || none.baseDigest != warm.baseDigest {
		t.Fatalf("base digest differs: none=%s cold=%s warm=%s", none.baseDigest, cold.baseDigest, warm.baseDigest)
	}
	for _, p := range bothPlatforms {
		if none.perPlat[p] != cold.perPlat[p] {
			t.Errorf("%s: cold-cache image differs from uncached", p)
		}
		if none.perPlat[p] != warm.perPlat[p] {
			t.Errorf("%s: warm-cache image differs from uncached", p)
		}
	}
}

// TestBlobCache_BaseLayersStayMountable: remote.Descriptor images wrap layers
// in remote.MountableLayer naming the source repository, which is what lets
// remote.Write cross-repo mount base layers instead of re-uploading them when
// the push target is on the same registry. The cached image must keep that,
// with the same source reference the uncached image carries.
func TestBlobCache_BaseLayersStayMountable(t *testing.T) {
	s, _ := newLoggedRegistry(t)
	ref := pushMultiLayerIndex(t, s, "base/mount:v1")
	dir := t.TempDir()
	lock := filepath.Join(t.TempDir(), "pokkum.lock")
	req := ports.BaseImageRequest{Preset: ports.BaseImageCustom, Ref: ref, Platforms: []ports.Platform{ports.LinuxAMD64}, LockfilePath: lock}

	mountRefs := func(r *Resolver) []string {
		got, err := r.Resolve(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		img := got.Images[ports.LinuxAMD64]
		ls, err := img.Layers()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range ls {
			ml, ok := l.(*remote.MountableLayer)
			if !ok {
				t.Fatalf("layer is %T, want *remote.MountableLayer", l)
			}
			out = append(out, ml.Reference.Context().Name())
		}
		cl, err := partial.ConfigLayer(img)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := cl.(*remote.MountableLayer); !ok {
			t.Fatalf("config layer is %T, want *remote.MountableLayer", cl)
		}
		return out
	}
	want := mountRefs(NewResolver(nil, WithBlobCacheDir("")))
	resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(dir)), req) // warm
	got := mountRefs(NewResolver(nil, WithBlobCacheDir(dir)))
	if strings.Join(got, ",") != strings.Join(want, ",") || len(got) != 3 {
		t.Fatalf("mount sources: cached %v, uncached %v", got, want)
	}
}

// TestBlobCache_OptOut: POKKUM_NO_BASE_CACHE=1 (what --no-base-cache sets)
// writes nothing to the cache and serves nothing from it.
func TestBlobCache_OptOut(t *testing.T) {
	s, log := newLoggedRegistry(t)
	ref := pushMultiLayerIndex(t, s, "base/optout:v1")
	dir := t.TempDir()
	lock := filepath.Join(t.TempDir(), "pokkum.lock")
	req := ports.BaseImageRequest{Preset: ports.BaseImageCustom, Ref: ref, Platforms: bothPlatforms, LockfilePath: lock}

	resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(dir)), req) // warm it first
	t.Setenv(blobcacheutils.EnvDisable, "1")
	log.reset()
	resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(dir)), req)
	if log.total() == 0 {
		t.Fatal("with POKKUM_NO_BASE_CACHE=1 the build was still served from the cache")
	}

	fresh := t.TempDir()
	resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(fresh)), req)
	if entries, _ := os.ReadDir(filepath.Join(fresh, "sha256")); len(entries) != 0 {
		t.Fatalf("with POKKUM_NO_BASE_CACHE=1, %d blobs were written", len(entries))
	}
}

// TestBlobCache_ConcurrentResolversShareOneCache: many Resolvers (stand-ins
// for parallel builds) filling the same cold cache at once all see correct
// bytes and leave a fully verified cache with no temp files behind.
func TestBlobCache_ConcurrentResolversShareOneCache(t *testing.T) {
	s, _ := newLoggedRegistry(t)
	ref := pushMultiLayerIndex(t, s, "base/conc:v1")
	dir := t.TempDir()
	req := ports.BaseImageRequest{Preset: ports.BaseImageCustom, Ref: ref, Platforms: bothPlatforms}
	_, want := resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir("")), req)

	var wg sync.WaitGroup
	results := make([]map[ports.Platform]string, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = resolveAndConsume(t, NewResolver(nil, WithBlobCacheDir(dir)), req)
		}(i)
	}
	wg.Wait()
	for i, got := range results {
		for _, p := range bothPlatforms {
			if got[p] != want[p] {
				t.Errorf("resolver %d, %s: content differs from the registry's", i, p)
			}
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "sha256"))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := blobcacheutils.Open(dir, 0)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
			continue
		}
		rc, _, ok, err := st.Open(v1.Hash{Algorithm: "sha256", Hex: e.Name()})
		if err != nil || !ok {
			t.Errorf("cache entry %s does not verify", e.Name())
			continue
		}
		_ = rc.Close()
	}
}
