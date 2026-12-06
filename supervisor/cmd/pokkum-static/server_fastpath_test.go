package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func fpGet(srv *staticServer, target string, hdr map[string]string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	srv.handler().ServeHTTP(rec, req)
	return rec
}

// The 304 fast path must answer from memory: after one full serve has cached
// the ETag, the file is deleted from disk. A 304 can then only come from the
// fast path (the open-based path would 404). This is the guard that proves the
// fast path exists; it goes red when notModifiedFast is disabled.
func TestStaticServer_NotModifiedFastPathSkipsOpen(t *testing.T) {
	root := writeTree(t, map[string]string{
		"_app/immutable/app-abc123.js": "console.log('hello world, fast path')",
		"about.html":                   "<h1>about</h1>",
		"docs/index.html":              "<h1>docs</h1>",
	})
	srv := newTestServer(t, root)
	for _, tc := range []struct{ url, file string }{
		{"/_app/immutable/app-abc123.js", "_app/immutable/app-abc123.js"}, // candidate 1
		{"/about", "about.html"},      // candidate 2
		{"/docs/", "docs/index.html"}, // candidate 3
		{"/", ""},                     // root has no index.html
	} {
		if tc.file == "" {
			continue
		}
		first := fpGet(srv, tc.url, nil)
		etag := first.Header().Get("ETag")
		if first.Code != http.StatusOK || etag == "" {
			t.Fatalf("%s: warmup = %d etag=%q", tc.url, first.Code, etag)
		}
		if err := os.Remove(filepath.Join(root, tc.file)); err != nil {
			t.Fatal(err)
		}
		got := fpGet(srv, tc.url, map[string]string{"If-None-Match": etag})
		if got.Code != http.StatusNotModified {
			t.Errorf("%s: matching INM with the file gone = %d, want 304 from the fast path", tc.url, got.Code)
		}
		if got.Header().Get("ETag") != etag {
			t.Errorf("%s: 304 ETag = %q, want %q", tc.url, got.Header().Get("ETag"), etag)
		}
	}
}

// A fast-path 304 must carry exactly the headers the open-based 304 carries.
func TestStaticServer_NotModifiedFastPathHeadersMatchSlowPath(t *testing.T) {
	root := writeTree(t, map[string]string{
		"_app/immutable/chunk-1a2b3c.js":    "console.log('payload payload payload payload')",
		"_app/immutable/chunk-1a2b3c.js.br": "BROTLI-BYTES",
	})
	srv := newTestServer(t, root)
	hdr := map[string]string{"Accept-Encoding": "br, gzip"}
	first := fpGet(srv, "/_app/immutable/chunk-1a2b3c.js", hdr)
	etag := first.Header().Get("ETag")
	if first.Header().Get("Content-Encoding") != "br" || etag == "" {
		t.Fatalf("warmup: encoding=%q etag=%q", first.Header().Get("Content-Encoding"), etag)
	}
	cond := map[string]string{"Accept-Encoding": "br, gzip", "If-None-Match": etag}

	fast := fpGet(srv, "/_app/immutable/chunk-1a2b3c.js", cond)
	srv.roots[0].filesIndexed = false // force the open-based path
	slow := fpGet(srv, "/_app/immutable/chunk-1a2b3c.js", cond)

	if fast.Code != http.StatusNotModified || slow.Code != http.StatusNotModified {
		t.Fatalf("codes fast=%d slow=%d, want 304/304", fast.Code, slow.Code)
	}
	for _, k := range []string{"ETag", "Cache-Control", "Vary", "Content-Encoding", "Content-Type", "Accept-Ranges", "Content-Length"} {
		if f, s := fast.Header().Get(k), slow.Header().Get(k); f != s {
			t.Errorf("header %s: fast=%q slow=%q", k, f, s)
		}
	}
	if fast.Header().Get("Vary") != "Accept-Encoding" || fast.Header().Get("Content-Encoding") != "br" {
		t.Errorf("fast 304 lost Vary/Content-Encoding: %v", fast.Header())
	}
}

