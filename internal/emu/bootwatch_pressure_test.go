//go:build windows

package emu

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"modavd/internal/host"
	"modavd/internal/hostmem"
	"modavd/internal/logx"
)

// fakeProbe is a pressureProbe that hands out what the test set; nothing is read from the computer.
type fakeProbe struct {
	procs    []host.ProcessCounters
	procsErr error
	pg       host.Paging
	pgErr    error
	pw       host.PowerStatus
	pwErr    error
	win      host.WindowState
	winErr   error
	winPIDs  []uint32
	closed   bool
}

func (f *fakeProbe) processes() ([]host.ProcessCounters, error) { return f.procs, f.procsErr }
func (f *fakeProbe) paging() (host.Paging, error)               { return f.pg, f.pgErr }
func (f *fakeProbe) power() (host.PowerStatus, error)           { return f.pw, f.pwErr }
func (f *fakeProbe) window(pid uint32) (host.WindowState, error) {
	f.winPIDs = append(f.winPIDs, pid)
	return f.win, f.winErr
}
func (f *fakeProbe) close() { f.closed = true }

// fieldLine is one message with its fields.
type fieldLine struct {
	msg    string
	fields logx.Fields
}

func fieldManager() (*Manager, *[]fieldLine) {
	var lines []fieldLine
	m := &Manager{Log: logx.NewFields(func(_ logx.Level, msg string, f logx.Fields) { lines = append(lines, fieldLine{msg, f}) })}
	return m, &lines
}

// filetime is t as a process creation time (FILETIME).
func filetime(t time.Time) uint64 { return uint64(t.UnixNano()/100) + 116444736000000000 }

func (l fieldLine) sample(t *testing.T) hostmem.Sample {
	t.Helper()
	s, ok := l.fields[hostmem.Field].(hostmem.Sample)
	if !ok {
		t.Fatalf("no %q field: %q %v", hostmem.Field, l.msg, l.fields)
	}
	return s
}

func fakeMemory(t *testing.T, pm *host.ProcessMemory, sm *host.SystemMemory) {
	savedP, savedS := processMemory, systemMemory
	t.Cleanup(func() { processMemory, systemMemory = savedP, savedS })
	processMemory = func(host.Process) (host.ProcessMemory, error) { return *pm, nil }
	systemMemory = func() (host.SystemMemory, error) { return *sm, nil }
}

