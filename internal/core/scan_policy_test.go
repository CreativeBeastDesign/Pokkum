package core_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// This file guards the --fail-on-cve fixable-only policy on the offline
// cached-audit path, conditional scan reuse (F5), the non-push CVE-scan /
// build overlap (F2), and the SBOM / publish overlap (F3). Each guard was
// watched failing with its fix reverted; see the change report.

const testBaseDigest = "sha256:1111222233334444555566667777888811112222333344445555666677778888"

// syncLog is a goroutine-safe log sink: the pipeline logs from several
// goroutines at once.
type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// memScanRecords is an in-memory ports.ScanRecordStore.
type memScanRecords struct {
	mu    sync.Mutex
	recs  map[string]ports.ScanRecord
	saves int
}

func (m *memScanRecords) LoadScanRecord(_ context.Context, _ string, digest string) (*ports.ScanRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[digest]
	if !ok {
		return nil, nil
	}
	return &r, nil
}

func (m *memScanRecords) SaveScanRecord(_ context.Context, _ string, digest string, rec ports.ScanRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.recs == nil {
		m.recs = map[string]ports.ScanRecord{}
	}
	m.recs[digest] = rec
	m.saves++
	return nil
}

// countingScanner is a ScanFingerprinter-capable Scanner that counts calls.
type countingScanner struct {
	calls  atomic.Int32
	scanFn func(ctx context.Context, req ports.ScanRequest) (ports.ScanResult, error)
}

func (c *countingScanner) Scan(ctx context.Context, req ports.ScanRequest) (ports.ScanResult, error) {
	c.calls.Add(1)
	if c.scanFn != nil {
		return c.scanFn(ctx, req)
	}
	return ports.ScanResult{Target: req.Target, Passed: true, MaxSeverityFound: ports.SeverityLow}, nil
}

func (c *countingScanner) ScanFingerprint() string { return "test-scanner/v1" }

func localReq() core.BuildRequest {
	return core.BuildRequest{
		ProjectDir: "/abs/project",
		Repo:       "example/app",
		Platforms:  []core.Platform{core.LinuxAMD64},
		Tags:       []string{"dev"},
		Output:     core.OutputOptions{Mode: core.OutputLocal},
	}
}

// keyFor is the reuse key Build derives for req against the mock resolver's
// base digest.
func keyFor(req core.BuildRequest) string {
	req.Normalize()
	return core.ScanReuseKey(core.ScanReuseKeyInput{
		BaseDigest:         testBaseDigest,
		Platforms:          req.Platforms,
		AppRuntime:         string(req.AppRuntime),
		BunVersion:         req.BunRuntime.Version,
		VEXExemptions:      req.VEXExemptions,
		Now:                time.Now(),
		FailOnUnfixed:      req.FailOnUnfixed,
		ScannerFingerprint: "test-scanner/v1",
	})
}

// ---------------------------------------------------------------------------
// Policy B on the offline/hermetic cached-audit path
// ---------------------------------------------------------------------------

func offlineDeps(t *testing.T, recorded *ports.ScanRecord, logs io.Writer) core.Deps {
	t.Helper()
	deps := newFullDeps(io.Discard)
	deps.Logger = slog.New(slog.NewTextHandler(logs, nil))
	inner := &mockBaseImageResolver{}
	deps.BaseImages = &mockBaseImageResolver{resolveFn: func(ctx context.Context, req ports.BaseImageRequest) (*ports.BaseImage, error) {
		b, err := inner.Resolve(ctx, req)
		if err != nil {
			return nil, err
		}
		b.LastScannedAt = "2026-12-05T10:00:00Z"
		b.VulnerabilitiesCount = 3
		b.MaxSeverity = "critical"
		return b, nil
	}}
	store := &memScanRecords{}
	if recorded != nil {
		store.recs = map[string]ports.ScanRecord{testBaseDigest: *recorded}
	}
	deps.ScanRecords = store
	deps.Scanner = &countingScanner{}
	return deps
}

