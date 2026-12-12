package emu

// What the boot watch adds to its memory line so that a problem package tells by itself whether the host ran short of
// memory (ModAVD/ModAVD#254): qemu's page faults, the computer's paging, the emulator window and the power source,
// and the other emulators running beside it. Every number comes from a system interface (host); one that cannot be
// read is written as such and never stops the watch. The same numbers go into the line's "memory" field
// (hostmem.Sample), which the problem report judges.

import (
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"modavd/internal/host"
	"modavd/internal/hostmem"
	"modavd/internal/logx"
)

// pressureProbe reads the host for the memory line. The boot watch uses hostProbe; tests give their own, and a watch
// without one writes the memory line as before.
type pressureProbe interface {
	processes() ([]host.ProcessCounters, error)
	paging() (host.Paging, error)
	power() (host.PowerStatus, error)
	window(pid uint32) (host.WindowState, error)
	close()
}

// hostProbe is the real pressureProbe. The paging query is opened at the first read and again after a failure.
type hostProbe struct {
	q host.PagingQuery
}

func (p *hostProbe) processes() ([]host.ProcessCounters, error) { return host.ProcessSnapshot() }

func (p *hostProbe) paging() (host.Paging, error) {
	if p.q == nil {
		q, err := host.OpenPaging()
		if err != nil {
			return host.Paging{}, err
		}
		p.q = q
	}
	g, err := p.q.Read()
	if err != nil {
		p.q.Close()
		p.q = nil
	}
	return g, err
}

func (p *hostProbe) power() (host.PowerStatus, error) { return host.GetPowerStatus() }
func (p *hostProbe) window(pid uint32) (host.WindowState, error) {
	return host.EmulatorWindowState(pid)
}

func (p *hostProbe) close() {
	if p.q != nil {
		p.q.Close()
		p.q = nil
	}
}

// pressureCounters are the cumulative counters of one sample, kept for the next sample's increments.
type pressureCounters struct {
	at                time.Time
	faults            uint64
	hard              uint64
	hardOK            bool
	pagesIn, pagesOut uint64
	pagingOK          bool
}

// pressureState is the probe's part of bootWatchMemory.
type pressureState struct {
	prev      *pressureCounters
	othersKey *string // the names of the other emulators last written; nil before the first list
	tight     bool    // the last sample found the computer short of memory (hostmem.System.Tight)
	processes map[uint32]host.ProcessCounters
	processAt time.Time
}

// bootMinutes is how long qemu has run at now: false when its start time is unknown.
func (w *bootWatch) bootAge(now time.Time) (time.Duration, bool) {
	start := w.q.StartedAt()
	if start.IsZero() || now.Before(start) {
		return 0, false
	}
	return now.Sub(start), true
}

// dense: the first hostmem.DenseMinutes after qemu started, when every sample is written.
func (w *bootWatch) dense(now time.Time) bool {
	age, ok := w.bootAge(now)
	return ok && age < hostmem.DenseMinutes*time.Minute
}

