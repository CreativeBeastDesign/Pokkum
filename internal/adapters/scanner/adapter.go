package scanner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/registryutils"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/scannerutils"
	"github.com/CreativeBeastDesign/pokkum/internal/adapters/sveltekitutils"
	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

var _ ports.Scanner = (*Adapter)(nil)

// Adapter implements ports.Scanner.
const defaultOSVBaseURL = "https://api.osv.dev"

type Adapter struct {
	logger *slog.Logger
	client *http.Client

	// osvBaseURL is the OSV.dev API base, overridable in tests so
	// queryOSVBatch can be exercised against a local mock server instead of
	// the real network.
	osvBaseURL string

	mu    sync.Mutex
	cache map[string][]ports.Vulnerability

	// records memoises full OSV records by id+modified (see fullRecord):
	// one CVE matches every binary built from a source package, and every
	// platform of a multi-arch build, so it is fetched once per process.
	recMu   sync.Mutex
	records map[string]osvVulnRecord
}

// NewAdapter constructs a Scanner Adapter.
func NewAdapter(logger *slog.Logger) *Adapter {
	if logger == nil {
		logger = slog.Default()
	}
	return &Adapter{
		logger:     logger,
		client:     &http.Client{Timeout: 10 * time.Second},
		osvBaseURL: defaultOSVBaseURL,
		cache:      make(map[string][]ports.Vulnerability),
		records:    make(map[string]osvVulnRecord),
	}
}

