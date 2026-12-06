package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// hydrateConcurrency bounds the parallel GET /v1/vulns/{id} requests one batch
// result fans out into. OSV.dev serves these from a CDN; eight keeps a
// 40-advisory image scan to a few round trips without hammering it.
const hydrateConcurrency = 8

// isThin reports whether rec is the {id, modified} stub /v1/querybatch returns
// rather than a full record. The batch endpoint never includes severity,
// affected ranges or summary, so scoring a stub always fell through to the
// "medium" default and reported no fixed version.
func isThin(rec osvVulnRecord) bool {
	return rec.Summary == "" && rec.Details == "" && len(rec.Severity) == 0 &&
		len(rec.Affected) == 0 && rec.DatabaseSpecific == nil
}

func recordKey(rec osvVulnRecord) string { return rec.ID + "\x00" + rec.Modified }

// prefetchRecords fetches, in parallel, the full record of every stub in res
// that is not already memoised. Any failure fails the whole batch: a finding
// whose severity is unknown must not be reported as a guess (the caller marks
// the scan incomplete instead).
func (s *Adapter) prefetchRecords(ctx context.Context, res osvBatchResponse) error {
	seen := map[string]bool{}
	var todo []osvVulnRecord
	s.recMu.Lock()
	for _, r := range res.Results {
		for _, v := range r.Vulns {
			k := recordKey(v)
			if !isThin(v) || seen[k] {
				continue
			}
			if _, ok := s.records[k]; ok {
				continue
			}
			seen[k] = true
			todo = append(todo, v)
		}
	}
	s.recMu.Unlock()

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(hydrateConcurrency)
	for _, stub := range todo {
		g.Go(func() error {
			full, err := s.getRecord(gctx, stub.ID)
			if err != nil {
				return err
			}
			s.recMu.Lock()
			s.records[recordKey(stub)] = full
			s.recMu.Unlock()
			return nil
		})
	}
	return g.Wait()
}

// fullRecord returns the full record for a batch result entry: the entry
// itself when the server already returned a full one, else the memoised fetch
// prefetchRecords made, else a fetch now.
func (s *Adapter) fullRecord(ctx context.Context, rec osvVulnRecord) (osvVulnRecord, error) {
	if !isThin(rec) {
		return rec, nil
	}
	k := recordKey(rec)
	s.recMu.Lock()
	full, ok := s.records[k]
	s.recMu.Unlock()
	if ok {
		return full, nil
	}
	full, err := s.getRecord(ctx, rec.ID)
	if err != nil {
		return osvVulnRecord{}, err
	}
	s.recMu.Lock()
	s.records[k] = full
	s.recMu.Unlock()
	return full, nil
}

func (s *Adapter) getRecord(ctx context.Context, id string) (osvVulnRecord, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.osvBaseURL+"/v1/vulns/"+url.PathEscape(id), nil)
	if err != nil {
		return osvVulnRecord{}, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return osvVulnRecord{}, fmt.Errorf("osv vulns %s: %w", id, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return osvVulnRecord{}, fmt.Errorf("osv vulns %s: api status %d", id, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return osvVulnRecord{}, fmt.Errorf("osv vulns %s: %w", id, err)
	}
	var rec osvVulnRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return osvVulnRecord{}, fmt.Errorf("osv vulns %s: %w", id, err)
	}
	if rec.ID == "" {
		rec.ID = id
	}
	return rec, nil
}

// cvssSeverity rates the first CVSS v3.x vector in sev. OSV stores CVSS as a
// vector string ("CVSS:3.1/AV:N/AC:L/..."), never as a number, so the numeric
// parse in parseOSVSeverity never matched an OSV record and every Debian
// finding defaulted to "medium". v2 and v4 vectors are not scored here: a
// record carrying only those keeps the caller's fallback.
func cvssSeverity(sev []osvSeverityRecord) (ports.Severity, bool) {
	for _, r := range sev {
		if r.Type != "CVSS_V3" && !strings.HasPrefix(r.Score, "CVSS:3.") {
			continue
		}
		score, ok := cvss3BaseScore(r.Score)
		if !ok {
			continue
		}
		switch {
		case score >= 9.0:
			return ports.SeverityCritical, true
		case score >= 7.0:
			return ports.SeverityHigh, true
		case score >= 4.0:
			return ports.SeverityMedium, true
		default:
			return ports.SeverityLow, true
		}
	}
	return "", false
}

