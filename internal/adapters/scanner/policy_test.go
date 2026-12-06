package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/lockfileutils"
	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// criticalOpenSSLOSV answers like OSV.dev with one CRITICAL (CVSS 9.8)
// Debian openssl advisory. fixed == "" models the glibc case that motivated
// the fixable-only gate: Debian rates it, but has shipped no fix.
func criticalOpenSSLOSV(t *testing.T, fixed string) *httptest.Server {
	t.Helper()
	events := []map[string]string{{"introduced": "0"}}
	if fixed != "" {
		events = append(events, map[string]string{"fixed": fixed})
	}
	full := map[string]any{
		"id":       "DEBIAN-CVE-2026-5450",
		"modified": "2026-12-01T00:00:00Z",
		"severity": []map[string]string{{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}},
		"affected": []map[string]any{{
			"package": map[string]string{"name": "openssl", "ecosystem": "Debian:12"},
			"ranges":  []map[string]any{{"type": "ECOSYSTEM", "events": events}},
		}},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/querybatch":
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
				if q.Package.Name == "openssl" {
					results[i]["vulns"] = []stub{{ID: "DEBIAN-CVE-2026-5450", Modified: "2026-12-01T00:00:00Z"}}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
		case "/v1/vulns/DEBIAN-CVE-2026-5450":
			_ = json.NewEncoder(w).Encode(full)
		default:
			http.NotFound(w, r)
		}
	}))
}

func scanCriticalOpenSSL(t *testing.T, fixed string, failOnUnfixed bool) (ports.ScanResult, error) {
	t.Helper()
	srv := criticalOpenSSLOSV(t, fixed)
	defer srv.Close()
	a := NewAdapter(nil)
	a.client = srv.Client()
	a.osvBaseURL = srv.URL
	return a.Scan(context.Background(), ports.ScanRequest{
		Target:        debianImageTar(t),
		FailOn:        ports.SeverityHigh,
		FailOnUnfixed: failOnUnfixed,
	})
}

// TestScan_UnfixedCriticalDoesNotFailDefaultGate guards policy "B": a
// CRITICAL finding the distro has no fix for is reported, but by default does
// not exceed --fail-on-cve — otherwise every Debian base fails a strict gate
// forever (CVE-2026-5450 in glibc, 2026-12).
func TestScan_UnfixedCriticalDoesNotFailDefaultGate(t *testing.T) {
	res, err := scanCriticalOpenSSL(t, "", false)
	if err != nil {
		t.Fatalf("BUG: an unfixed critical failed the default (fixable-only) gate: %v", err)
	}
	if !res.Passed {
		t.Error("Passed = false, want true: no fixable finding is at or above the threshold")
	}
	if len(res.Vulnerabilities) == 0 {
		t.Fatal("the unfixed critical must still be REPORTED; got no vulnerabilities")
	}
	if res.UnfixedCount == 0 || res.MaxUnfixedSeverity != ports.SeverityCritical {
		t.Errorf("UnfixedCount=%d MaxUnfixedSeverity=%q, want >0 and critical", res.UnfixedCount, res.MaxUnfixedSeverity)
	}
	if res.MaxFixableSeverity != "" {
		t.Errorf("MaxFixableSeverity = %q, want empty (no fixable findings)", res.MaxFixableSeverity)
	}
	if res.MaxSeverityFound != ports.SeverityCritical {
		t.Errorf("MaxSeverityFound = %q, want critical (the overall max is unchanged)", res.MaxSeverityFound)
	}
}

// TestScan_FailOnUnfixedRestoresStrictGate is the escape hatch: the same
// result must fail once unfixed findings are counted.
func TestScan_FailOnUnfixedRestoresStrictGate(t *testing.T) {
	_, err := scanCriticalOpenSSL(t, "", true)
	if !errors.Is(err, core.ErrVulnerabilityThresholdExceeded) {
		t.Fatalf("err = %v, want ErrVulnerabilityThresholdExceeded with FailOnUnfixed", err)
	}
	if !strings.Contains(err.Error(), "--fail-on-unfixed") {
		t.Errorf("err = %q, want it to say the unfixed findings were counted because of --fail-on-unfixed", err)
	}
}

// TestScan_FixableCriticalStillFailsDefaultGate: the default must not be
// fail-open for findings that DO have a fix.
func TestScan_FixableCriticalStillFailsDefaultGate(t *testing.T) {
	res, err := scanCriticalOpenSSL(t, "3.0.99-1~deb12u1", false)
	if !errors.Is(err, core.ErrVulnerabilityThresholdExceeded) {
		t.Fatalf("err = %v, want ErrVulnerabilityThresholdExceeded for a fixable critical", err)
	}
	if res.MaxFixableSeverity != ports.SeverityCritical || res.UnfixedCount != 0 {
		t.Errorf("MaxFixableSeverity=%q UnfixedCount=%d, want critical and 0", res.MaxFixableSeverity, res.UnfixedCount)
	}
}

