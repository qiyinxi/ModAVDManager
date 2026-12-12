// Copyright 2026 jinghero

package usage

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"modavd/internal/errs"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

func fixture(t *testing.T, dir, rel string) string {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, 8192), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBreakdown(t *testing.T) {
	dir := testutil.TempDir(t)
	for _, rel := range []string{
		"avd/mas_2.ini", "avd/mas_2.avd/userdata-qemu.img", "avd/mas_2.avd/userdata-qemu.img.qcow2",
		"avd/mas_2.avd/system.img.qcow2", "avd/mas_2.avd/vendor.img.qcow2", "avd/mas_2.avd/snapshots/disk",
		"AVD/MAS_12.AVD/cache.img", "avd/mas_1.avd.old/data", "avd/mas_1.ini.old", "extra.txt",
		"sdk/emulator/emulator.exe", "sdk/system-images/system.img", "components/ime.apk", "guest-patches/x", "tools/modavd.exe", "ModAVD.exe",
		"ModAVD.app/Contents/MacOS/ModAVD", "modavd", "sdk/.staging/platform-tools/adb.exe",
		"logs/session", "ModAVD-问题信息-2026.zip", "downloads/file.part", ".update/download/item", "shader-cache/a",
		"avd/mas_2.avd/missing",
	} {
		fixture(t, dir, rel)
	}
	got, err := scan(t.Context(), dir, func(_ *os.File, path string, _ fs.FileInfo) (uint64, fileID, error) {
		if filepath.Base(path) == "missing" {
			return 0, fileID{}, fs.ErrPermission
		}
		return 1, fileID{}, nil
	}, func(string) (uint64, error) { return 0, fs.ErrPermission })
	if err != nil {
		t.Fatal(err)
	}
	if got.TotalBytes != 24 || got.InstancesBytes != 7 || got.OtherBytes != 3 || got.ComponentsBytes != 8 ||
		got.CacheBytes != 4 || got.LogsBytes != 2 || got.FreeBytes != nil || got.Unreadable != 1 || got.SkippedLinks != 0 {
		t.Fatalf("usage %+v", got)
	}
	want := Instance{Index: 2, TotalBytes: 6, DataBytes: 2, OverlayBytes: 2, OtherBytes: 2}
	if len(got.Instances) != 2 || *got.Instances[0] != want || got.Instances[1].Index != 12 {
		t.Fatalf("instances %+v", got.Instances)
	}
}

func TestLinksAndCancel(t *testing.T) {
	dir := testutil.TempDir(t)
	file := fixture(t, dir, "logs/one")
	r := &root.Root{Dir: dir}
	before, err := Scan(t.Context(), r)
	if err != nil || before.TotalBytes == 0 || before.FreeBytes == nil || before.Instances == nil {
		t.Fatalf("initial scan %+v %v", before, err)
	}
	if err := os.Link(file, filepath.Join(dir, "two")); err != nil {
		t.Fatal(err)
	}
	links := 0
	outside := testutil.TempDir(t)
	fixture(t, outside, "not-in-root")
	if err := os.Symlink(outside, filepath.Join(dir, "outside")); err == nil {
		links++
		if _, err := Scan(t.Context(), &root.Root{Dir: filepath.Join(dir, "outside")}); err == nil {
			t.Fatal("linked root was followed")
		}
	} else {
		t.Log(err)
	}
	result, err := Scan(t.Context(), r)
	if err != nil || result.TotalBytes != before.TotalBytes || result.SkippedLinks != links || result.Unreadable != 0 {
		t.Fatalf("links %+v %v", result, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Scan(ctx, r); errs.CodeOf(err) != errs.Canceled {
		t.Errorf("cancellation: %v", err)
	}
	if _, err := Scan(t.Context(), &root.Root{Dir: file}); err == nil {
		t.Error("expected root error")
	}
}
