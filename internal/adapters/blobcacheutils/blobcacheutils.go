// Package blobcacheutils is an on-disk, content-addressed store of OCI blobs
// (base-image layers, config files and manifests), shared by every project
// that runs as the same user.
//
// # Trust model
//
// A blob's file name is its sha256 digest and nothing else — never a tag, a
// reference or a repository — so two images can share a blob only when they
// share its bytes. The store trusts nothing it finds on disk:
//
//   - Verify on write. Put streams the bytes through a hasher into a temp file
//     in the same directory, fsyncs it, and renames it into place only when the
//     digest (and, when known, the size) matches. A short, long or substituted
//     stream never becomes a cache entry, and a crash mid-write leaves only a
//     temp file, never a truncated blob under a real name.
//   - Verify on read. Open hashes the whole file before handing it out, and
//     the reader it returns hashes again as it is consumed and fails at EOF on
//     a mismatch. A tampered or truncated entry is deleted and reported as a
//     miss, so the caller re-fetches it instead of serving it.
//
// Because the only key is the content digest of the exact bytes stored, the
// key is complete by construction: there is no transformation between what
// was fetched and what is stored, so there is no parameter (encoder version,
// compression level, timestamp) that could be missing from it — the failure
// mode recorded in Lessons.md for the layer cache (2026-12-05).
//
// # Concurrency
//
// Goroutines in one process coalesce concurrent fills of the same digest
// (singleflight). Separate processes never coordinate and do not need to:
// each writes its own temp file and renames it atomically, so a reader sees
// either no file or a complete one, and two concurrent writers of the same
// digest both produce identical bytes.
//
// # Size
//
// The store is bounded. After every successful write, Prune deletes the least
// recently used blobs (by mtime; a cache hit refreshes it) until the store is
// back under its cap. Deleting a blob another process has open is harmless on
// Unix (the open descriptor stays valid); on a platform where it fails, the
// file is simply kept until the next prune.
package blobcacheutils

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"golang.org/x/sync/singleflight"
)

// IsUtilityPackage marks this as a reusable utility, not a port adapter.
const IsUtilityPackage = true

// Environment variables controlling the default store.
const (
	// EnvDisable turns the base-image blob cache off when set to a true value
	// ("1", "true", "yes"). `pokkum build --no-base-cache` sets it.
	EnvDisable = "POKKUM_NO_BASE_CACHE"
	// EnvMaxMB overrides DefaultMaxBytes, in MiB. 0 or an invalid value keeps
	// the default.
	EnvMaxMB = "POKKUM_BASE_CACHE_MAX_MB"
)

// DefaultMaxBytes is the default size cap: room for a few dozen base-image
// revisions across both architectures.
const DefaultMaxBytes int64 = 2 << 30

// touchInterval is how stale a hit's mtime must be before Open refreshes it.
// Refreshing on every hit would turn every warm build into a burst of
// metadata writes for no gain in LRU precision that matters.
const touchInterval = time.Hour

// staleTempAge is how old an abandoned temp file (a crashed writer's) must be
// before Prune removes it. Younger ones may belong to a live writer.
const staleTempAge = time.Hour

const tempPrefix = ".tmp-"

// ErrDigestMismatch reports bytes whose sha256 (or size) does not match the
// digest they were offered under.
var ErrDigestMismatch = errors.New("blobcacheutils: content does not match digest")

// StoreError wraps a failure of the cache directory itself (cannot create,
// write, sync or rename a file), as opposed to a failure of the source the
// bytes were being read from. OpenOrFill uses the distinction to degrade to an
// uncached read instead of failing the caller.
type StoreError struct{ Err error }

func (e *StoreError) Error() string { return "blobcacheutils: " + e.Err.Error() }
func (e *StoreError) Unwrap() error { return e.Err }

// readErrRecorder remembers the error its source returned, so Put can tell a
// failing source (propagate) from a failing destination (StoreError).
type readErrRecorder struct {
	r   io.Reader
	err error
}

func (r *readErrRecorder) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.err = err
	}
	return n, err
}

// Disabled reports whether EnvDisable asks for the cache to be off.
func Disabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvDisable))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// DefaultDir returns the shared blob directory: $POKKUM_CACHE_DIR/base-blobs,
// or <user cache dir>/pokkum/base-blobs — the same root layercacheutils uses.
func DefaultDir() string {
	if env := os.Getenv("POKKUM_CACHE_DIR"); env != "" {
		return filepath.Join(env, "base-blobs")
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		cacheDir = os.TempDir()
	}
	return filepath.Join(cacheDir, "pokkum", "base-blobs")
}

// DefaultMaxBytesFromEnv returns EnvMaxMB in bytes, or DefaultMaxBytes.
func DefaultMaxBytesFromEnv() int64 {
	if v := strings.TrimSpace(os.Getenv(EnvMaxMB)); v != "" {
		if mb, err := strconv.ParseInt(v, 10, 64); err == nil && mb > 0 {
			return mb << 20
		}
	}
	return DefaultMaxBytes
}

