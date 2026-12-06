package scanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/lockfileutils"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// ResultFormatVersion versions what a scan RESULT means for fixed inputs:
// bump it whenever a scanner change can alter the findings, their severity,
// their fixability, or the threshold decision for the same image (a new OS
// package source, a severity-mapping fix, a changed fixability rule). It is
// part of ScanFingerprint, so bumping it invalidates every scan recorded in
// any pokkum.lock and forces the next build to scan fresh.
const ResultFormatVersion = 1

var _ ports.ScanFingerprinter = (*Adapter)(nil)

// advisorySnapshotDigest is the sha256 of the embedded advisories.json bytes.
// The snapshot date alone is not enough: the file can be regenerated twice on
// one day, and a hand-edited advisory keeps the date.
var advisorySnapshotDigest = func() string {
	sum := sha256.Sum256(advisorySnapshotJSON)
	return hex.EncodeToString(sum[:])
}()

// ScanFingerprint implements ports.ScanFingerprinter.
func (s *Adapter) ScanFingerprint() string {
	return fmt.Sprintf("pokkum-scanner/v%d;advisories=%s;sha256=%s", ResultFormatVersion, embeddedSnapshot.Snapshot, advisorySnapshotDigest)
}

// LockRecordStore implements ports.ScanRecordStore on pokkum.lock.
//
// It identifies entries by digest, not by the base-image resolver's slot key,
// on purpose: the scan describes image CONTENT, so every slot pinned to that
// content gets the record, and a slot re-pinned to new content (whose entry
// the resolver rebuilds) can never be read as carrying the old content's
// record — LoadScanRecord only returns a record from an entry whose Digest is
// the one asked for.
type LockRecordStore struct{}

var _ ports.ScanRecordStore = LockRecordStore{}

// LoadScanRecord implements ports.ScanRecordStore.
func (LockRecordStore) LoadScanRecord(_ context.Context, lockfilePath, digest string) (*ports.ScanRecord, error) {
	if lockfilePath == "" || digest == "" {
		return nil, nil
	}
	lf, err := lockfileutils.LoadLockfile(lockfilePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("scanner: load scan record from %s: %w", lockfilePath, err)
	}
	// Sorted keys so that, if two slots pinned to one digest somehow carry
	// different records, the answer is still deterministic: the newest.
	keys := make([]string, 0, len(lf.Bases))
	for k := range lf.Bases {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var best *ports.ScanRecord
	for _, k := range keys {
		e := lf.Bases[k]
		if e.Digest != digest || e.Scan == nil {
			continue
		}
		if best == nil || e.Scan.ScannedAt > best.ScannedAt {
			rec := *e.Scan
			best = &rec
		}
	}
	return best, nil
}

// SaveScanRecord implements ports.ScanRecordStore. A lockfile that does not
// exist, or has no entry for digest, is left alone — the resolver owns
// creating entries, exactly as BaseImageResolver.RecordScanResult does.
func (LockRecordStore) SaveScanRecord(_ context.Context, lockfilePath, digest string, rec ports.ScanRecord) error {
	if lockfilePath == "" || digest == "" {
		return nil
	}
	lf, err := lockfileutils.LoadLockfile(lockfilePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("scanner: save scan record to %s: %w", lockfilePath, err)
	}
	changed := false
	for k, e := range lf.Bases {
		if e.Digest != digest {
			continue
		}
		r := rec
		r.VEXApplied = append([]string(nil), rec.VEXApplied...)
		e.Scan = &r
		lf.Bases[k] = e
		changed = true
	}
	if !changed {
		return nil
	}
	if err := lockfileutils.SaveLockfile(lockfilePath, lf); err != nil {
		return fmt.Errorf("scanner: save scan record to %s: %w", lockfilePath, err)
	}
	return nil
}
