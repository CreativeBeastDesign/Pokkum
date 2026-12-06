package ports

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Severity indicates the security risk level of a vulnerability.
type Severity string

const (
	SeverityLow      Severity = "low"
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

// Valid reports whether s is a recognized severity level.
func (s Severity) Valid() bool {
	switch Severity(strings.ToLower(string(s))) {
	case SeverityLow, SeverityMedium, SeverityHigh, SeverityCritical:
		return true
	default:
		return false
	}
}

// Rank returns a numerical ordering for severity comparison (higher = more severe).
func (s Severity) Rank() int {
	switch Severity(strings.ToLower(string(s))) {
	case SeverityLow:
		return 1
	case SeverityMedium:
		return 2
	case SeverityHigh:
		return 3
	case SeverityCritical:
		return 4
	default:
		return 0
	}
}

// ParseSeverity parses a string into a valid Severity.
func ParseSeverity(raw string) (Severity, error) {
	s := Severity(strings.ToLower(strings.TrimSpace(raw)))
	if !s.Valid() {
		return "", fmt.Errorf("invalid severity level %q: choose from low, medium, high, critical", raw)
	}
	return s, nil
}

// Vulnerability details a security advisory or CVE.
type Vulnerability struct {
	ID           string   `json:"id"`
	Severity     Severity `json:"severity"`
	Package      string   `json:"package"`
	Version      string   `json:"version"`
	FixedVersion string   `json:"fixed_version,omitempty"`
	Title        string   `json:"title"`
	Description  string   `json:"description,omitempty"`
	URL          string   `json:"url,omitempty"`
	Ecosystem    string   `json:"ecosystem,omitempty"`
}

// Fixable reports whether the advisory names a version that fixes it — the
// same notion as `trivy --ignore-unfixed`. A finding with no FixedVersion has
// no remedy a user can apply short of switching base images (e.g. a glibc
// CVE Debian has not patched), so by default it is reported but does not
// count toward --fail-on-cve; see ThresholdExceeded.
func (v Vulnerability) Fixable() bool {
	return strings.TrimSpace(v.FixedVersion) != ""
}

// ThresholdExceeded is the one --fail-on-cve decision, shared by a live scan
// (the scanner adapter), a reused recorded scan, and the offline/hermetic
// cached-audit path, so the three can never disagree about what fails.
//
// maxFixable and maxUnfixed are the highest severities among the findings
// that COUNT toward the threshold (i.e. after VEX exemptions), split by
// Vulnerability.Fixable; "" means there were none. By default only fixable
// findings can exceed the threshold (policy "B", the same contract as
// `trivy --ignore-unfixed`); failOnUnfixed restores the strict behaviour
// where any counted finding at or above failOn fails.
func ThresholdExceeded(maxFixable, maxUnfixed, failOn Severity, failOnUnfixed bool) bool {
	if maxFixable.Rank() > 0 && maxFixable.Rank() >= failOn.Rank() {
		return true
	}
	return failOnUnfixed && maxUnfixed.Rank() > 0 && maxUnfixed.Rank() >= failOn.Rank()
}

// ScanRequest specifies parameters for vulnerability scanning.
type ScanRequest struct {
	// Target is an image reference, tarball path, or project directory.
	Target string `json:"target"`

	// FailOn sets the minimum severity threshold that causes Scan to fail.
	FailOn Severity `json:"fail_on"`

	// FailOnUnfixed makes findings with no FixedVersion count toward FailOn.
	// False (the default) counts only fixable findings — see
	// ThresholdExceeded. Unfixed findings are reported either way.
	FailOnUnfixed bool `json:"fail_on_unfixed,omitempty"`

	// ToolchainOnly restricts scanning to embedded runtime & dependency advisories.
	ToolchainOnly bool `json:"toolchain_only"`

	// AppRuntime is the application runtime of the build this scan gates
	// ("bun" or "node"; see AppRuntime in runtime.go). It keys which
	// embedded toolchain advisories can apply to the produced image: a
	// --runtime=node image ships no Bun at all, so reporting Bun advisories
	// against it would be a false claim. Empty means bun — the default, and
	// the correct assumption for every standalone `pokkum scan` invocation,
	// which has no build request to read a runtime from.
	AppRuntime string `json:"app_runtime,omitempty"`

	// BunVersion is the Bun runtime version the scanned build embeds
	// (--bun-version). For a project directory, empty means
	// DefaultBunVersion, which is what a build without --bun-version ships.
	// For an image or tarball target, empty means no Bun runtime is checked
	// beyond any Bun the image itself contains; a build gate, which scans the
	// base image the runtime is later layered onto, must set it or the
	// runtime its image ships is never checked. Ignored when AppRuntime is
	// "node".
	BunVersion string `json:"bun_version,omitempty"`

	// Offline disables remote vulnerability database lookups (OSV.dev).
	Offline bool `json:"offline"`

	// AllowIncomplete permits Scan to report success even when an OSV.dev
	// lookup failed partway through (e.g. a network blip) and coverage is
	// therefore reduced. Without it, Scan fails closed on incompleteness —
	// a scan that silently degrades to "0 vulnerabilities found" because a
	// query failed, rather than because nothing was there, is a false
	// clean bill of health, worse than no scan at all. Not needed with
	// Offline, which is an intentional, expected reduction in coverage.
	AllowIncomplete bool `json:"allow_incomplete"`

	// VEXExemptions lists CVEs that must not count toward FailOn's
	// threshold decision — see VEXExemption's doc comment. A vulnerability
	// matched by an exemption is moved to ScanResult.ExemptedVulnerabilities
	// rather than silently dropped, so exemptions stay auditable in output.
	VEXExemptions []VEXExemption `json:"vex_exemptions,omitempty"`

	// Now is the real current time, used only to evaluate whether a
	// VEXExemption has expired — see VEXExemption.Expired's doc comment for
	// why this is real wall-clock time, not SOURCE_DATE_EPOCH. The caller
	// supplies it explicitly rather than Scan calling time.Now() itself, so
	// this stays unit-testable.
	Now time.Time `json:"-"`
}

// ScanResult contains the discovered security vulnerabilities.
type ScanResult struct {
	Target              string          `json:"target"`
	Vulnerabilities     []Vulnerability `json:"vulnerabilities"`
	ToolchainAdvisories []Vulnerability `json:"toolchain_advisories"`
	Passed              bool            `json:"passed"`
	MaxSeverityFound    Severity        `json:"max_severity_found"`

	// Incomplete is true if one or more OSV.dev lookups failed partway
	// through the scan (network error, API error), reducing real coverage
	// below what a clean scan would have checked. See Warnings for which
	// lookups failed. A Passed:true, Incomplete:true result must not be
	// read the same as a genuinely clean scan.
	Incomplete bool `json:"incomplete,omitempty"`

	// Warnings lists non-fatal problems encountered during the scan (e.g.
	// which specific OSV.dev query failed and why).
	Warnings []string `json:"warnings,omitempty"`

	// ExemptedVulnerabilities lists vulnerabilities that matched an active
	// (non-expired) ScanRequest.VEXExemptions entry and were therefore
	// excluded from the FailOn threshold decision. Never silently dropped —
	// still reported here, and MaxSeverityFound/Passed only reflect the
	// non-exempted set.
	ExemptedVulnerabilities []Vulnerability `json:"exempted_vulnerabilities,omitempty"`

	// MaxFixableSeverity and MaxUnfixedSeverity split MaxSeverityFound by
	// Vulnerability.Fixable, over the same counted (non-exempted) set. ""
	// means no counted finding of that kind — unlike MaxSeverityFound, which
	// has always defaulted to "low" for an empty result.
	MaxFixableSeverity Severity `json:"max_fixable_severity,omitempty"`
	MaxUnfixedSeverity Severity `json:"max_unfixed_severity,omitempty"`

	// UnfixedCount is how many counted findings have no FixedVersion.
	UnfixedCount int `json:"unfixed_count,omitempty"`

	// InputKey is the scan-reuse key of the inputs this result was computed
	// from (see core.ScanReuseKey). Set by the build pipeline, not by the
	// scanner, before the result is recorded in pokkum.lock; empty for a
	// standalone `pokkum scan` and for an incomplete scan, which is never
	// eligible for reuse.
	InputKey string `json:"input_key,omitempty"`
}

// Record is the summary of r that pokkum.lock keeps alongside the legacy
// last_scanned_at/vulnerabilities_count/max_severity trio.
func (r ScanResult) Record() *ScanRecord {
	rec := &ScanRecord{
		VulnerabilityCount: len(r.Vulnerabilities) + len(r.ToolchainAdvisories),
		MaxSeverity:        r.MaxSeverityFound,
		MaxFixableSeverity: r.MaxFixableSeverity,
		MaxUnfixedSeverity: r.MaxUnfixedSeverity,
		UnfixedCount:       r.UnfixedCount,
		InputKey:           r.InputKey,
	}
	seen := make(map[string]bool, len(r.ExemptedVulnerabilities))
	for _, v := range r.ExemptedVulnerabilities {
		if !seen[v.ID] {
			seen[v.ID] = true
			rec.VEXApplied = append(rec.VEXApplied, v.ID)
		}
	}
	slices.Sort(rec.VEXApplied)
	return rec
}

// ScanRecord is the per-base scan summary pokkum.lock records (as the
// "scan" object of a BaseLockEntry) and carries back onto BaseImage.
//
// Its PRESENCE is meaningful: a lock written before it existed has only
// max_severity, which cannot tell fixable from unfixed findings, so the
// offline/hermetic gate treats a missing record conservatively (strict).
type ScanRecord struct {
	// MaxFixableSeverity / MaxUnfixedSeverity: see the ScanResult fields of
	// the same names. "" means none.
	MaxFixableSeverity Severity `json:"max_fixable_severity,omitempty"`
	MaxUnfixedSeverity Severity `json:"max_unfixed_severity,omitempty"`
	UnfixedCount       int      `json:"unfixed_count,omitempty"`

	// InputKey is the scan-reuse key (ScanResult.InputKey). Empty means the
	// recorded scan may not be reused.
	InputKey string `json:"input_key,omitempty"`

	// VEXApplied is the sorted, de-duplicated list of CVE IDs that VEX
	// exemptions removed from the threshold decision. A reused scan must
	// stamp exactly the dev.pokkum.vex-exemptions label a fresh one would.
	VEXApplied []string `json:"vex_applied,omitempty"`

	// ScannedAt is when the scan ran (RFC3339, real wall-clock time — it
	// decides whether the record is fresh enough to reuse, never an image
	// byte).
	ScannedAt string `json:"scanned_at,omitempty"`

	// VulnerabilityCount is the total number of findings, exempted ones
	// included (ScanResult.Vulnerabilities and ToolchainAdvisories hold every
	// finding; ExemptedVulnerabilities is a subset of them) — the same count
	// as BaseLockEntry.VulnerabilitiesCount.
	VulnerabilityCount int `json:"vulnerability_count,omitempty"`

	// MaxSeverity is ScanResult.MaxSeverityFound.
	MaxSeverity Severity `json:"max_severity,omitempty"`
}

// ScanRecordStore persists ScanRecords in pokkum.lock. Records are keyed by
// the base image DIGEST: a scan result is a property of the image content,
// so every lock entry pinned to that digest gets it, and a re-pinned entry
// (new digest) can never inherit a record from different content.
//
// Load returns (nil, nil) when the lockfile or a record for digest does not
// exist — including a lock written before records existed.
type ScanRecordStore interface {
	LoadScanRecord(ctx context.Context, lockfilePath, digest string) (*ScanRecord, error)
	SaveScanRecord(ctx context.Context, lockfilePath, digest string, rec ScanRecord) error
}

// ScanFingerprinter is implemented by a Scanner whose results can be reused
// across builds. ScanFingerprint identifies everything inside the scanner
// that determines a result for fixed inputs — its result-format version and
// the embedded advisory snapshot — so a scanner upgrade invalidates every
// recorded scan. A Scanner that does not implement it is never reused.
type ScanFingerprinter interface {
	ScanFingerprint() string
}

// Scanner scans container images, tarballs, or toolchain versions for CVEs and advisories.
type Scanner interface {
	Scan(ctx context.Context, req ScanRequest) (ScanResult, error)
}