// TestBuild_OfflineCachedAuditGatesOnFixableSeverity: an offline build whose
// lock records only UNFIXED criticals must pass --fail-on-cve=high, the same
// answer a live scan gives under the default policy.
func TestBuild_OfflineCachedAuditGatesOnFixableSeverity(t *testing.T) {
	rec := &ports.ScanRecord{MaxSeverity: ports.SeverityCritical, MaxUnfixedSeverity: ports.SeverityCritical, UnfixedCount: 2, VulnerabilityCount: 3}
	deps := offlineDeps(t, rec, io.Discard)
	req := localReq()
	req.Hermetic = true
	req.FailOnCVE = ports.SeverityHigh
	if _, err := core.Build(context.Background(), deps, req, core.BuildOptions{}); err != nil {
		t.Fatalf("BUG: the offline cached-audit gate failed on unfixed findings only (fixable-only is the default): %v", err)
	}

	// --fail-on-unfixed restores the strict reading.
	req.FailOnUnfixed = true
	_, err := core.Build(context.Background(), offlineDeps(t, rec, io.Discard), req, core.BuildOptions{})
	if !errors.Is(err, core.ErrVulnerabilityThresholdExceeded) {
		t.Fatalf("with FailOnUnfixed: err = %v, want ErrVulnerabilityThresholdExceeded", err)
	}
}

// TestBuild_OfflineCachedAuditFixableStillFails: the split must not make the
// gate fail-open for a recorded FIXABLE critical.
func TestBuild_OfflineCachedAuditFixableStillFails(t *testing.T) {
	rec := &ports.ScanRecord{MaxSeverity: ports.SeverityCritical, MaxFixableSeverity: ports.SeverityCritical, VulnerabilityCount: 3}
	req := localReq()
	req.Hermetic = true
	req.FailOnCVE = ports.SeverityHigh
	_, err := core.Build(context.Background(), offlineDeps(t, rec, io.Discard), req, core.BuildOptions{})
	if !errors.Is(err, core.ErrVulnerabilityThresholdExceeded) {
		t.Fatalf("err = %v, want ErrVulnerabilityThresholdExceeded for a recorded fixable critical", err)
	}
}

// TestBuild_OfflineOldLockIsStrictAndSaysSo: a lock with no fixable/unfixed
// split (written before it existed) is read conservatively — strict — and
// the build says why.
func TestBuild_OfflineOldLockIsStrictAndSaysSo(t *testing.T) {
	logs := &syncLog{}
	req := localReq()
	req.Hermetic = true
	req.FailOnCVE = ports.SeverityHigh
	_, err := core.Build(context.Background(), offlineDeps(t, nil, logs), req, core.BuildOptions{})
	if !errors.Is(err, core.ErrVulnerabilityThresholdExceeded) {
		t.Fatalf("err = %v, want the strict max_severity gate to fail an old lock recording critical", err)
	}
	if !strings.Contains(logs.String(), "predates it") {
		t.Errorf("no log line explaining the conservative fallback; logs:\n%s", logs)
	}
}

// ---------------------------------------------------------------------------
// F5: conditional scan reuse
// ---------------------------------------------------------------------------

