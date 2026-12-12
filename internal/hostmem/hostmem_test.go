package hostmem

import (
	"strings"
	"testing"
)

func u(n uint64) *uint64 { return &n }

// sample at minute m with working set ws, commit 6000 MB, and the computer's commit / limit / available.
func sample(m int, ws uint64, committed, limit, avail uint64) Sample {
	return Sample{BootS: int64(m) * 60, CommitMB: 6000, WorkingSetMB: ws, IntervalS: 60,
		System: &System{AvailMB: avail, TotalMB: 16000, CommittedMB: committed, LimitMB: limit}}
}

func TestJudge(t *testing.T) {
	for _, tc := range []struct {
		name    string
		samples []Sample
		want    string
		trimmed bool
		tight   bool
	}{
		{"trimmed while the commit charge is at the limit", []Sample{
			sample(0, 2700, 33000, 34800, 4300), sample(1, 4200, 33500, 37000, 3400),
			sample(2, 900, 35000, 37000, 3600), sample(8, 580, 36000, 38100, 1600),
		}, "这次开机期间宿主内存紧张：开机后 2 分钟 qemu 工作集被修剪到 900 MB（提交的 15 %），电脑在开机后 1 分钟提交顶到上限、页面文件扩容", true, true},
		{"the commit charge at 95 % of the limit is tight", []Sample{
			sample(0, 4200, 33100, 34800, 4300), sample(2, 900, 33200, 34800, 3600),
		}, "这次开机期间宿主内存紧张：开机后 2 分钟 qemu 工作集被修剪到 900 MB（提交的 15 %），电脑在开机后 0 分钟提交到了上限的 95 %", true, true},
		{"low available memory alone is tight", []Sample{
			sample(0, 4000, 10000, 40000, 3000), sample(3, 1000, 10000, 40000, 800),
		}, "这次开机期间宿主内存紧张：开机后 3 分钟 qemu 工作集被修剪到 1000 MB（提交的 16 %），电脑在开机后 3 分钟可用物理内存只剩 800 MB", true, true},
		{"a limit that grew is tight", []Sample{
			sample(0, 4000, 30000, 34000, 3000), sample(1, 1500, 30000, 36000, 3000),
		}, "这次开机期间宿主内存紧张：开机后 1 分钟 qemu 工作集被修剪到 1500 MB（提交的 25 %），电脑在开机后 1 分钟提交顶到上限、页面文件扩容", true, true},
		{"a drop without pressure is not judged tight", []Sample{
			sample(0, 4000, 20000, 60000, 30000), sample(5, 1500, 20000, 60000, 32000),
		}, "开机后 5 分钟 qemu 工作集掉到 1500 MB（提交的 25 %），但电脑的提交和可用内存都没到紧张的线，不判为宿主内存紧张（可能是客体还回了空闲内存）", true, false},
		{"a freshly booted guest is small, not trimmed", []Sample{
			sample(0, 700, 33500, 34800, 2000), sample(1, 1100, 33600, 34800, 1900), sample(2, 3000, 33600, 34800, 1500),
		}, "电脑内存偏紧（开机后 0 分钟提交到了上限的 96 %），但 qemu 工作集没有被明显修剪", false, true},
		{"a drop of less than 1 GiB is not a trim", []Sample{
			sample(0, 1800, 20000, 60000, 30000), sample(1, 900, 20000, 60000, 30000),
		}, "没看出宿主内存紧张", false, false},
		{"nothing in the span", nil, "没有这段时间的内存记录，判断不了", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := Judge(tc.samples, 0, DenseMinutes)
			if got := v.Conclusion(); got != tc.want || v.Trimmed != tc.trimmed || v.Tight != tc.tight {
				t.Errorf("Conclusion() = %q (trimmed %v, tight %v)\nwant %q (trimmed %v, tight %v)", got, v.Trimmed, v.Tight,
					tc.want, tc.trimmed, tc.tight)
			}
		})
	}
}

// The span counts minutes after the start; samples before it still set the largest working set and the limit.
func TestJudgeSpan(t *testing.T) {
	s := []Sample{sample(10, 4000, 20000, 34000, 9000), sample(40, 900, 20000, 36000, 9000)}
	first := Judge(s, 0, 30)
	if first.Samples != 1 || first.Trimmed || first.LimitGrew != 0 {
		t.Errorf("first half hour = %+v", first)
	}
	later := Judge(s, 30, -1)
	if later.Samples != 1 || !later.Trimmed || later.TrimmedMin != 40 || later.LimitGrew != 1 || !later.Tight {
		t.Errorf("after half an hour = %+v", later)
	}
	if v := Judge([]Sample{{BootS: -1, WorkingSetMB: 1}}, 0, 30); v.Samples != 0 {
		t.Errorf("a sample without a boot time counted: %+v", v)
	}
}

