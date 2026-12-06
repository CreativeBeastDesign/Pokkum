package scanner

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// realisticOSV mimics OSV.dev the way it actually answers, which is not what
// the older mocks in adapter_test.go assumed (2026-12-05):
//   - Debian advisories are keyed by SOURCE package: a query for "libssl3"
//     matches nothing, one for "openssl" matches.
//   - /v1/querybatch returns only {id, modified} per match; severity (as a
//     CVSS vector string, never a number), affected ranges and summary exist
//     only on GET /v1/vulns/{id}.
//
// The record is the shape of DEBIAN-CVE-2026-84782, which trivy rated HIGH
// against distroless/cc-debian12's libssl3 while Pokkum's scanner reported
// nothing for that package.
func realisticOSV(t *testing.T, gets *atomic.Int32) *httptest.Server {
	t.Helper()
	full := map[string]any{
		"id":       "DEBIAN-CVE-2026-84782",
		"modified": "2026-12-01T00:00:00Z",
		"upstream": []string{"CVE-2026-84782"},
		"severity": []map[string]string{{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:L/I:N/A:H"}},
		"affected": []map[string]any{{
			"package": map[string]string{"name": "openssl", "ecosystem": "Debian:12"},
			"ranges":  []map[string]any{{"type": "ECOSYSTEM", "events": []map[string]string{{"introduced": "0"}, {"fixed": "3.0.22-1~deb12u2"}}}},
		}},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/querybatch":
			var req osvBatchRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			type stub struct {
				ID       string `json:"id"`
				Modified string `json:"modified"`
			}
			results := make([]map[string][]stub, len(req.Queries))
			for i, q := range req.Queries {
				results[i] = map[string][]stub{}
				if q.Package.Name == "openssl" && q.Package.Ecosystem == "Debian:12" {
					results[i]["vulns"] = []stub{{ID: "DEBIAN-CVE-2026-84782", Modified: "2026-12-01T00:00:00Z"}}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
		case r.URL.Path == "/v1/vulns/DEBIAN-CVE-2026-84782":
			gets.Add(1)
			_ = json.NewEncoder(w).Encode(full)
		default:
			http.NotFound(w, r)
		}
	}))
}

// debianImageTar writes a one-layer Debian 12 image whose dpkg database holds
// libssl3 (built from openssl) and the openssl CLI package.
func debianImageTar(t *testing.T) string {
	t.Helper()
	files := map[string]string{
		"etc/os-release":                "ID=debian\nVERSION_ID=\"12\"\nNAME=\"Debian GNU/Linux\"\n",
		"var/lib/dpkg/status.d/libssl3": "Package: libssl3\nVersion: 3.0.20-1~deb12u2\nArchitecture: arm64\nSource: openssl\n\n",
		"var/lib/dpkg/status.d/openssl": "Package: openssl\nVersion: 3.0.20-1~deb12u2\nArchitecture: arm64\n\n",
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, n := range []string{"etc/os-release", "var/lib/dpkg/status.d/libssl3", "var/lib/dpkg/status.d/openssl"} {
		body := files[n]
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf.Bytes())), nil })
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "debian.tar")
	ref, _ := name.ParseReference("example.test/debian:12")
	if err := tarball.WriteToFile(path, ref, img); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestScanImage_DebianLibraryFoundViaSourcePackage guards both halves of the
// 2026-12-05 miss: the library binary must be queried under its source
// package, and the batch stub must be hydrated so the CVSS vector rates it.
func TestScanImage_DebianLibraryFoundViaSourcePackage(t *testing.T) {
	var gets atomic.Int32
	srv := realisticOSV(t, &gets)
	defer srv.Close()

	a := NewAdapter(nil)
	a.client = srv.Client()
	a.osvBaseURL = srv.URL

	vulns, _, incomplete, err := a.scanImageOrTarball(context.Background(), debianImageTar(t), false)
	if err != nil || incomplete {
		t.Fatalf("scan: err=%v incomplete=%v", err, incomplete)
	}
	byPkg := map[string]ports.Vulnerability{}
	for _, v := range vulns {
		byPkg[v.Package] = v
	}
	for _, pkg := range []string{"libssl3", "openssl"} {
		v, ok := byPkg[pkg]
		if !ok {
			t.Errorf("%s: DEBIAN-CVE-2026-84782 not reported (got %d findings: %+v); was it queried by binary name instead of source package?", pkg, len(vulns), vulns)
			continue
		}
		if v.Severity != ports.SeverityHigh {
			t.Errorf("%s: severity %q, want high (CVSS 3.1 base 8.2); was the querybatch stub scored without its full record?", pkg, v.Severity)
		}
		if v.FixedVersion != "3.0.22-1~deb12u2" {
			t.Errorf("%s: fixed version %q, want 3.0.22-1~deb12u2", pkg, v.FixedVersion)
		}
		if v.Version != "3.0.20-1~deb12u2" {
			t.Errorf("%s: version %q, want the installed binary's", pkg, v.Version)
		}
	}
	if n := gets.Load(); n != 1 {
		t.Errorf("full record fetched %d times, want once (two binaries of one source share it)", n)
	}
}

func TestCVSS3BaseScore(t *testing.T) {
	for _, tc := range []struct {
		vector string
		want   float64
	}{
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:L/I:N/A:H", 8.2},
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", 9.8},
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H", 10.0},
		{"CVSS:3.1/AV:L/AC:L/PR:L/UI:N/S:U/C:H/I:N/A:N", 5.5},
		{"CVSS:3.0/AV:N/AC:H/PR:N/UI:R/S:C/C:L/I:L/A:N", 4.7},
		{"CVSS:3.1/AV:P/AC:H/PR:H/UI:R/S:U/C:N/I:N/A:N", 0},
	} {
		got, ok := cvss3BaseScore(tc.vector)
		if !ok || got != tc.want {
			t.Errorf("cvss3BaseScore(%s) = %v, %v; want %v", tc.vector, got, ok, tc.want)
		}
	}
	for _, bad := range []string{"", "7.5", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N", "CVSS:3.1/AV:N/AC:L"} {
		if _, ok := cvss3BaseScore(bad); ok {
			t.Errorf("cvss3BaseScore(%q) ok, want rejected", bad)
		}
	}
}

func TestSameEcosystem(t *testing.T) {
	for _, tc := range []struct {
		affected, queried string
		want              bool
	}{
		{"Debian:12", "Debian:12", true},
		{"Ubuntu:22.04:LTS", "Ubuntu:22.04", true},
		{"Debian:13", "Debian:12", false},
		{"Debian:120", "Debian:12", false},
		{"", "Debian:12", true},
	} {
		if got := sameEcosystem(tc.affected, tc.queried); got != tc.want {
			t.Errorf("sameEcosystem(%q, %q) = %v, want %v", tc.affected, tc.queried, got, tc.want)
		}
	}
}