func reuseDeps(t *testing.T, rec *ports.ScanRecord, logs io.Writer) (core.Deps, *countingScanner, *memScanRecords) {
	t.Helper()
	deps := newFullDeps(io.Discard)
	if logs != nil {
		deps.Logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	sc := &countingScanner{}
	store := &memScanRecords{}
	if rec != nil {
		store.recs = map[string]ports.ScanRecord{testBaseDigest: *rec}
	}
	deps.Scanner = sc
	deps.ScanRecords = store
	return deps, sc, store
}

func freshRecord(req core.BuildRequest, age time.Duration) *ports.ScanRecord {
	return &ports.ScanRecord{
		InputKey:           keyFor(req),
		ScannedAt:          time.Now().Add(-age).UTC().Format(time.RFC3339),
		MaxSeverity:        ports.SeverityHigh,
		MaxUnfixedSeverity: ports.SeverityCritical,
		UnfixedCount:       1,
		VulnerabilityCount: 4,
	}
}

// TestBuild_ScanReuseHonouredWhenKeyMatchesAndFresh: the happy path — no
// scanner call, and the log says the scan was reused and how old it is.
func TestBuild_ScanReuseHonouredWhenKeyMatchesAndFresh(t *testing.T) {
	logs := &syncLog{}
	req := localReq()
	deps, sc, store := reuseDeps(t, freshRecord(req, 2*time.Hour), logs)
	if _, err := core.Build(context.Background(), deps, req, core.BuildOptions{ScanReuse: core.ScanReuseAllow}); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if n := sc.calls.Load(); n != 0 {
		t.Errorf("scanner called %d time(s); a matching, fresh record must be reused", n)
	}
	if !strings.Contains(logs.String(), "REUSED") || !strings.Contains(logs.String(), "age=2h0m0s") {
		t.Errorf("log must say the scan was reused and its age; logs:\n%s", logs)
	}
	if store.saves != 0 {
		t.Errorf("a reused scan was re-recorded %d time(s); re-stamping its time would make it reusable forever", store.saves)
	}
}

// TestBuild_ScanReuseRefused covers every reason core must scan fresh even
// though the caller allowed reuse.
func TestBuild_ScanReuseRefused(t *testing.T) {
	base := localReq()
	for _, tc := range []struct {
		name string
		mut  func(*core.BuildRequest)
		rec  func(core.BuildRequest) *ports.ScanRecord
		opts core.BuildOptions
	}{
		{"push build", func(r *core.BuildRequest) {
			r.Output = core.OutputOptions{Mode: core.OutputPush}
			r.Repo = "ghcr.io/example/app"
		},
			func(r core.BuildRequest) *ports.ScanRecord { return freshRecord(r, time.Hour) }, core.BuildOptions{ScanReuse: core.ScanReuseAllow}},
		{"platform set changed", func(r *core.BuildRequest) { r.Platforms = []core.Platform{core.LinuxAMD64, core.LinuxARM64} },
			func(core.BuildRequest) *ports.ScanRecord { return freshRecord(base, time.Hour) }, core.BuildOptions{ScanReuse: core.ScanReuseAllow}},
		{"fail-on-unfixed changed", func(r *core.BuildRequest) { r.FailOnUnfixed = true },
			func(core.BuildRequest) *ports.ScanRecord { return freshRecord(base, time.Hour) }, core.BuildOptions{ScanReuse: core.ScanReuseAllow}},
		{"VEX exemptions changed", func(r *core.BuildRequest) {
			r.VEXExemptions = []core.VEXExemption{{CVE: "CVE-2026-1", Justification: ports.VEXComponentNotPresent, Expires: time.Now().Add(48 * time.Hour), Owner: "o"}}
		}, func(core.BuildRequest) *ports.ScanRecord { return freshRecord(base, time.Hour) }, core.BuildOptions{ScanReuse: core.ScanReuseAllow}},
		{"older than 24h", func(*core.BuildRequest) {},
			func(r core.BuildRequest) *ports.ScanRecord { return freshRecord(r, 25*time.Hour) }, core.BuildOptions{ScanReuse: core.ScanReuseAllow}},
		{"never mode", func(*core.BuildRequest) {},
			func(r core.BuildRequest) *ports.ScanRecord { return freshRecord(r, time.Hour) }, core.BuildOptions{}},
		{"ask with no confirm callback", func(*core.BuildRequest) {},
			func(r core.BuildRequest) *ports.ScanRecord { return freshRecord(r, time.Hour) }, core.BuildOptions{ScanReuse: core.ScanReuseAsk}},
		{"ask declined", func(*core.BuildRequest) {},
			func(r core.BuildRequest) *ports.ScanRecord { return freshRecord(r, time.Hour) },
			core.BuildOptions{ScanReuse: core.ScanReuseAsk, ConfirmScanReuse: func(core.ScanReuseOffer) bool { return false }}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := localReq()
			tc.mut(&req)
			deps, sc, _ := reuseDeps(t, tc.rec(req), nil)
			if _, err := core.Build(context.Background(), deps, req, tc.opts); err != nil {
				t.Fatalf("Build: %v", err)
			}
			if sc.calls.Load() != 1 {
				t.Errorf("scanner called %d time(s), want exactly 1 fresh scan", sc.calls.Load())
			}
		})
	}
}

