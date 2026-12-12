// Package hostmem is what the boot watch records about the host's memory while an instance runs (the machine-readable
// fields of its lines in modavd-bootwatch.log), and the judgement the problem report draws from those records: whether
// the computer ran short of memory while the instance booted, so that Windows took the emulator's memory away
// (ModAVD/ModAVD#254). Plain data and arithmetic, no host calls: both sides and their tests share it.
package hostmem

import (
	"fmt"
	"sort"
	"strings"
)

// Field and OthersField are the log fields of a boot watch line that carry a Sample and an Others.
const (
	Field       = "memory"
	OthersField = "other_emulators"
)

// DenseMinutes: the boot watch writes a Sample every minute this long after the emulator started; the judgement looks at
// the same span.
const DenseMinutes = 30

// Window states of Sample.Window.
const (
	WindowHeadless   = "headless"
	WindowHidden     = "hidden"
	WindowMinimized  = "minimized"
	WindowForeground = "foreground"
	WindowBackground = "background"
)

// Power sources of Sample.Power.
const (
	PowerAC      = "ac"
	PowerBattery = "battery"
)

// Sample is one memory sample of the boot watch. A pointer or empty string is a value that could not be read. The
// increments are since the previous sample, IntervalS seconds before (0: the first sample, no increments).
type Sample struct {
	Instance     int          `json:"instance"`
	QemuPID      uint32       `json:"qemu_pid"`
	QemuCreated  uint64       `json:"qemu_created"`
	BootS        int64        `json:"boot_s"` // seconds since the emulator process started
	CommitMB     uint64       `json:"commit_mb"`
	WorkingSetMB uint64       `json:"ws_mb"`
	System       *System      `json:"system,omitempty"`
	IntervalS    int64        `json:"interval_s,omitempty"`
	PageFaults   *uint64      `json:"faults,omitempty"`      // qemu, soft and hard
	HardFaults   *uint64      `json:"hard_faults,omitempty"` // qemu, from disk
	PagesIn      *uint64      `json:"pages_in,omitempty"`    // the computer, read from disk for hard faults
	PagesOut     *uint64      `json:"pages_out,omitempty"`   // the computer, written out to disk
	Window       string       `json:"window,omitempty"`
	Power        string       `json:"power,omitempty"`
	BatteryPct   *int         `json:"battery_pct,omitempty"`
	Saver        bool         `json:"saver,omitempty"`
	TopCPU       []CPUProcess `json:"top_cpu,omitempty"`
}

// CPUProcess is one of the busiest host processes during the sample interval.
// Only the executable name and its share of total host CPU are retained.
type CPUProcess struct {
	Name    string  `json:"name"`
	Percent float64 `json:"host_cpu_pct"`
}

// System is the computer's memory at a Sample, in MB.
type System struct {
	AvailMB     uint64 `json:"avail_mb"`
	TotalMB     uint64 `json:"total_mb"`
	CommittedMB uint64 `json:"committed_mb"`
	LimitMB     uint64 `json:"limit_mb"`
}

// Others lists the other emulators' processes running on the computer, recorded when the boot watch starts and
// whenever the list of names changes. Names and memory only.
type Others struct {
	Instance    int     `json:"instance"`
	QemuPID     uint32  `json:"qemu_pid"`
	QemuCreated uint64  `json:"qemu_created"`
	BootS       int64   `json:"boot_s"`
	List        []Other `json:"list"`
}

// Other is one process of Others.
type Other struct {
	Name         string `json:"name"`
	CommitMB     uint64 `json:"commit_mb"`
	WorkingSetMB uint64 `json:"ws_mb"`
}

// knownEmulators: executable names of other emulators (and of the VMs that hold memory the same way), lower case,
// with what they are. qemu-system-* is matched by prefix (other ModAVD instances, Android Studio's emulator).
var knownEmulators = map[string]string{
	"mumuvmmheadless.exe": "MuMu", "mumunxdevice.exe": "MuMu", "mumuplayer.exe": "MuMu", "mumunxmain.exe": "MuMu",
	"nemuheadless.exe": "MuMu", "nemuplayer.exe": "MuMu",
	"ld9boxheadless.exe": "雷电", "ldvboxheadless.exe": "雷电", "ldboxheadless.exe": "雷电", "dnplayer.exe": "雷电",
	"hd-player.exe": "BlueStacks", "nox.exe": "夜神", "noxvmhandle.exe": "夜神", "memu.exe": "逍遥",
	"memuheadless.exe": "逍遥", "vmmem": "WSL / WSA / Hyper-V 虚拟机", "vmmemwsa": "WSA",
}

