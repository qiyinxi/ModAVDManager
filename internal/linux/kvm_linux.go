//go:build linux && amd64

package linux

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// From linux/kvm.h: KVM_GET_SUPPORTED_CPUID, _IOWR(0xAE, 0x05, struct kvm_cpuid2), and KVM_MAX_CPUID_ENTRIES, the
// most entries KVM returns.
const (
	kvmGetSupportedCPUID = 0xC008AE05
	kvmMaxCPUIDEntries   = 256
)

type kvmCPUIDEntry struct {
	function, index, flags uint32
	eax, ebx, ecx, edx     uint32
	_                      [3]uint32
}

type kvmCPUID struct {
	nent, _ uint32
	entries [kvmMaxCPUIDEntries]kvmCPUIDEntry
}

// KVMGuestIBT reports whether KVM offers its guests Indirect Branch Tracking. The host's "ibt" flag in /proc/cpuinfo
// does not answer that: KVM virtualizes CET only since Linux 6.18, never on AMD, and not with every module option.
func KVMGuestIBT() (bool, error) {
	cpuid, err := kvmSupportedCPUID()
	if err != nil {
		return false, err
	}
	return cpuid.ibt(), nil
}

func kvmSupportedCPUID() (*kvmCPUID, error) {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cpuid := &kvmCPUID{nent: kvmMaxCPUIDEntries}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), kvmGetSupportedCPUID, uintptr(unsafe.Pointer(cpuid))); errno != 0 {
		return nil, fmt.Errorf("KVM_GET_SUPPORTED_CPUID: %w", errno)
	}
	return cpuid, nil
}

// ibt: CPUID leaf 7, subleaf 0, EDX bit 20.
func (c *kvmCPUID) ibt() bool {
	for _, e := range c.entries[:min(c.nent, kvmMaxCPUIDEntries)] {
		if e.function == 7 && e.index == 0 {
			return e.edx&(1<<20) != 0
		}
	}
	return false
}
