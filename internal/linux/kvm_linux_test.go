//go:build linux && amd64

package linux

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"unsafe"
)

func TestKVMCPUIDIBT(t *testing.T) {
	// The kernel reads and writes these structs: their sizes are part of the ioctl.
	if e, c := unsafe.Sizeof(kvmCPUIDEntry{}), unsafe.Sizeof(kvmCPUID{}); e != 40 || c != 8+40*kvmMaxCPUIDEntries {
		t.Fatalf("entry %d bytes, cpuid %d bytes", e, c)
	}
	const ibt = 1 << 20
	for _, tc := range []struct {
		name    string
		entries []kvmCPUIDEntry
		want    bool
	}{
		{"none", nil, false},
		{"offered", []kvmCPUIDEntry{{function: 1, edx: ibt}, {function: 7, edx: ibt | 1<<28}}, true},
		{"other bits only", []kvmCPUIDEntry{{function: 7, ecx: 1 << 7, edx: ^uint32(ibt)}}, false},
		{"other subleaf", []kvmCPUIDEntry{{function: 7, index: 1, edx: ibt}, {function: 7, index: 0}}, false},
	} {
		c := kvmCPUID{nent: uint32(len(tc.entries))}
		copy(c.entries[:], tc.entries)
		if got := c.ibt(); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// Entries past nent are leftovers of the buffer.
	c := kvmCPUID{nent: 1}
	c.entries[1] = kvmCPUIDEntry{function: 7, edx: ibt}
	if c.ibt() {
		t.Error("read past nent")
	}
}

func TestKVMGuestIBTOnThisHost(t *testing.T) {
	got, err := KVMGuestIBT()
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		t.Fatal(err)
	}
	// KVM never offers what the processor lacks.
	if host := strings.Contains(string(info), " ibt"); got && !host {
		t.Fatal("KVM offers IBT on a processor without it")
	}
	t.Logf("KVM offers IBT: %v", got)
}
