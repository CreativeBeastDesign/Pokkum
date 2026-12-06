package blobcacheutils

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

func hashOf(b []byte) v1.Hash {
	s := sha256.Sum256(b)
	return v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(s[:])}
}

func blob(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i*31)
	}
	return b
}

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readAll(t *testing.T, rc io.ReadCloser) []byte {
	t.Helper()
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return b
}

func TestPut_RejectsContentThatDoesNotMatchItsDigest(t *testing.T) {
	s := open(t)
	good := blob(4096, 1)
	h := hashOf(good)

	bad := append([]byte(nil), good...)
	bad[100] ^= 1
	cases := map[string]struct {
		data []byte
		size int64
	}{
		"substituted bytes":   {bad, int64(len(bad))},
		"truncated stream":    {good[:2000], int64(len(good))},
		"over-long stream":    {append(append([]byte(nil), good...), 'x'), int64(len(good))},
		"wrong, size unknown": {bad, -1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := s.Put(h, c.size, bytes.NewReader(c.data))
			if !errors.Is(err, ErrDigestMismatch) {
				t.Fatalf("Put = %v, want ErrDigestMismatch", err)
			}
			if _, err := os.Stat(filepath.Join(s.Dir(), h.Hex)); !os.IsNotExist(err) {
				t.Fatalf("a mismatched blob was stored under its digest (stat err=%v)", err)
			}
			if entries, _ := os.ReadDir(s.Dir()); len(entries) != 0 {
				t.Fatalf("temp file left behind: %v", entries)
			}
		})
	}
	if err := s.Put(h, int64(len(good)), bytes.NewReader(good)); err != nil {
		t.Fatalf("Put(good) = %v", err)
	}
}

func TestOpen_CorruptedOrTruncatedEntryIsAMissAndIsDeleted(t *testing.T) {
	for name, damage := range map[string]func(p string){
		"flipped byte": func(p string) {
			b, _ := os.ReadFile(p)
			b[len(b)/2] ^= 0xff
			_ = os.WriteFile(p, b, 0o600)
		},
		"truncated": func(p string) { _ = os.Truncate(p, 17) },
		"emptied":   func(p string) { _ = os.Truncate(p, 0) },
		"appended": func(p string) {
			f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
			_, _ = f.Write([]byte("tail"))
			_ = f.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			data := blob(8192, 7)
			h := hashOf(data)
			if err := s.PutBytes(h, data); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(s.Dir(), h.Hex)
			damage(p)

			rc, _, ok, err := s.Open(h)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if ok {
				got := readAll(t, rc)
				t.Fatalf("damaged entry was served (%d bytes, equal=%v)", len(got), bytes.Equal(got, data))
			}
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("damaged entry was not removed (stat err=%v)", err)
			}
			if b, ok, _ := s.ReadAll(h, 0); ok {
				t.Fatalf("ReadAll served %d bytes of a damaged entry", len(b))
			}
		})
	}
}

func TestOpen_DetectsAFileChangedAfterTheCheck(t *testing.T) {
	s := open(t)
	data := blob(1<<16, 3)
	h := hashOf(data)
	if err := s.PutBytes(h, data); err != nil {
		t.Fatal(err)
	}
	rc, _, ok, err := s.Open(h)
	if err != nil || !ok {
		t.Fatalf("Open: ok=%v err=%v", ok, err)
	}
	defer rc.Close()
	// Rewrite the file in place (same inode) between the up-front check and
	// the read.
	f, err := os.OpenFile(filepath.Join(s.Dir(), h.Hex), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteAt([]byte("tampered"), 1000)
	_ = f.Close()
	if _, err := io.ReadAll(rc); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("reading a file changed after Open = %v, want ErrDigestMismatch", err)
	}
}

func TestPath_RejectsNonDigests(t *testing.T) {
	s := open(t)
	for _, h := range []v1.Hash{
		{Algorithm: "sha256", Hex: "../../etc/passwd"},
		{Algorithm: "sha256", Hex: strings.Repeat("A", 64)},
		{Algorithm: "sha512", Hex: strings.Repeat("a", 64)},
		{Algorithm: "sha256", Hex: strings.Repeat("a", 63) + "/"},
	} {
		if err := s.PutBytes(h, nil); err == nil || errors.Is(err, ErrDigestMismatch) {
			t.Errorf("PutBytes(%q) = %v, want a malformed-digest error", h, err)
		}
		if _, _, _, err := s.Open(h); err == nil {
			t.Errorf("Open(%q) accepted a malformed digest", h)
		}
	}
}

func TestOpenOrFill_ConcurrentCallersShareOneFill(t *testing.T) {
	s := open(t)
	data := blob(1<<20, 9)
	h := hashOf(data)
	var fills atomic.Int32
	fill := func() (io.ReadCloser, error) {
		fills.Add(1)
		time.Sleep(20 * time.Millisecond) // widen the race window
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rc, err := s.OpenOrFill(h, int64(len(data)), fill)
			if err != nil {
				errs <- err
				return
			}
			b, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil || !bytes.Equal(b, data) {
				errs <- fmt.Errorf("wrong bytes (err=%v)", err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if n := fills.Load(); n != 1 {
		t.Errorf("fills = %d, want 1", n)
	}
}

func TestOpenOrFill_BadFillIsAnErrorAndNotCached(t *testing.T) {
	s := open(t)
	data := blob(4096, 5)
	h := hashOf(data)
	_, err := s.OpenOrFill(h, int64(len(data)), func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(blob(4096, 6))), nil
	})
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("OpenOrFill with a wrong source = %v, want ErrDigestMismatch", err)
	}
	if _, _, ok, _ := s.Open(h); ok {
		t.Fatal("a wrong source was cached")
	}
}

