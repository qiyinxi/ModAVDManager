// Copyright 2026 jinghero

package usage

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"modavd/internal/host"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

func TestSparseDisk(t *testing.T) {
	dir := testutil.TempDir(t)
	path := fixture(t, dir, "avd/mas_3.avd/userdata-qemu.img.qcow2")
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var returned uint32
	if err := windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &returned, nil); err != nil {
		if err == windows.ERROR_INVALID_FUNCTION || err == windows.ERROR_NOT_SUPPORTED {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	const logical = 8 << 30
	if _, err := f.WriteAt([]byte("end"), logical-3); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	want, err := host.AllocatedFileBytes(path)
	if err != nil || want == 0 || want >= logical {
		t.Fatalf("allocation %d %v", want, err)
	}
	got, err := Scan(t.Context(), &root.Root{Dir: dir})
	if err != nil || got.TotalBytes != want || got.Unreadable != 0 || len(got.Instances) != 1 || got.Instances[0].DataBytes != want {
		t.Fatalf("want %d, got %+v %v", want, got, err)
	}
	t.Logf("logical %d allocated %d", logical, want)
}

func TestAllocationRejectsReplacedParent(t *testing.T) {
	dir := testutil.TempDir(t)
	outside := testutil.TempDir(t)
	fixture(t, outside, "data")
	anchor, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer anchor.Close()
	if err := os.Symlink(outside, filepath.Join(dir, "parent")); err != nil {
		t.Skip(err)
	}
	if _, _, err := allocation(anchor, filepath.Join("parent", "data"), nil); err == nil {
		t.Fatal("followed a redirected parent")
	}
}

// A running instance can hold a disk without sharing read access. The
// directory entry and FILE_READ_ATTRIBUTES are still available.
func TestExclusiveDisk(t *testing.T) {
	dir := testutil.TempDir(t)
	path := fixture(t, dir, "avd/mas_3.avd/userdata-qemu.img")
	r := &root.Root{Dir: dir}
	before, err := Scan(t.Context(), r)
	if err != nil || before.TotalBytes == 0 {
		t.Fatalf("initial scan %+v %v", before, err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	got, err := Scan(t.Context(), r)
	if err != nil || got.TotalBytes != before.TotalBytes || got.Unreadable != 0 {
		t.Fatalf("want %d bytes, got %+v %v", before.TotalBytes, got, err)
	}
}