// Scan scans an image reference, tarball, or directory for security vulnerabilities and toolchain advisories.
func (s *Adapter) Scan(ctx context.Context, req ports.ScanRequest) (ports.ScanResult, error) {
	if req.FailOn == "" {
		req.FailOn = ports.SeverityCritical
	}
	if !req.FailOn.Valid() {
		return ports.ScanResult{}, fmt.Errorf("scanner: invalid fail-on severity %q: %w", req.FailOn, core.ErrInvalidRequest)
	}

	var (
		vulnerabilities     []ports.Vulnerability
		toolchainAdvisories []ports.Vulnerability
		incomplete          bool
		warnings            []string
		// toolchainResolved records whether a real toolchain check actually
		// ran against a resolved version — as opposed to producing no
		// advisories because it never got to look. "Found nothing" and "could
		// not check" are different answers and must not share a representation;
		// conflating them (via len(toolchainAdvisories) == 0) is what made the
		// scanner report a placeholder advisory for a healthy project.
		toolchainResolved bool
	)

	target := strings.TrimSpace(req.Target)
	if target == "" {
		target = "."
	}

	// Determine target type: directory or container image/tarball
	info, statErr := os.Stat(target)
	isDir := statErr == nil && info.IsDir()

	if isDir {
		// 1. Directory scan: toolchain and project dependencies
		tAdvisories, toolchainIncomplete, err := s.scanProjectToolchain(ctx, req.AppRuntime, requestedBunVersion(req), target, req.Offline)
		if err == nil {
			toolchainAdvisories = append(toolchainAdvisories, tAdvisories...)
			// A real @sveltejs/kit version was resolved and checked against the
			// embedded advisories. Whatever that produced — including nothing —
			// is the true answer for this project.
			toolchainResolved = true
		} else {
			// The toolchain version could not be resolved (no readable
			// package.json). That is reduced coverage, and it is reported as
			// such below rather than papered over with a placeholder finding.
			s.logger.WarnContext(ctx, "scanner: could not resolve the project's toolchain version; toolchain advisories were not checked", "target", target, "err", err)
		}
		if toolchainIncomplete {
			incomplete = true
			warnings = append(warnings, "toolchain (@sveltejs/kit) OSV lookup failed, coverage reduced")
		}

		switch {
		case req.ToolchainOnly:
			// Caller asked for toolchain advisories only; nothing was skipped
			// against their intent, so the result is not incomplete.
		case req.Offline:
			// --offline skips the dependency lookup entirely. That is the point
			// of the flag, but the result must still say so: without this the
			// scan reported Passed with zero vulnerabilities and Incomplete
			// unset, which is indistinguishable from "scanned everything and
			// found nothing". On a project with six real CVEs that reads as a
			// clean bill of health — a security control reporting success while
			// doing nothing, which is the failure mode this codebase keeps
			// finding. Marking it incomplete lets a CI gate tell the two apart;
			// the fail-closed exemption for --offline below is deliberate and
			// unchanged, since air-gapped scanning is a supported workflow.
			incomplete = true
			warnings = append(warnings, "project dependency OSV lookup skipped (--offline), coverage reduced: no dependency CVEs were checked")
			s.logger.WarnContext(ctx, "scanner: project dependency scan skipped because --offline is set; no dependency CVEs were checked", "target", target)
		default:
			dirVulns, err := s.scanProjectDependencies(ctx, target)
			if err == nil {
				vulnerabilities = append(vulnerabilities, dirVulns...)
			} else {
				incomplete = true
				warnings = append(warnings, fmt.Sprintf("project dependency OSV lookup failed, coverage reduced: %v", err))
				s.logger.WarnContext(ctx, "scanner: project dependency OSV lookup failed, scan is incomplete", "target", target, "err", err)
			}
		}
	} else {
		// 2. Container image or tarball scan
		imgVulns, imgToolchain, imgIncomplete, err := s.scanImageOrTarball(ctx, target, req.Offline)
		if err != nil {
			incomplete = true
			warnings = append(warnings, fmt.Sprintf("image/tarball scan failed for %s: %v", target, err))
			s.logger.DebugContext(ctx, "scanner: fallback to embedded advisories", "target", target, "err", err)
		}
		if imgIncomplete {
			incomplete = true
			warnings = append(warnings, fmt.Sprintf("image/tarball OS-package OSV lookup failed, coverage reduced for %s", target))
		}
		vulnerabilities = append(vulnerabilities, imgVulns...)
		toolchainAdvisories = append(toolchainAdvisories, imgToolchain...)
		// A build gate scans the BASE image, which does not contain the Bun
		// runtime the build layers on top of it. When the caller names that
		// runtime version, check it too, or the runtime the image actually
		// ships is never checked at all. Gated by AppRuntime like every other
		// requested-runtime check: a node image ships no Bun.
		if req.BunVersion != "" {
			toolchainAdvisories = append(toolchainAdvisories, s.checkEmbeddedAdvisories(req.AppRuntime, req.BunVersion, "")...)
		}
		toolchainAdvisories = dedupeAdvisories(toolchainAdvisories)
		if err == nil {
			// The image/tarball scan ran; its toolchain result (including an
			// empty one) is the real answer for this artifact.
			toolchainResolved = true
		}
	}

	// An unresolvable toolchain version is reduced coverage, not a finding.
	//
	// This used to append checkEmbeddedAdvisories(..., "2.2.0") — a hardcoded
	// version literal chosen to be older than the embedded kit advisory's
	// FixedVersion — whenever no toolchain advisory had been produced, so that
	// "there's always a fallback advisory". Two things were wrong with it.
	//
	// First the condition: it fired on len(toolchainAdvisories) == 0, which is
	// also what a perfectly successful scan of an up-to-date project looks
	// like. A real field test on a project running @sveltejs/kit 2.68.0 got
	// back a medium advisory against "@sveltejs/kit 2.2.0" — a version that
	// project has never had — because the genuine check correctly found
	// nothing. Online the real OSV results masked it; offline it was the only
	// advisory reported, so `scan --offline` was simultaneously honest about
	// coverage (incomplete: true) and wrong about findings.
	//
	// Second the substance: emitting a placeholder version as a real finding in
	// a security report is fabricated data in a success path, which this
	// codebase forbids outright. When the toolchain version cannot be resolved
	// the honest answer is "not checked" — the scanner already has machinery
	// for exactly that, so use it and let the existing fail-closed rules decide
	// what an incomplete scan means for the caller.
	if !toolchainResolved {
		incomplete = true
		warnings = append(warnings, "toolchain (@sveltejs/kit) version could not be resolved, coverage reduced: no toolchain advisories were checked")
	}

	if req.Offline && toolchainResolved {
		warnings = append(warnings, fmt.Sprintf("toolchain advisories checked against the embedded snapshot from %s only; advisories published since then are not included", embeddedSnapshot.Snapshot))
	}

	allFound := append([]ports.Vulnerability{}, vulnerabilities...)
	allFound = append(allFound, toolchainAdvisories...)

	maxSev := ports.SeverityLow
	var maxFixable, maxUnfixed ports.Severity
	var exempted []ports.Vulnerability
	var unfixedCount, overFixable, overUnfixed int

	for _, adv := range allFound {
		if activeVEXExemption(adv, req.VEXExemptions, req.Now) {
			exempted = append(exempted, adv)
			continue
		}
		if adv.Severity.Rank() > maxSev.Rank() {
			maxSev = adv.Severity
		}
		over := adv.Severity.Rank() >= req.FailOn.Rank()
		if adv.Fixable() {
			if adv.Severity.Rank() > maxFixable.Rank() {
				maxFixable = adv.Severity
			}
			if over {
				overFixable++
			}
			continue
		}
		unfixedCount++
		if adv.Severity.Rank() > maxUnfixed.Rank() {
			maxUnfixed = adv.Severity
		}
		if over {
			overUnfixed++
		}
	}
	// One decision, shared with the build pipeline's reused-scan and
	// offline cached-audit paths: by default only findings that HAVE a fix
	// count (policy "B", `trivy --ignore-unfixed`); FailOnUnfixed restores
	// the strict gate. Unfixed findings stay in Vulnerabilities either way.
	failed := ports.ThresholdExceeded(maxFixable, maxUnfixed, req.FailOn, req.FailOnUnfixed)

	res := ports.ScanResult{
		Target:                  target,
		Vulnerabilities:         vulnerabilities,
		ToolchainAdvisories:     toolchainAdvisories,
		Passed:                  !failed,
		MaxSeverityFound:        maxSev,
		Incomplete:              incomplete,
		Warnings:                warnings,
		ExemptedVulnerabilities: exempted,
		MaxFixableSeverity:      maxFixable,
		MaxUnfixedSeverity:      maxUnfixed,
		UnfixedCount:            unfixedCount,
	}

	if failed {
		if req.FailOnUnfixed {
			return res, fmt.Errorf("scanner: %d vulnerability(ies) exceed threshold %s (%d of them with no available fix, counted because of --fail-on-unfixed): %w", overFixable+overUnfixed, req.FailOn, overUnfixed, core.ErrVulnerabilityThresholdExceeded)
		}
		return res, fmt.Errorf("scanner: %d fixable vulnerability(ies) exceed threshold %s: %w", overFixable, req.FailOn, core.ErrVulnerabilityThresholdExceeded)
	}
	if overUnfixed > 0 {
		s.logger.WarnContext(ctx, "scanner: vulnerabilities with no available fix are at or above the threshold but do not fail it (pass --fail-on-unfixed to count them)",
			"target", target, "unfixed", overUnfixed, "threshold", req.FailOn, "maxUnfixedSeverity", maxUnfixed)
	}

	// A scan that silently degraded to "0 vulnerabilities" because a
	// lookup failed, rather than because nothing was there, must not
	// report Passed without qualification — that is a false clean bill of
	// health. Fail closed unless the caller explicitly opted in to
	// best-effort results, or this was an intentional --offline scan
	// (where reduced coverage is expected, not a failure).
	if incomplete && !req.Offline && !req.AllowIncomplete {
		res.Passed = false
		return res, fmt.Errorf("scanner: %s: %w", strings.Join(warnings, "; "), core.ErrScanIncomplete)
	}

	return res, nil
}