// Store is a verified content-addressed blob directory. It is safe for
// concurrent use by multiple goroutines and multiple processes.
type Store struct {
	dir      string // <root>/sha256
	maxBytes int64  // <= 0 disables pruning
	fills    singleflight.Group
	now      func() time.Time
}

// Open opens (creating if needed) a store rooted at dir with the given cap.
// maxBytes <= 0 means unbounded.
func Open(dir string, maxBytes int64) (*Store, error) {
	if dir == "" {
		return nil, errors.New("blobcacheutils: empty directory")
	}
	sub := filepath.Join(dir, "sha256")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return nil, fmt.Errorf("blobcacheutils: create %s: %w", sub, err)
	}
	return &Store{dir: sub, maxBytes: maxBytes, now: time.Now}, nil
}

// Dir returns the directory blobs are stored in.
func (s *Store) Dir() string { return s.dir }

// path returns the file for h, refusing anything that is not a well-formed
// sha256 digest so that a digest string can never name a path outside dir.
func (s *Store) path(h v1.Hash) (string, error) {
	if h.Algorithm != "sha256" || len(h.Hex) != sha256.Size*2 {
		return "", fmt.Errorf("blobcacheutils: unsupported digest %q", h.String())
	}
	for _, c := range h.Hex {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", fmt.Errorf("blobcacheutils: malformed digest %q", h.String())
		}
	}
	return filepath.Join(s.dir, h.Hex), nil
}

// Put stores the bytes read from r under h, verifying them first. size is the
// expected length, or -1 when unknown. It returns ErrDigestMismatch (and
// stores nothing) when the bytes do not hash to h.
func (s *Store) Put(h v1.Hash, size int64, r io.Reader) error {
	dst, err := s.path(h)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, tempPrefix+h.Hex[:12]+"-*")
	if err != nil {
		return &StoreError{fmt.Errorf("create temp: %w", err)}
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	src := r
	if size >= 0 {
		// One byte past the declared size is enough to detect a long stream
		// without buffering an unbounded one onto disk.
		src = io.LimitReader(r, size+1)
	}
	hasher := sha256.New()
	rec := &readErrRecorder{r: src}
	n, err := io.Copy(io.MultiWriter(tmp, hasher), rec)
	if err != nil {
		if rec.err != nil {
			return fmt.Errorf("blobcacheutils: read source for %s: %w", h, rec.err)
		}
		return &StoreError{fmt.Errorf("write %s: %w", h, err)}
	}
	if size >= 0 && n != size {
		return fmt.Errorf("%w: %s: got %d bytes, want %d", ErrDigestMismatch, h, n, size)
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != h.Hex {
		return fmt.Errorf("%w: %s: got sha256:%s", ErrDigestMismatch, h, got)
	}
	if err := tmp.Sync(); err != nil {
		return &StoreError{fmt.Errorf("fsync %s: %w", h, err)}
	}
	if err := tmp.Close(); err != nil {
		return &StoreError{fmt.Errorf("close %s: %w", h, err)}
	}
	if err := os.Rename(tmpName, dst); err != nil {
		// A concurrent writer may hold dst open on a platform that refuses to
		// replace it. If what is already there is the right blob, the write
		// has effectively happened.
		if s.verifyFile(dst, h) == nil {
			_ = os.Remove(tmpName)
			committed = true
			return nil
		}
		return &StoreError{fmt.Errorf("rename %s: %w", h, err)}
	}
	committed = true
	s.prune()
	return nil
}

// PutBytes is Put for an in-memory blob.
func (s *Store) PutBytes(h v1.Hash, b []byte) error {
	return s.Put(h, int64(len(b)), bytes.NewReader(b))
}

// verifyFile hashes the file at p and reports whether it is exactly h.
func (s *Store) verifyFile(p string, h v1.Hash) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only
	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != h.Hex {
		return fmt.Errorf("%w: %s: file hashes to sha256:%s", ErrDigestMismatch, h, got)
	}
	return nil
}

// Open returns a reader over the verified blob h and its size, or ok=false
// on a miss. A file that exists but fails verification is deleted and
// reported as a miss: it is never served.
//
// The returned reader verifies a second time while it is read and returns
// ErrDigestMismatch instead of io.EOF if the file changed underneath it after
// the first check.
func (s *Store) Open(h v1.Hash) (rc io.ReadCloser, size int64, ok bool, err error) {
	p, err := s.path(h)
	if err != nil {
		return nil, 0, false, err
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, false, nil
		}
		return nil, 0, false, fmt.Errorf("blobcacheutils: open %s: %w", h, err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, false, fmt.Errorf("blobcacheutils: stat %s: %w", h, err)
	}

	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		_ = f.Close()
		return nil, 0, false, fmt.Errorf("blobcacheutils: read %s: %w", h, err)
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != h.Hex {
		_ = f.Close()
		// Never serve it; remove it so the next fill replaces it.
		_ = os.Remove(p)
		return nil, 0, false, nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, 0, false, fmt.Errorf("blobcacheutils: seek %s: %w", h, err)
	}

	if now := s.now(); now.Sub(st.ModTime()) > touchInterval {
		_ = os.Chtimes(p, now, now) // LRU bookkeeping only; best effort
	}
	return &verifyingReader{f: f, h: sha256.New(), want: h.Hex}, st.Size(), true, nil
}