// pressureSample reads the probe at now for the sample pm: the field and the text to add to the memory line. It also
// writes the other emulators' line when their names changed. sys is the computer's memory read for this sample.
func (w *bootWatch) pressureSample(now time.Time, pm host.ProcessMemory, sys *host.SystemMemory) (hostmem.Sample, string) {
	st := &w.memory.pressure
	const mb = 1 << 20
	s := hostmem.Sample{Instance: w.i, QemuPID: w.q.PID, QemuCreated: w.q.Created, CommitMB: pm.Commit / mb,
		WorkingSetMB: pm.WorkingSet / mb}
	if age, ok := w.bootAge(now); ok {
		s.BootS = int64(age / time.Second)
	} else {
		s.BootS = -1
	}
	if sys != nil {
		s.System = &hostmem.System{AvailMB: sys.AvailPhys / mb, TotalMB: sys.TotalPhys / mb,
			CommittedMB: sys.Committed / mb, LimitMB: sys.CommitLimit / mb}
	}
	cur := pressureCounters{at: now, faults: pm.PageFaults}
	procs, perr := w.probe.processes()
	if perr == nil {
		for _, p := range procs {
			if p.PID == w.q.PID && (p.Created == w.q.Created || w.q.Created == 0) {
				cur.hard, cur.hardOK = p.HardFaults, true
			}
		}
		w.logOtherEmulators(now, s.BootS, procs)
		s.TopCPU = st.topCPU(now, procs)
	}
	g, gerr := w.probe.paging()
	if gerr == nil {
		cur.pagesIn, cur.pagesOut, cur.pagingOK = g.PagesIn, g.PagesOut, true
	}

	var parts []string
	if prev := st.prev; prev != nil {
		s.IntervalS = int64(now.Sub(prev.at).Round(time.Second) / time.Second)
		span := fmt.Sprintf("近 %d 分钟：", max(1, (s.IntervalS+30)/60))
		var q []string
		if d, ok := increase(prev.faults, cur.faults, true); ok {
			s.PageFaults = &d
			q = append(q, fmt.Sprintf("qemu 缺页 +%d", d))
		}
		if d, ok := increase(prev.hard, cur.hard, prev.hardOK && cur.hardOK); ok {
			s.HardFaults = &d
			q = append(q, fmt.Sprintf("硬缺页 +%d", d))
		} else {
			q = append(q, "qemu 硬缺页读不到")
		}
		in, inOK := increase(prev.pagesIn, cur.pagesIn, prev.pagingOK && cur.pagingOK)
		out, outOK := increase(prev.pagesOut, cur.pagesOut, prev.pagingOK && cur.pagingOK)
		if inOK && outOK {
			s.PagesIn, s.PagesOut = &in, &out
			q = append(q, fmt.Sprintf("电脑从盘换入 +%d 页、换出 +%d 页", in, out))
		} else {
			q = append(q, "电脑换页读不到")
		}
		parts = append(parts, span+strings.Join(q, "，"))
	} else {
		parts = append(parts, "缺页和换页的增量从下一次采样起记")
		if perr != nil {
			parts = append(parts, "进程表读不到（"+perr.Error()+"）")
		}
		if gerr != nil {
			parts = append(parts, "换页计数读不到（"+gerr.Error()+"）")
		}
	}
	st.prev = &cur

	if ws, err := w.probe.window(w.q.PID); err != nil {
		parts = append(parts, "窗口状态读不到")
	} else {
		s.Window = windowStateOf(ws)
		parts = append(parts, windowText(s.Window))
	}
	if ps, err := w.probe.power(); err != nil {
		parts = append(parts, "电源读不到")
	} else {
		parts = append(parts, powerText(ps, &s))
	}
	if s.System.Tight() {
		parts = append(parts, fmt.Sprintf("电脑内存紧张（提交到上限的 %d %%，可用 %d MB）", s.System.CommitPct(), s.System.AvailMB))
	}
	if s.BootS >= 0 {
		parts = append(parts, fmt.Sprintf("开机后 %d 分钟", s.BootS/60))
	}
	if s.TopCPU != nil {
		parts = append(parts, "宿主 CPU 前几名："+hostmem.CPUText(s.TopCPU))
	}
	return s, strings.Join(parts, "；")
}

// topCPU compares the process CPU counters with the previous one-minute snapshot. It keeps only executable names
// and the share of total host CPU, so command lines and paths never enter the bootwatch log.
func (st *pressureState) topCPU(now time.Time, procs []host.ProcessCounters) []hostmem.CPUProcess {
	previous, previousAt := st.processes, st.processAt
	st.processes = make(map[uint32]host.ProcessCounters, len(procs))
	for _, p := range procs {
		st.processes[p.PID] = p
	}
	st.processAt = now
	if previous == nil || previousAt.IsZero() || !now.After(previousAt) || runtime.NumCPU() <= 0 {
		return nil
	}
	total := uint64(now.Sub(previousAt).Nanoseconds()/100) * uint64(runtime.NumCPU())
	if total == 0 {
		return nil
	}
	top := make([]hostmem.CPUProcess, 0, 5)
	for _, p := range procs {
		old, ok := previous[p.PID]
		if !ok || old.Created != p.Created || p.Name == "" || p.CPUTime <= old.CPUTime {
			continue
		}
		name := filepath.Base(p.Name)
		if name == "." || strings.ContainsAny(name, "/\\:\r\n") {
			continue
		}
		pct := math.Round(min(1, float64(p.CPUTime-old.CPUTime)/float64(total))*10000) / 100
		top = append(top, hostmem.CPUProcess{Name: name, Percent: pct})
	}
	sort.Slice(top, func(i, j int) bool {
		if top[i].Percent != top[j].Percent {
			return top[i].Percent > top[j].Percent
		}
		return top[i].Name < top[j].Name
	})
	if len(top) == 0 {
		return nil
	}
	return top[:min(len(top), 5)]
}