// activeVEXExemption reports whether adv is covered by a non-expired entry
// in exemptions as of now. An exemption that matches but has expired does
// NOT exempt — the CVE counts toward the threshold again, which is the
// entire point of a mandatory expiry (see ports.VEXExemption's doc comment).
func activeVEXExemption(adv ports.Vulnerability, exemptions []ports.VEXExemption, now time.Time) bool {
	for _, ex := range exemptions {
		if ex.Matches(adv) && !ex.Expired(now) {
			return true
		}
	}
	return false
}

func (s *Adapter) scanProjectToolchain(ctx context.Context, appRuntime, bunVer, projectDir string, offline bool) ([]ports.Vulnerability, bool, error) {
	pkgJSON, err := sveltekitutils.ReadPackageJSON(projectDir)
	if err != nil {
		return nil, false, err
	}

	kitVer := sveltekitutils.ResolveVersion(projectDir, "@sveltejs/kit", pkgJSON)

	var advisories []ports.Vulnerability
	incomplete := false
	if !offline {
		// Live OSV results come first so that, for an advisory also present
		// in the embedded snapshot, the fresher record is the one kept.
		remote, err := s.queryOSV(ctx, "@sveltejs/kit", kitVer, "npm")
		if err == nil {
			advisories = append(advisories, remote...)
		} else {
			incomplete = true
			s.logger.WarnContext(ctx, "scanner: toolchain OSV lookup failed, scan is incomplete", "err", err)
		}
	}
	advisories = append(advisories, s.checkEmbeddedAdvisories(appRuntime, bunVer, kitVer)...)

	return dedupeAdvisories(advisories), incomplete, nil
}