// TestBuild_ScanReuseAskConfirmed: the interactive path reuses only after
// the callback says yes, and the callback sees the age and a summary.
func TestBuild_ScanReuseAskConfirmed(t *testing.T) {
	req := localReq()
	deps, sc, _ := reuseDeps(t, freshRecord(req, 3*time.Hour), nil)
	var offer core.ScanReuseOffer
	opts := core.BuildOptions{ScanReuse: core.ScanReuseAsk, ConfirmScanReuse: func(o core.ScanReuseOffer) bool { offer = o; return true }}
	if _, err := core.Build(context.Background(), deps, req, opts); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if sc.calls.Load() != 0 {
		t.Errorf("scanner called after the user confirmed reuse")
	}
	if offer.Age < 2*time.Hour || offer.Summary == "" {
		t.Errorf("offer = %+v, want the record's age and a summary", offer)
	}
}

// TestBuild_ReusedScanFlowsThroughTheSameGate: a reused record is re-gated
// against the CURRENT threshold (a fixable high fails --fail-on-cve=high),
// and the VEX exemptions it recorded reach the packager exactly as a fresh
// scan's would — the image label must not depend on whether the scan was
// reused.
func TestBuild_ReusedScanFlowsThroughTheSameGate(t *testing.T) {
	req := localReq()
	rec := freshRecord(req, time.Hour)
	rec.MaxFixableSeverity = ports.SeverityHigh
	rec.VEXApplied = []string{"CVE-2026-7777"}

	deps, sc, _ := reuseDeps(t, rec, nil)
	gated := req
	gated.FailOnCVE = ports.SeverityHigh
	_, err := core.Build(context.Background(), deps, gated, core.BuildOptions{ScanReuse: core.ScanReuseAllow})
	if !errors.Is(err, core.ErrVulnerabilityThresholdExceeded) || !strings.Contains(err.Error(), "base image vulnerability scan failed") {
		t.Fatalf("err = %v, want the same wrapped gate failure a fresh scan produces", err)
	}
	if sc.calls.Load() != 0 {
		t.Fatalf("test setup: the record was not reused (scanner called)")
	}

	deps, _, _ = reuseDeps(t, rec, nil)
	var gotVEX []string
	var mu sync.Mutex
	deps.Packager = &mockPackager{buildFn: func(ctx context.Context, pr ports.PackageRequest) (v1.Image, error) {
		mu.Lock()
		gotVEX = pr.Runtime.VEXExemptions
		mu.Unlock()
		return (&mockPackager{}).Build(ctx, pr)
	}}
	if _, err := core.Build(context.Background(), deps, req, core.BuildOptions{ScanReuse: core.ScanReuseAllow}); err != nil {
		t.Fatalf("warn-only build: %v", err)
	}
	if len(gotVEX) != 1 || gotVEX[0] != "CVE-2026-7777" {
		t.Errorf("packager saw VEX exemptions %v, want [CVE-2026-7777] from the reused record", gotVEX)
	}
}

