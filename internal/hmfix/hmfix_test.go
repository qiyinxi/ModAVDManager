package hmfix

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/errs"
)

// The real libraries (read-only) in $MODAVD_TEST_HMLIBS: the image's libandroidemu.so and the patched copy,
// libandroidemu.hmoff1.so (the Python reference mkpatch.py made it). Copies of the image's file, never a production
// root. The tests that need them are skipped when they are absent.
var (
	origLib = filepath.Join(os.Getenv("MODAVD_TEST_HMLIBS"), "libandroidemu.so")
	fixLib  = filepath.Join(os.Getenv("MODAVD_TEST_HMLIBS"), CacheName)
)

func readOrSkip(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		t.Skipf("%s 不存在", path)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func buildID(t *testing.T, data []byte) string {
	t.Helper()
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	sec := f.Section(".note.gnu.build-id")
	if sec == nil {
		t.Fatal("no .note.gnu.build-id")
	}
	b, err := sec.Data()
	if err != nil || len(b) < 16+16 {
		t.Fatalf("build-id note: %d bytes, %v", len(b), err)
	}
	return hex.EncodeToString(b[16:32])
}

// TestPatchRealLibrary: the image's library gives exactly the reference file, 11 bytes at CreateHealthMonitor changed.
func TestPatchRealLibrary(t *testing.T) {
	orig := readOrSkip(t, origLib)
	want := readOrSkip(t, fixLib)
	if got := SHA256Hex(orig); got != OrigSHA256 {
		t.Fatalf("original sha256 %s, want %s", got, OrigSHA256)
	}
	keep := bytes.Clone(orig)
	got, err := Patch(orig)
	if err != nil {
		t.Fatalf("Patch: %v", err)
	}
	if !bytes.Equal(orig, keep) {
		t.Fatal("Patch modified its input")
	}
	if SHA256Hex(got) != FixSHA256 || !bytes.Equal(got, want) {
		t.Fatalf("patched sha256 %s, want %s (the file in %s)", SHA256Hex(got), FixSHA256, fixLib)
	}
	if len(got) != len(orig) {
		t.Fatalf("size %d, want %d", len(got), len(orig))
	}
	off, err := fileOffset(orig, createVA, len(origEntry))
	if err != nil || off != createVA-0x1000 { // .text: file offset = VA - 0x1000 in this library
		t.Fatalf("file offset 0x%x, %v", off, err)
	}
	changed := 0
	for k := range orig {
		if orig[k] == got[k] {
			continue
		}
		changed++
		if k < off || k >= off+len(fixEntry) {
			t.Errorf("byte 0x%x changed outside CreateHealthMonitor's entry", k)
		}
	}
	if changed != 11 { // every byte of the entry differs
		t.Errorf("%d bytes changed, want 11", changed)
	}
	if !bytes.Equal(got[off:off+len(fixEntry)], fixEntry) {
		t.Errorf("entry %x", got[off:off+len(fixEntry)])
	}
	if a, b := buildID(t, orig), buildID(t, got); a != BuildID || b != BuildID {
		t.Errorf("build-id %s -> %s, want %s", a, b, BuildID)
	}
	// the symbol at createVA is the one the patch means
	f, err := elf.NewFile(bytes.NewReader(orig))
	if err != nil {
		t.Fatal(err)
	}
	syms, err := f.DynamicSymbols()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range syms {
		if s.Value == createVA && strings.Contains(s.Name, "CreateHealthMonitor") && elf.ST_TYPE(s.Info) == elf.STT_FUNC {
			found = true
		}
	}
	if !found {
		t.Error("no dynamic CreateHealthMonitor function at createVA")
	}
}

// TestPatchResultChecked: a result that is not the reference file is refused even when the input was right (here the
// new entry bytes changed under it), and the input stays as it was.
func TestPatchResultChecked(t *testing.T) {
	orig := readOrSkip(t, origLib)
	keepEntry := fixEntry
	t.Cleanup(func() { fixEntry = keepEntry })
	fixEntry = bytes.Clone(keepEntry)
	fixEntry[len(fixEntry)-1] = 0x90
	keep := bytes.Clone(orig)
	out, err := Patch(orig)
	if out != nil || errs.CodeOf(err) != errs.Unsupported || !strings.HasPrefix(err.Error(), "改完的客体图形库 libandroidemu sha256 ") {
		t.Errorf("got %v, %v; want the result refused", out != nil, err)
	}
	if !bytes.Equal(orig, keep) {
		t.Error("input changed")
	}
}

// TestPatchWrongInput: anything but the image's library is refused before a byte is changed, the already patched
// library and the image's library with one byte flipped included.
func TestPatchWrongInput(t *testing.T) {
	cases := map[string][]byte{"empty": nil, "junk": []byte("x"), "elf": synthetic(t)}
	if orig, err := os.ReadFile(origLib); err == nil {
		flipped := bytes.Clone(orig)
		flipped[len(flipped)/2] ^= 0x01
		cases["flipped"] = flipped
		if fix, err := os.ReadFile(fixLib); err == nil {
			cases["patched"] = fix
		}
	}
	for name, in := range cases {
		keep := bytes.Clone(in)
		out, err := Patch(in)
		if out != nil || errs.CodeOf(err) != errs.Unsupported {
			t.Errorf("%s: got %v, %v; want unsupported", name, out != nil, err)
			continue
		}
		if want := "客体图形库 libandroidemu sha256 " + SHA256Hex(in) + " 不是预期版本"; err.Error() != want {
			t.Errorf("%s: message %q, want %q", name, err.Error(), want)
		}
		if !bytes.Equal(in, keep) {
			t.Errorf("%s: input changed", name)
		}
	}
}

// synthetic is an ELF with one executable PT_LOAD (file 0x1000, VA 0x2000, as the library's .text maps) holding
// CreateHealthMonitor's entry at createVA, and zeros elsewhere.
func synthetic(t *testing.T) []byte {
	t.Helper()
	const off, va, size = 0x1000, 0x2000, 0x14000
	data := make([]byte, off+size)
	copy(data, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	le := binary.LittleEndian
	le.PutUint16(data[16:], 3)  // ET_DYN
	le.PutUint16(data[18:], 62) // EM_X86_64
	le.PutUint32(data[20:], 1)
	le.PutUint64(data[32:], 64) // e_phoff
	le.PutUint16(data[52:], 64) // e_ehsize
	le.PutUint16(data[54:], 56) // e_phentsize
	le.PutUint16(data[56:], 1)  // e_phnum
	le.PutUint16(data[58:], 64) // e_shentsize
	ph := data[64:]
	le.PutUint32(ph[0:], uint32(elf.PT_LOAD))
	le.PutUint32(ph[4:], uint32(elf.PF_R|elf.PF_X))
	le.PutUint64(ph[8:], off)
	le.PutUint64(ph[16:], va)
	le.PutUint64(ph[24:], va)
	le.PutUint64(ph[32:], size)
	le.PutUint64(ph[40:], size)
	le.PutUint64(ph[48:], 0x1000)
	copy(data[createVA-va+off:], origEntry)
	return data
}

// TestApply: on the library's layout exactly the entry's 11 bytes are replaced.
func TestApply(t *testing.T) {
	data := synthetic(t)
	before := bytes.Clone(data)
	if err := apply(data); err != nil {
		t.Fatal(err)
	}
	at := createVA - 0x1000
	if got := data[at : at+len(fixEntry)]; !bytes.Equal(got, fixEntry) {
		t.Errorf("entry %x, want %x", got, fixEntry)
	}
	copy(data[at:], origEntry)
	if !bytes.Equal(data, before) {
		t.Error("bytes changed outside the entry")
	}
	if hex.EncodeToString(fixEntry) != "48c707000000004889f8c3" || len(fixEntry) != len(origEntry) {
		t.Errorf("fixEntry %x", fixEntry)
	}
}

// TestApplyRefuses: any entry byte off, or the entry outside an executable segment, changes nothing at all.
func TestApplyRefuses(t *testing.T) {
	for k := range origEntry {
		data := synthetic(t)
		data[createVA-0x1000+k] ^= 0x01
		before := bytes.Clone(data)
		err := apply(data)
		if errs.CodeOf(err) != errs.Unsupported || !strings.Contains(err.Error(), "原字节不符") {
			t.Errorf("byte %d: %v", k, err)
		}
		if !bytes.Equal(data, before) {
			t.Errorf("byte %d: data changed although the entry did not match", k)
		}
	}
	data := synthetic(t)
	binary.LittleEndian.PutUint32(data[64+4:], uint32(elf.PF_R)) // the segment loses its X
	before := bytes.Clone(data)
	if err := apply(data); errs.CodeOf(err) != errs.Unsupported || !strings.Contains(err.Error(), "不在可执行段里") {
		t.Errorf("non-executable segment: %v", err)
	}
	if !bytes.Equal(data, before) {
		t.Error("non-executable segment: data changed")
	}
	data = synthetic(t)
	binary.LittleEndian.PutUint64(data[64+32:], createVA-0x2000+5) // the segment ends inside the entry
	if err := apply(data); errs.CodeOf(err) != errs.Unsupported {
		t.Errorf("entry past the segment: %v", err)
	}
	if err := apply([]byte("not an elf")); errs.CodeOf(err) != errs.Unsupported {
		t.Errorf("not an ELF: %v", err)
	}
}