// requestedBunVersion is the Bun runtime version a scan should check:
// the one the caller says the build embeds, else the default a build
// without --bun-version gets.
func requestedBunVersion(req ports.ScanRequest) string {
	if v := strings.TrimSpace(req.BunVersion); v != "" {
		return v
	}
	return ports.DefaultBunVersion
}

// dedupeAdvisories drops repeats of the same advisory against the same
// package and version, keeping the first. The embedded snapshot carries real
// advisory IDs, so an online scan sees most @sveltejs/kit advisories twice:
// once from OSV and once from the snapshot.
func dedupeAdvisories(in []ports.Vulnerability) []ports.Vulnerability {
	seen := make(map[string]bool, len(in))
	out := in[:0:0]
	for _, v := range in {
		key := v.ID + "\x00" + v.Package + "\x00" + cleanVersion(v.Version)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
	}
	return out
}

func (s *Adapter) scanProjectDependencies(ctx context.Context, projectDir string) ([]ports.Vulnerability, error) {
	pkgs, err := scannerutils.ExtractProjectDependencies(projectDir)
	if err != nil {
		return nil, err
	}

	var queries []osvQueryItem
	for _, p := range pkgs {
		v := cleanVersion(p.Version)
		if v != "" {
			queries = append(queries, osvQueryItem{
				Package: osvPackageItem{Name: p.Name, Ecosystem: "npm"},
				Version: v,
			})
		}
	}

	if len(queries) == 0 {
		return nil, nil
	}

	return s.queryOSVBatch(ctx, queries)
}