// Anything the fast path cannot prove falls through to the open-based path:
// cold ETag cache, mismatching validator, files created after startup, SPA
// fallback, traversal.
func TestStaticServer_NotModifiedFastPathFallsThrough(t *testing.T) {
	root := writeTree(t, map[string]string{"index.html": "<h1>shell</h1>", "a.txt": "aaaa"})
	srv := newTestServerFallback(t, []string{root}, filepath.Join(root, "index.html"), nil)

	// Cold cache: slow path computes the ETag and answers 304 itself.
	etag := fpGet(srv, "/a.txt", nil).Header().Get("ETag")
	srv2 := newTestServer(t, root)
	if got := fpGet(srv2, "/a.txt", map[string]string{"If-None-Match": etag}); got.Code != http.StatusNotModified {
		t.Errorf("cold-cache matching INM = %d, want 304 via slow path", got.Code)
	}
	// Mismatch: full 200.
	if got := fpGet(srv, "/a.txt", map[string]string{"If-None-Match": `"nope"`}); got.Code != http.StatusOK || got.Body.String() != "aaaa" {
		t.Errorf("mismatching INM = %d %q, want 200 body", got.Code, got.Body.String())
	}
	// File that appeared after startup is not in the index and is still served.
	if err := os.WriteFile(filepath.Join(root, "late.txt"), []byte("late"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := fpGet(srv, "/late.txt", map[string]string{"If-None-Match": `"x"`}); got.Code != http.StatusOK || got.Body.String() != "late" {
		t.Errorf("post-startup file = %d %q, want 200", got.Code, got.Body.String())
	}
	// Unknown route with INM: SPA fallback still answers (200 shell), 404 without it.
	if got := fpGet(srv, "/some/route", map[string]string{"If-None-Match": `"x"`}); got.Code != http.StatusOK || got.Body.String() != "<h1>shell</h1>" {
		t.Errorf("fallback with INM = %d %q", got.Code, got.Body.String())
	}
	plain := newTestServer(t, root)
	if got := fpGet(plain, "/missing.js", map[string]string{"If-None-Match": `"x"`}); got.Code != http.StatusNotFound {
		t.Errorf("missing with INM = %d, want 404", got.Code)
	}
	// Traversal protection is applied before the fast path.
	if got := fpGet(srv, "/..%2f..%2fetc/passwd", map[string]string{"If-None-Match": `"x"`}); got.Code == http.StatusNotModified || got.Code == http.StatusOK && got.Body.String() != "<h1>shell</h1>" {
		t.Errorf("traversal with INM = %d %q", got.Code, got.Body.String())
	}
}

// The server must handle any subset of precompressed variants per file: the
// packager may ship no .zst, and skip .gz/.br when they do not save enough.
func TestStaticServer_AnySubsetOfSidecarVariants(t *testing.T) {
	const body = "console.log('subset test payload');"
	variants := map[string]string{".br": "br", ".gz": "gzip", ".zst": "zstd"}
	exts := []string{".br", ".gz", ".zst"}
	for mask := 0; mask < 8; mask++ {
		files := map[string]string{"app.js": body}
		var present []string
		for i, ext := range exts {
			if mask&(1<<i) != 0 {
				files["app.js"+ext] = "SIDECAR" + ext
				present = append(present, ext)
			}
		}
		srv := newTestServer(t, writeTree(t, files))
		// Preference order br > gzip > zstd among the PRESENT variants.
		want := ""
		for _, ext := range exts {
			for _, p := range present {
				if p == ext && want == "" {
					want = variants[ext]
				}
			}
		}
		rec := fpGet(srv, "/app.js", map[string]string{"Accept-Encoding": "br, gzip, zstd"})
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != want {
			t.Errorf("mask %03b: code=%d encoding=%q, want %q", mask, rec.Code, rec.Header().Get("Content-Encoding"), want)
		}
		if want == "" && rec.Body.String() != body {
			t.Errorf("mask %03b: identity body = %q", mask, rec.Body.String())
		}
		if rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("mask %03b: Vary = %q", mask, rec.Header().Get("Vary"))
		}
		// A client that accepts only an encoding that is absent gets identity.
		only := fpGet(srv, "/app.js", map[string]string{"Accept-Encoding": "zstd"})
		wantOnly := ""
		if mask&4 != 0 {
			wantOnly = "zstd"
		}
		if only.Header().Get("Content-Encoding") != wantOnly {
			t.Errorf("mask %03b: zstd-only client got %q, want %q", mask, only.Header().Get("Content-Encoding"), wantOnly)
		}
		// And the fast path agrees with the full serve for conditional requests.
		etag := rec.Header().Get("ETag")
		if c := fpGet(srv, "/app.js", map[string]string{"Accept-Encoding": "br, gzip, zstd", "If-None-Match": etag}); c.Code != http.StatusNotModified || c.Header().Get("Content-Encoding") != want {
			t.Errorf("mask %03b: conditional = %d encoding %q, want 304 %q", mask, c.Code, c.Header().Get("Content-Encoding"), want)
		}
	}
}