// TestBuild_FreshScanRecordsReuseKey: a complete fresh scan is recorded with
// the key a later build will compare against; an incomplete one is recorded
// without a key (never reusable); a dry run records nothing.
func TestBuild_FreshScanRecordsReuseKey(t *testing.T) {
	req := localReq()
	deps, _, store := reuseDeps(t, nil, nil)
	if _, err := core.Build(context.Background(), deps, req, core.BuildOptions{}); err != nil {
		t.Fatalf("Build: %v", err)
	}
	got, ok := store.recs[testBaseDigest]
	if !ok || got.InputKey != keyFor(req) || got.ScannedAt == "" {
		t.Fatalf("recorded %+v (ok=%v), want InputKey %s and a ScannedAt", got, ok, keyFor(req))
	}

	deps, sc, store := reuseDeps(t, nil, nil)
	sc.scanFn = func(_ context.Context, r ports.ScanRequest) (ports.ScanResult, error) {
		return ports.ScanResult{Target: r.Target, Passed: true, Incomplete: true, MaxSeverityFound: ports.SeverityLow}, nil
	}
	if _, err := core.Build(context.Background(), deps, req, core.BuildOptions{}); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := store.recs[testBaseDigest]; got.InputKey != "" {
		t.Errorf("an incomplete scan was recorded as reusable (InputKey %q)", got.InputKey)
	}

	deps, _, store = reuseDeps(t, nil, nil)
	if _, err := core.Build(context.Background(), deps, req, core.BuildOptions{DryRun: true}); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if store.saves != 0 {
		t.Errorf("dry run wrote %d scan record(s); it must write nothing", store.saves)
	}
}

// TestScanReuseKey_Dimensions: every documented key input changes the key,
// order does not, and an exemption expiring flips it.
func TestScanReuseKey_Dimensions(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	ex := core.VEXExemption{CVE: "CVE-2026-1", Expires: now.Add(time.Hour)}
	in := core.ScanReuseKeyInput{BaseDigest: "sha256:a", Platforms: []core.Platform{core.LinuxAMD64, core.LinuxARM64}, AppRuntime: "bun", BunVersion: "1.3.0",
		VEXExemptions: []core.VEXExemption{ex}, Now: now, ScannerFingerprint: "s1"}
	k := core.ScanReuseKey(in)
	swapped := in
	swapped.Platforms = []core.Platform{core.LinuxARM64, core.LinuxAMD64}
	if core.ScanReuseKey(swapped) != k {
		t.Error("platform order changed the key")
	}
	for name, mut := range map[string]func(*core.ScanReuseKeyInput){
		"digest":    func(i *core.ScanReuseKeyInput) { i.BaseDigest = "sha256:b" },
		"platforms": func(i *core.ScanReuseKeyInput) { i.Platforms = []core.Platform{core.LinuxAMD64} },
		"runtime":   func(i *core.ScanReuseKeyInput) { i.AppRuntime = "node" },
		"bun":       func(i *core.ScanReuseKeyInput) { i.BunVersion = "1.3.1" },
		"vex":       func(i *core.ScanReuseKeyInput) { i.VEXExemptions = nil },
		"expiry": func(i *core.ScanReuseKeyInput) {
			i.VEXExemptions = []core.VEXExemption{{CVE: ex.CVE, Expires: now.Add(2 * time.Hour)}}
		},
		"expired": func(i *core.ScanReuseKeyInput) { i.Now = now.Add(2 * time.Hour) },
		"unfixed": func(i *core.ScanReuseKeyInput) { i.FailOnUnfixed = true },
		"scanner": func(i *core.ScanReuseKeyInput) { i.ScannerFingerprint = "s2" },
	} {
		c := in
		c.Platforms = append([]core.Platform(nil), in.Platforms...)
		mut(&c)
		if core.ScanReuseKey(c) == k {
			t.Errorf("changing %s did not change the key", name)
		}
	}
}

// ---------------------------------------------------------------------------
// F2: non-push CVE scan overlaps the SvelteKit build
// ---------------------------------------------------------------------------