// increase is cur - prev when both were read and the counter did not go back (a wrap or a reset is unknown).
func increase(prev, cur uint64, ok bool) (uint64, bool) {
	if !ok || cur < prev {
		return 0, false
	}
	return cur - prev, true
}

func windowStateOf(s host.WindowState) string {
	switch {
	case s.Windows == 0:
		return hostmem.WindowHeadless
	case !s.Visible:
		return hostmem.WindowHidden
	case s.Minimized:
		return hostmem.WindowMinimized
	case s.Foreground:
		return hostmem.WindowForeground
	}
	return hostmem.WindowBackground
}

func windowText(state string) string {
	switch state {
	case hostmem.WindowHeadless:
		return "无头（没有窗口）"
	case hostmem.WindowHidden:
		return "窗口隐藏"
	case hostmem.WindowMinimized:
		return "窗口最小化"
	case hostmem.WindowForeground:
		return "窗口在前台"
	}
	return "窗口在后台"
}

// powerText says where the power comes from and fills the sample's power fields.
func powerText(p host.PowerStatus, s *hostmem.Sample) string {
	var t string
	switch p.AC {
	case host.PowerAC:
		s.Power, t = hostmem.PowerAC, "接电"
		if !p.HasBattery {
			t = "接电（没有电池）"
		}
	case host.PowerBattery:
		s.Power, t = hostmem.PowerBattery, "用电池"
		if p.Percent >= 0 {
			t = fmt.Sprintf("用电池（剩 %d %%）", p.Percent)
		}
	default:
		t = "电源读不到"
	}
	if p.HasBattery && p.Percent >= 0 {
		pct := p.Percent
		s.BatteryPct = &pct
	}
	if p.Saver {
		s.Saver = true
		t += "，省电模式开"
	}
	return t
}

// logOtherEmulators writes the other emulators' processes (names and memory, hostmem.KnownEmulator) at the first sample
// and whenever their names change.
func (w *bootWatch) logOtherEmulators(now time.Time, bootS int64, procs []host.ProcessCounters) {
	st := &w.memory.pressure
	const mb = 1 << 20
	var list []hostmem.Other
	for _, p := range procs {
		if p.PID == w.q.PID {
			continue
		}
		if _, ok := hostmem.KnownEmulator(p.Name); ok {
			list = append(list, hostmem.Other{Name: p.Name, CommitMB: p.Commit / mb, WorkingSetMB: p.WorkingSet / mb})
		}
	}
	key := hostmem.OthersKey(list)
	first := st.othersKey == nil
	if !first && *st.othersKey == key {
		return
	}
	st.othersKey = &key
	when := "开机守护起来时"
	if bootS >= 0 {
		when = fmt.Sprintf("开机后 %d 分钟", bootS/60)
	}
	what := "电脑上别的模拟器进程"
	if !first {
		what = "电脑上别的模拟器进程有变化"
	}
	if list == nil {
		list = []hostmem.Other{}
	}
	w.m.Log.LogFields(logx.Info, fmt.Sprintf("实例 %d %s（%s）：%s", w.i, what, when, hostmem.OthersText(list)),
		logx.Fields{hostmem.OthersField: hostmem.Others{Instance: w.i, QemuPID: w.q.PID, QemuCreated: w.q.Created,
			BootS: bootS, List: list}})
}

