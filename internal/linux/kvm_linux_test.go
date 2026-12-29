//go:build linux && amd64

package linux

import (
	"errors"
	"io/fs"
	"os"
	"slices"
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
	cpuid, err := kvmSupportedCPUID()
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	// Every x86-64 processor KVM runs on has leaf 1 with long-known bits: the answer is really parsed.
	const fpuTSCSSE2 = 1 | 1<<4 | 1<<26
	if !slices.ContainsFunc(cpuid.entries[:cpuid.nent], func(e kvmCPUIDEntry) bool {
		return e.function == 1 && e.edx&fpuTSCSSE2 == fpuTSCSSE2
	}) {
		t.Fatalf("no plausible leaf 1 in %d entries", cpuid.nent)
	}
	got := cpuid.ibt()
	info, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		t.Fatal(err)
	}
	// KVM never offers what the processor lacks.
	if host := strings.Contains(string(info), " ibt"); got && !host {
		t.Fatal("KVM offers IBT on a processor without it")
	}
	t.Logf("%d entries, KVM offers IBT: %v", cpuid.nent, got)
}