// KnownEmulator tells whether an executable name is another emulator's, and which.
func KnownEmulator(name string) (what string, ok bool) {
	n := strings.ToLower(name)
	if what, ok := knownEmulators[n]; ok {
		return what, true
	}
	if strings.HasPrefix(n, "qemu-system-") {
		return "qemu（别的 ModAVD 实例或安卓模拟器）", true
	}
	return "", false
}

// OthersText is the list in one line: "MuMuVMMHeadless.exe（MuMu）提交 6625 MB、工作集 3000 MB；…".
func OthersText(list []Other) string {
	if len(list) == 0 {
		return "没有认得出的"
	}
	parts := make([]string, 0, len(list))
	for _, o := range list {
		what, _ := KnownEmulator(o.Name)
		parts = append(parts, fmt.Sprintf("%s（%s）提交 %d MB、工作集 %d MB", o.Name, what, o.CommitMB, o.WorkingSetMB))
	}
	return strings.Join(parts, "；")
}

// OthersKey identifies a list by its names, for noticing a change.
func OthersKey(list []Other) string {
	names := make([]string, 0, len(list))
	for _, o := range list {
		names = append(names, strings.ToLower(o.Name))
	}
	sort.Strings(names)
	return strings.Join(names, "\n")
}

// CPUText renders the bounded top-process list for a human-readable log line.
func CPUText(list []CPUProcess) string {
	if len(list) == 0 {
		return "没有可读到的进程"
	}
	parts := make([]string, 0, len(list))
	for _, p := range list {
		if p.Name == "" || strings.ContainsAny(p.Name, "/\\:\r\n") {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %.2f %%", p.Name, p.Percent))
	}
	if len(parts) == 0 {
		return "没有可读到的进程"
	}
	return strings.Join(parts, "；")
}

// The judgement's lines.
const (
	// TrimmedPct, TrimmedDropMB: the emulator's working set was cut down when it fell below this share of its commit,
	// at least this much below the largest working set seen before in the same boot (a freshly booted guest has not
	// touched its memory yet and has a small working set without anything being taken away).
	TrimmedPct    = 30
	TrimmedDropMB = 1024
	// TightCommitPct, TightAvailMB: the computer was short of memory at a sample whose commit charge was at least
	// this share of the commit limit, or with less physical memory available than this; or when the limit grew
	// between two samples (Windows grew the page file because the commit charge reached it).
	TightCommitPct = 95
	TightAvailMB   = 1024
)

// Tight: s says the computer was short of memory (without looking at a limit that grew).
func (s *System) Tight() bool {
	return s != nil && (s.LimitMB > 0 && s.CommittedMB*100 >= TightCommitPct*s.LimitMB || s.AvailMB < TightAvailMB)
}

// CommitPct is the commit charge in per cent of the limit (0 when unknown).
func (s *System) CommitPct() int {
	if s == nil || s.LimitMB == 0 {
		return 0
	}
	return int(s.CommittedMB * 100 / s.LimitMB)
}

// Verdict is what Judge found in the samples of one boot.
type Verdict struct {
	Samples int // in the span

	MaxWSMB uint64
	// Trimmed: the first sample where the working set was cut down (TrimmedPct, TrimmedDropMB).
	Trimmed                      bool
	TrimmedMin                   int // minutes after the start
	TrimmedWSMB, TrimmedCommitMB uint64
	MinWSMB                      uint64 // the lowest working set after the largest one before it
	MinWSMin                     int

	HasSystem              bool
	Tight                  bool // TightCommitPct, TightAvailMB or a limit that grew
	MaxCommitPct           int
	MaxCommitMin           int
	MinAvailMB             uint64
	MinAvailMin            int
	LimitGrew              int // times the commit limit grew between two samples
	TightMin               int // the first sample that was tight
	TightReason            string
	HardFaultsPerMin       uint64 // the most in one sample, per minute
	HardFaultsMin          int
	HasHardFaults          bool
	PagesInPerMin          uint64
	PagesInMin             int
	HasPaging              bool
	Minimized, Hidden      int // samples
	Background, Foreground int
	Headless               int
	OnBattery, Saver       int
}

// Judge looks at the samples of one boot (in the order they were written) taken between fromMin and toMin minutes
// after the emulator started (toMin < 0: to the end).
func Judge(samples []Sample, fromMin, toMin int) Verdict {
	var v Verdict
	var maxWS uint64
	var prevLimit uint64
	for _, s := range samples {
		minute := int(s.BootS / 60)
		if s.BootS < 0 || minute < fromMin || toMin >= 0 && minute >= toMin {
			if s.System != nil {
				prevLimit = s.System.LimitMB
			}
			maxWS = max(maxWS, s.WorkingSetMB)
			continue
		}
		v.Samples++
		if s.WorkingSetMB > v.MaxWSMB {
			v.MaxWSMB = s.WorkingSetMB
		}
		if maxWS > s.WorkingSetMB && (v.MinWSMB == 0 || s.WorkingSetMB < v.MinWSMB) {
			v.MinWSMB, v.MinWSMin = s.WorkingSetMB, minute
		}
		if !v.Trimmed && s.CommitMB > 0 && s.WorkingSetMB*100 < TrimmedPct*s.CommitMB &&
			maxWS >= s.WorkingSetMB+TrimmedDropMB {
			v.Trimmed, v.TrimmedMin, v.TrimmedWSMB, v.TrimmedCommitMB = true, minute, s.WorkingSetMB, s.CommitMB
		}
		maxWS = max(maxWS, s.WorkingSetMB)
		if sys := s.System; sys != nil {
			if !v.HasSystem || sys.AvailMB < v.MinAvailMB {
				v.MinAvailMB, v.MinAvailMin = sys.AvailMB, minute
			}
			if p := sys.CommitPct(); !v.HasSystem || p > v.MaxCommitPct {
				v.MaxCommitPct, v.MaxCommitMin = p, minute
			}
			v.HasSystem = true
			grew := prevLimit > 0 && sys.LimitMB > prevLimit
			if grew {
				v.LimitGrew++
			}
			prevLimit = sys.LimitMB
			if !v.Tight && (sys.Tight() || grew) {
				v.Tight, v.TightMin = true, minute
				switch {
				case sys.LimitMB > 0 && sys.CommittedMB*100 >= TightCommitPct*sys.LimitMB:
					v.TightReason = fmt.Sprintf("提交到了上限的 %d %%", sys.CommitPct())
				case sys.AvailMB < TightAvailMB:
					v.TightReason = fmt.Sprintf("可用物理内存只剩 %d MB", sys.AvailMB)
				default:
					v.TightReason = "提交顶到上限、页面文件扩容"
				}
			}
		}
		if n, ok := perMinute(s.HardFaults, s.IntervalS); ok {
			if !v.HasHardFaults || n > v.HardFaultsPerMin {
				v.HardFaultsPerMin, v.HardFaultsMin = n, minute
			}
			v.HasHardFaults = true
		}
		if n, ok := perMinute(s.PagesIn, s.IntervalS); ok {
			if !v.HasPaging || n > v.PagesInPerMin {
				v.PagesInPerMin, v.PagesInMin = n, minute
			}
			v.HasPaging = true
		}
		switch s.Window {
		case WindowMinimized:
			v.Minimized++
		case WindowHidden:
			v.Hidden++
		case WindowBackground:
			v.Background++
		case WindowForeground:
			v.Foreground++
		case WindowHeadless:
			v.Headless++
		}
		if s.Power == PowerBattery {
			v.OnBattery++
		}
		if s.Saver {
			v.Saver++
		}
	}
	return v
}

// perMinute scales an increment over intervalS seconds to one minute.
func perMinute(n *uint64, intervalS int64) (uint64, bool) {
	if n == nil || intervalS <= 0 {
		return 0, false
	}
	return *n * 60 / uint64(intervalS), true
}

// Conclusion is the one sentence of the judgement.
func (v Verdict) Conclusion() string {
	switch {
	case v.Samples == 0:
		return "没有这段时间的内存记录，判断不了"
	case v.Trimmed && v.Tight:
		return fmt.Sprintf("这次开机期间宿主内存紧张：开机后 %d 分钟 qemu 工作集被修剪到 %d MB（提交的 %d %%），"+
			"电脑在开机后 %d 分钟%s", v.TrimmedMin, v.TrimmedWSMB, pct(v.TrimmedWSMB, v.TrimmedCommitMB), v.TightMin,
			v.TightReason)
	case v.Trimmed && !v.HasSystem:
		return fmt.Sprintf("开机后 %d 分钟 qemu 工作集掉到 %d MB（提交的 %d %%），电脑的内存数读不到，判断不了是不是宿主内存紧张",
			v.TrimmedMin, v.TrimmedWSMB, pct(v.TrimmedWSMB, v.TrimmedCommitMB))
	case v.Trimmed:
		return fmt.Sprintf("开机后 %d 分钟 qemu 工作集掉到 %d MB（提交的 %d %%），但电脑的提交和可用内存都没到紧张的线，"+
			"不判为宿主内存紧张（可能是客体还回了空闲内存）", v.TrimmedMin, v.TrimmedWSMB,
			pct(v.TrimmedWSMB, v.TrimmedCommitMB))
	case v.Tight:
		return fmt.Sprintf("电脑内存偏紧（开机后 %d 分钟%s），但 qemu 工作集没有被明显修剪", v.TightMin, v.TightReason)
	case !v.HasSystem:
		return "qemu 工作集没有被明显修剪；电脑的内存数读不到"
	}
	return "没看出宿主内存紧张"
}

// Details are the numbers behind the conclusion, one line.
func (v Verdict) Details() string {
	if v.Samples == 0 {
		return ""
	}
	parts := []string{fmt.Sprintf("%d 次采样", v.Samples), fmt.Sprintf("qemu 工作集最高 %d MB", v.MaxWSMB)}
	if v.MinWSMB > 0 {
		parts = append(parts, fmt.Sprintf("之后最低 %d MB（开机后 %d 分钟）", v.MinWSMB, v.MinWSMin))
	}
	if v.HasSystem {
		parts = append(parts, fmt.Sprintf("电脑可用物理内存最低 %d MB（开机后 %d 分钟）", v.MinAvailMB, v.MinAvailMin),
			fmt.Sprintf("提交最高到上限的 %d %%（开机后 %d 分钟）", v.MaxCommitPct, v.MaxCommitMin))
		if v.LimitGrew > 0 {
			parts = append(parts, fmt.Sprintf("提交上限变大 %d 次（页面文件扩容）", v.LimitGrew))
		}
	}
	if v.HasHardFaults {
		parts = append(parts, fmt.Sprintf("qemu 硬缺页最多每分钟 %d 次（开机后 %d 分钟）", v.HardFaultsPerMin, v.HardFaultsMin))
	}
	if v.HasPaging {
		parts = append(parts, fmt.Sprintf("电脑从盘换入最多每分钟 %d 页（开机后 %d 分钟）", v.PagesInPerMin, v.PagesInMin))
	}
	var win []string
	for _, w := range []struct {
		n    int
		what string
	}{{v.Foreground, "在前台"}, {v.Background, "在后台"}, {v.Minimized, "最小化"}, {v.Hidden, "隐藏"}, {v.Headless, "无头"}} {
		if w.n > 0 {
			win = append(win, fmt.Sprintf("%s %d 次", w.what, w.n))
		}
	}
	if len(win) > 0 {
		parts = append(parts, "窗口"+strings.Join(win, "、"))
	}
	if v.OnBattery > 0 {
		parts = append(parts, fmt.Sprintf("用电池 %d 次", v.OnBattery))
	}
	if v.Saver > 0 {
		parts = append(parts, fmt.Sprintf("省电模式 %d 次", v.Saver))
	}
	return strings.Join(parts, "，")
}

func pct(a, b uint64) uint64 {
	if b == 0 {
		return 0
	}
	return a * 100 / b
}