// TestBuild_NonPushScanOverlapsPrepare: for a --local build the scan and
// Prepare must be in flight at the same time (both directions observed, so a
// sequential order cannot pass), while a push build must still finish the
// scan before Prepare starts.
func TestBuild_NonPushScanOverlapsPrepare(t *testing.T) {
	run := func(t *testing.T, req core.BuildRequest) (scanSawPrepare, prepareSawScan, prepareAfterScan bool) {
		t.Helper()
		scanStarted, prepStarted := make(chan struct{}), make(chan struct{})
		var scanDone atomic.Bool
		var a, b, c atomic.Bool
		deps := newFullDeps(io.Discard)
		deps.Scanner = &countingScanner{scanFn: func(_ context.Context, r ports.ScanRequest) (ports.ScanResult, error) {
			close(scanStarted)
			select {
			case <-prepStarted:
				a.Store(true)
			case <-time.After(time.Second):
			}
			scanDone.Store(true)
			return ports.ScanResult{Target: r.Target, Passed: true, MaxSeverityFound: ports.SeverityLow}, nil
		}}
		deps.Compiler = &mockCompiler{prepareFn: func(context.Context, ports.PrepareRequest) (ports.PrepareResult, error) {
			c.Store(scanDone.Load())
			close(prepStarted)
			select {
			case <-scanStarted:
				b.Store(true)
			case <-time.After(time.Second):
			}
			return ports.PrepareResult{EntrypointPath: "/tmp/project/build/index.js"}, nil
		}}
		if _, err := core.Build(context.Background(), deps, req, core.BuildOptions{}); err != nil {
			t.Fatalf("Build: %v", err)
		}
		return a.Load(), b.Load(), c.Load()
	}
	t.Run("local overlaps", func(t *testing.T) {
		a, b, _ := run(t, localReq())
		if !a || !b {
			t.Errorf("BUG: scan saw Prepare=%v, Prepare saw scan=%v; a non-push build must run the base-image scan alongside the SvelteKit build", a, b)
		}
	})
	t.Run("push keeps gate first", func(t *testing.T) {
		req := localReq()
		req.Output = core.OutputOptions{Mode: core.OutputPush}
		req.Repo = "ghcr.io/example/app"
		_, _, after := run(t, req)
		if !after {
			t.Error("BUG: a push build started Prepare before the CVE gate finished; a push must fail on the gate before the expensive build")
		}
	})
}

// TestBuild_NonPushGateFailureCancelsInFlightBuild: a gate failure while
// Prepare is running must cancel it and surface the GATE's error, not the
// cancellation it caused.
func TestBuild_NonPushGateFailureCancelsInFlightBuild(t *testing.T) {
	prepStarted := make(chan struct{})
	var prepCancelled atomic.Bool
	deps := newFullDeps(io.Discard)
	deps.Scanner = &countingScanner{scanFn: func(_ context.Context, r ports.ScanRequest) (ports.ScanResult, error) {
		select { // bounded: a sequential pipeline must fail, not hang
		case <-prepStarted:
		case <-time.After(time.Second):
		}
		return ports.ScanResult{Target: r.Target, MaxSeverityFound: ports.SeverityCritical, MaxFixableSeverity: ports.SeverityCritical},
			errors.Join(errors.New("1 fixable critical"), core.ErrVulnerabilityThresholdExceeded)
	}}
	deps.Compiler = &mockCompiler{prepareFn: func(ctx context.Context, _ ports.PrepareRequest) (ports.PrepareResult, error) {
		close(prepStarted)
		select {
		case <-ctx.Done():
			prepCancelled.Store(true)
			return ports.PrepareResult{}, ctx.Err()
		case <-time.After(5 * time.Second):
			return ports.PrepareResult{EntrypointPath: "/tmp/project/build/index.js"}, nil
		}
	}}
	req := localReq()
	req.FailOnCVE = ports.SeverityHigh
	start := time.Now()
	_, err := core.Build(context.Background(), deps, req, core.BuildOptions{})
	if !errors.Is(err, core.ErrVulnerabilityThresholdExceeded) || !strings.Contains(err.Error(), "base image vulnerability scan failed") {
		t.Fatalf("err = %v, want the gate's own wrapped error", err)
	}
	if !prepCancelled.Load() || time.Since(start) > 3*time.Second {
		t.Errorf("BUG: Prepare cancelled=%v after %s; a gate failure must cancel the in-flight build", prepCancelled.Load(), time.Since(start))
	}
}

