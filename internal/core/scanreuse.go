package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// ScanReuseMode is BuildOptions.ScanReuse.
type ScanReuseMode string

const (
	// ScanReuseNever always scans fresh. The default, and what CI, agents,
	// pipes and every --push build get.
	ScanReuseNever ScanReuseMode = ""

	// ScanReuseAllow reuses a matching, fresh-enough record without asking
	// (--reuse-scan / POKKUM_REUSE_SCAN=1).
	ScanReuseAllow ScanReuseMode = "allow"

	// ScanReuseAsk asks BuildOptions.ConfirmScanReuse first (an interactive
	// terminal).
	ScanReuseAsk ScanReuseMode = "ask"
)

// ScanReuseMaxAge is how old a recorded scan may be and still be reused. A
// scan's answer for fixed inputs changes as advisories are published, so
// reuse is bounded in time even when nothing about the build changed.
const ScanReuseMaxAge = 24 * time.Hour

// ScanReuseOffer is what ConfirmScanReuse is shown.
type ScanReuseOffer struct {
	// Age is how long ago the recorded scan ran.
	Age time.Duration
	// Summary is a one-line description of the recorded findings, e.g.
	// "12 vulnerabilities, max critical, 0 fixable".
	Summary string
}

// ScanReuseKeyInput is everything that determines a base-image scan's
// findings and threshold-relevant summary. The --fail-on-cve threshold itself
// is deliberately NOT in it: a reused record is re-gated against the current
// threshold through ports.ThresholdExceeded, exactly like a fresh scan.
type ScanReuseKeyInput struct {
	// BaseDigest is the resolved base image digest (manifest or index).
	BaseDigest string
	// Platforms is the build's platform set; order-insensitive.
	Platforms []Platform
	// AppRuntime and BunVersion select which embedded toolchain advisories
	// apply (see ports.ScanRequest).
	AppRuntime string
	BunVersion string
	// VEXExemptions, order-insensitive, each with its expiry AND whether it
	// is active as of Now: an exemption that expires between the recorded
	// scan and this build changes the key, so its CVE is counted again.
	VEXExemptions []VEXExemption
	Now           time.Time
	// FailOnUnfixed is the fixable-only vs strict policy.
	FailOnUnfixed bool
	// ScannerFingerprint is ports.ScanFingerprinter.ScanFingerprint: the
	// scanner's result-format version and embedded advisory snapshot id.
	ScannerFingerprint string
}