// In the first half hour every minute is written, with the increments, the window, the power and the other emulators.
func TestBootWatchPressureDense(t *testing.T) {
	const mb = 1 << 20
	t0 := time.Date(2026, 11, 27, 18, 9, 0, 0, time.Local)
	start := t0.Add(-30 * time.Second)
	pm := host.ProcessMemory{Commit: 5790 * mb, PeakCommit: 5800 * mb, WorkingSet: 2728 * mb, PageFaults: 1000}
	sm := host.SystemMemory{TotalPhys: 15728 * mb, AvailPhys: 4324 * mb, CommitLimit: 34842 * mb, Committed: 33116 * mb}
	fakeMemory(t, &pm, &sm)
	q := host.Process{PID: 4242, Created: filetime(start)}
	probe := &fakeProbe{
		procs: []host.ProcessCounters{
			{PID: 4242, Name: "qemu-system-x86_64.exe", Created: q.Created, HardFaults: 50},
			{PID: 4243, Name: "qemu-system-x86_64.exe", Created: q.Created + 1, HardFaults: 99999}, // not ours
			{PID: 77, Name: "MuMuVMMHeadless.exe", Commit: 6625 * mb, WorkingSet: 3000 * mb},
			{PID: 78, Name: "QQ.exe", Commit: 3000 * mb, WorkingSet: 900 * mb},
		},
		pg:  host.Paging{PagesIn: 1000, PagesOut: 10},
		pw:  host.PowerStatus{AC: host.PowerBattery, HasBattery: true, Percent: 54},
		win: host.WindowState{Windows: 2, Visible: true, Foreground: true},
	}
	m, lines := fieldManager()
	w := &bootWatch{m: m, i: 0, q: q, probe: probe}

	w.logMemory(t0)
	if len(*lines) != 2 {
		t.Fatalf("first sample: %v", *lines)
	}
	others := (*lines)[0]
	if others.msg != "实例 0 电脑上别的模拟器进程（开机后 0 分钟）：qemu-system-x86_64.exe（qemu（别的 ModAVD 实例或安卓模拟器））提交 0 MB、工作集 0 MB；MuMuVMMHeadless.exe（MuMu）提交 6625 MB、工作集 3000 MB" {
		t.Errorf("others line = %q", others.msg)
	}
	if o, ok := others.fields[hostmem.OthersField].(hostmem.Others); !ok || len(o.List) != 2 || o.QemuPID != 4242 {
		t.Errorf("others field = %v", others.fields)
	}
	first := (*lines)[1]
	want := "实例 0 模拟器内存（qemu pid 4242）：提交 5790 MB（OS 提交峰值 5800 MB），工作集 2728 MB；电脑：物理内存可用 4324 / 15728 MB，" +
		"提交 33116 / 34842 MB；缺页和换页的增量从下一次采样起记；窗口在前台；用电池（剩 54 %）；" +
		"电脑内存紧张（提交到上限的 95 %，可用 4324 MB）；开机后 0 分钟"
	if first.msg != want {
		t.Errorf("first line =\n%s\nwant\n%s", first.msg, want)
	}
	if s := first.sample(t); s.BootS != 30 || s.IntervalS != 0 || s.PageFaults != nil || s.System == nil ||
		s.System.LimitMB != 34842 || s.Window != hostmem.WindowForeground || s.Power != hostmem.PowerBattery ||
		s.BatteryPct == nil || *s.BatteryPct != 54 || s.QemuCreated != q.Created {
		t.Errorf("first sample = %+v", s)
	}

	// a minute later: nothing changed enough for the old rule, written anyway; the commit charge reached the limit
	pm.WorkingSet, pm.PageFaults = 907*mb, 251000
	sm.Committed, sm.CommitLimit, sm.AvailPhys = 35300*mb, 37086*mb, 3601*mb
	probe.procs[0].HardFaults = 12050
	probe.pg = host.Paging{PagesIn: 41000, PagesOut: 9010}
	probe.win = host.WindowState{Windows: 2, Visible: true, Minimized: true}
	probe.pw = host.PowerStatus{AC: host.PowerAC, HasBattery: true, Percent: 55, Saver: true}
	w.logMemory(t0.Add(time.Minute))
	if len(*lines) != 3 {
		t.Fatalf("second sample: %v", *lines)
	}
	l := (*lines)[2]
	want = "实例 0 模拟器内存（qemu pid 4242）：提交 5790 MB（OS 提交峰值 5800 MB），工作集 907 MB；电脑：物理内存可用 3601 / 15728 MB，" +
		"提交 35300 / 37086 MB；近 1 分钟：qemu 缺页 +250000，硬缺页 +12000，电脑从盘换入 +40000 页、换出 +9000 页；窗口最小化；" +
		"接电，省电模式开；电脑内存紧张（提交到上限的 95 %，可用 3601 MB）；开机后 1 分钟"
	if l.msg != want {
		t.Errorf("second line =\n%s\nwant\n%s", l.msg, want)
	}
	s := l.sample(t)
	if s.IntervalS != 60 || s.PageFaults == nil || *s.PageFaults != 250000 || s.HardFaults == nil || *s.HardFaults != 12000 ||
		s.PagesIn == nil || *s.PagesIn != 40000 || s.PagesOut == nil || *s.PagesOut != 9000 || !s.Saver ||
		s.Window != hostmem.WindowMinimized || s.Power != hostmem.PowerAC {
		t.Errorf("second sample = %+v", s)
	}

	// the other emulators change: one more line; unchanged next time: none
	probe.procs = probe.procs[:3]
	probe.procs[1].Name = "dnplayer.exe"
	w.logMemory(t0.Add(2 * time.Minute))
	w.logMemory(t0.Add(3 * time.Minute))
	var changes int
	for _, l := range *lines {
		if strings.Contains(l.msg, "别的模拟器进程有变化") {
			changes++
		}
	}
	if changes != 1 || len(*lines) != 6 {
		t.Errorf("lines after the change: %d changes in %v", changes, *lines)
	}
	if len(probe.winPIDs) != 4 || probe.winPIDs[0] != 4242 {
		t.Errorf("window asked for %v", probe.winPIDs)
	}
}

