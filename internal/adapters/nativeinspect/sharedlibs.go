package nativeinspect

import (
	"bytes"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

var _ ports.SharedLibraryChecker = (*SharedLibraryChecker)(nil)

// SharedLibraryChecker implements ports.SharedLibraryChecker by reading the
// DT_NEEDED entries of every ELF under the given roots.
//
// Unlike ClosuredNativeAdapter.Inspect, which skips a file it cannot parse,
// this fails closed: it decides whether an image can start on a base with
// fewer libraries, so "could not tell" must count as "needs more".
type SharedLibraryChecker struct{}

// NewSharedLibraryChecker returns a SharedLibraryChecker.
func NewSharedLibraryChecker() *SharedLibraryChecker { return &SharedLibraryChecker{} }

var elfMagic = []byte{0x7f, 'E', 'L', 'F'}

// UnsatisfiedLibraries implements ports.SharedLibraryChecker.
func (c *SharedLibraryChecker) UnsatisfiedLibraries(ctx context.Context, roots []string, provided map[string]bool) ([]string, error) {
	var findings []string
	for _, root := range roots {
		if root == "" {
			continue
		}
		if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			isELF, err := hasELFMagic(path)
			if err != nil {
				return err
			}
			if !isELF {
				return nil
			}
			f, err := elf.Open(path)
			if err != nil {
				findings = append(findings, fmt.Sprintf("%s: unreadable ELF (%v)", path, err))
				return nil
			}
			needed, err := f.ImportedLibraries()
			_ = f.Close()
			if err != nil {
				findings = append(findings, fmt.Sprintf("%s: unreadable dynamic section (%v)", path, err))
				return nil
			}
			var missing []string
			for _, lib := range needed {
				if !provided[lib] {
					missing = append(missing, lib)
				}
			}
			if len(missing) > 0 {
				sort.Strings(missing)
				findings = append(findings, fmt.Sprintf("%s needs %s", path, strings.Join(missing, ", ")))
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("nativeinspect: check shared libraries under %s: %w", root, err)
		}
	}
	sort.Strings(findings)
	return findings, nil
}

// hasELFMagic reads the first four bytes of path. Content, not name or mode:
// an addon's .node, a bundled .so.1.2 and an extensionless prebuilt helper
// binary are all ELFs, and nothing about their names is reliable.
func hasELFMagic(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close() //nolint:errcheck // read-only
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		return false, err
	}
	return bytes.Equal(hdr[:], elfMagic), nil
}

// Mach-O (32/64-bit, both byte orders) and universal-binary magics. The
// universal magic is shared with Java class files; counting one of those as
// foreign only costs the lean base, never correctness.
var machOMagics = [][]byte{
	{0xfe, 0xed, 0xfa, 0xce}, {0xce, 0xfa, 0xed, 0xfe},
	{0xfe, 0xed, 0xfa, 0xcf}, {0xcf, 0xfa, 0xed, 0xfe},
	{0xca, 0xfe, 0xba, 0xbe},
}

// noLinuxCounterpart lists packages that ship native code only for another OS
// and are never installed on Linux, so their presence implies nothing about
// what a Linux install needs. fsevents is macOS's file watcher, pulled in by
// every Vite/chokidar dev setup; without this entry no macOS host could ever
// prove the lean base.
var noLinuxCounterpart = []string{"/node_modules/fsevents/"}

// ForeignNativeBinaries implements ports.SharedLibraryChecker.
func (c *SharedLibraryChecker) ForeignNativeBinaries(ctx context.Context, roots []string) ([]string, error) {
	var found []string
	for _, root := range roots {
		if root == "" {
			continue
		}
		if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			slashed := filepath.ToSlash(path)
			for _, skip := range noLinuxCounterpart {
				if strings.Contains(slashed, skip) {
					return nil
				}
			}
			hdr, err := readMagic(path)
			if err != nil {
				return err
			}
			foreign := false
			for _, m := range machOMagics {
				if bytes.Equal(hdr, m) {
					foreign = true
				}
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".node", ".dll", ".exe":
				if len(hdr) >= 2 && hdr[0] == 'M' && hdr[1] == 'Z' {
					foreign = true
				}
			}
			if foreign {
				found = append(found, path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("nativeinspect: look for foreign native binaries under %s: %w", root, err)
		}
	}
	sort.Strings(found)
	return found, nil
}

// readMagic returns up to the first four bytes of path.
func readMagic(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	var hdr [4]byte
	n, err := io.ReadFull(f, hdr[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return hdr[:n], nil
}
