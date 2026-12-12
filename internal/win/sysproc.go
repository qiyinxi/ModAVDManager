//go:build windows

package win

import (
	"encoding/binary"
	"errors"
	"unicode/utf16"
	"unsafe"
)

// systemProcessInformation is SYSTEM_INFORMATION_CLASS SystemProcessInformation.
const systemProcessInformation = 5

// ProcessCounters is one entry of SystemProcesses (host.ProcessCounters has the same fields).
type ProcessCounters struct {
	PID        uint32
	Name       string
	Created    uint64
	CPUTime    uint64
	PageFaults uint64
	HardFaults uint64
	WorkingSet uint64
	Commit     uint64
}

// SYSTEM_PROCESS_INFORMATION on 64-bit Windows (phnt's layout; HardFaultCount since Windows 7). Offsets in bytes.
const (
	spiNextEntry      = 0
	spiHardFaults     = 16
	spiCreateTime     = 32
	spiUserTime       = 40
	spiKernelTime     = 48
	spiNameLength     = 56 // UNICODE_STRING.Length, in bytes
	spiNameBuffer     = 64 // UNICODE_STRING.Buffer
	spiPID            = 80
	spiPageFaults     = 128
	spiWorkingSet     = 144
	spiPagefileUsage  = 184 // the private commit charge (PROCESS_MEMORY_COUNTERS_EX.PrivateUsage)
	spiMinEntryLength = 216
)

var errProcessTable = errors.New("进程表的格式认不出")

// SystemProcesses reads every process's name and counters in one NtQuerySystemInformation call: the same numbers
// GetProcessMemoryInfo gives, plus the hard faults, without opening any process.
func SystemProcesses() ([]ProcessCounters, error) {
	if err := procNtQuerySystemInformation.Find(); err != nil {
		return nil, err
	}
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return nil, errProcessTable // the offsets above are the 64-bit layout
	}
	size := uint32(1 << 20)
	for range 6 {
		buf := make([]uint64, size/8) // 8-byte aligned, as the structure needs
		var ret uint32
		st, _, _ := procNtQuerySystemInformation.Call(systemProcessInformation, uintptr(unsafe.Pointer(&buf[0])),
			uintptr(size), uintptr(unsafe.Pointer(&ret)))
		switch uint32(st) {
		case 0:
			b := unsafe.Slice((*byte)(unsafe.Pointer(&buf[0])), len(buf)*8)
			return parseSystemProcesses(b, uint64(uintptr(unsafe.Pointer(&buf[0]))))
		case statusInfoLengthMismatch, statusBufferOverflow, statusBufferTooSmall:
			// processes come and go between the calls: ask for some more than it said
			size = (max(ret+ret/4, size*2) + 7) &^ 7
		default:
			return nil, ntError(st)
		}
	}
	return nil, errProcessTable
}

// parseSystemProcesses walks the SYSTEM_PROCESS_INFORMATION entries in b, which the kernel wrote at address base. An
// image name is read only where it lies inside b (the kernel puts the names in the same buffer), never through the
// pointer itself.
func parseSystemProcesses(b []byte, base uint64) ([]ProcessCounters, error) {
	le := binary.LittleEndian
	var out []ProcessCounters
	for off := 0; ; {
		if off+spiMinEntryLength > len(b) {
			return out, errProcessTable
		}
		e := b[off:]
		p := ProcessCounters{
			PID:        uint32(le.Uint64(e[spiPID:])),
			Created:    le.Uint64(e[spiCreateTime:]),
			CPUTime:    le.Uint64(e[spiUserTime:]) + le.Uint64(e[spiKernelTime:]),
			HardFaults: uint64(le.Uint32(e[spiHardFaults:])),
			PageFaults: uint64(le.Uint32(e[spiPageFaults:])),
			WorkingSet: le.Uint64(e[spiWorkingSet:]),
			Commit:     le.Uint64(e[spiPagefileUsage:]),
		}
		if n, ptr := uint64(le.Uint16(e[spiNameLength:])), le.Uint64(e[spiNameBuffer:]); n > 0 && ptr >= base &&
			ptr-base+n <= uint64(len(b)) {
			s := b[ptr-base : ptr-base+n]
			u := make([]uint16, n/2)
			for k := range u {
				u[k] = le.Uint16(s[2*k:])
			}
			p.Name = string(utf16.Decode(u))
		}
		out = append(out, p)
		next := int(le.Uint32(e[spiNextEntry:]))
		if next == 0 {
			return out, nil
		}
		if next < spiMinEntryLength {
			return out, errProcessTable
		}
		off += next
	}
}