// ScanReuseKey is the hex sha256 over a canonical encoding of in.
func ScanReuseKey(in ScanReuseKeyInput) string {
	type vex struct {
		CVE     string `json:"cve"`
		Package string `json:"package"`
		Expires string `json:"expires"`
		Active  bool   `json:"active"`
	}
	platforms := make([]string, 0, len(in.Platforms))
	for _, p := range in.Platforms {
		platforms = append(platforms, p.String())
	}
	slices.Sort(platforms)
	platforms = slices.Compact(platforms)
	exemptions := make([]vex, 0, len(in.VEXExemptions))
	for _, ex := range in.VEXExemptions {
		exemptions = append(exemptions, vex{
			CVE:     strings.ToUpper(strings.TrimSpace(ex.CVE)),
			Package: ex.Package,
			Expires: ex.Expires.UTC().Format(time.RFC3339Nano),
			Active:  !ex.Expired(in.Now),
		})
	}
	slices.SortFunc(exemptions, func(a, b vex) int {
		if c := strings.Compare(a.CVE, b.CVE); c != 0 {
			return c
		}
		if c := strings.Compare(a.Package, b.Package); c != 0 {
			return c
		}
		return strings.Compare(a.Expires, b.Expires)
	})
	canonical, _ := json.Marshal(struct {
		V             int      `json:"v"`
		BaseDigest    string   `json:"base_digest"`
		Platforms     []string `json:"platforms"`
		AppRuntime    string   `json:"app_runtime"`
		BunVersion    string   `json:"bun_version"`
		VEX           []vex    `json:"vex"`
		FailOnUnfixed bool     `json:"fail_on_unfixed"`
		Scanner       string   `json:"scanner"`
	}{1, in.BaseDigest, platforms, in.AppRuntime, in.BunVersion, exemptions, in.FailOnUnfixed, in.ScannerFingerprint})
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// scanRecordSummary renders rec for the reuse prompt and log lines.
func scanRecordSummary(rec ports.ScanRecord) string {
	if rec.VulnerabilityCount == 0 {
		return "no vulnerabilities"
	}
	fixable := string(rec.MaxFixableSeverity)
	if fixable == "" {
		fixable = "none"
	}
	return fmt.Sprintf("%d vulnerabilities, max %s, max fixable %s, %d without a fix", rec.VulnerabilityCount, rec.MaxSeverity, fixable, rec.UnfixedCount)
}

// scanReuseCandidate decides, on Build's own goroutine and before any scan is
// dispatched, whether rec may replace this build's base-image scan. It returns
// rec when it may, nil otherwise, logging why at Info. The interactive
// confirmation (if any) happens here too, so it can never interleave with the
// concurrent build output.
func scanReuseCandidate(log *slog.Logger, opts BuildOptions, req BuildRequest, rec *ports.ScanRecord, key string, now time.Time) *ports.ScanRecord {
	if opts.ScanReuse == ScanReuseNever {
		return nil
	}
	if req.Output.Mode == OutputPush {
		// Defense in depth: the CLI never asks for reuse on a push, but a
		// release must never be gated on a cached answer whoever calls Build.
		log.Info("scan reuse not permitted for a registry push; scanning the base image fresh")
		return nil
	}
	if rec == nil || rec.InputKey == "" {
		log.Info("no reusable base image scan recorded in pokkum.lock; scanning fresh")
		return nil
	}
	if key == "" || rec.InputKey != key {
		log.Info("recorded base image scan does not match this build (base digest, platforms, runtime, Bun version, VEX exemptions, fail-on-unfixed policy or scanner version changed); scanning fresh")
		return nil
	}
	scannedAt, err := time.Parse(time.RFC3339, rec.ScannedAt)
	if err != nil {
		log.Info("recorded base image scan has an unreadable timestamp; scanning fresh", "scannedAt", rec.ScannedAt)
		return nil
	}
	age := now.Sub(scannedAt)
	if age < 0 || age >= ScanReuseMaxAge {
		log.Info("recorded base image scan is too old to reuse; scanning fresh", "scannedAt", rec.ScannedAt, "maxAge", ScanReuseMaxAge)
		return nil
	}
	if opts.ScanReuse == ScanReuseAsk {
		if opts.ConfirmScanReuse == nil || !opts.ConfirmScanReuse(ScanReuseOffer{Age: age, Summary: scanRecordSummary(*rec)}) {
			log.Info("recorded base image scan not reused (declined); scanning fresh")
			return nil
		}
	}
	return rec
}

// reusedScanResult turns a recorded scan back into the (ScanResult, error)
// pair a live Scanner.Scan would have returned, so it flows through the same
// gate handling in scanBaseImage. The threshold decision is the same
// ports.ThresholdExceeded call the scanner makes.
func reusedScanResult(target string, rec ports.ScanRecord, failOn Severity, failOnUnfixed bool) (ports.ScanResult, error) {
	res := ports.ScanResult{
		Target:             target,
		MaxSeverityFound:   rec.MaxSeverity,
		MaxFixableSeverity: rec.MaxFixableSeverity,
		MaxUnfixedSeverity: rec.MaxUnfixedSeverity,
		UnfixedCount:       rec.UnfixedCount,
		InputKey:           rec.InputKey,
	}
	for _, id := range rec.VEXApplied {
		res.ExemptedVulnerabilities = append(res.ExemptedVulnerabilities, ports.Vulnerability{ID: id})
	}
	if ports.ThresholdExceeded(rec.MaxFixableSeverity, rec.MaxUnfixedSeverity, failOn, failOnUnfixed) {
		return res, fmt.Errorf("reused scan of %s exceeds threshold %s (%s): %w", target, failOn, scanRecordSummary(rec), ErrVulnerabilityThresholdExceeded)
	}
	res.Passed = true
	return res, nil
}

// loadScanRecord reads this base's ScanRecord, treating a read error as "no
// record" (logged): a missing record only ever makes the gate stricter.
func loadScanRecord(ctx context.Context, log *slog.Logger, deps Deps, lockPath, digest string) *ports.ScanRecord {
	if deps.ScanRecords == nil || lockPath == "" {
		return nil
	}
	rec, err := deps.ScanRecords.LoadScanRecord(ctx, lockPath, digest)
	if err != nil {
		log.Warn("could not read the recorded base image scan from pokkum.lock; treating it as absent", "err", err)
		return nil
	}
	return rec
}
