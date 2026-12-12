package report

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modavd/internal/jsonord"
	"modavd/internal/root"
)

func TestCollectSelectedInstances(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ids     []int
		wantOne bool
	}{{"selected", []int{1}, true}, {"host only", []int{}, false}, {"selected without logs", []int{7}, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "full", testTempDir(t), "")
			guardDials(t, f.adbPort)
			const secret = "excluded-instance-marker"
			for i, proc := range f.host.sc.Processes {
				if strings.EqualFold(proc.Name, "adb.exe") {
					f.host.sc.Processes[i].CommandLine = "adb -s emulator-20030 shell " + secret
				}
			}
			for _, name := range []string{
				"mas_3-20260114-090000.log", "modavd-bridge-3-20260114-090000.log",
				"mas_3-20260114-090000-clocksource.txt", "mas_3-20260114-090000-kernel.txt",
				"startup-mas_3-20260114-090000-hang-threads.txt", "mas_3-20260114-090000-bootfail/focus.txt", "mas_3-crashdumps/probe.dmp",
			} {
				p := filepath.Join(f.root, "logs", name)
				putDiagnosticFile(t, p, secret)
				if err := os.Chtimes(p, f.now, f.now); err != nil {
					t.Fatal(err)
				}
			}
			watch := `{"msg":"实例 3 ` + secret + `"}
{"msg":"实例 1 selected-watch-marker"}
`
			putDiagnosticFile(t, filepath.Join(f.root, "logs", "modavd-bootwatch.log"), watch)
			const stamp = "2026-01-14 12:00:00.000 [信息] "
			for _, logName := range []string{"modavd-ui.log", "modavd-ui.log.1"} {
				contents := strings.Join([]string{
					"    " + secret,
					stamp + "管理器已启动: host-record",
					stamp + "[j6] 开始收集问题信息",
					stamp + "[j6] public-progress",
					stamp + "[j2] 开始安装 APK实例 3",
					stamp + "[j2] ModAVD 实例 3 安装 APK: " + secret,
					"    second-line-" + secret,
					stamp + "[j2] " + secret,
					stamp + "已写入实例 3 的按应用走代理：" + secret,
					stamp + "[j4] 开始安装 APK实例 1",
					stamp + "[j4] chosen-progress",
					stamp + "[j4] ModAVD 实例 1 安装 APK: selected-install",
					"    selected-continuation",
					stamp + "已把 ModAVD 实例 1 复制成实例 3 " + secret,
					stamp + "read guest log:",
					"    logs/mas_3.avd/" + secret,
					stamp + "adb -s emulator-20030 shell " + secret,
					stamp + "unfinished " + secret,
				}, "\n")
				putDiagnosticFile(t, filepath.Join(f.root, "logs", logName), contents)
			}
			r := &root.Root{Dir: f.root}
			if err := r.UpdateInstanceMeta(3, map[string]*jsonord.Value{"diagnostics": jsonord.NewBool(true), "title": jsonord.NewString(secret)}); err != nil {
				t.Fatal(err)
			}
			res, err := collect(context.Background(), f.root, f.host, CollectOptions{
				Instances: tc.ids, OutDir: filepath.Join(f.base, "out"), StageDir: filepath.Join(f.base, "stage"), NoExplorer: true,
				now: func() time.Time { return f.now }, getenv: f.getenv, pid: 4321,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, files := readZip(t, res.ZipPath)
			for name, data := range files {
				if strings.Contains(name, "mas_3") || strings.Contains(name, "mas_10") || strings.Contains(name, "bridge-3-") || strings.Contains(string(data), secret) {
					t.Errorf("archive contains unselected data in %s", name)
				}
			}
			for _, name := range []string{"avd/mas_1.ini", "logs/logcat-mas_1-20260113-080000.txt", "logs/modavd-bridge-1-20260113-080100.log", "live/mas_1-getprop.txt", "logs/modavd-bootwatch.log"} {
				if _, ok := files[name]; ok != tc.wantOne {
					t.Errorf("presence of %s = %t", name, ok)
				}
			}
			// crash dumps do not say which instance crashed: a host source, there with any selection (the package from the
			// manager always has a selection)
			for _, name := range []string{"logs/fetch-components.log", "logs/modavd-ui.log", "mas-avd.json", "crash/emu-crash-37.2.10-mas.db/r1.dmp", "crash/emu-crash-37.2.11-mas.db/r3.dmp"} {
				if _, ok := files[name]; !ok {
					t.Errorf("missing host file %s", name)
				}
			}
			for _, name := range []string{"logs/modavd-ui.log", "logs/modavd-ui.log.1"} {
				records := string(files[name])
				if !strings.Contains(records, "host-record") || !strings.Contains(records, "public-progress") || strings.Contains(records, "chosen-progress") != tc.wantOne || strings.Contains(records, "selected-install") != tc.wantOne || strings.Contains(records, "selected-continuation") != tc.wantOne {
					t.Errorf("unexpected scoped manager records for %s", name)
				}
			}
			if !strings.Contains(res.Summary, "未选实例：") || !strings.Contains(res.Summary, "platform-tools：Pkg.Revision=") || !strings.Contains(res.Summary, "r1.dmp") {
				t.Error("missing selection manifest, host component details or crash dump list")
			}
			if res.PrivacyNote != scopedPrivacyNote || !strings.Contains(res.PrivacyNote, "不要公开：crash 文件夹") {
				t.Error("scoped privacy note missing the publish rules")
			}
			if len(tc.ids) == 1 && tc.ids[0] == 7 && (!strings.Contains(res.Summary, "已选实例：mas_7") || !strings.Contains(res.Summary, "mas_7：模拟器日志 0 份")) {
				t.Fatal("missing explicit zero-log count for selected instance")
			}
			_, requests := f.adb.seen()
			for _, req := range requests {
				if strings.HasPrefix(req, "emulator-20030 ") || (!tc.wantOne && strings.HasPrefix(req, "emulator-")) {
					t.Fatalf("queried excluded guest: %s", req)
				}
			}
		})
	}
}