func (s *Adapter) scanImageOrTarball(ctx context.Context, target string, offline bool) ([]ports.Vulnerability, []ports.Vulnerability, bool, error) {
	s.mu.Lock()
	if cached, ok := s.cache[target]; ok {
		s.mu.Unlock()
		return cached, nil, false, nil
	}
	s.mu.Unlock()

	var (
		img v1.Image
		err error
	)

	if _, statErr := os.Stat(target); statErr == nil || strings.HasSuffix(target, ".tar") {
		img, err = tarball.ImageFromPath(target, nil)
		if err != nil {
			return nil, nil, false, fmt.Errorf("loading tarball %s: %w", target, err)
		}
	} else {
		ref, parseErr := name.ParseReference(target, name.WeakValidation)
		if parseErr != nil {
			return nil, nil, false, fmt.Errorf("parsing image reference %s: %w", target, parseErr)
		}
		kc, kerr := registryutils.ResolveKeychain("")
		if kerr != nil {
			return nil, nil, false, fmt.Errorf("resolving registry auth: %w", kerr)
		}
		desc, getErr := remote.Get(ref, remote.WithContext(ctx), remote.WithAuthFromKeychain(kc))
		if getErr != nil {
			return nil, nil, false, fmt.Errorf("fetching remote image %s: %w", target, getErr)
		}
		img, err = desc.Image()
		if err != nil {
			return nil, nil, false, fmt.Errorf("resolving image from descriptor for %s: %w", target, err)
		}
	}

	packages, _, err := scannerutils.ExtractImagePackages(ctx, img)
	if err != nil {
		return nil, nil, false, fmt.Errorf("extracting packages from image %s: %w", target, err)
	}

	var queries []osvQueryItem
	for _, p := range packages {
		if p.Ecosystem != "" && p.Version != "" {
			name, version := p.OSVQuery()
			queries = append(queries, osvQueryItem{
				Package:  osvPackageItem{Name: name, Ecosystem: p.Ecosystem},
				Version:  version,
				reportAs: p.Name,
				reportV:  p.Version,
			})
		}
	}

	var vulns []ports.Vulnerability
	incomplete := false
	if !offline && len(queries) > 0 {
		discovered, err := s.queryOSVBatch(ctx, queries)
		if err == nil {
			vulns = append(vulns, discovered...)
		} else {
			incomplete = true
			s.logger.WarnContext(ctx, "scanner: osv batch query failed, scan is incomplete", "err", err)
		}
	}

	// Toolchain advisories from embedded checks on the packages discovered.
	// appRuntime is deliberately passed as "bun" (i.e. ungated) here: these
	// packages were positively OBSERVED inside the image being scanned, and
	// evidence of presence beats whatever runtime the build requested — see
	// checkEmbeddedAdvisories' doc comment.
	var toolchainAdvisories []ports.Vulnerability
	for _, p := range packages {
		if p.Name == "bun" || p.Name == "@sveltejs/kit" {
			toolchainAdvisories = append(toolchainAdvisories, s.checkEmbeddedAdvisories(string(ports.RuntimeBun), p.Version, p.Version)...)
		}
	}

	// Only cache a complete result — caching an incomplete one would make a
	// transient network failure permanently sticky for the process
	// lifetime, silently hiding real findings from every scan after it.
	if !incomplete {
		s.mu.Lock()
		s.cache[target] = vulns
		s.mu.Unlock()
	}

	return vulns, toolchainAdvisories, incomplete, nil
}

// checkEmbeddedAdvisories matches the embedded advisory list against the
// given toolchain versions. appRuntime keys which runtime advisories can
// apply at all (the second dimension the --runtime flag introduced): a
// "node" build ships no Bun anywhere in the produced image, so a Bun
// advisory reported against it would be a false claim — the advisory's
// subject simply is not present. Empty appRuntime means bun, matching
// ports.ScanRequest.AppRuntime's documented default and every pre-existing
// caller. An advisory for a package the scan positively OBSERVED (e.g. a
// "bun" package found inside an image's own metadata — see
// scanImageOrTarball) is deliberately NOT gated by this: evidence of
// presence beats the requested runtime, so those call sites pass "bun".
func (s *Adapter) checkEmbeddedAdvisories(appRuntime, bunVer, kitVer string) []ports.Vulnerability {
	var matches []ports.Vulnerability
	for _, adv := range embeddedSnapshot.Advisories {
		var v string
		switch adv.Package {
		case "bun":
			if appRuntime == string(ports.RuntimeNode) {
				continue
			}
			v = bunVer
		case "@sveltejs/kit":
			v = kitVer
		default:
			continue
		}
		if fixed, ok := adv.affects(v); ok {
			matches = append(matches, adv.vulnerability(v, fixed))
		}
	}
	return matches
}