// cvss3BaseScore computes the CVSS v3.0/v3.1 base score from a vector string,
// per the FIRST v3.1 specification §7.1. ok is false when any base metric is
// missing or unknown.
func cvss3BaseScore(vector string) (float64, bool) {
	parts := strings.Split(vector, "/")
	if len(parts) == 0 || !strings.HasPrefix(parts[0], "CVSS:3.") {
		return 0, false
	}
	m := map[string]string{}
	for _, p := range parts[1:] {
		if k, v, ok := strings.Cut(p, ":"); ok {
			m[k] = v
		}
	}
	scopeChanged := m["S"] == "C"
	if m["S"] != "U" && !scopeChanged {
		return 0, false
	}
	av, ok1 := map[string]float64{"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.2}[m["AV"]]
	ac, ok2 := map[string]float64{"L": 0.77, "H": 0.44}[m["AC"]]
	prTable := map[string]float64{"N": 0.85, "L": 0.62, "H": 0.27}
	if scopeChanged {
		prTable = map[string]float64{"N": 0.85, "L": 0.68, "H": 0.5}
	}
	pr, ok3 := prTable[m["PR"]]
	ui, ok4 := map[string]float64{"N": 0.85, "R": 0.62}[m["UI"]]
	cia := map[string]float64{"H": 0.56, "L": 0.22, "N": 0}
	c, ok5 := cia[m["C"]]
	i, ok6 := cia[m["I"]]
	a, ok7 := cia[m["A"]]
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 {
		return 0, false
	}

	iss := 1 - (1-c)*(1-i)*(1-a)
	var impact float64
	if scopeChanged {
		impact = 7.52*(iss-0.029) - 3.25*math.Pow(iss-0.02, 15)
	} else {
		impact = 6.42 * iss
	}
	if impact <= 0 {
		return 0, true
	}
	exploitability := 8.22 * av * ac * pr * ui
	if scopeChanged {
		return roundUp1(math.Min(1.08*(impact+exploitability), 10)), true
	}
	return roundUp1(math.Min(impact+exploitability, 10)), true
}

// roundUp1 is the CVSS v3.1 Roundup: the smallest one-decimal number >= x,
// computed on integers to avoid float artefacts (Appendix A of the spec).
func roundUp1(x float64) float64 {
	n := int64(math.Round(x * 100000))
	if n%10000 == 0 {
		return float64(n) / 100000
	}
	return float64(n/10000+1) / 10
}

// severityFor rates a finding the way trivy does for distro packages: the
// distribution's own assessment of the package first, the CVSS base score only
// when the distribution has not assessed it.
//
// Debian's security tracker rates a CVE per package and release
// (affected[].ecosystem_specific.urgency); it marks e.g. glibc's 2018 regex
// CVEs "unimportant" because no Debian use reaches them, while their NVD score
// is 7.5-9.8. Scoring those by CVSS reported ten HIGH/CRITICAL findings in a
// distroless base where trivy reports one, and would fail a build gate on
// advisories the distribution has triaged as harmless.
func severityFor(v osvVulnRecord, pkg osvPackageItem) ports.Severity {
	for _, aff := range v.Affected {
		if aff.Package.Name != pkg.Name || !sameEcosystem(aff.Package.Ecosystem, pkg.Ecosystem) {
			continue
		}
		if sev, ok := distroUrgency(aff.EcosystemSpecific); ok {
			return sev
		}
		break
	}
	return parseOSVSeverity(v)
}

// distroUrgency maps a Debian/Ubuntu urgency to a severity. ok is false for
// "not yet assigned", "end-of-life" and anything unknown, so the caller falls
// back to CVSS — trivy does the same (its SeveritySource becomes "nvd").
func distroUrgency(es map[string]any) (ports.Severity, bool) {
	raw, _ := es["urgency"].(string)
	if raw == "" {
		raw, _ = es["ubuntu_priority"].(string)
	}
	switch strings.ToLower(strings.TrimRight(strings.TrimSpace(raw), "*")) {
	case "unimportant", "negligible", "low":
		return ports.SeverityLow, true
	case "medium":
		return ports.SeverityMedium, true
	case "high":
		return ports.SeverityHigh, true
	case "critical":
		return ports.SeverityCritical, true
	}
	return "", false
}

// sameEcosystem reports whether an affected entry's ecosystem is the one a
// package was queried under. OSV may qualify the queried release further
// ("Ubuntu:22.04" is recorded as "Ubuntu:22.04:LTS"), so a suffix after a ':'
// still matches; "Debian:12" never matches "Debian:13" or "Debian:120". An
// empty side matches anything.
func sameEcosystem(affected, queried string) bool {
	if affected == "" || queried == "" || affected == queried {
		return true
	}
	return strings.HasPrefix(affected, queried+":")
}