// After the first half hour the old rule holds, plus a line when the computer becomes short of memory and when it
// stops being so.
func TestBootWatchPressureLater(t *testing.T) {
	const mb = 1 << 20
	t0 := time.Date(2026, 11, 27, 20, 0, 0, 0, time.Local)
	pm := host.ProcessMemory{Commit: 6000 * mb, WorkingSet: 3000 * mb}
	sm := host.SystemMemory{TotalPhys: 16000 * mb, AvailPhys: 5000 * mb, CommitLimit: 40000 * mb, Committed: 30000 * mb}
	fakeMemory(t, &pm, &sm)
	probe := &fakeProbe{win: host.WindowState{}, pw: host.PowerStatus{AC: host.PowerAC}}
	m, lines := fieldManager()
	w := &bootWatch{m: m, i: 1, q: host.Process{PID: 9, Created: filetime(t0.Add(-2 * time.Hour))}, probe: probe}
	count := func() int {
		n := 0
		for _, l := range *lines {
			if strings.Contains(l.msg, "模拟器内存（") {
				n++
			}
		}
		return n
	}
	w.logMemory(t0)
	w.logMemory(t0.Add(time.Minute))
	if count() != 1 {
		t.Fatalf("unchanged minute written after the first half hour: %v", *lines)
	}
	sm.Committed = 38500 * mb // 96 %
	w.logMemory(t0.Add(2 * time.Minute))
	w.logMemory(t0.Add(3 * time.Minute))
	if count() != 2 || !strings.Contains((*lines)[len(*lines)-1].msg, "电脑内存紧张") {
		t.Fatalf("becoming tight: %v", *lines)
	}
	sm.Committed = 30000 * mb
	w.logMemory(t0.Add(4 * time.Minute))
	if count() != 3 || strings.Contains((*lines)[len(*lines)-1].msg, "电脑内存紧张") {
		t.Fatalf("no longer tight: %v", *lines)
	}
	if !strings.Contains((*lines)[len(*lines)-1].msg, "无头（没有窗口）；接电（没有电池）；开机后 124 分钟") {
		t.Errorf("headless desktop line = %q", (*lines)[len(*lines)-1].msg)
	}
}

// What cannot be read is said so, never a made-up number, and the sample is still written.
func TestBootWatchPressureUnreadable(t *testing.T) {
	const mb = 1 << 20
	t0 := time.Date(2026, 11, 27, 18, 0, 0, 0, time.Local)
	pm := host.ProcessMemory{Commit: 6000 * mb, WorkingSet: 3000 * mb, PageFaults: 500}
	fakeMemory(t, &pm, &host.SystemMemory{})
	savedS := systemMemory
	systemMemory = func() (host.SystemMemory, error) { return host.SystemMemory{}, errors.New("no") }
	t.Cleanup(func() { systemMemory = savedS })
	no := errors.New("denied")
	probe := &fakeProbe{procsErr: no, pgErr: no, pwErr: no, winErr: no}
	m, lines := fieldManager()
	w := &bootWatch{m: m, i: 2, q: host.Process{PID: 9, Created: filetime(t0.Add(-time.Minute))}, probe: probe}
	w.logMemory(t0)
	pm.PageFaults = 400 // went back: not an increment
	w.logMemory(t0.Add(time.Minute))
	if len(*lines) != 2 {
		t.Fatalf("lines = %v", *lines)
	}
	if got := (*lines)[0].msg; !strings.Contains(got, "进程表读不到（denied）；换页计数读不到（denied）；窗口状态读不到；电源读不到；开机后 1 分钟") ||
		strings.Contains(got, "电脑：") {
		t.Errorf("first line = %q", got)
	}
	if got := (*lines)[1].msg; !strings.Contains(got, "近 1 分钟：qemu 硬缺页读不到，电脑换页读不到；") || strings.Contains(got, "缺页 +") {
		t.Errorf("second line = %q", got)
	}
	s := (*lines)[1].sample(t)
	if s.System != nil || s.PageFaults != nil || s.HardFaults != nil || s.PagesIn != nil || s.Window != "" || s.Power != "" {
		t.Errorf("unreadable values in the sample: %+v", s)
	}
}