func TestOpenOrFill_UnwritableStoreDegradesToTheSource(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	s := open(t)
	if err := os.Chmod(s.Dir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(s.Dir(), 0o700) })
	data := blob(4096, 2)
	h := hashOf(data)
	rc, err := s.OpenOrFill(h, int64(len(data)), func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	})
	if err != nil {
		t.Fatalf("OpenOrFill on a read-only cache = %v, want the source's bytes", err)
	}
	if got := readAll(t, rc); !bytes.Equal(got, data) {
		t.Fatal("wrong bytes from degraded fill")
	}
}

func TestPrune_RemovesLeastRecentlyUsedFirst(t *testing.T) {
	s := open(t)
	base := time.Now().Add(-48 * time.Hour)
	var hs []v1.Hash
	for i := range 5 {
		data := blob(1000, byte(i))
		h := hashOf(data)
		if err := s.PutBytes(h, data); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(i) * time.Hour)
		_ = os.Chtimes(filepath.Join(s.Dir(), h.Hex), mt, mt)
		hs = append(hs, h)
	}
	// A hit on the oldest refreshes it, so it should survive.
	rc, _, ok, err := s.Open(hs[0])
	if err != nil || !ok {
		t.Fatal("Open failed")
	}
	_ = rc.Close()
	stale := filepath.Join(s.Dir(), tempPrefix+"abandoned")
	_ = os.WriteFile(stale, []byte("x"), 0o600)
	_ = os.Chtimes(stale, base, base)

	if _, err := s.Prune(2500); err != nil {
		t.Fatal(err)
	}
	exists := func(h v1.Hash) bool {
		_, err := os.Stat(filepath.Join(s.Dir(), h.Hex))
		return err == nil
	}
	if !exists(hs[0]) || !exists(hs[4]) {
		t.Errorf("the most recently used blobs were pruned")
	}
	for _, h := range hs[1:4] {
		if exists(h) {
			t.Errorf("blob %s should have been pruned (LRU)", h.Hex[:8])
		}
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("abandoned temp file was not removed")
	}
}

func TestPut_PrunesToTheCap(t *testing.T) {
	s, err := Open(t.TempDir(), 3000)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		data := blob(1000, byte(i))
		if err := s.PutBytes(hashOf(data), data); err != nil {
			t.Fatal(err)
		}
	}
	var total int64
	entries, _ := os.ReadDir(s.Dir())
	for _, e := range entries {
		info, _ := e.Info()
		total += info.Size()
	}
	if total > 3000 {
		t.Fatalf("store holds %d bytes, cap is 3000", total)
	}
}

// TestCrossProcessFillers runs several real OS processes that fill and read
// the same digest in one directory at once. Each must read back exactly the
// right bytes, and the directory must end with one verified blob and no temp
// files.
func TestCrossProcessFillers(t *testing.T) {
	dir := t.TempDir()
	data := blob(4<<20, 11)
	h := hashOf(data)
	var cmds []*exec.Cmd
	for i := range 6 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperFillerProcess$")
		cmd.Env = append(os.Environ(), "BLOBCACHE_HELPER=1", "BLOBCACHE_DIR="+dir, fmt.Sprintf("BLOBCACHE_SEED=%d", i))
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("helper %d output:\n%s", i, out.String())
			}
		})
	}
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Errorf("helper %d: %v", i, err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "sha256"))
	if len(entries) != 1 || entries[0].Name() != h.Hex {
		t.Fatalf("directory holds %v, want exactly the one blob", entries)
	}
	s, _ := Open(dir, 0)
	b, ok, err := s.ReadAll(h, 0)
	if err != nil || !ok || !bytes.Equal(b, data) {
		t.Fatalf("final blob does not verify (ok=%v err=%v)", ok, err)
	}
}

// TestHelperFillerProcess is the child side of TestCrossProcessFillers.
func TestHelperFillerProcess(t *testing.T) {
	if os.Getenv("BLOBCACHE_HELPER") != "1" {
		t.Skip("helper process only")
	}
	s, err := Open(os.Getenv("BLOBCACHE_DIR"), 0)
	if err != nil {
		t.Fatal(err)
	}
	data := blob(4<<20, 11)
	h := hashOf(data)
	for i := range 20 {
		rc, err := s.OpenOrFill(h, int64(len(data)), func() (io.ReadCloser, error) {
			// Slow, chunked source so writers genuinely overlap.
			return io.NopCloser(&slowReader{r: bytes.NewReader(data)}), nil
		})
		if err != nil {
			t.Fatalf("OpenOrFill: %v", err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("read wrong bytes (err=%v)", err)
		}
		// Force refills to race with other processes' reads (but leave the
		// blob in place at the end).
		if i < 19 {
			_ = os.Remove(filepath.Join(s.Dir(), h.Hex))
		}
	}
}

type slowReader struct{ r io.Reader }

func (s *slowReader) Read(p []byte) (int, error) {
	if len(p) > 256<<10 {
		p = p[:256<<10]
	}
	time.Sleep(time.Millisecond)
	return s.r.Read(p)
}
