// Package hmfix builds the guest graphics library libandroidemu.so with the gfxstream HealthMonitor turned off, from
// the image's own /vendor/lib64/libandroidemu.so (Google's android-34 google_apis x86_64 r14 image, UE1A.230829.050) on
// the user's machine; the patched file is never distributed.
//
// The image's goldfish-opengl was built with -DENABLE_ANDROID_HEALTH_MONITOR, so every GL / Vulkan client process
// (SurfaceFlinger, system_server, every game) starts a watchdog thread, and every AddressSpaceStream flush / wait and
// every host-connection VkEncoder call queues a start and a stop event for it (a lock, clock_gettime, two heap events
// freed on the watchdog thread). The thread wakes about once a second and sorts what queued up: measured 1–5 % of a
// core per game process (Onmyoji's courtyard 5 %, Arknights' main screen about 2 %, Star Rail's open world 1.1–1.4 %).
// All it does with that is log "Logging hang event" to logcat when a call has waited over 5 s: nothing aborts, nothing
// reaches the host. Upstream deleted it (gfxstream 7ecccf04, 2024-08: "not used in CF/AAOS/Emulator").
//
// CreateHealthMonitor becomes the source's own #else branch, `return nullptr`: its first 11 bytes store a null
// unique_ptr through the sret pointer (rdi) and return that pointer, where the original stores the new monitor through
// the same pointer and returns it. The only caller is libOpenglSystemCommon's getGlobalHealthMonitor (through the
// PLT). Every user takes null: HealthWatchdog's constructor tests the monitor and leaves its id empty, the stop calls
// run only with an id, getGlobalHealthMonitor's atexit destructor tests the pointer (checked one by one: 607 sites in
// libvulkan_enc, 8 in libOpenglSystemCommon). The 64-bit library is the only one: the image has no 32-bit ABI.
//
// The edit is in place and of the same length; build-id, symbols, relocations and data stay as they are.
package hmfix

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"

	"modavd/internal/errs"
)

const (
	// The image's library (104896 bytes, build-id BuildID) and the patched one.
	OrigSHA256 = "6020e5b8057b9f9338016e0968e6cc3ed3e923d021f74bf35a23f32fd1d3aae5"
	FixSHA256  = "4e087d0cf916b0277fba2d77859f104db167d3635673b1594d53da9405e59afd"
	BuildID    = "22304483b8460d3538a30355ce0965d4"
	// Where the guest library lives, and where the host uploads the patched copy for libfix.sh.
	GuestPath  = "/vendor/lib64/libandroidemu.so"
	UploadPath = "/data/local/tmp/hmfix-upload.so"
	// File name of the cached patched library in <root>\guest-patches and in the guest's /data/local/tmp. A new patch
	// gets a new name.
	CacheName = "libandroidemu.hmoff1.so"

	// createVA is android::base::guest::CreateHealthMonitor(HealthMonitorConsumer&, unsigned long) (dynsym, T).
	createVA = 0x14120
)

var (
	// push %r15; push %r14; push %r12; push %rbx; push %rax; mov %rdx,%rbx: the function's first 11 bytes
	origEntry = []byte{0x41, 0x57, 0x41, 0x56, 0x41, 0x54, 0x53, 0x50, 0x48, 0x89, 0xd3}
	// movq $0x0,(%rdi); movq %rdi,%rax; ret
	fixEntry = []byte{0x48, 0xc7, 0x07, 0x00, 0x00, 0x00, 0x00, 0x48, 0x89, 0xf8, 0xc3}
)

func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Patch returns the patched library. errs.Unsupported when the input's hash, the entry bytes or the result's hash does
// not match; the input is never changed.
func Patch(original []byte) ([]byte, error) {
	if digest := SHA256Hex(original); digest != OrigSHA256 {
		return nil, errs.Newf(errs.Unsupported, "客体图形库 libandroidemu sha256 %s 不是预期版本", digest)
	}
	data := bytes.Clone(original)
	if err := apply(data); err != nil {
		return nil, err
	}
	if digest := SHA256Hex(data); digest != FixSHA256 {
		return nil, errs.Newf(errs.Unsupported, "改完的客体图形库 libandroidemu sha256 %s 不是预期值", digest)
	}
	return data, nil
}

// apply checks CreateHealthMonitor's first bytes in data and replaces them with fixEntry; nothing is written when they
// do not match.
func apply(data []byte) error {
	off, err := fileOffset(data, createVA, len(origEntry))
	if err != nil {
		return errs.Newf(errs.Unsupported, "CreateHealthMonitor（0x%x）: %v", createVA, err)
	}
	if got := data[off : off+len(origEntry)]; !bytes.Equal(got, origEntry) {
		return errs.Newf(errs.Unsupported, "CreateHealthMonitor（0x%x）原字节不符: %s", createVA, hex.EncodeToString(got))
	}
	copy(data[off:], fixEntry)
	return nil
}

// fileOffset maps the virtual address range [va, va+n) to a file offset through the executable PT_LOAD that holds it
// in the file.
func fileOffset(data []byte, va, n int) (int, error) {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD || p.Flags&elf.PF_X == 0 {
			continue
		}
		start, end := p.Vaddr, p.Vaddr+p.Filesz
		if uint64(va) >= start && uint64(va+n) <= end {
			off := int(p.Off + uint64(va) - start)
			if off < 0 || off+n > len(data) {
				break
			}
			return off, nil
		}
	}
	return 0, errs.Newf(errs.Unsupported, "不在可执行段里")
}