// ReadAll returns the verified bytes of h, or ok=false on a miss. limit caps
// how much is read into memory; a larger file is treated as corrupt (it cannot
// be the small document the caller expects) and removed.
func (s *Store) ReadAll(h v1.Hash, limit int64) ([]byte, bool, error) {
	rc, size, ok, err := s.Open(h)
	if err != nil || !ok {
		return nil, false, err
	}
	defer rc.Close() //nolint:errcheck // read-only
	if limit > 0 && size > limit {
		if p, perr := s.path(h); perr == nil {
			_ = os.Remove(p)
		}
		return nil, false, nil
	}
	b, err := io.ReadAll(rc)
	if err != nil {
		if errors.Is(err, ErrDigestMismatch) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return b, true, nil
}

// OpenOrFill returns a verified reader for h, filling the store from fill on
// a miss. Concurrent callers in this process share one fill. When the store
// cannot hold the blob (disk full, read-only cache) OpenOrFill degrades to
// reading straight from a fresh fill, so the cache can make a build faster but
// never make it fail. A fill whose bytes do not match h is an error.
func (s *Store) OpenOrFill(h v1.Hash, size int64, fill func() (io.ReadCloser, error)) (io.ReadCloser, error) {
	if rc, _, ok, err := s.Open(h); err == nil && ok {
		return rc, nil
	}
	_, err, _ := s.fills.Do(h.String(), func() (any, error) {
		// Re-check: another goroutine (or process) may have filled it while
		// this one waited for the flight.
		if rc, _, ok, oerr := s.Open(h); oerr == nil && ok {
			_ = rc.Close()
			return nil, nil
		}
		src, ferr := fill()
		if ferr != nil {
			return nil, ferr
		}
		defer src.Close() //nolint:errcheck // read side
		return nil, s.Put(h, size, src)
	})
	if err != nil {
		var se *StoreError
		if errors.As(err, &se) {
			// The cache directory failed, not the source: serve uncached.
			return fill()
		}
		return nil, err
	}
	if rc, _, ok, oerr := s.Open(h); oerr == nil && ok {
		return rc, nil
	}
	// Pruned or replaced between the write and this read (a cap smaller than
	// one blob, or a concurrent prune): serve uncached rather than fail.
	return fill()
}

// verifyingReader hashes what it reads and turns EOF into ErrDigestMismatch
// when the content is not what it was opened as.
type verifyingReader struct {
	f    *os.File
	h    hash.Hash
	want string
	done bool
}

func (v *verifyingReader) Read(p []byte) (int, error) {
	n, err := v.f.Read(p)
	if n > 0 {
		v.h.Write(p[:n])
	}
	if errors.Is(err, io.EOF) && !v.done {
		v.done = true
		if got := hex.EncodeToString(v.h.Sum(nil)); got != v.want {
			return n, fmt.Errorf("%w: sha256:%s changed while being read (now sha256:%s)", ErrDigestMismatch, v.want, got)
		}
	}
	return n, err
}

func (v *verifyingReader) Close() error { return v.f.Close() }

// prune runs Prune with the store's own cap, ignoring errors: pruning is
// housekeeping and must never fail the write that triggered it.
func (s *Store) prune() {
	if s.maxBytes > 0 {
		_, _ = s.Prune(s.maxBytes)
	}
}

// Prune deletes least-recently-used blobs (oldest mtime first) until the
// store holds at most maxBytes, and removes temp files abandoned by crashed
// writers. It returns the number of bytes removed.
func (s *Store) Prune(maxBytes int64) (int64, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, fmt.Errorf("blobcacheutils: list %s: %w", s.dir, err)
	}
	type blob struct {
		path  string
		size  int64
		mtime time.Time
	}
	var (
		blobs   []blob
		total   int64
		removed int64
		now     = s.now()
	)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue // raced with a concurrent delete
		}
		p := filepath.Join(s.dir, e.Name())
		if strings.HasPrefix(e.Name(), tempPrefix) {
			if now.Sub(info.ModTime()) > staleTempAge {
				if os.Remove(p) == nil {
					removed += info.Size()
				}
			}
			continue
		}
		blobs = append(blobs, blob{path: p, size: info.Size(), mtime: info.ModTime()})
		total += info.Size()
	}
	if total <= maxBytes {
		return removed, nil
	}
	sort.Slice(blobs, func(i, j int) bool {
		if !blobs[i].mtime.Equal(blobs[j].mtime) {
			return blobs[i].mtime.Before(blobs[j].mtime)
		}
		return blobs[i].path < blobs[j].path
	})
	for _, b := range blobs {
		if total <= maxBytes {
			break
		}
		if os.Remove(b.path) == nil {
			total -= b.size
			removed += b.size
		}
	}
	return removed, nil
}
