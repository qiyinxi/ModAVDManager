package ndkfix

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/errs"
)

// The reference library with both patches (mkb2.py made it from libndk_translation.hintnop1.so), next to the others in
// $MODAVD_TEST_NDKLIBS under its cache name.
var tableLib = filepath.Join(os.Getenv("MODAVD_TEST_NDKLIBS"), TableCacheName)

// TestPatchTableRealLibrary: the image's library gives exactly the reference file. Against the HINT-patched library
// exactly the 22 bytes of the edits differ, none of them a HINT byte; build-id and size stay.
func TestPatchTableRealLibrary(t *testing.T) {
	orig := readOrSkip(t, origLib)
	hint := readOrSkip(t, fixLib)
	want := readOrSkip(t, tableLib)
	keep := bytes.Clone(orig)
	got, err := PatchTable(orig)
	if err != nil {
		t.Fatalf("PatchTable: %v", err)
	}
	if !bytes.Equal(orig, keep) {
		t.Fatal("PatchTable modified its input")
	}
	if SHA256Hex(got) != TableFixSHA256 || !bytes.Equal(got, want) {
		t.Fatalf("patched sha256 %s, want %s (the file in %s)", SHA256Hex(got), TableFixSHA256, tableLib)
	}
	if len(got) != len(hint) {
		t.Fatalf("size %d, want %d", len(got), len(hint))
	}
	inEdit := func(k int) bool {
		for _, e := range tableEdits {
			if off := e.va - 0x1000; off <= k && k < off+len(e.old) {
				return true
			}
		}
		return false
	}
	hintBytes := map[int]bool{}
	for _, r := range jbeRanges(t, orig) {
		for k := r[0]; k < r[1]; k++ {
			hintBytes[k] = true
		}
	}
	changed := 0
	for k := range hint {
		if hint[k] == got[k] {
			continue
		}
		changed++
		if !inEdit(k) {
			t.Errorf("byte 0x%x changed outside the table edits", k)
		}
		if hintBytes[k] {
			t.Errorf("byte 0x%x is one of the HINT patch's", k)
		}
	}
	if changed != 22 {
		t.Errorf("%d bytes changed against the HINT patch, want 22", changed)
	}
	if a, b := buildID(t, orig), buildID(t, got); a != BuildID || b != BuildID {
		t.Errorf("build-id %s -> %s, want %s", a, b, BuildID)
	}
	// every edit and kept place is in .text, where the file offset is VA - 0x1000
	for _, e := range append(append([]tableEdit{}, tableEdits...), tableKeep...) {
		if off, err := fileOffset(orig, e.va, len(e.old)); err != nil || off != e.va-0x1000 {
			t.Errorf("%s 0x%x: file offset 0x%x, %v", e.name, e.va, off, err)
		}
	}
	if out := os.Getenv("MODAVD_NDKFIX_TABLE_DUMP"); out != "" {
		if err := os.WriteFile(out, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPatchTableWrongInput: only the image's own library is taken, not the HINT-patched one, not the result, not a
// library one byte off; the input is never changed.
func TestPatchTableWrongInput(t *testing.T) {
	cases := map[string][]byte{"empty": nil, "junk": []byte("x"), "elf": synthetic(t)}
	if orig, err := os.ReadFile(origLib); err == nil {
		flipped := bytes.Clone(orig)
		flipped[len(flipped)/3] ^= 0x01
		cases["flipped"] = flipped
	}
	for _, p := range []string{fixLib, tableLib} {
		if b, err := os.ReadFile(p); err == nil {
			cases[filepath.Base(p)] = b
		}
	}
	for name, in := range cases {
		keep := bytes.Clone(in)
		out, err := PatchTable(in)
		if out != nil || errs.CodeOf(err) != errs.Unsupported || !strings.Contains(err.Error(), "不是预期版本") {
			t.Errorf("%s: got %v, %v; want unsupported", name, out != nil, err)
		}
		if !bytes.Equal(in, keep) {
			t.Errorf("%s: input changed", name)
		}
	}
}

// TestApplyTableRefuses: one byte off at any edit or any kept place of the HINT-patched library changes nothing at all.
func TestApplyTableRefuses(t *testing.T) {
	hint := readOrSkip(t, fixLib)
	all := append(append([]tableEdit{}, tableEdits...), tableKeep...)
	for k, e := range all {
		data := bytes.Clone(hint)
		data[e.va-0x1000+len(e.old)-1] ^= 0x01
		before := bytes.Clone(data)
		err := applyTable(data)
		if errs.CodeOf(err) != errs.Unsupported || !strings.Contains(err.Error(), "原字节不符") {
			t.Errorf("place %d (%s 0x%x): %v", k, e.name, e.va, err)
		}
		if !bytes.Equal(data, before) {
			t.Errorf("place %d (%s 0x%x): data changed although a place did not match", k, e.name, e.va)
		}
	}
	// the synthetic library has none of them: refused, unchanged
	data := synthetic(t)
	before := bytes.Clone(data)
	if err := applyTable(data); errs.CodeOf(err) != errs.Unsupported || !bytes.Equal(data, before) {
		t.Errorf("synthetic: %v", err)
	}
}

// TestPatchTableResultChecked: a result that is not the reference file is refused even when every place matched.
func TestPatchTableResultChecked(t *testing.T) {
	orig := readOrSkip(t, origLib)
	saved := tableEdits
	t.Cleanup(func() { tableEdits = saved })
	tableEdits = append([]tableEdit{}, saved...)
	last := len(tableEdits) - 1
	tableEdits[last].new = mustHex("be 00 00 00 04")
	out, err := PatchTable(orig)
	if out != nil || errs.CodeOf(err) != errs.Unsupported || !strings.HasPrefix(err.Error(), "改完二级翻译表的 ARM 转译层库 sha256 ") {
		t.Errorf("got %v, %v; want the result refused", out != nil, err)
	}
}

// TestTableEdits: each edit keeps its length and changes something, 22 bytes in all; the HINT sites, the edits and the
// kept places do not overlap; the patched forms say what the reference check says (and immediate 0xfffffc, scale ×2
// in the SIB byte, table size 0x2000000).
func TestTableEdits(t *testing.T) {
	type span struct {
		name   string
		lo, hi int
	}
	var spans []span
	total := 0
	for _, e := range tableEdits {
		if len(e.old) != len(e.new) {
			t.Errorf("%s 0x%x: %d -> %d bytes", e.name, e.va, len(e.old), len(e.new))
		}
		n := 0
		for k := range e.old {
			if e.old[k] != e.new[k] {
				n++
			}
		}
		if n == 0 {
			t.Errorf("%s 0x%x changes nothing", e.name, e.va)
		}
		total += n
		spans = append(spans, span{e.name, e.va, e.va + len(e.old)})
	}
	if total != 22 || len(tableEdits) != 21 || len(tableKeep) != 10 {
		t.Errorf("%d edits, %d bytes, %d kept places; want 21, 22, 10", len(tableEdits), total, len(tableKeep))
	}
	for _, e := range tableKeep {
		spans = append(spans, span{e.name, e.va, e.va + len(e.old)})
	}
	for _, s := range sites {
		spans = append(spans, span{s.name, s.va, s.va + len(s.block)})
	}
	for a := range spans {
		for b := a + 1; b < len(spans); b++ {
			if spans[a].lo < spans[b].hi && spans[b].lo < spans[a].hi {
				t.Errorf("%s 0x%x overlaps %s 0x%x", spans[a].name, spans[a].lo, spans[b].name, spans[b].lo)
			}
		}
	}
	kinds := map[string]int{}
	for _, e := range tableEdits {
		switch {
		case bytes.Contains(e.new, []byte{0xfc, 0xff, 0xff, 0x00}):
			kinds["and"]++
		case bytes.Equal(e.new, mustHex("be 00 00 00 02")):
			kinds["size"]++
		case len(e.new) == 8:
			kinds["operand"]++
		case e.new[len(e.new)-1]>>6 == 1 && e.old[len(e.old)-1]>>6 == 3:
			kinds["sib"]++
		}
	}
	if kinds["and"] != 7 || kinds["sib"] != 6 || kinds["size"] != 7 || kinds["operand"] != 1 {
		t.Errorf("edit kinds %v", kinds)
	}
}