// TestBuild_NonPushLockWriteAfterPrepareBeforeSBOM: with the scan joined
// late, the pokkum.lock write must still never overlap a project-tree reader:
// it lands after Prepare returned and before the SBOM walk starts.
func TestBuild_NonPushLockWriteAfterPrepareBeforeSBOM(t *testing.T) {
	var prepInFlight, sbomStarted, bad atomic.Bool
	var wrote atomic.Bool
	deps := newFullDeps(io.Discard)
	deps.Compiler = &mockCompiler{prepareFn: func(context.Context, ports.PrepareRequest) (ports.PrepareResult, error) {
		prepInFlight.Store(true)
		time.Sleep(30 * time.Millisecond)
		prepInFlight.Store(false)
		return ports.PrepareResult{EntrypointPath: "/tmp/project/build/index.js"}, nil
	}}
	deps.BaseImages = &mockBaseImageResolver{recordScanResultFn: func(context.Context, string, ports.BaseImagePreset, ports.ScanResult) error {
		if prepInFlight.Load() || sbomStarted.Load() {
			bad.Store(true)
		}
		wrote.Store(true)
		return nil
	}}
	deps.SBOM = &mockSBOMGenerator{generateFn: func(_ context.Context, r ports.SBOMRequest) (*ports.SBOMDocument, error) {
		sbomStarted.Store(true)
		if !wrote.Load() {
			bad.Store(true)
		}
		return (&mockSBOMGenerator{}).Generate(context.Background(), r)
	}}
	if _, err := core.Build(context.Background(), deps, localReq(), core.BuildOptions{}); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !wrote.Load() || bad.Load() {
		t.Errorf("pokkum.lock write wrote=%v overlapped/misordered=%v against Prepare or the SBOM walk", wrote.Load(), bad.Load())
	}
}

// ---------------------------------------------------------------------------
// F3: SBOM generation overlaps publish
// ---------------------------------------------------------------------------