type osvPackageItem struct {
	Name      string `json:"name"`
	Ecosystem string `json:"ecosystem"`
}

type osvQueryItem struct {
	Package osvPackageItem `json:"package"`
	Version string         `json:"version,omitempty"`

	// reportAs/reportV name the package a finding is reported against when
	// it differs from the queried one: an OS binary package ("libssl3") is
	// queried under its source ("openssl"), but the image contains, and
	// trivy and the SBOM name, the binary. Empty means the query's own.
	reportAs string
	reportV  string
}

type osvBatchRequest struct {
	Queries []osvQueryItem `json:"queries"`
}

type osvBatchResponse struct {
	Results []struct {
		Vulns []osvVulnRecord `json:"vulns"`
	} `json:"results"`
}

type osvVulnRecord struct {
	ID               string              `json:"id"`
	Modified         string              `json:"modified,omitempty"`
	Summary          string              `json:"summary"`
	Details          string              `json:"details"`
	DatabaseSpecific map[string]any      `json:"database_specific"`
	Severity         []osvSeverityRecord `json:"severity"`
	Affected         []osvAffectedRecord `json:"affected"`
}

type osvSeverityRecord struct {
	Type  string `json:"type"`
	Score string `json:"score"`
}

type osvAffectedRecord struct {
	Package           osvPackageItem `json:"package"`
	Ranges            []osvRange     `json:"ranges"`
	EcosystemSpecific map[string]any `json:"ecosystem_specific,omitempty"`
}

type osvRange struct {
	Type   string     `json:"type"`
	Events []osvEvent `json:"events"`
}

type osvEvent struct {
	Introduced string `json:"introduced,omitempty"`
	Fixed      string `json:"fixed,omitempty"`
}

func (s *Adapter) queryOSVBatch(ctx context.Context, queries []osvQueryItem) ([]ports.Vulnerability, error) {
	if len(queries) == 0 {
		return nil, nil
	}

	const batchLimit = 500
	var allVulns []ports.Vulnerability

	for i := 0; i < len(queries); i += batchLimit {
		end := i + batchLimit
		if end > len(queries) {
			end = len(queries)
		}
		chunk := queries[i:end]

		reqPayload := osvBatchRequest{Queries: chunk}
		body, err := json.Marshal(reqPayload)
		if err != nil {
			return nil, err
		}

		httpReq, err := http.NewRequestWithContext(ctx, "POST", s.osvBaseURL+"/v1/querybatch", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")

		resp, err := s.client.Do(httpReq)
		if err != nil {
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("osv querybatch api status %d", resp.StatusCode)
		}

		respBytes, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}

		var batchRes osvBatchResponse
		if err := json.Unmarshal(respBytes, &batchRes); err != nil {
			return nil, err
		}

		if err := s.prefetchRecords(ctx, batchRes); err != nil {
			return nil, err
		}

		for qIdx, res := range batchRes.Results {
			if qIdx >= len(chunk) {
				break
			}
			//nolint:gosec // G602 false positive: the `qIdx >= len(chunk)` guard
			// directly above bounds this index, which gosec's taint analysis does
			// not follow. Excluded at this site rather than disabling G602
			// repo-wide, where it could catch a genuine unguarded index.
			query := chunk[qIdx]
			for _, thin := range res.Vulns {
				// querybatch returns only {id, modified} per match: severity,
				// affected ranges and summary exist only on the full record.
				v, err := s.fullRecord(ctx, thin)
				if err != nil {
					return nil, err
				}
				sev := severityFor(v, query.Package)
				fixed := extractFixedVersion(v, query.Package.Name, query.Package.Ecosystem)
				title := v.Summary
				if title == "" {
					title = v.ID
				}
				pkg, ver := query.Package.Name, query.Version
				if query.reportAs != "" {
					pkg, ver = query.reportAs, query.reportV
				}
				allVulns = append(allVulns, ports.Vulnerability{
					ID:           v.ID,
					Severity:     sev,
					Package:      pkg,
					Version:      ver,
					FixedVersion: fixed,
					Title:        title,
					Description:  v.Details,
					URL:          fmt.Sprintf("https://osv.dev/vulnerability/%s", v.ID),
					Ecosystem:    query.Package.Ecosystem,
				})
			}
		}
	}

	return allVulns, nil
}