// TestEmbeddedBunAdvisoryBoundedByLastAffectedIsFixable: a Bun advisory
// whose range ends at last_affected is fixed by any later Bun release, so it
// must count toward the default gate rather than hide as "unfixed".
func TestEmbeddedBunAdvisoryBoundedByLastAffectedIsFixable(t *testing.T) {
	a := NewAdapter(nil)
	var found bool
	for _, v := range a.checkEmbeddedAdvisories(string(ports.RuntimeBun), "1.1.30", "") {
		if v.ID == "GHSA-4j66-8f4r-3pjx" {
			found = true
			if !v.Fixable() {
				t.Errorf("GHSA-4j66-8f4r-3pjx (last_affected 1.1.39) reported against bun 1.1.30 with no fix (FixedVersion=%q); upgrading Bun fixes it, so it must be fixable", v.FixedVersion)
			}
		}
	}
	if !found {
		t.Fatal("test setup: GHSA-4j66-8f4r-3pjx not matched for bun 1.1.30; pick another last_affected advisory from advisories.json")
	}
}

// TestScanFingerprint_ChangesWithSnapshot: the reuse key's scanner component
// must name the embedded advisory content, not just a constant.
func TestScanFingerprint_ChangesWithSnapshot(t *testing.T) {
	fp := NewAdapter(nil).ScanFingerprint()
	if !strings.Contains(fp, advisorySnapshotDigest) || !strings.Contains(fp, embeddedSnapshot.Snapshot) {
		t.Errorf("ScanFingerprint() = %q, want it to include the snapshot date %q and content digest %q", fp, embeddedSnapshot.Snapshot, advisorySnapshotDigest)
	}
}

// TestLockRecordStore_RoundTripByDigest: records land on every entry pinned
// to the digest, survive a load, and are never returned for another digest.
func TestLockRecordStore_RoundTripByDigest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ports.PokkumLockfileName)
	lf := &ports.PokkumLockfile{Bases: map[string]ports.BaseLockEntry{
		"distroless": {Ref: "a", Digest: "sha256:aaa", PinnedRef: "a@sha256:aaa", MaxSeverity: "critical"},
		"custom:b":   {Ref: "b", Digest: "sha256:bbb", PinnedRef: "b@sha256:bbb"},
	}}
	if err := lockfileutils.SaveLockfile(path, lf); err != nil {
		t.Fatal(err)
	}
	st := LockRecordStore{}
	ctx := context.Background()
	rec := ports.ScanRecord{InputKey: "k", MaxFixableSeverity: ports.SeverityHigh, VEXApplied: []string{"CVE-1"}, ScannedAt: "2026-12-06T00:00:00Z"}
	if err := st.SaveScanRecord(ctx, path, "sha256:aaa", rec); err != nil {
		t.Fatal(err)
	}
	got, err := st.LoadScanRecord(ctx, path, "sha256:aaa")
	if err != nil || got == nil || got.InputKey != "k" || got.MaxFixableSeverity != ports.SeverityHigh || len(got.VEXApplied) != 1 {
		t.Fatalf("LoadScanRecord = %+v, %v; want the saved record", got, err)
	}
	if other, _ := st.LoadScanRecord(ctx, path, "sha256:bbb"); other != nil {
		t.Errorf("record leaked onto a different digest: %+v", other)
	}
	// The legacy fields the resolver owns must survive the rewrite.
	back, err := lockfileutils.LoadLockfile(path)
	if err != nil {
		t.Fatal(err)
	}
	if back.Bases["distroless"].MaxSeverity != "critical" || back.Bases["distroless"].PinnedRef != "a@sha256:aaa" {
		t.Errorf("SaveScanRecord clobbered resolver-owned fields: %+v", back.Bases["distroless"])
	}
	// Missing lockfile: no record, no error, nothing created.
	missing := filepath.Join(dir, "nope", ports.PokkumLockfileName)
	if r, err := st.LoadScanRecord(ctx, missing, "sha256:aaa"); r != nil || err != nil {
		t.Errorf("missing lockfile: got %+v, %v", r, err)
	}
	if err := st.SaveScanRecord(ctx, missing, "sha256:aaa", rec); err != nil {
		t.Errorf("missing lockfile save: %v", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("SaveScanRecord created a lockfile that did not exist")
	}
}