// TestBuild_SBOMOverlapsPublish: both directions observed.
func TestBuild_SBOMOverlapsPublish(t *testing.T) {
	sbomStarted, pushStarted := make(chan struct{}), make(chan struct{})
	var sbomSawPush, pushSawSBOM atomic.Bool
	deps := newFullDeps(io.Discard)
	deps.SBOM = &mockSBOMGenerator{generateFn: func(_ context.Context, r ports.SBOMRequest) (*ports.SBOMDocument, error) {
		close(sbomStarted)
		select {
		case <-pushStarted:
			sbomSawPush.Store(true)
		case <-time.After(time.Second):
		}
		return (&mockSBOMGenerator{}).Generate(context.Background(), r)
	}}
	deps.Registry = &mockRegistry{pushFn: func(ctx context.Context, r ports.PushRequest) (ports.PublishResult, error) {
		close(pushStarted)
		select {
		case <-sbomStarted:
			pushSawSBOM.Store(true)
		case <-time.After(time.Second):
		}
		return (&mockRegistry{}).Push(ctx, r)
	}}
	req := core.BuildRequest{ProjectDir: "/abs/project", Repo: "ghcr.io/example/app", Platforms: []core.Platform{core.LinuxAMD64, core.LinuxARM64}, Tags: []string{"v1"}}
	res, err := core.Build(context.Background(), deps, req, core.BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !sbomSawPush.Load() || !pushSawSBOM.Load() {
		t.Errorf("BUG: SBOM saw publish=%v, publish saw SBOM=%v; SBOM generation must overlap publish", sbomSawPush.Load(), pushSawSBOM.Load())
	}
	if res.SBOM == nil || res.SBOM.Ref == "" {
		t.Errorf("SBOM result %+v: the joined SBOM must still be recorded and attached", res.SBOM)
	}
}

// TestBuild_SBOMAndPublishFailureSemantics: an SBOM failure still fails the
// build with the SBOM's error (also when it lands mid-publish, cancelling
// it); a publish failure still returns the publish error.
func TestBuild_SBOMAndPublishFailureSemantics(t *testing.T) {
	req := core.BuildRequest{ProjectDir: "/abs/project", Repo: "ghcr.io/example/app", Platforms: []core.Platform{core.LinuxAMD64}, Tags: []string{"v1"}}
	sbomErr := errors.New("sbom: catalogue exploded")
	pushErr := errors.New("registry: 500")

	t.Run("sbom fails during publish", func(t *testing.T) {
		pushStarted := make(chan struct{})
		var pushCancelled atomic.Bool
		deps := newFullDeps(io.Discard)
		deps.SBOM = &mockSBOMGenerator{generateFn: func(context.Context, ports.SBOMRequest) (*ports.SBOMDocument, error) {
			<-pushStarted
			return nil, sbomErr
		}}
		deps.Registry = &mockRegistry{pushFn: func(ctx context.Context, _ ports.PushRequest) (ports.PublishResult, error) {
			close(pushStarted)
			select {
			case <-ctx.Done():
				pushCancelled.Store(true)
				return ports.PublishResult{}, ctx.Err()
			case <-time.After(3 * time.Second):
				return ports.PublishResult{}, nil
			}
		}}
		_, err := core.Build(context.Background(), deps, req, core.BuildOptions{})
		if !errors.Is(err, sbomErr) {
			t.Fatalf("err = %v, want the SBOM error", err)
		}
		if !pushCancelled.Load() {
			t.Error("the SBOM failure did not cancel the in-flight publish")
		}
	})
	t.Run("publish fails while sbom runs", func(t *testing.T) {
		deps := newFullDeps(io.Discard)
		deps.SBOM = &mockSBOMGenerator{generateFn: func(ctx context.Context, r ports.SBOMRequest) (*ports.SBOMDocument, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
			return (&mockSBOMGenerator{}).Generate(ctx, r)
		}}
		deps.Registry = &mockRegistry{pushFn: func(context.Context, ports.PushRequest) (ports.PublishResult, error) {
			return ports.PublishResult{}, pushErr
		}}
		_, err := core.Build(context.Background(), deps, req, core.BuildOptions{})
		if !errors.Is(err, pushErr) {
			t.Fatalf("err = %v, want the publish error", err)
		}
	})
	t.Run("sbom fails after publish succeeded", func(t *testing.T) {
		deps := newFullDeps(io.Discard)
		pushed := make(chan struct{})
		deps.Registry = &mockRegistry{pushFn: func(ctx context.Context, r ports.PushRequest) (ports.PublishResult, error) {
			defer close(pushed)
			return (&mockRegistry{}).Push(ctx, r)
		}}
		deps.SBOM = &mockSBOMGenerator{generateFn: func(context.Context, ports.SBOMRequest) (*ports.SBOMDocument, error) {
			<-pushed
			return nil, sbomErr
		}}
		stdout := &strings.Builder{}
		deps.Stdout = stdout
		_, err := core.Build(context.Background(), deps, req, core.BuildOptions{})
		if !errors.Is(err, sbomErr) {
			t.Fatalf("err = %v, want the SBOM error even though publish completed", err)
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout = %q; a failed build must not print a result reference", stdout.String())
		}
	})
}