func TestJudgeDetails(t *testing.T) {
	a, b := sample(0, 4200, 33000, 34800, 4300), sample(2, 900, 35000, 37000, 3600)
	a.Window, a.Power = WindowForeground, PowerAC
	b.Window, b.Power, b.Saver = WindowMinimized, PowerBattery, true
	b.HardFaults, b.PagesIn, b.IntervalS = u(3000), u(90000), 120 // two minutes: per minute is half
	got := Judge([]Sample{a, b}, 0, DenseMinutes).Details()
	want := "2 次采样，qemu 工作集最高 4200 MB，之后最低 900 MB（开机后 2 分钟），电脑可用物理内存最低 3600 MB（开机后 2 分钟），" +
		"提交最高到上限的 94 %（开机后 0 分钟），提交上限变大 1 次（页面文件扩容），qemu 硬缺页最多每分钟 1500 次（开机后 2 分钟），" +
		"电脑从盘换入最多每分钟 45000 页（开机后 2 分钟），窗口在前台 1 次、最小化 1 次，用电池 1 次，省电模式 1 次"
	if got != want {
		t.Errorf("Details() =\n%s\nwant\n%s", got, want)
	}
	if Judge(nil, 0, 30).Details() != "" {
		t.Error("details without samples")
	}
	noSys := Sample{BootS: 60, CommitMB: 6000, WorkingSetMB: 3000}
	if v := Judge([]Sample{noSys}, 0, 30); v.HasSystem || v.Conclusion() != "qemu 工作集没有被明显修剪；电脑的内存数读不到" ||
		strings.Contains(v.Details(), "电脑") {
		t.Errorf("without the computer's numbers: %q / %q", v.Conclusion(), v.Details())
	}
}

func TestSystemTight(t *testing.T) {
	var none *System
	if none.Tight() || none.CommitPct() != 0 {
		t.Error("nil system")
	}
	for _, tc := range []struct {
		s    System
		want bool
	}{
		{System{AvailMB: 5000, CommittedMB: 94, LimitMB: 100}, false},
		{System{AvailMB: 5000, CommittedMB: 95, LimitMB: 100}, true},
		{System{AvailMB: 1023, CommittedMB: 10, LimitMB: 100}, true},
		{System{AvailMB: 1024, CommittedMB: 10, LimitMB: 0}, false},
	} {
		if got := tc.s.Tight(); got != tc.want {
			t.Errorf("%+v Tight() = %v", tc.s, got)
		}
	}
}

func TestKnownEmulator(t *testing.T) {
	for name, want := range map[string]string{"MuMuVMMHeadless.exe": "MuMu", "Ld9BoxHeadless.exe": "雷电",
		"HD-Player.exe": "BlueStacks", "qemu-system-x86_64-headless.exe": "qemu（别的 ModAVD 实例或安卓模拟器）",
		"vmmem": "WSL / WSA / Hyper-V 虚拟机"} {
		if got, ok := KnownEmulator(name); !ok || got != want {
			t.Errorf("KnownEmulator(%q) = %q, %v", name, got, ok)
		}
	}
	for _, name := range []string{"QQ.exe", "chrome.exe", "qemu-img.exe", ""} {
		if _, ok := KnownEmulator(name); ok {
			t.Errorf("%q taken for an emulator", name)
		}
	}
	list := []Other{{Name: "MuMuVMMHeadless.exe", CommitMB: 6625, WorkingSetMB: 3000}, {Name: "dnplayer.exe", CommitMB: 300, WorkingSetMB: 200}}
	if got := OthersText(list); got != "MuMuVMMHeadless.exe（MuMu）提交 6625 MB、工作集 3000 MB；dnplayer.exe（雷电）提交 300 MB、工作集 200 MB" {
		t.Errorf("OthersText = %q", got)
	}
	if OthersText(nil) != "没有认得出的" {
		t.Error("empty list")
	}
	if OthersKey(list) != OthersKey([]Other{list[1], {Name: "mumuvmmheadless.EXE", CommitMB: 1}}) || OthersKey(list) == OthersKey(list[:1]) {
		t.Error("OthersKey should depend on the names only")
	}
}