func (s *Adapter) queryOSV(ctx context.Context, pkgName, version, ecosystem string) ([]ports.Vulnerability, error) {
	if version == "" {
		return nil, nil
	}
	if ecosystem == "" {
		ecosystem = "npm"
	}
	return s.queryOSVBatch(ctx, []osvQueryItem{
		{
			Package: osvPackageItem{Name: pkgName, Ecosystem: ecosystem},
			Version: cleanVersion(version),
		},
	})
}

func parseOSVSeverity(v osvVulnRecord) ports.Severity {
	if v.DatabaseSpecific != nil {
		if raw, ok := v.DatabaseSpecific["severity"].(string); ok {
			switch strings.ToUpper(raw) {
			case "CRITICAL":
				return ports.SeverityCritical
			case "HIGH":
				return ports.SeverityHigh
			case "MODERATE", "MEDIUM":
				return ports.SeverityMedium
			case "LOW":
				return ports.SeverityLow
			}
		}
	}

	if sev, ok := cvssSeverity(v.Severity); ok {
		return sev
	}

	for _, sRecord := range v.Severity {
		if sRecord.Score != "" {
			if score, err := strconv.ParseFloat(sRecord.Score, 64); err == nil {
				if score >= 9.0 {
					return ports.SeverityCritical
				}
				if score >= 7.0 {
					return ports.SeverityHigh
				}
				if score >= 4.0 {
					return ports.SeverityMedium
				}
				return ports.SeverityLow
			}
		}
	}

	return ports.SeverityMedium
}

// extractFixedVersion returns the first fixed event of the affected entry for
// pkgName in ecosystem. Matching the ecosystem matters for distro records: one
// DEBIAN-CVE record lists openssl for Debian:12, :13 and :14 with a different
// fix each, and a name-only match reported Debian 13's fix for a Debian 12
// package. An empty ecosystem on either side matches any.
func extractFixedVersion(v osvVulnRecord, pkgName, ecosystem string) string {
	for _, aff := range v.Affected {
		if aff.Package.Name != "" && aff.Package.Name != pkgName {
			continue
		}
		if !sameEcosystem(aff.Package.Ecosystem, ecosystem) {
			continue
		}
		for _, r := range aff.Ranges {
			for _, ev := range r.Events {
				if ev.Fixed != "" {
					return ev.Fixed
				}
			}
		}
	}
	return ""
}

func cleanVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "^")
	v = strings.TrimPrefix(v, "~")
	v = strings.TrimPrefix(v, ">=")
	v = strings.TrimPrefix(v, "<=")
	v = strings.TrimPrefix(v, "=")
	v = strings.TrimPrefix(v, "v")
	return v
}

func isVersionOlderThan(v, fixed string) bool {
	v = cleanVersion(v)
	fixed = cleanVersion(fixed)
	if v == "" || fixed == "" {
		return false
	}
	return compareVersions(v, fixed) < 0
}

