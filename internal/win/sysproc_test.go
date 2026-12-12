//go:build windows

package win

import (
	"encoding/binary"
	"os"
	"strings"
	"testing"
	"unicode/utf16"
)

// entry writes one SYSTEM_PROCESS_INFORMATION at off in b (size bytes, the name right after the fixed part).
func putEntry(b []byte, base uint64, off, size int, last bool, p ProcessCounters) {
	le := binary.LittleEndian
	e := b[off:]
	if !last {
		le.PutUint32(e[spiNextEntry:], uint32(size))
	}
	le.PutUint32(e[spiHardFaults:], uint32(p.HardFaults))
	le.PutUint64(e[spiCreateTime:], p.Created)
	le.PutUint64(e[spiUserTime:], p.CPUTime/2)
	le.PutUint64(e[spiKernelTime:], p.CPUTime-p.CPUTime/2)
	le.PutUint64(e[spiPID:], uint64(p.PID))
	le.PutUint32(e[spiPageFaults:], uint32(p.PageFaults))
	le.PutUint64(e[spiWorkingSet:], p.WorkingSet)
	le.PutUint64(e[spiPagefileUsage:], p.Commit)
	if p.Name != "" {
		u := utf16.Encode([]rune(p.Name))
		nameOff := off + spiMinEntryLength
		for k, c := range u {
			le.PutUint16(b[nameOff+2*k:], c)
		}
		le.PutUint16(e[spiNameLength:], uint16(2*len(u)))
		le.PutUint64(e[spiNameBuffer:], base+uint64(nameOff))
	}
}

func TestParseSystemProcesses(t *testing.T) {
	const base, size = 0x10000, 400
	b := make([]byte, 3*size)
	want := []ProcessCounters{
		{PID: 0},
		{PID: 4242, Name: "qemu-system-x86_64.exe", Created: 1234, CPUTime: 293, PageFaults: 900, HardFaults: 70, WorkingSet: 1 << 30, Commit: 6 << 30},
		{PID: 77, Name: "MuMuVMMHeadless.exe", Created: 99, WorkingSet: 5, Commit: 6},
	}
	for k, p := range want {
		putEntry(b, base, k*size, size, k == len(want)-1, p)
	}
	got, err := parseSystemProcesses(b, base)
	if err != nil || len(got) != len(want) {
		t.Fatalf("parse = %+v, %v", got, err)
	}
	for k := range want {
		if got[k] != want[k] {
			t.Errorf("entry %d = %+v, want %+v", k, got[k], want[k])
		}
	}

	// a name pointing outside the buffer is not read; a broken chain is an error, with what was read so far
	bad := make([]byte, 2*size)
	putEntry(bad, base, 0, size, false, ProcessCounters{PID: 5})
	binary.LittleEndian.PutUint16(bad[spiNameLength:], 8)
	binary.LittleEndian.PutUint64(bad[spiNameBuffer:], base+uint64(len(bad)))
	binary.LittleEndian.PutUint32(bad[size+spiNextEntry:], 8) // shorter than an entry
	got, err = parseSystemProcesses(bad, base)
	if err == nil || len(got) != 2 || got[0].Name != "" || got[0].PID != 5 {
		t.Errorf("broken table = %+v, %v", got, err)
	}
	if got, err := parseSystemProcesses(make([]byte, 10), base); err == nil || len(got) != 0 {
		t.Errorf("short buffer = %+v, %v", got, err)
	}
}

// The real table has this test process, with its name, creation time and counters.
func TestSystemProcessesOwn(t *testing.T) {
	ps, err := SystemProcesses()
	if err != nil {
		t.Fatal(err)
	}
	me, ok := FindProcess(uint32(os.Getpid()))
	if !ok {
		t.Fatal("own process not found")
	}
	_, _, ws, faults, err := me.Memory()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if p.PID != me.PID {
			continue
		}
		if !strings.EqualFold(p.Name, me.Name) || p.Created != me.Created || p.WorkingSet == 0 || p.Commit == 0 ||
			p.PageFaults == 0 || p.HardFaults > p.PageFaults || p.PageFaults > faults+1_000_000 || p.WorkingSet > 4*ws+(64<<20) {
			t.Errorf("own entry = %+v, want name %q created %d (faults %d, working set %d)", p, me.Name, me.Created, faults, ws)
		}
		return
	}
	t.Errorf("own process %d not in the table of %d", me.PID, len(ps))
}

// The paging counters only go up between two reads.
func TestPagingCounters(t *testing.T) {
	q, err := OpenPaging()
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	in1, out1, err := q.Read()
	if err != nil {
		t.Fatal(err)
	}
	in2, out2, err := q.Read()
	if err != nil || in2 < in1 || out2 < out1 {
		t.Errorf("reads %d/%d then %d/%d, %v", in1, out1, in2, out2, err)
	}
	q.Close()
	if _, _, err := q.Read(); err == nil {
		t.Error("a closed query read")
	}
}

func TestPowerAndWindowState(t *testing.T) {
	if _, _, _, _, err := PowerStatus(); err != nil {
		t.Errorf("PowerStatus: %v", err)
	}
	// this test process has no emulator window
	if s, err := EmulatorWindowState(uint32(os.Getpid())); err != nil || s != (WindowState{}) {
		t.Errorf("own window state = %+v, %v", s, err)
	}
	if s, err := EmulatorWindowState(0); err != nil || s != (WindowState{}) {
		t.Errorf("pid 0 = %+v, %v", s, err)
	}
}
