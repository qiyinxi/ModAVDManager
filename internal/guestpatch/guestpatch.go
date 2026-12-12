// Package guestpatch lists the guest library patches modavd bind-mounts after boot (internal/emu/guestfix.go,
// internal/guest/scripts/libfix.sh), and on an instance with a writable system image also writes into the instance's
// own overlay (internal/emu/guestbake.go): per library its path in the image, the hash it must have there, and the
// patched copy made from it on the user's machine (the patched files are never distributed).
package guestpatch

import (
	"crypto/sha256"
	"encoding/hex"

	"modavd/internal/hmfix"
	"modavd/internal/ndkfix"
	"modavd/internal/vkfix"
)

// SHA256Hex is the lower-case hex sha256 the profiles and libfix.sh compare.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Profile keeps one verified guest library's byte contract together. An ABI alone does not make a different
// Android release compatible with a binary patch: the image's file has to have OrigSHA256.
type Profile struct {
	Name string // the patch, in messages: "客体 Vulkan 驱动补丁"
	Lib  string // the library, in messages: "客体驱动库"

	GuestPath  string // the image's library, where the patched copy is mounted
	CachePath  string // the guest's cached patched copy (relabelled like GuestPath, so adb cannot write it)
	UploadPath string // where the host pushes the patched copy when the guest has no valid cache
	CacheName  string // file name of the host's cached patched copy in <root>\guest-patches

	OrigSHA256 string
	FixSHA256  string
	Patch      func([]byte) ([]byte, error)
}

// guestCacheDir holds the guest caches, next to the scripts.
const guestCacheDir = "/data/local/tmp/"

// Vulkan is the guest Vulkan encoder fix (khrfix + bindlock2 + template rollover, internal/vkfix). Its upload name is
// AUTO-MAS's vulkanfix.sh's; the cache name and hash are not (AUTO-MAS's library lacks the template fix), so a library
// AUTO-MAS mounted reads as ALREADY with another hash and is left alone until the next boot.
func Vulkan() Profile {
	return Profile{Name: "客体 Vulkan 驱动补丁", Lib: "客体驱动库",
		GuestPath: vkfix.GuestPath, CachePath: guestCacheDir + vkfix.CacheName, UploadPath: vkfix.UploadPath,
		CacheName: vkfix.CacheName, OrigSHA256: vkfix.OrigSHA256, FixSHA256: vkfix.FixSHA256, Patch: vkfix.Patch}
}

// NDK is the ARM translation layer fix (WFE / WFI / SEV / SEVL as NOP, internal/ndkfix; ModAVD/ModAVD#131).
func NDK() Profile {
	return Profile{Name: "ARM 转译层补丁", Lib: "ARM 转译层库",
		GuestPath: ndkfix.GuestPath, CachePath: guestCacheDir + ndkfix.CacheName, UploadPath: ndkfix.UploadPath,
		CacheName: ndkfix.CacheName, OrigSHA256: ndkfix.OrigSHA256, FixSHA256: ndkfix.FixSHA256, Patch: ndkfix.Patch}
}

// NDKTable is NDK with the translation table patch on top (internal/ndkfix table.go; modavd.toml
// guest.ndk_table_patch, on by default). The same image library, mounted at the same path in place of NDK (one file
// can only be mounted once), with its own cache name and hash: the switch picks the one or the other file, neither
// overwrites the other, and NDK's stays byte for byte what it was.
func NDKTable() Profile {
	return Profile{Name: "ARM 转译层补丁（含二级翻译表）", Lib: "ARM 转译层库",
		GuestPath: ndkfix.GuestPath, CachePath: guestCacheDir + ndkfix.TableCacheName, UploadPath: ndkfix.UploadPath,
		CacheName: ndkfix.TableCacheName, OrigSHA256: ndkfix.OrigSHA256, FixSHA256: ndkfix.TableFixSHA256,
		Patch: ndkfix.PatchTable}
}

// HealthMonitor turns off the guest graphics library's watchdog thread (gfxstream HealthMonitor, internal/hmfix).
func HealthMonitor() Profile {
	return Profile{Name: "客体图形库看门狗补丁", Lib: "客体图形库",
		GuestPath: hmfix.GuestPath, CachePath: guestCacheDir + hmfix.CacheName, UploadPath: hmfix.UploadPath,
		CacheName: hmfix.CacheName, OrigSHA256: hmfix.OrigSHA256, FixSHA256: hmfix.FixSHA256, Patch: hmfix.Patch}
}

// Options are the instance's switches of the patches that can be turned off or on (its modavd.toml, internal/
// instsettings); the zero value is not the defaults.
type Options struct {
	GfxWatchdog bool // HealthMonitor: guest.gfx_watchdog_patch, on by default
	NDKTable    bool // NDKTable in place of NDK: guest.ndk_table_patch, on by default
}

// ForABI selects the patches for the instance's guest ABI, independently of the manager's host architecture. Only
// the API34 x86_64 image's libraries are verified. An ARM64 guest runs ARM code natively (no translation layer), and
// the Mac API35 image has no /vendor/lib64/libvulkan_enc.so; its different Vulkan HAL must not inherit either the
// retired API34 ARM64 edits or the x86 patch. nil: nothing applies. o leaves out the patches switched off.
func ForABI(abi string, o Options) []Profile {
	switch abi {
	case "x86_64":
		ndk := NDK()
		if o.NDKTable {
			ndk = NDKTable()
		}
		ps := []Profile{Vulkan(), ndk}
		if o.GfxWatchdog {
			ps = append(ps, HealthMonitor())
		}
		return ps
	default:
		return nil
	}
}

// AllForABI is every patch ForABI may select for the ABI, whatever the switches (NDK and NDKTable both, one target):
// what a boot may have written into the instance's overlay earlier (internal/emu guestbake.go).
func AllForABI(abi string) []Profile {
	if abi == "" {
		abi = "x86_64"
	}
	switch abi {
	case "x86_64":
		return []Profile{Vulkan(), NDK(), NDKTable(), HealthMonitor()}
	default:
		return nil
	}
}
