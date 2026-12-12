package ndkfix

// The table patch (modavd.toml guest.ndk_table_patch, on by default) goes on top of the HINT patch: the translation
// cache's second-level table is indexed by pc>>2 instead of pc, a quarter of its size.
//
// The translator looks guest code up in a two-level table of host entry points: the first level by pc >> 24, the
// second by pc & 0xffffff, 8 bytes a slot, so every second-level table is 128 MB of address space (memfd-backed,
// copy-on-write from a 16 MB default page) and a 4 KB page of it covers 512 bytes of guest code. ARM64 code is 4-byte
// aligned, so three slots in four are never used, but a page of them is dirtied as soon as one is. Indexing by
// (pc >> 2) & 0x3fffff makes a table 32 MB and a page cover 2 KB of code: measured on Star Rail, the tables' dirty
// memory went from 381 MiB to 152 MiB per process; call+ret microbenchmarks got 0–30 % faster.
//
// All edits are in place and of the same length (21 sites, 22 bytes; none of them touches the HINT patch's bytes):
//   - every C++ index computation `and $0xffffff` becomes `and $0xfffffc` and its ×8 addressing ×2:
//     (pc & 0xfffffc) * 2 == ((pc >> 2) & 0x3fffff) * 8, so insertion (AddAndLockForTranslation / ForWrapping,
//     InitHostCallFrameGuestPC), the main loop (ExecuteGuest), the interpreter (GetDispatchAddress) and the slot address
//     baked into direct dispatches (EmitDirectDispatch) agree;
//   - EmitIndirectDispatch writes 0xfffffc for the second `and` of generated code and scale 1 (×2) for its second load;
//   - the second-level and default table sizes of mmap / mprotect / munmap become 0x2000000 (the first level stays).
//
// Build-id, symbols, the .bss offsets and the map layout the execution bridge's companion relies on stay as they are.
// Two guest code entry points within the same 4 bytes would share a slot: valid ARM64 code never has them (none of
// about 3 million region entries measured in Star Rail and Endfield had a pc that is not a multiple of 4). Code that
// jumps to an unaligned address on purpose could break a neighbouring entry, which is why the patch is a switch.
//
// Reference: the Python patch mkb2.py and its independent check (2026-11-28); on the device Star Rail ran 10 minutes
// with every benchmark checksum unchanged. 2026-12-11 Arknights reached its home screen and ran a full round of daily
// tasks with it (together with the other start-up patches), with the tables' dirty memory at the home screen down from
// 150 MiB to 57 MiB per process; that made it on by default.

import (
	"bytes"
	"encoding/hex"

	"modavd/internal/errs"
)

const (
	// TableFixSHA256 is the library with the HINT patch and the table patch.
	TableFixSHA256 = "5d094a97bac9d5153a6bf9a7c4b179dcdbf363a8f21e553b3038811547a3f7ec"
	// TableCacheName is the cache file name of that library (host and guest): its own name, so turning the switch on
	// or off picks the other file instead of overwriting one, and each is checked against its own hash.
	TableCacheName = "libndk_translation.hintnop1-b2tab1.so"
)

// tableEdit is one instruction (or run of bytes) the table patch rewrites: its bytes in the HINT-patched library and
// after.
type tableEdit struct {
	name     string
	va       int
	old, new []byte
}

var tableEdits = []tableEdit{
	// the C++ index computations: and immediate, then the scale of the addressing that uses it
	{"TranslationCache::AddAndLockForTranslation", 0x18a80f, mustHex("81 e1 ff ff ff 00"), mustHex("81 e1 fc ff ff 00")},
	{"TranslationCache::AddAndLockForTranslation", 0x18a815, mustHex("4c 8d 24 c8"), mustHex("4c 8d 24 48")},
	{"TranslationCache::AddAndLockForWrapping", 0x18b05b, mustHex("81 e1 ff ff ff 00"), mustHex("81 e1 fc ff ff 00")},
	{"TranslationCache::AddAndLockForWrapping", 0x18b061, mustHex("48 8d 2c c8"), mustHex("48 8d 2c 48")},
	{"InitHostCallFrameGuestPC", 0x18be90, mustHex("41 81 e6 ff ff ff 00"), mustHex("41 81 e6 fc ff ff 00")},
	{"InitHostCallFrameGuestPC", 0x18beb8, mustHex("f0 4a 0f b1 34 f2"), mustHex("f0 4a 0f b1 34 72")},
	{"ExecuteGuest", 0x18c002, mustHex("41 81 e5 ff ff ff 00"), mustHex("41 81 e5 fc ff ff 00")},
	{"ExecuteGuest", 0x18c020, mustHex("4a 8b 34 e8"), mustHex("4a 8b 34 68")},
	{"ndk_translation_GetDispatchAddress", 0x18d6b7, mustHex("41 81 e7 ff ff ff 00"), mustHex("41 81 e7 fc ff ff 00")},
	{"ndk_translation_GetDispatchAddress", 0x18d6d2, mustHex("4a 8b 04 f8"), mustHex("4a 8b 04 78")},
	{"EmitDirectDispatch", 0x20221e, mustHex("41 81 e6 ff ff ff 00"), mustHex("41 81 e6 fc ff ff 00")},
	{"EmitDirectDispatch", 0x202238, mustHex("4a 8d 14 f0"), mustHex("4a 8d 14 70")},
	// EmitIndirectDispatch: what it writes into the code buffer
	{"EmitIndirectDispatch", 0x201f45, mustHex("c7 00 ff ff ff 00"), mustHex("c7 00 fc ff ff 00")},
	{"EmitIndirectDispatch", 0x201f6c, mustHex("c7 44 24 10 00 00 00 00"), mustHex("c7 44 24 0c 01 00 00 00")},
	// second-level and default table sizes 0x8000000 -> 0x2000000
	{"PreZygoteForkUnsafe (inlined TableOfTables constructor)", 0x18a0d7, mustHex("be 00 00 00 08"), mustHex("be 00 00 00 02")},
	{"PreZygoteForkUnsafe (inlined TableOfTables constructor)", 0x18a12b, mustHex("be 00 00 00 08"), mustHex("be 00 00 00 02")},
	{"TableOfTables::TableOfTables", 0x18a1aa, mustHex("be 00 00 00 08"), mustHex("be 00 00 00 02")},
	{"TableOfTables::TableOfTables", 0x18a1f5, mustHex("be 00 00 00 08"), mustHex("be 00 00 00 02")},
	{"TableOfTables::~TableOfTables", 0x18a242, mustHex("be 00 00 00 08"), mustHex("be 00 00 00 02")},
	{"TableOfTables::~TableOfTables", 0x18a260, mustHex("be 00 00 00 08"), mustHex("be 00 00 00 02")},
	{"TableOfTables::AllocateIfNecessary", 0x18b805, mustHex("be 00 00 00 08"), mustHex("be 00 00 00 02")},
}