// Without a known start time no sample counts as the first half hour.
func TestBootWatchPressureUnknownStart(t *testing.T) {
	w := &bootWatch{q: host.Process{PID: 9}}
	if w.dense(time.Now()) {
		t.Error("unknown start taken for the first half hour")
	}
	start := time.Now()
	w.q.Created = filetime(start)
	if !w.dense(start.Add(29*time.Minute)) || w.dense(start.Add(30*time.Minute)) || w.dense(start.Add(-time.Minute)) {
		t.Error("dense span")
	}
}

func TestBootWatchWindowAndPower(t *testing.T) {
	for _, tc := range []struct {
		s    host.WindowState
		want string
	}{
		{host.WindowState{}, hostmem.WindowHeadless},
		{host.WindowState{Windows: 2, Minimized: true}, hostmem.WindowHidden},
		{host.WindowState{Windows: 2, Visible: true, Minimized: true, Foreground: true}, hostmem.WindowMinimized},
		{host.WindowState{Windows: 1, Visible: true, Foreground: true}, hostmem.WindowForeground},
		{host.WindowState{Windows: 1, Visible: true}, hostmem.WindowBackground},
	} {
		if got := windowStateOf(tc.s); got != tc.want {
			t.Errorf("windowStateOf(%+v) = %q, want %q", tc.s, got, tc.want)
		}
	}
	for _, tc := range []struct {
		p    host.PowerStatus
		want string
	}{
		{host.PowerStatus{AC: host.PowerAC, HasBattery: true, Percent: 80}, "接电"},
		{host.PowerStatus{AC: host.PowerAC, Percent: -1}, "接电（没有电池）"},
		{host.PowerStatus{AC: host.PowerBattery, HasBattery: true, Percent: -1}, "用电池"},
		{host.PowerStatus{AC: host.PowerUnknown, Percent: -1, Saver: true}, "电源读不到，省电模式开"},
	} {
		var s hostmem.Sample
		if got := powerText(tc.p, &s); got != tc.want {
			t.Errorf("powerText(%+v) = %q, want %q", tc.p, got, tc.want)
		}
	}
}

func TestBootWatchTopCPU(t *testing.T) {
	var st pressureState
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	created := uint64(7)
	if got := st.topCPU(t0, []host.ProcessCounters{{PID: 10, Name: "qemu-system-x86_64.exe", Created: created, CPUTime: 100}}); got != nil {
		t.Fatalf("first snapshot = %+v, want nil", got)
	}
	got := st.topCPU(t0.Add(time.Minute), []host.ProcessCounters{
		{PID: 10, Name: "qemu-system-x86_64.exe", Created: created, CPUTime: 100 + uint64(runtime.NumCPU())*60*10000000/2},
		{PID: 11, Name: "MaaCore.exe", Created: 8, CPUTime: uint64(runtime.NumCPU()) * 60 * 10000000 / 4},
		{PID: 12, Name: `C:\private\game.exe`, Created: 9, CPUTime: uint64(runtime.NumCPU()) * 60 * 10000000 / 8},
	})
	if len(got) != 1 || got[0].Name != "qemu-system-x86_64.exe" || got[0].Percent < 49 || got[0].Percent > 51 {
		t.Fatalf("top CPU = %+v, want qemu near 50%% and no new processes", got)
	}
}

