package kernelsu

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"modavd/internal/testutil"
)

func TestPatchRamdiskPreservesDualStream(t *testing.T) {
	stream0 := encodeLZ4LegacyLiteral(packNewcCPIO([]cpioEntry{
		{ino: 1, mode: 0o40755, nlink: 2, name: "dev"},
		{ino: 2, mode: 0o100750, nlink: 1, name: "init", data: []byte("STOCK-INIT-ELF")},
	}))
	stream1 := encodeLZ4LegacyLiteral(packNewcCPIO([]cpioEntry{
		{ino: 10, mode: 0o100644, nlink: 1, name: "first_stage_ramdisk/fstab.ranchu", data: []byte("/dev/block/vda /system\n")},
	}))
	stock := append(append([]byte(nil), stream0...), stream1...)

	patched, err := PatchRamdisk(stock, []byte("KSUINIT-BIN"), []byte("KSU-LKM-BIN"))
	if err != nil {
		t.Fatalf("PatchRamdisk failed: %v", err)
	}

	s0, tail, err := splitFirstLZ4LegacyStream(patched)
	if err != nil {
		t.Fatalf("splitFirstLZ4LegacyStream failed: %v", err)
	}
	if !bytes.Equal(tail, stream1) {
		t.Fatalf("trailing vendor ramdisk stream was modified: got %d bytes, want %d bytes", len(tail), len(stream1))
	}
	entries, err := parseNewcCPIO(s0)
	if err != nil {
		t.Fatalf("parseNewcCPIO failed: %v", err)
	}
	got := map[string][]byte{}
	for _, e := range entries {
		got[e.name] = e.data
	}
	if string(got["init.real"]) != "STOCK-INIT-ELF" {
		t.Fatalf("init.real = %q, want STOCK-INIT-ELF", got["init.real"])
	}
	if string(got["init"]) != "KSUINIT-BIN" {
		t.Fatalf("init = %q, want KSUINIT-BIN", got["init"])
	}
	if string(got["kernelsu.ko"]) != "KSU-LKM-BIN" {
		t.Fatalf("kernelsu.ko = %q, want KSU-LKM-BIN", got["kernelsu.ko"])
	}

	// Patching an already patched ramdisk must be rejected.
	if _, err := PatchRamdisk(patched, []byte("KSUINIT-BIN"), []byte("KSU-LKM-BIN")); err == nil {
		t.Fatalf("expected error when patching already-patched ramdisk")
	}
}

func TestParseBzImageRelease(t *testing.T) {
	buf := make([]byte, 0x1000)
	copy(buf[0x202:0x206], []byte("HdrS"))
	binary.LittleEndian.PutUint16(buf[0x20E:0x210], 0x0400) // -> 0x0600
	copy(buf[0x600:], []byte("6.1.23-android14-4-00257-g7e35917775b8-ab9964412 (build-user@build-host) #1 SMP\x00"))

	rel, prefix, err := parseBzImageRelease(buf)
	if err != nil {
		t.Fatalf("parseBzImageRelease failed: %v", err)
	}
	if rel != "6.1.23-android14-4-00257-g7e35917775b8-ab9964412" {
		t.Fatalf("release = %q", rel)
	}
	if prefix != "6.1.23" {
		t.Fatalf("prefix = %q", prefix)
	}
}

func TestValidateLKM(t *testing.T) {
	release := WindowsX64API34Profile.KernelRelease
	for _, tc := range []struct {
		name   string
		module []byte
		valid  bool
	}{
		{"locked", testutil.KernelSUTestModule("kernelsu", release+" SMP", false), true},
		{"different build", testutil.KernelSUTestModule("kernelsu", "6.1.23-different SMP", false), false},
		{"unloadable", testutil.KernelSUTestModule("kernelsu", release+" SMP", true), false},
		{"name outside modinfo", append(testutil.KernelSUTestModule("other", release+" SMP", false), []byte("name=kernelsu\x00")...), false},
		{"not ELF", []byte("not an elf"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := ValidateLKM(tc.module, release); (err == nil) != tc.valid {
				t.Fatalf("ValidateLKM: %q, %v", got, err)
			}
		})
	}
}

func TestInspectModuleZip(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "vector.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("module.prop")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("id=zygisk_vector\nname=Vector\nversion=v2.2\nauthor=JingMatrix\n"))
	_ = zw.Close()
	_ = f.Close()

	meta, err := InspectModuleZip(zipPath)
	if err != nil {
		t.Fatalf("InspectModuleZip failed: %v", err)
	}
	if meta.ID != "zygisk_vector" || meta.Name != "Vector" || meta.InstallPriority() != 2 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
}