// tableKeep are places that look like the edits but must stay (the first level, the memfd chunk, the first-level
// index of generated code, the Operand the second load starts from): checked too, against a wrong library.
var tableKeep = []tableEdit{
	{"PreZygoteForkUnsafe: first level 128 MB", 0x18a105, mustHex("be 00 00 00 08"), nil},
	{"TableOfTables::TableOfTables: first level 128 MB", 0x18a1d5, mustHex("be 00 00 00 08"), nil},
	{"TableOfTables::~TableOfTables: first level munmap 128 MB", 0x18a252, mustHex("be 00 00 00 08"), nil},
	{"TableOfTables::~TableOfTables: 2^24 first-level entries", 0x18a223, mustHex("49 81 fe 00 00 00 01"), nil},
	{"EmitIndirectDispatch: first-level index and", 0x201e76, mustHex("c7 00 ff ff ff 00"), nil},
	{"EmitIndirectDispatch: Operand{base=rcx,index=rax,scale=3}", 0x201ea8, mustHex("49 bc 01 00 00 00 03 00 00 00"), nil},
	{"EmitIndirectDispatch: first load Operand (disp=0)", 0x201eb2, mustHex("4c 89 64 24 08 c7 44 24 10 00 00 00 00"), nil},
	{"EmitIndirectDispatch: second load Operand base/index/scale", 0x201f67, mustHex("4c 89 64 24 08"), nil},
	{"TableOfTables::AllocateIfNecessary: memfd 16 MB", 0x18b7f6, mustHex("be 00 00 00 01"), nil},
	{"TableOfTables::AllocateIfNecessary: mapping chunk 16 MB", 0x18b80a, mustHex("ba 00 00 00 01"), nil},
}

// PatchTable returns the library with the HINT patch (Patch) and the table patch. errs.Unsupported when the input is
// not the image's library, any byte the table patch checks does not match, or the result's hash is not
// TableFixSHA256; the input is never changed.
func PatchTable(original []byte) ([]byte, error) {
	data, err := Patch(original) // checks the input and returns a new slice
	if err != nil {
		return nil, err
	}
	if err := applyTable(data); err != nil {
		return nil, err
	}
	if digest := SHA256Hex(data); digest != TableFixSHA256 {
		return nil, errs.Newf(errs.Unsupported, "改完二级翻译表的 ARM 转译层库 sha256 %s 不是预期值", digest)
	}
	return data, nil
}

// applyTable checks every edit's and every kept place's bytes in data (the HINT-patched library) and then writes the
// edits. Nothing is written unless all of them check out.
func applyTable(data []byte) error {
	offs := make([]int, len(tableEdits))
	for k, e := range append(append([]tableEdit{}, tableEdits...), tableKeep...) {
		off, err := fileOffset(data, e.va, len(e.old))
		if err != nil {
			return errs.Newf(errs.Unsupported, "%s（0x%x）: %v", e.name, e.va, err)
		}
		if got := data[off : off+len(e.old)]; !bytes.Equal(got, e.old) {
			return errs.Newf(errs.Unsupported, "%s（0x%x）原字节不符: %s", e.name, e.va, hex.EncodeToString(got))
		}
		if k < len(offs) {
			offs[k] = off
		}
	}
	for k, e := range tableEdits {
		copy(data[offs[k]:], e.new)
	}
	return nil
}