// compareVersions performs a dot-segment-wise, numeric-aware comparison of
// two already-cleaned version strings (see cleanVersion), returning -1, 0,
// or 1 depending on whether v is older than, equal to, or newer than fixed.
//
// Unlike a plain byte-wise string compare, each '.'-delimited segment of
// the NUMERIC core is compared as an integer whenever both sides parse as
// one, so width differences ("1.9.0" vs "1.10.0") compare correctly instead
// of lexicographically. A version with fewer core segments than the other
// is padded with implicit trailing zeros ("1.2" == "1.2.0"), matching
// ordinary semantic-version comparison.
//
// A trailing "-suffix" (a semver pre-release tag such as "-beta", or a
// distro build/package revision such as Debian/Ubuntu's "-1ubuntu4") is
// split off the numeric core before the core comparison runs. If the
// numeric cores are equal, a version carrying a suffix is treated as OLDER
// than the bare numeric version with no suffix. That is correct per semver
// for pre-release tags ("a pre-release version precedes the associated
// normal version", semver.org #11) and is a deliberately conservative
// choice for unrecognized distro-style suffixes: this is a CVE gate, so
// when the exact meaning of a suffix can't be determined, treating the
// suffixed build as still-vulnerable (rather than silently trusting an
// unfamiliar suffix format to mean "already patched") is the fail-safe
// direction. A false positive here costs a human a few seconds re-reading a
// report; a false negative would let an unpatched dependency silently pass
// the exact check meant to catch it.
//
// Any core segment that isn't a clean non-negative integer on both sides
// (and isn't byte-identical to its counterpart) can't be numerically
// ordered at all. Rather than fall back to an incidental byte-wise compare
// — whose result would depend on arbitrary ASCII code points and carries no
// real security meaning — this also resolves in the fail-safe direction:
// v is treated as NOT provably newer-or-equal, i.e. as older /
// potentially-still-vulnerable. Same reasoning applies when both versions
// carry different, mutually-unordered suffixes.
func compareVersions(v, fixed string) int {
	vCore, vSuffix := splitVersionSuffix(v)
	fCore, fSuffix := splitVersionSuffix(fixed)

	if c := compareNumericCores(vCore, fCore); c != 0 {
		return c
	}

	switch {
	case vSuffix == "" && fSuffix == "":
		return 0
	case vSuffix == "" && fSuffix != "":
		return 1
	case vSuffix != "" && fSuffix == "":
		return -1
	case vSuffix == fSuffix:
		return 0
	default:
		// Two differently-suffixed builds of the same numeric core: no
		// universal ordering exists (pre-release ordering rules vary, and
		// distro revision schemes aren't standardized), so this also
		// resolves fail-safe rather than via an arbitrary byte compare.
		return -1
	}
}

// splitVersionSuffix separates a version's numeric dotted core from a
// trailing "-suffix" (pre-release tag or distro build revision), e.g.
// "1.2.0-beta" -> ("1.2.0", "beta"), "1.2.3-1ubuntu4" -> ("1.2.3", "1ubuntu4").
// A version with no hyphen returns itself as the core with an empty suffix.
func splitVersionSuffix(v string) (core, suffix string) {
	if i := strings.IndexByte(v, '-'); i >= 0 {
		return v[:i], v[i+1:]
	}
	return v, ""
}

// compareNumericCores compares two dot-delimited numeric cores segment by
// segment, returning -1, 0, or 1. Missing trailing segments on the shorter
// side are treated as an implicit "0". A segment that isn't a clean integer
// on both sides falls back to the fail-safe -1 (treat v as not provably
// newer-or-equal) rather than an arbitrary byte-wise compare — see
// compareVersions' doc comment for the full justification.
func compareNumericCores(v, fixed string) int {
	vSegs := strings.Split(v, ".")
	fSegs := strings.Split(fixed, ".")
	n := len(vSegs)
	if len(fSegs) > n {
		n = len(fSegs)
	}
	for i := 0; i < n; i++ {
		vSeg, fSeg := "0", "0"
		if i < len(vSegs) {
			vSeg = vSegs[i]
		}
		if i < len(fSegs) {
			fSeg = fSegs[i]
		}
		if vSeg == fSeg {
			continue
		}
		vNum, vErr := strconv.Atoi(vSeg)
		fNum, fErr := strconv.Atoi(fSeg)
		if vErr != nil || fErr != nil {
			// Non-numeric segment(s) that aren't byte-identical: no
			// reliable numeric ordering exists. Fail safe (see
			// compareVersions' doc comment).
			return -1
		}
		if vNum != fNum {
			if vNum < fNum {
				return -1
			}
			return 1
		}
	}
	return 0
}
