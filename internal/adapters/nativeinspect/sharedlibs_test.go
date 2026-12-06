package nativeinspect

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// minimalELF builds a tiny but genuine ELF64 shared object whose .dynamic
// section lists the given DT_NEEDED sonames — enough for debug/elf's
// ImportedLibraries, which is what the checker reads. Built in memory because
// a real addon cannot be cross-compiled here without a C toolchain.
func minimalELF(t *testing.T, needed ...string) []byte {
	t.Helper()
	dynstr := []byte{0}
	var offs []uint32
	for _, n := range needed {
		offs = append(offs, uint32(len(dynstr)))
		dynstr = append(append(dynstr, n...), 0)
	}
	var dyn bytes.Buffer
	for _, o := range offs {
		_ = binary.Write(&dyn, binary.LittleEndian, elf.Dyn64{Tag: int64(elf.DT_NEEDED), Val: uint64(o)})
	}
	_ = binary.Write(&dyn, binary.LittleEndian, elf.Dyn64{Tag: int64(elf.DT_NULL)})
	shstr := []byte("\x00.dynstr\x00.dynamic\x00.shstrtab\x00")

	const ehsize = 64
	dynstrOff := uint64(ehsize)
	dynOff := dynstrOff + uint64(len(dynstr))
	shstrOff := dynOff + uint64(dyn.Len())
	shOff := shstrOff + uint64(len(shstr))

	var out bytes.Buffer
	hdr := elf.Header64{
		Type: uint16(elf.ET_DYN), Machine: uint16(elf.EM_X86_64), Version: uint32(elf.EV_CURRENT),
		Shoff: shOff, Ehsize: ehsize, Shentsize: 64, Shnum: 4, Shstrndx: 3,
	}
	copy(hdr.Ident[:], "\x7fELF")
	hdr.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	hdr.Ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	hdr.Ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	_ = binary.Write(&out, binary.LittleEndian, hdr)
	out.Write(dynstr)
	out.Write(dyn.Bytes())
	out.Write(shstr)
	for _, sh := range []elf.Section64{
		{},
		{Name: 1, Type: uint32(elf.SHT_STRTAB), Off: dynstrOff, Size: uint64(len(dynstr)), Addralign: 1},
		{Name: 9, Type: uint32(elf.SHT_DYNAMIC), Off: dynOff, Size: uint64(dyn.Len()), Link: 1, Entsize: 16, Addralign: 8},
		{Name: 18, Type: uint32(elf.SHT_STRTAB), Off: shstrOff, Size: uint64(len(shstr)), Addralign: 1},
	} {
		_ = binary.Write(&out, binary.LittleEndian, sh)
	}
	return out.Bytes()
}

func writeELFFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestSharedLibraryChecker(t *testing.T) {
	ctx := context.Background()
	c := NewSharedLibraryChecker()

	// The fixture itself must be what it claims, or every assertion below is vacuous.
	if f, err := elf.NewFile(bytes.NewReader(minimalELF(t, "libc.so.6", "libstdc++.so.6"))); err != nil {
		t.Fatalf("fixture is not a parseable ELF: %v", err)
	} else if libs, _ := f.ImportedLibraries(); len(libs) != 2 {
		t.Fatalf("fixture DT_NEEDED = %v, want 2 entries", libs)
	}

	t.Run("glibc-only tree passes", func(t *testing.T) {
		dir := t.TempDir()
		writeELFFixture(t, filepath.Join(dir, "bun"), minimalELF(t, "libc.so.6", "libm.so.6", "libpthread.so.0", "libdl.so.2", "ld-linux-x86-64.so.2"))
		writeELFFixture(t, filepath.Join(dir, "pkg/index.js"), []byte("module.exports = 1"))
		got, err := c.UnsatisfiedLibraries(ctx, []string{dir}, ports.NoSSLBaseSharedLibs)
		if err != nil || len(got) != 0 {
			t.Fatalf("got %v, %v; want no findings", got, err)
		}
	})

	t.Run("addon needing libstdc++ is reported, whatever its name", func(t *testing.T) {
		dir := t.TempDir()
		writeELFFixture(t, filepath.Join(dir, "sharp/build/Release/sharp-linux-x64.node"), minimalELF(t, "libc.so.6", "libstdc++.so.6"))
		writeELFFixture(t, filepath.Join(dir, "prisma/query-engine"), minimalELF(t, "libssl.so.3", "libc.so.6"))
		got, err := c.UnsatisfiedLibraries(ctx, []string{dir}, ports.NoSSLBaseSharedLibs)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || !strings.Contains(strings.Join(got, "\n"), "libstdc++.so.6") || !strings.Contains(strings.Join(got, "\n"), "libssl.so.3") {
			t.Fatalf("findings = %v, want the .node addon's libstdc++ and the extensionless binary's libssl", got)
		}
	})

	t.Run("an unparseable ELF fails closed", func(t *testing.T) {
		dir := t.TempDir()
		writeELFFixture(t, filepath.Join(dir, "broken.node"), []byte("\x7fELF garbage"))
		got, err := c.UnsatisfiedLibraries(ctx, []string{dir}, ports.NoSSLBaseSharedLibs)
		if err != nil || len(got) != 1 || !strings.Contains(got[0], "unreadable") {
			t.Fatalf("got %v, %v; want one 'unreadable' finding", got, err)
		}
	})

	t.Run("a single-file root and a missing root", func(t *testing.T) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "bun")
		writeELFFixture(t, bin, minimalELF(t, "libc.so.6", "libgcc_s.so.1"))
		got, err := c.UnsatisfiedLibraries(ctx, []string{bin, filepath.Join(dir, "nope")}, ports.NoSSLBaseSharedLibs)
		if err != nil || len(got) != 1 || !strings.Contains(got[0], "libgcc_s.so.1") {
			t.Fatalf("got %v, %v; want the Bun binary's libgcc_s", got, err)
		}
	})
}

// TestForeignNativeBinaries guards the macOS-host case of the lean-base
// prediction: a Mach-O or PE addon in the host's node_modules means the Linux
// build installs a counterpart this host cannot inspect, while fsevents (macOS
// only, no Linux counterpart) must not count, or no Mac could ever go lean.
func TestForeignNativeBinaries(t *testing.T) {
	root := t.TempDir()
	write := func(rel string, body []byte) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	machO := []byte{0xcf, 0xfa, 0xed, 0xfe, 0, 0, 0, 0}
	write("node_modules/@img/sharp-darwin-arm64/lib/sharp.node", machO)
	write("node_modules/@img/sharp-libvips-darwin-arm64/lib/libvips.dylib", machO)
	write("node_modules/win/addon.node", []byte("MZ\x90\x00"))
	write("node_modules/fsevents/fsevents.node", machO)
	write("node_modules/text/readme.txt", []byte("MZ is just text here"))
	write("node_modules/linux/addon.node", minimalELF(t, "libc.so.6"))

	got, err := NewSharedLibraryChecker().ForeignNativeBinaries(context.Background(), []string{filepath.Join(root, "node_modules"), filepath.Join(root, "missing")})
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for _, p := range got {
		r, _ := filepath.Rel(root, p)
		rels = append(rels, filepath.ToSlash(r))
	}
	want := []string{
		"node_modules/@img/sharp-darwin-arm64/lib/sharp.node",
		"node_modules/@img/sharp-libvips-darwin-arm64/lib/libvips.dylib",
		"node_modules/win/addon.node",
	}
	if strings.Join(rels, "\n") != strings.Join(want, "\n") {
		t.Fatalf("foreign binaries:\n%s\nwant:\n%s", strings.Join(rels, "\n"), strings.Join(want, "\n"))
	}
}
