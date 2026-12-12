package report

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/hostmem"
	"modavd/internal/logx"
)

func u64(n uint64) *uint64 { return &n }

// The section reads what the boot watch writes (logx's JSON lines with fields), groups it by emulator process and
// judges the first half hour of each boot, newest first.
func TestBootMemory(t *testing.T) {
	dir := t.TempDir()
	var old, cur bytes.Buffer
	oldLog := logx.NewFields(logx.JSONFieldSink(&old, logx.Info))
	curLog := logx.NewFields(logx.JSONFieldSink(&cur, logx.Info))
	sys := func(committed, limit, avail uint64) *hostmem.System {
		return &hostmem.System{AvailMB: avail, TotalMB: 15728, CommittedMB: committed, LimitMB: limit}
	}
	// an older boot in the backup: nothing tight
	oldLog.Infof("实例 0 开机守护已起（qemu pid 100）：客体自己重启后补做开机后调优")
	oldLog.LogFields(logx.Info, "实例 0 模拟器内存（qemu pid 100）…", logx.Fields{hostmem.Field: hostmem.Sample{
		Instance: 0, QemuPID: 100, QemuCreated: 1, BootS: 40, CommitMB: 5000, WorkingSetMB: 2500, System: sys(20000, 40000, 9000)}})
	// the boot that matters: trimmed at minute 2 while the commit charge is at the limit
	samples := []hostmem.Sample{
		{BootS: 43, CommitMB: 5790, WorkingSetMB: 2728, System: sys(33116, 34842, 4324), Window: hostmem.WindowForeground, Power: hostmem.PowerAC,
			TopCPU: []hostmem.CPUProcess{{Name: "qemu-system-x86_64.exe", Percent: 48.25}, {Name: "MaaCore.exe", Percent: 12.5}}},
		{BootS: 103, CommitMB: 5800, WorkingSetMB: 4191, System: sys(34500, 37086, 3360), IntervalS: 60, HardFaults: u64(800), PagesIn: u64(2000), Window: hostmem.WindowForeground, Power: hostmem.PowerAC},
		{BootS: 163, CommitMB: 5810, WorkingSetMB: 907, System: sys(35300, 37086, 3601), IntervalS: 60, HardFaults: u64(12000), PagesIn: u64(40000), Window: hostmem.WindowBackground, Power: hostmem.PowerAC},
		{BootS: 3000, CommitMB: 9000, WorkingSetMB: 1243, System: sys(36000, 38126, 900), IntervalS: 60, Window: hostmem.WindowMinimized, Power: hostmem.PowerBattery},
	}
	curLog.LogFields(logx.Info, "实例 0 电脑上别的模拟器进程（开机后 0 分钟）：…", logx.Fields{hostmem.OthersField: hostmem.Others{
		Instance: 0, QemuPID: 200, QemuCreated: 2, BootS: 43, List: []hostmem.Other{{Name: "MuMuVMMHeadless.exe", CommitMB: 6625, WorkingSetMB: 3000}}}})
	for _, s := range samples {
		s.Instance, s.QemuPID, s.QemuCreated = 0, 200, 2
		curLog.LogFields(logx.Info, "实例 0 模拟器内存（qemu pid 200）…", logx.Fields{hostmem.Field: s})
	}
	curLog.LogFields(logx.Info, "实例 0 电脑上别的模拟器进程有变化（开机后 40 分钟）：…", logx.Fields{hostmem.OthersField: hostmem.Others{
		Instance: 0, QemuPID: 200, QemuCreated: 2, BootS: 2400, List: []hostmem.Other{}}})
	// the tail of a copied log can start in the middle of a line; a field of the wrong shape is skipped
	backup := append([]byte(`ory":{"instance":0}}`+"\n"), old.Bytes()...)
	current := append(cur.Bytes(), []byte(`{"time":"x","level":"info","msg":"m","memory":"not a sample"}`+"\n")...)
	if err := os.WriteFile(filepath.Join(dir, "modavd-bootwatch.log.1"), backup, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "modavd-bootwatch.log"), current, 0o644); err != nil {
		t.Fatal(err)
	}
	boots := readBootMemory(filepath.Join(dir, "modavd-bootwatch.log.1"), filepath.Join(dir, "modavd-bootwatch.log"),
		filepath.Join(dir, "missing.log"))
	if len(boots) != 2 || boots[0].pid != 200 || len(boots[0].samples) != 4 || len(boots[0].others) != 2 || boots[1].pid != 100 {
		t.Fatalf("boots = %+v", boots)
	}
	if got, want := boots[0].started, boots[0].first.Add(-43e9); !got.Equal(want) {
		t.Errorf("start = %v, want %v", got, want)
	}
	text := bootMemoryText(boots)
	when := boots[0].started.Local().Format("2006-01-02 15:04")
	for _, want := range []string{
		"mas_0 " + when + " 的开机（qemu pid 200）：",
		"  判断：这次开机期间宿主内存紧张：开机后 2 分钟 qemu 工作集被修剪到 907 MB（提交的 15 %），电脑在开机后 0 分钟提交到了上限的 95 %",
		"  头 30 分钟：3 次采样，qemu 工作集最高 4191 MB，之后最低 907 MB（开机后 2 分钟），电脑可用物理内存最低 3360 MB（开机后 1 分钟），" +
			"提交最高到上限的 95 %（开机后 0 分钟），提交上限变大 1 次（页面文件扩容），qemu 硬缺页最多每分钟 12000 次（开机后 2 分钟），" +
			"电脑从盘换入最多每分钟 40000 页（开机后 2 分钟），窗口在前台 2 次、在后台 1 次",
		"  30 分钟以后（只记变化大的和每 10 分钟一次）：1 次采样，qemu 工作集最高 1243 MB，之后最低 1243 MB（开机后 50 分钟），" +
			"电脑可用物理内存最低 900 MB（开机后 50 分钟），提交最高到上限的 94 %（开机后 50 分钟），提交上限变大 1 次（页面文件扩容），窗口最小化 1 次，用电池 1 次",
		"  宿主 CPU 前几名（采样最高）：qemu-system-x86_64.exe 48.25 %；MaaCore.exe 12.50 %",
		"  开机时别的模拟器进程：MuMuVMMHeadless.exe（MuMu）提交 6625 MB、工作集 3000 MB",
		"  开机后 40 分钟别的模拟器进程变成：没有认得出的",
		"  判断：没看出宿主内存紧张",
	} {
		if !hasBootMemoryLine(text, want) {
			t.Errorf("missing line %q in\n%s", want, strings.Join(text, "\n"))
		}
	}
	if text[0] != "mas_0 "+when+" 的开机（qemu pid 200）：" {
		t.Errorf("newest boot not first: %q", text[0])
	}

	if got := bootMemoryText(nil); len(got) != 1 || !strings.Contains(got[0], "没有内存记录") {
		t.Errorf("no records = %v", got)
	}
	many := make([]*bootMemoryBoot, bootMemoryBoots+2)
	for k := range many {
		many[k] = &bootMemoryBoot{instance: k, first: boots[0].first}
	}
	if got := bootMemoryText(many); got[len(got)-1] != "更早的 2 次开机略过" {
		t.Errorf("long list ends with %q", got[len(got)-1])
	}
}

func hasBootMemoryLine(lines []string, s string) bool {
	for _, l := range lines {
		if l == s {
			return true
		}
	}
	return false
}

