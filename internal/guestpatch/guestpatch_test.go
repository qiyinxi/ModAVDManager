package guestpatch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/hmfix"
	"modavd/internal/ndkfix"
	"modavd/internal/vkfix"
)

// TestForABI: only the verified x86_64 image gets patches, the Vulkan driver and the translation layer always, the
// graphics library's watchdog patch unless switched off; ARM64 (native ARM code, an unvalidated Vulkan HAL), an empty
// and an unknown ABI get none, whatever the switches say.
func TestForABI(t *testing.T) {
	ps := ForABI("x86_64", Options{GfxWatchdog: true})
	if len(ps) != 3 || ps[0].GuestPath != vkfix.GuestPath || ps[1].GuestPath != ndkfix.GuestPath ||
		ps[2].GuestPath != hmfix.GuestPath {
		t.Fatalf("x86_64: %+v", ps)
	}
	ps = ForABI("x86_64", Options{})
	if len(ps) != 2 || ps[0].GuestPath != vkfix.GuestPath || ps[1].GuestPath != ndkfix.GuestPath {
		t.Fatalf("x86_64, watchdog patch off: %+v", ps)
	}
	// the table patch takes the translation layer's place, same path, its own cache and hash
	ps = ForABI("x86_64", Options{GfxWatchdog: true, NDKTable: true})
	if len(ps) != 3 || ps[1].GuestPath != ndkfix.GuestPath || ps[1].FixSHA256 != ndkfix.TableFixSHA256 ||
		ps[1].CacheName != ndkfix.TableCacheName || ps[2].GuestPath != hmfix.GuestPath {
		t.Fatalf("x86_64 with the table patch: %+v", ps)
	}
	// off: the translation layer's profile is exactly NDK()'s
	ps = ForABI("x86_64", Options{GfxWatchdog: true})
	if ps[1].FixSHA256 != ndkfix.FixSHA256 || ps[1].CacheName != ndkfix.CacheName || ps[1].CachePath != NDK().CachePath {
		t.Fatalf("x86_64 without the table patch: %+v", ps[1])
	}
	for _, abi := range []string{"arm64-v8a", "", "x86", "X86_64", "mips"} {
		for _, o := range []Options{{}, {GfxWatchdog: true}, {GfxWatchdog: true, NDKTable: true}} {
			if ps := ForABI(abi, o); ps != nil {
				t.Errorf("%q %+v: %+v", abi, o, ps)
			}
		}
	}
}

// TestProfiles: each profile carries its own package's contract, and every guest path is one libfix.sh can take
// (absolute, no blanks: the script splits its arguments on them).
func TestProfiles(t *testing.T) {
	vk, ndk, hm, tab := Vulkan(), NDK(), HealthMonitor(), NDKTable()
	if vk.OrigSHA256 != vkfix.OrigSHA256 || vk.FixSHA256 != vkfix.FixSHA256 || vk.CacheName != vkfix.CacheName ||
		vk.UploadPath != vkfix.UploadPath || vk.Patch == nil {
		t.Errorf("vulkan: %+v", vk)
	}
	if ndk.OrigSHA256 != ndkfix.OrigSHA256 || ndk.FixSHA256 != ndkfix.FixSHA256 || ndk.CacheName != ndkfix.CacheName ||
		ndk.UploadPath != ndkfix.UploadPath || ndk.Patch == nil {
		t.Errorf("ndk: %+v", ndk)
	}
	if hm.OrigSHA256 != hmfix.OrigSHA256 || hm.FixSHA256 != hmfix.FixSHA256 || hm.CacheName != hmfix.CacheName ||
		hm.UploadPath != hmfix.UploadPath || hm.GuestPath != "/vendor/lib64/libandroidemu.so" ||
		hm.CachePath != "/data/local/tmp/libandroidemu.hmoff1.so" || hm.Patch == nil {
		t.Errorf("health monitor: %+v", hm)
	}
	// the table variant: the translation layer's image library, target and upload; its own cache and result
	if tab.GuestPath != ndk.GuestPath || tab.OrigSHA256 != ndk.OrigSHA256 || tab.UploadPath != ndk.UploadPath ||
		tab.Lib != ndk.Lib || tab.FixSHA256 != ndkfix.TableFixSHA256 || tab.CacheName != ndkfix.TableCacheName ||
		tab.CachePath != "/data/local/tmp/"+ndkfix.TableCacheName || tab.CacheName == ndk.CacheName ||
		tab.FixSHA256 == ndk.FixSHA256 || tab.Name == ndk.Name || tab.Patch == nil {
		t.Errorf("ndk table: %+v", tab)
	}
	// within one list of patches (ForABI's) no path is used twice
	for _, list := range [][]Profile{{vk, ndk, hm}, {vk, tab, hm}} {
		seen := map[string]bool{}
		for _, p := range list {
			for _, s := range []string{p.GuestPath, p.CachePath, p.UploadPath} {
				if !strings.HasPrefix(s, "/") || strings.ContainsAny(s, " \t'\"") || seen[s] {
					t.Errorf("%s: path %q", p.Name, s)
				}
				seen[s] = true
			}
			if len(p.OrigSHA256) != 64 || len(p.FixSHA256) != 64 || p.Name == "" || p.Lib == "" {
				t.Errorf("%s: %+v", p.Name, p)
			}
		}
	}
	if out, err := tab.Patch([]byte("x")); out != nil || err == nil {
		t.Error("ndk table patch accepted junk")
	}
	// the patch refuses anything but its image's library
	if out, err := ndk.Patch([]byte("x")); out != nil || err == nil {
		t.Error("ndk patch accepted junk")
	}
	if out, err := hm.Patch([]byte("x")); out != nil || err == nil {
		t.Error("health monitor patch accepted junk")
	}
	if SHA256Hex(nil) != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Error("SHA256Hex")
	}
}

// TestTranslatorVariantsRealLibrary: from the image's library, the translation layer profile ForABI picks with the
// table switch off makes exactly the HINT reference file (what modavd made before the switch existed), and with it on
// exactly the table reference file. The libraries are read from $MODAVD_TEST_NDKLIBS (skipped when absent).
func TestTranslatorVariantsRealLibrary(t *testing.T) {
	dir := os.Getenv("MODAVD_TEST_NDKLIBS")
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			t.Skipf("%s 不存在", name)
		}
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	orig := read("libndk_translation.so")
	for _, c := range []struct {
		table bool
		ref   string
	}{{false, ndkfix.CacheName}, {true, ndkfix.TableCacheName}} {
		p := ForABI("x86_64", Options{NDKTable: c.table})[1]
		want := read(p.CacheName)
		if p.CacheName != c.ref {
			t.Fatalf("table %v: cache name %s", c.table, p.CacheName)
		}
		got, err := p.Patch(orig)
		if err != nil || !bytes.Equal(got, want) || SHA256Hex(got) != p.FixSHA256 {
			t.Errorf("table %v: %s, %v; want the file %s", c.table, SHA256Hex(got), err, c.ref)
		}
	}
}
