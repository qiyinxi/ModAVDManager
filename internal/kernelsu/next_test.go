package kernelsu

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestNextProfileKMI(t *testing.T) {
	for _, r := range []string{"6.12.81-android16-6-gabc", "6.12.110-android16-7"} {
		p, err := NextProfile(r)
		if err != nil || p.KMI != "android16-6.12" || p.Version != "3.3.2" || len(p.Files) != 4 {
			t.Fatal(p, err)
		}
		for j, f := range p.Files {
			if f.Name != []string{"ksuinit", "kernelsu.ko", "ksud", "manager.apk"}[j] || f.IsManager != (f.Name == "manager.apk") || len(f.SHA256) != 64 || f.Size == 0 {
				t.Fatal(f)
			}
		}
	}
	for _, r := range []string{"", "6.12.81-android160-6", "6.1.23-android14", "6.18.0-android17-1", "6.12.8-android15-6"} {
		if _, err := NextProfile(r); err == nil {
			t.Fatal(r)
		}
	}
}

func TestNextRamdisk(t *testing.T) {
	dir := t.TempDir()
	input := func(name string, b []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stock := func(init string) []byte {
		return append(encodeLZ4LegacyLiteral(packNewcCPIO([]cpioEntry{{name: "init", data: []byte(init)}})), encodeLZ4LegacyLiteral(packNewcCPIO([]cpioEntry{{name: "vendor"}}))...)
	}
	base := input("ramdisk.img", stock("stock"))
	p, _ := NextProfile("6.12.81-android16-6")
	set := func(i int, data string) {
		b := []byte(data)
		input(p.Files[i].Name, b)
		p.Files[i].Size = int64(len(b))
		p.Files[i].SHA256 = fmt.Sprintf("%x", sha256.Sum256(b))
	}
	for j, f := range p.Files {
		if !f.IsManager {
			set(j, f.Name)
		}
	}
	build := func() string {
		path, err := NextRamdisk(filepath.Join(dir, "cache"), base, dir, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := build()
	original, err := PatchRamdisk(stock("stock"), []byte("ksuinit"), []byte("kernelsu.ko"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(data, original) {
		t.Fatal("existing streams changed", err)
	}
	extra, tail, err := splitFirstLZ4LegacyStream(data[len(original):])
	if err != nil || len(tail) != 0 {
		t.Fatal("bad extra stream", err)
	}
	files, err := parseNewcCPIO(extra)
	if err != nil || len(files) != 1 || files[0].name != "ksu_config" || string(files[0].data) != "allow_shell=1" || files[0].mode != 0100644 {
		t.Fatal(files, err)
	}
	before, _ := os.Stat(path)
	if build() != path {
		t.Fatal("not shared")
	}
	after, _ := os.Stat(path)
	if !os.SameFile(before, after) {
		t.Fatal("rewrote cached file")
	}
	seen := map[string]bool{path: true}
	for j := -1; j < len(p.Files); j++ {
		if j < 0 {
			input("ramdisk.img", stock("different"))
		} else {
			if p.Files[j].IsManager {
				continue
			}
			set(j, "different")
		}
		changed := build()
		if seen[changed] {
			t.Fatal("stale key", j)
		}
		seen[changed] = true
	}
	input("ksud", []byte("corrupted"))
	if _, err := NextRamdisk(dir, base, dir, p, nil); err == nil {
		t.Fatal("unverified daemon")
	}
}

func TestNextRamdiskFirstProgram(t *testing.T) {
	vendor := encodeLZ4LegacyLiteral(packNewcCPIO([]cpioEntry{{name: "vendor"}}))
	stock := append(encodeLZ4LegacyLiteral(packNewcCPIO([]cpioEntry{{ino: 7, name: "init", data: []byte("stock")}})), vendor...)
	cache := t.TempDir()
	plain, err := cachedRamdisk(cache, stock, []byte("ksuinit"), []byte("ko"), []byte("ksud"), nil)
	if err != nil {
		t.Fatal(err)
	}
	path, err := cachedRamdisk(cache, stock, []byte("ksuinit"), []byte("ko"), []byte("ksud"), []byte("first"))
	if err != nil || path == plain {
		t.Fatal(path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stream, tail, err := splitFirstLZ4LegacyStream(data)
	if err != nil || !bytes.HasPrefix(tail, vendor) {
		t.Fatal(err)
	}
	files, err := parseNewcCPIO(stream)
	if err != nil {
		t.Fatal(err)
	}
	got, inodes := map[string]string{}, map[uint32]bool{}
	for _, f := range files {
		got[f.name] = string(f.data)
		inodes[f.ino] = true
		if f.data != nil && f.name != "init.real" && f.name != "kernelsu.ko" && f.mode != 0o100750 {
			t.Fatalf("%s has mode %o", f.name, f.mode)
		}
	}
	want := map[string]string{"init": "first", "init.ksu": "ksuinit", "init.real": "stock", "kernelsu.ko": "ko"}
	if !maps.Equal(got, want) || len(inodes) != len(want) {
		t.Fatal(got, inodes)
	}
}

func TestCrashesWithIBT(t *testing.T) {
	with := func(sha string) Profile {
		return Profile{Files: []File{{Name: "ksuinit", SHA256: ibtCrashLKM}, {Name: "kernelsu.ko", IsLKM: true, SHA256: sha}}}
	}
	if !with(ibtCrashLKM).CrashesWithIBT() {
		t.Error("the v1.0.0 module is not recognized")
	}
	// Pinning any other module ends it without a second change.
	if with("fixed").CrashesWithIBT() || (Profile{}).CrashesWithIBT() {
		t.Error("another module is taken for the v1.0.0 one")
	}
}
