package emu

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"modavd/internal/adb"
	"modavd/internal/errs"
	"modavd/internal/logx"
)

// A trimmed dumpsys activity services dump (shape of ActiveServices.ServiceDumper and ServiceRecord.dump as in AOSP;
// a real one from a guest is hgDumpGuest; the class names are made up, only HGDownloadService is what the step looks
// for). Arknights' downloader was started and runs in the foreground; Endfield's is only bound by the game.
const hgDumpRunning = `ACTIVITY MANAGER SERVICES (dumpsys activity services)
  User 0 active services:
  * ServiceRecord{3f2a1b u0 com.hypergryph.arknights/com.hg.sdk.download.HGDownloadService}
    intent={cmp=com.hypergryph.arknights/com.hg.sdk.download.HGDownloadService}
    packageName=com.hypergryph.arknights
    processName=com.hypergryph.arknights:download
    app=ProcessRecord{77aa 4321:com.hypergryph.arknights:download/u0a120}
    isForeground=true foregroundId=1001 foregroundNoti=Notification(channel=download)
    createTime=-5m2s144ms startingBgTimeout=--
    lastActivity=-1s3ms restartTime=-5m2s144ms createdFromFg=true
    startRequested=true delayedStop=false stopIfKilled=false callStart=true lastStartId=3
  * ServiceRecord{4b5c6d u0 com.hypergryph.arknights/com.hg.sdk.push.PushService}
    isForeground=false
    startRequested=true delayedStop=false stopIfKilled=true callStart=true lastStartId=1
  * ServiceRecord{5c6d7e u0 com.hypergryph.endfield/com.hg.sdk.download.HGDownloadService}
    intent={cmp=com.hypergryph.endfield/com.hg.sdk.download.HGDownloadService}
    app=ProcessRecord{88bb 5555:com.hypergryph.endfield/u0a130}
    createTime=-40s lastActivity=-40s restartTime=-40s createdFromFg=true
    Bindings:
    * IntentBindRecord{1d2e3f CREATE}:
      intent={cmp=com.hypergryph.endfield/com.hg.sdk.download.HGDownloadService}
      requested=true received=true hasBound=true doRebind=false
      * Client AppBindRecord{2e3f4a ProcessRecord{88bb 5555:com.hypergryph.endfield/u0a130}}
        Per-process Connections:
          ConnectionRecord{99cc u0 CR com.hypergryph.endfield/com.hg.sdk.download.HGDownloadService:@1234}
    All Connections:
      ConnectionRecord{99cc u0 CR com.hypergryph.endfield/com.hg.sdk.download.HGDownloadService:@1234}

  Connection bindings to services:
  * ConnectionRecord{99cc u0 CR com.hypergryph.endfield/com.hg.sdk.download.HGDownloadService:@1234}
    isForeground=true
`

// hgDumpGuest is hgDownloadCommand's real output on an Android 14 guest (API 34, 11-29) with Arknights at its main
// screen and not downloading: two of its services, one also bound by the game. hgDumpGuestDownloader is the same with
// the bound one renamed to the downloader, so that the shape of a real record (its "key=" lines, the binding under
// "Bindings:", the "Connection bindings to services:" section after it) goes through the parser.
const hgDumpGuest = `ACTIVITY MANAGER SERVICES (dumpsys activity services)
  User 0 active services:
  * ServiceRecord{e1c052f u0 com.hypergryph.arknights/com.ace.gshell.GP7Service}
    intent={act=com.ace.gshell.GP7Service pkg=com.hypergryph.arknights}
    packageName=com.hypergryph.arknights
    processName=com.hypergryph.arknights:GP7Service
    baseDir=/data/app/~~mZtuQQOTmKofZJGtudABdw==/com.hypergryph.arknights-GG8sZH4wAl6Rd4qxkHrNKg==/base.apk
    dataDir=/data/user/0/com.hypergryph.arknights
    app=ProcessRecord{4ca5909 4385:com.hypergryph.arknights:GP7Service/u0a195}
    mAllowWhileInUsePermissionInFgsReason=PROC_STATE_TOP
    allowUiJobScheduling=false
    recentCallingPackage=com.hypergryph.arknights
    recentCallingUid=10195
    allowStartForeground=PROC_STATE_TOP
    startForegroundCount=0
    infoAllowStartForeground=[callingPackage: com.hypergryph.arknights; callingUid: 10195; uidState: TOP ; uidBFSL: [BFSL]; intent: Intent { act=com.ace.gshell.GP7Service pkg=com.hypergryph.arknights (has extras) }; code:PROC_STATE_TOP; tempAllowListReason:<null>; targetSdkVersion:35; callerTargetSdkVersion:35; startForegroundCount:0; bindFromPackage:null: isBindService:false]
    createTime=-1m23s787ms startingBgTimeout=--
    lastActivity=-49s302ms restartTime=-1m23s644ms createdFromFg=true
    startRequested=true delayedStop=false stopIfKilled=true callStart=true lastStartId=3
 startCommandResult=2

  * ServiceRecord{e3deed7 u0 com.hypergryph.arknights/com.hypergryph.adtrack.jiguang.JPushService}
    intent={cmp=com.hypergryph.arknights/com.hypergryph.adtrack.jiguang.JPushService}
    packageName=com.hypergryph.arknights
    processName=com.hypergryph.arknights:pushcore
    baseDir=/data/app/~~mZtuQQOTmKofZJGtudABdw==/com.hypergryph.arknights-GG8sZH4wAl6Rd4qxkHrNKg==/base.apk
    dataDir=/data/user/0/com.hypergryph.arknights
    app=ProcessRecord{cdb738a 5371:com.hypergryph.arknights:pushcore/u0a195}
    mAllowWhileInUsePermissionInFgsReason=PROC_STATE_TOP
    allowUiJobScheduling=false
    recentCallingPackage=com.hypergryph.arknights
    recentCallingUid=10195
    allowStartForeground=PROC_STATE_TOP
    startForegroundCount=0
    infoAllowStartForeground=[callingPackage: com.hypergryph.arknights; callingUid: 10195; uidState: TOP ; uidBFSL: [BFSL]; intent: Intent { cmp=com.hypergryph.arknights/com.hypergryph.adtrack.jiguang.JPushService (has extras) }; code:PROC_STATE_TOP; tempAllowListReason:<null>; targetSdkVersion:35; callerTargetSdkVersion:35; startForegroundCount:0; bindFromPackage:null: isBindService:false]
    createTime=-42s415ms startingBgTimeout=--
    lastActivity=-42s327ms restartTime=-42s327ms createdFromFg=true
    startRequested=true delayedStop=false stopIfKilled=true callStart=true lastStartId=1
 startCommandResult=2
    Bindings:
    * IntentBindRecord{2b28073 CREATE}:
      intent={cmp=com.hypergryph.arknights/com.hypergryph.adtrack.jiguang.JPushService}
      binder=android.os.BinderProxy@515eb30
      requested=true received=true hasBound=true doRebind=false
      * Client AppBindRecord{f1df3a9 ProcessRecord{337d469 4129:com.hypergryph.arknights/u0a195}}
        Per-process Connections:
          ConnectionRecord{eb37e18 u0 CR com.hypergryph.arknights/com.hypergryph.adtrack.jiguang.JPushService:@d606dfb flags=0x1}
    All Connections:
      ConnectionRecord{eb37e18 u0 CR com.hypergryph.arknights/com.hypergryph.adtrack.jiguang.JPushService:@d606dfb flags=0x1}

  Connection bindings to services:
  * ConnectionRecord{eb37e18 u0 CR com.hypergryph.arknights/com.hypergryph.adtrack.jiguang.JPushService:@d606dfb flags=0x1}
    binding=AppBindRecord{f1df3a9 com.hypergryph.arknights/com.hypergryph.adtrack.jiguang.JPushService:com.hypergryph.arknights}
    conn=android.os.BinderProxy@d606dfb flags=0x1
`

var hgDumpGuestDownloader = strings.ReplaceAll(hgDumpGuest, "com.hypergryph.adtrack.jiguang.JPushService", "com.hg.HGDownloadService")

func TestParseHGDownloads(t *testing.T) {
	const head = "ACTIVITY MANAGER SERVICES (dumpsys activity services)\n"
	longApp := "app=ProcessRecord{" + strings.Repeat("长", 200) + "}"
	for _, c := range []struct {
		name    string
		out     string
		want    []hgDownload
		unknown bool
	}{
		{"two running", hgDumpRunning, []hgDownload{
			{Package: "com.hypergryph.arknights", Component: "com.hypergryph.arknights/com.hg.sdk.download.HGDownloadService",
				Foreground: true, StartRequested: true, Details: []string{
					"app=ProcessRecord{77aa 4321:com.hypergryph.arknights:download/u0a120}",
					"isForeground=true foregroundId=1001 foregroundNoti=Notification(channel=download)",
					"createTime=-5m2s144ms startingBgTimeout=--",
					"lastActivity=-1s3ms restartTime=-5m2s144ms createdFromFg=true",
					"startRequested=true delayedStop=false stopIfKilled=false callStart=true lastStartId=3"}},
			{Package: "com.hypergryph.endfield", Component: "com.hypergryph.endfield/com.hg.sdk.download.HGDownloadService",
				Bindings: 1, Details: []string{
					"app=ProcessRecord{88bb 5555:com.hypergryph.endfield/u0a130}",
					"createTime=-40s lastActivity=-40s restartTime=-40s createdFromFg=true"}},
		}, false},
		{"bilibili, short class, CRLF", head + "  User 0 active services:\r\n" +
			"  * ServiceRecord{a1 u0 com.hypergryph.arknights.bilibili/.HGDownloadService}\r\n",
			[]hgDownload{{Package: "com.hypergryph.arknights.bilibili", Component: "com.hypergryph.arknights.bilibili/.HGDownloadService"}}, false},
		{"long line cut", head + "  User 0 active services:\n  * ServiceRecord{a1 u0 com.hypergryph.arknights/.HGDownloadService}\n" +
			"    " + longApp + "\n",
			[]hgDownload{{Package: "com.hypergryph.arknights", Component: "com.hypergryph.arknights/.HGDownloadService",
				Details: []string{string([]rune(longApp)[:hgDetailMax]) + "…"}}}, false},
		{"not downloading", head + "  (nothing)\n", nil, false},
		{"other services only", head + "  User 0 active services:\n" +
			"  * ServiceRecord{4b5c6d u0 com.hypergryph.arknights/com.hg.sdk.push.PushService}\n", nil, false},
		// pending (its process is not up), restarting, being destroyed: not running. AOSP puts a word before the
		// record in these lists; the records' fields belong to none of the running.
		{"pending, restarting, destroying", head + "  Pending services:\n" +
			"  * Pending ServiceRecord{a0 u0 com.hypergryph.arknights.bilibili/.HGDownloadService}\n" +
			"    startRequested=true delayedStop=false stopIfKilled=false callStart=true lastStartId=1\n" +
			"  Restarting services:\n  * Restarting ServiceRecord{a1 u0 com.hypergryph.arknights/.HGDownloadService}\n" +
			"    isForeground=true\n  Destroying services:\n" +
			"  * Destroy ServiceRecord{a2 u0 com.hypergryph.endfield/.HGDownloadService}\n", nil, false},
		// the word alone (a dump without the section headers) is enough
		{"pending word only", head + "  * Pending ServiceRecord{a0 u0 com.hypergryph.arknights/.HGDownloadService}\n", nil, false},
		// active and pending: the active record, without the pending one's fields
		{"active and pending", head + "  User 0 active services:\n" +
			"  * ServiceRecord{a1 u0 com.hypergryph.arknights/.HGDownloadService}\n  Pending services:\n" +
			"  * Pending ServiceRecord{a1 u0 com.hypergryph.arknights/.HGDownloadService}\n    isForeground=true\n",
			[]hgDownload{{Package: "com.hypergryph.arknights", Component: "com.hypergryph.arknights/.HGDownloadService"}}, false},
		// listed twice among the active ones (a second dump pass): once, the fields of both
		{"twice active", head + "  User 0 active services:\n" +
			"  * ServiceRecord{a1 u0 com.hypergryph.arknights/.HGDownloadService}\n    isForeground=true\n" +
			"  * ServiceRecord{a1 u0 com.hypergryph.arknights/.HGDownloadService}\n" +
			"    startRequested=true lastStartId=2\n",
			[]hgDownload{{Package: "com.hypergryph.arknights", Component: "com.hypergryph.arknights/.HGDownloadService",
				Foreground: true, StartRequested: true, Details: []string{"isForeground=true", "startRequested=true lastStartId=2"}}}, false},
		{"Android 14 guest, not downloading", hgDumpGuest, nil, false},
		{"Android 14 guest, record shape", hgDumpGuestDownloader, []hgDownload{
			{Package: "com.hypergryph.arknights", Component: "com.hypergryph.arknights/com.hg.HGDownloadService",
				StartRequested: true, Bindings: 1, Details: []string{
					"app=ProcessRecord{cdb738a 5371:com.hypergryph.arknights:pushcore/u0a195}",
					"createTime=-42s415ms startingBgTimeout=--",
					"lastActivity=-42s327ms restartTime=-42s327ms createdFromFg=true",
					"startRequested=true delayedStop=false stopIfKilled=true callStart=true lastStartId=1"}},
		}, false},
		{"error text", "error: device offline", nil, true},
		{"cannot run", "/system/bin/sh: dumpsys: inaccessible or not found", nil, true},
		{"empty", "", nil, true},
	} {
		running, known := parseHGDownloads(c.out)
		if !reflect.DeepEqual(running, c.want) || known == c.unknown {
			t.Errorf("%s: %+v known %v; want %+v known %v", c.name, running, known, c.want, !c.unknown)
		}
	}
}

// fakeShutdownGuest answers the two guest commands of recordBeforeShutdown and records what ran with which timeout.
type fakeShutdownGuest struct {
	downloads, kernel adb.Result
	delay             time.Duration // each command takes this long
	ran               []string
	timeouts          []time.Duration
}

func (g *fakeShutdownGuest) run(command string, timeout time.Duration) adb.Result {
	g.ran = append(g.ran, command)
	g.timeouts = append(g.timeouts, timeout)
	time.Sleep(min(g.delay, timeout))
	switch command {
	case hgDownloadCommand:
		return g.downloads
	case clocksourceKernelCommand:
		return g.kernel
	}
	return adb.Result{Code: 127, Out: "unexpected " + command}
}

// shutdownNow is a function, not a package variable: time.Local read at package init costs every copy of this test
// binary that runs as a fake adb / qemu / helper tens of milliseconds on Windows (the zone is looked up in the registry).
func shutdownNow() time.Time { return time.Date(2026, 11, 29, 21, 5, 7, 0, time.Local) }

func linesAt(lines []clockLine, level logx.Level) []string {
	var out []string
	for _, l := range lines {
		if l.level == level {
			out = append(out, l.msg)
		}
	}
	return out
}

// A download service that was started (or runs in the foreground) is a warning per game; each one found is an info
// line with what its record says, so one that is only bound is that line alone; none, or an answer that is not the
// dump, only a debug line. The kernel log is saved either way, with what the download check left of the budget.
func TestRecordBeforeShutdownDownloads(t *testing.T) {
	const head = "ACTIVITY MANAGER SERVICES (dumpsys activity services)\n  User 0 active services:\n"
	kernel := adb.Result{Out: "<6>[    0.000000] Linux version 6.1\n"}
	for _, c := range []struct {
		name  string
		res   adb.Result
		warns []string
		infos []string // the info lines, in order, contain these
		debug string
	}{
		{"downloading and bound", adb.Result{Out: hgDumpRunning}, []string{
			"ModAVD 实例 2 关机时 com.hypergryph.arknights 正在下载（HGDownloadService 在跑），这次下载会被打断"},
			[]string{"ModAVD 实例 2 关机时 com.hypergryph.arknights/com.hg.sdk.download.HGDownloadService 在跑：已启动 true，前台服务 true，绑定 0 个；" +
				"app=ProcessRecord{77aa 4321:com.hypergryph.arknights:download/u0a120} | isForeground=true foregroundId=1001 ",
				"ModAVD 实例 2 关机时 com.hypergryph.endfield/com.hg.sdk.download.HGDownloadService 在跑：已启动 false，前台服务 false，绑定 1 个；" +
					"app=ProcessRecord{88bb 5555:com.hypergryph.endfield/u0a130} | createTime=-40s lastActivity=-40s"}, ""},
		{"started, background", adb.Result{Out: head + "  * ServiceRecord{a1 u0 com.hypergryph.arknights.bilibili/.HGDownloadService}\n" +
			"    startRequested=true delayedStop=false stopIfKilled=false callStart=true lastStartId=1\n"}, []string{
			"ModAVD 实例 2 关机时 com.hypergryph.arknights.bilibili 正在下载（HGDownloadService 在跑），这次下载会被打断"},
			[]string{"已启动 true，前台服务 false，绑定 0 个；startRequested=true delayedStop=false"}, ""},
		{"no fields", adb.Result{Out: head + "  * ServiceRecord{a1 u0 com.hypergryph.endfield/.HGDownloadService}\n"}, nil,
			[]string{"ModAVD 实例 2 关机时 com.hypergryph.endfield/.HGDownloadService 在跑：已启动 false，前台服务 false，绑定 0 个；记录里没有别的字段"}, ""},
		{"not downloading", adb.Result{Out: "ACTIVITY MANAGER SERVICES (dumpsys activity services)\n  (nothing)\n"}, nil, nil,
			"ModAVD 实例 2 关机时没有游戏在下载（没有 HGDownloadService 在跑）"},
		{"unreadable", adb.Result{Out: "something else entirely"}, nil, nil,
			"ModAVD 实例 2 关机前查不了游戏是不是在下载: something else entirely"},
		{"adb failed", adb.Result{Code: 1, Out: "error: closed\n"}, nil, nil, "ModAVD 实例 2 关机前查不了游戏是不是在下载: error: closed"},
		{"adb failed, no output", adb.Result{Code: 255}, nil, nil, "ModAVD 实例 2 关机前查不了游戏是不是在下载: 退出码 255"},
	} {
		m, lines := clockManager(t)
		g := &fakeShutdownGuest{downloads: c.res, kernel: kernel}
		m.recordBeforeShutdown(2, 3*time.Second, g.run, shutdownNow)
		if !slices.Equal(linesAt(*lines, logx.Warn), c.warns) {
			t.Errorf("%s: warnings %q", c.name, linesAt(*lines, logx.Warn))
		}
		infos := linesAt(*lines, logx.Info)
		if len(infos) != len(c.infos) {
			t.Errorf("%s: info lines %q", c.name, infos)
		} else {
			for k := range infos {
				if !strings.Contains(infos[k], c.infos[k]) {
					t.Errorf("%s: info line %q, want it to contain %q", c.name, infos[k], c.infos[k])
				}
			}
		}
		if debug := strings.Join(linesAt(*lines, logx.Debug), "\n"); !strings.Contains(debug, c.debug) ||
			!strings.Contains(debug, "关机前的客体内核日志已存到 ") {
			t.Errorf("%s: debug lines %q", c.name, debug)
		}
		if !slices.Equal(g.ran, []string{hgDownloadCommand, clocksourceKernelCommand}) {
			t.Errorf("%s: ran %q", c.name, g.ran)
		}
		if g.timeouts[0] != hgDownloadTimeout || g.timeouts[1] > 3*time.Second || g.timeouts[1] < 2*time.Second {
			t.Errorf("%s: timeouts %v", c.name, g.timeouts)
		}
	}
	// A guest command that is a fixed line: nothing for the outer shell to expand, nothing piped in the guest.
	if strings.ContainsAny(hgDownloadCommand, "$|;&'\"`") {
		t.Errorf("hgDownloadCommand = %q", hgDownloadCommand)
	}
}

// The budget bounds both commands: a small one goes to the download check alone, and a slow download check leaves
// the kernel log out rather than overrunning.
func TestRecordBeforeShutdownBudget(t *testing.T) {
	m, lines := clockManager(t)
	g := &fakeShutdownGuest{downloads: adb.Result{Out: "(nothing)"}, kernel: adb.Result{Out: "x\n"}}
	m.recordBeforeShutdown(2, 400*time.Millisecond, g.run, time.Now)
	if !slices.Equal(g.ran, []string{hgDownloadCommand}) || g.timeouts[0] != 400*time.Millisecond {
		t.Fatalf("small budget: ran %q %v", g.ran, g.timeouts)
	}
	if !strings.Contains(strings.Join(linesAt(*lines, logx.Debug), "\n"), "关机前没时间存内核日志了") {
		t.Fatalf("small budget: %v", *lines)
	}
	if _, err := os.Stat(m.Root.LogsDir()); !os.IsNotExist(err) {
		t.Fatalf("small budget: logs dir %v", err)
	}

	m, lines = clockManager(t)
	g = &fakeShutdownGuest{downloads: adb.Result{Out: "(nothing)"}, delay: time.Second}
	started := time.Now()
	m.recordBeforeShutdown(2, 1200*time.Millisecond, g.run, time.Now)
	if d := time.Since(started); d > 1500*time.Millisecond || !slices.Equal(g.ran, []string{hgDownloadCommand}) {
		t.Fatalf("slow check: %v, ran %q", d, g.ran)
	}
	if len(linesAt(*lines, logx.Warn)) != 0 {
		t.Fatalf("slow check warned: %v", *lines)
	}
}

// A kernel log that cannot be read (adb failed, an empty answer) is a debug line and leaves no file.
func TestRecordBeforeShutdownKernelUnread(t *testing.T) {
	for _, kernel := range []adb.Result{{Code: 1, Out: "su: not found"}, {Out: " \n"}} {
		m, lines := clockManager(t)
		g := &fakeShutdownGuest{downloads: adb.Result{Out: "(nothing)"}, kernel: kernel}
		m.recordBeforeShutdown(2, 3*time.Second, g.run, time.Now)
		if debug := strings.Join(linesAt(*lines, logx.Debug), "\n"); !strings.Contains(debug, "ModAVD 实例 2 关机前的客体内核日志没存下: logcat -b kernel -d: ") {
			t.Errorf("%+v: %q", kernel, debug)
		}
		if len(linesAt(*lines, logx.Warn)) != 0 {
			t.Errorf("%+v: warned %v", kernel, *lines)
		}
		if entries, _ := os.ReadDir(m.Root.LogsDir()); len(entries) != 0 {
			t.Errorf("%+v: wrote %v", kernel, entries)
		}
	}
}

// The file: the agreed name (the problem report collects it), the comment line, an empty line, the log with LF.
func TestSaveShutdownKernelLog(t *testing.T) {
	m, _ := clockManager(t)
	path, err := m.saveShutdownKernelLog(3, adb.Result{Out: "<6>[    0.000000] a\r\n<3>[   12.5] EXT4-fs error\r\n"}, shutdownNow())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(m.Root.LogsDir(), "mas_3-20261129-210507-kernel.txt"); path != want {
		t.Fatalf("path %s, want %s", path, want)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "# 实例 3 关机前的客体内核日志，读于 " + shutdownNow().Format(time.RFC3339) + "；来源 adb shell su 0 logcat -b kernel -d\n" +
		"\n<6>[    0.000000] a\n<3>[   12.5] EXT4-fs error\n"
	if string(b) != want {
		t.Fatalf("content %q\nwant %q", b, want)
	}
	// not one of the start logs the problem report takes by name (report.logName), nor a clock source log
	// (report.logName, copied: the report package is not imported here)
	logName := regexp.MustCompile(`(?i)^(?:logcat-)?(.+)-[0-9]{8}-[0-9]{6}\.(?:log|txt)$`)
	if logName.MatchString(filepath.Base(path)) {
		t.Fatalf("%s matches the start log pattern", filepath.Base(path))
	}
}

// More than 4 MiB: the newest part stays, cut at a line start, with a line saying how much was cut; the whole file
// stays within the limit.
func TestShutdownKernelLogContentTruncates(t *testing.T) {
	var log strings.Builder
	for k := 0; log.Len() < shutdownKernelLogMax+300<<10; k++ {
		fmt.Fprintf(&log, "<6>[%10d.000000] 第 %d 行 kernel line\n", k, k)
	}
	full := log.String()
	b := shutdownKernelLogContent(1, full, shutdownNow(), shutdownKernelLogMax)
	if len(b) > shutdownKernelLogMax {
		t.Fatalf("%d bytes, over %d", len(b), shutdownKernelLogMax)
	}
	if len(b) < shutdownKernelLogMax-200 {
		t.Fatalf("%d bytes, wasted room", len(b))
	}
	lines := strings.SplitN(string(b), "\n", 4)
	if !strings.HasPrefix(lines[0], "# 实例 1 关机前的客体内核日志，读于 ") || lines[2] != "" {
		t.Fatalf("head %q", lines[:3])
	}
	body := lines[3]
	cut := len(full) - len(body)
	if wantNote := fmt.Sprintf("# 原文 %d 字节，超过上限 %d 字节，截掉了最旧的 %d 字节", len(full), shutdownKernelLogMax, cut); lines[1] != wantNote {
		t.Fatalf("note %q, want %q", lines[1], wantNote)
	}
	if !strings.HasSuffix(full, body) || !strings.HasPrefix(body, "<6>[") || full[cut-1] != '\n' {
		t.Fatalf("kept part does not start at a line of the newest part: %q", body[:40])
	}

	// one huge line: cut at a character start, still within the limit
	huge := strings.Repeat("内核", 200)
	b = shutdownKernelLogContent(1, huge, shutdownNow(), 600)
	if len(b) > 600 || !strings.HasSuffix(huge, string(b[strings.LastIndex(string(b), "\n\n")+2:])) {
		t.Fatalf("huge line: %d bytes %q", len(b), b)
	}
	if s := string(b); !strings.Contains(s, "截掉了最旧的") || !utf8.ValidString(s) {
		t.Fatalf("huge line: %q", s)
	}

	// Lines of one length, every limit in a range: the kept part starts at a line and no further line would have
	// fitted (a cut that falls right on a line start keeps that line). The note is sized for the whole log cut, so
	// it may leave as many bytes unused as the cut has fewer digits than the log.
	log.Reset()
	for k := range 200 {
		fmt.Fprintf(&log, "<6>[%06d] line\n", k) // 17 bytes
	}
	full = log.String()
	for limit := 1000; limit < 1400; limit++ {
		b := shutdownKernelLogContent(1, full, shutdownNow(), limit)
		parts := strings.SplitN(string(b), "\n", 4)
		body := parts[3]
		cut := len(full) - len(body)
		slack := len(strconv.Itoa(len(full))) - len(strconv.Itoa(cut))
		if len(b) > limit || !strings.HasSuffix(full, body) || full[cut-1] != '\n' || len(b)+17 <= limit-slack {
			t.Fatalf("limit %d: %d bytes, kept %d of %d", limit, len(b), len(body), len(full))
		}
	}
}

// Five per instance are kept, by the time in the name; other instances, the clock source logs and other files stay.
func TestShutdownKernelLogKeepsFive(t *testing.T) {
	m, _ := clockManager(t)
	dir := m.Root.LogsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	others := []string{"mas_4-20261101-000000-kernel.txt", "mas_3-20261101-000000-clocksource.txt",
		"mas_3-20261101-000000.log", "mas_3-x-kernel.txt"}
	for _, n := range others {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for k := range 7 {
		if _, err := m.saveShutdownKernelLog(3, adb.Result{Out: "k\n"}, shutdownNow().Add(time.Duration(k)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, e := range entries {
		kept = append(kept, e.Name())
	}
	want := append([]string{}, others...)
	for k := 2; k < 7; k++ {
		want = append(want, "mas_3-"+shutdownNow().Add(time.Duration(k)*time.Second).Format("20060102-150405")+"-kernel.txt")
	}
	slices.Sort(kept)
	slices.Sort(want)
	if !slices.Equal(kept, want) {
		t.Fatalf("kept %q\nwant %q", kept, want)
	}
}

// The step's budget leaves Android at least its worst-case window whatever prepare, HOME (and the wait after it) and
// the sync before the shutdown command take, even when the step hangs and runStop waits for it the full grace on top
// of its budget; and the whole graceful path still fits stopBudget (TestGracefulBudget's arithmetic is unchanged: the
// fallback starts at gracefulDeadline at the latest).
func TestBeforeShutdownBudget(t *testing.T) {
	if homeWait != 2*time.Second || beforeShutdownMax != 3*time.Second || beforeShutdownGrace != time.Second {
		t.Fatalf("homeWait %v, beforeShutdownMax %v, beforeShutdownGrace %v; check the shutdown constants",
			homeWait, beforeShutdownMax, beforeShutdownGrace)
	}
	for _, c := range []struct{ elapsed, want time.Duration }{
		{0, 3 * time.Second},
		{50 * time.Millisecond, 2950 * time.Millisecond},
		{2 * time.Second, time.Second},
		{adbServerStartOnClose, -time.Second},
	} {
		if got := beforeShutdownBudget(c.elapsed); got != c.want {
			t.Errorf("beforeShutdownBudget(%v) = %v, want %v", c.elapsed, got, c.want)
		}
	}
	after := homeTimeout + homeWait + shutdownSyncTimeout
	for prepare := time.Duration(0); prepare <= adbServerStartOnClose; prepare += 100 * time.Millisecond {
		step := beforeShutdownBudget(prepare)
		if step < beforeShutdownMin {
			step = 0 // skipped
		} else {
			step += beforeShutdownGrace // hung: runStop gives up on it after budget + grace
		}
		if window := gracefulWindow(prepare + step + after); window < gracefulWindowMin {
			t.Errorf("prepare %v, step %v: Android gets %v", prepare, step, window)
		}
	}
}

// beforeShutdown: a step that overruns is left behind after budget + grace and the stop goes on; a nil step and a
// budget below the minimum do nothing; a cancel is errs.Canceled.
func TestBeforeShutdownStep(t *testing.T) {
	savedMax, savedGrace := beforeShutdownMax, beforeShutdownGrace
	t.Cleanup(func() { beforeShutdownMax, beforeShutdownGrace = savedMax, savedGrace })
	beforeShutdownMax, beforeShutdownGrace = 1200*time.Millisecond, 200*time.Millisecond

	release := make(chan struct{})
	defer close(release)
	// the step left behind hands its budget over a channel: nothing it writes is read here without a sync
	budgets := make(chan time.Duration, 1)
	c := &logx.Collector{}
	var debug []string
	log := logx.New(c.Sink(), func(level logx.Level, msg string) {
		if level == logx.Debug {
			debug = append(debug, msg)
		}
	})
	started := time.Now()
	err := beforeShutdown(context.Background(), log, 3, 0, func(budget time.Duration) { budgets <- budget; <-release })
	if d := time.Since(started); err != nil || d < 1400*time.Millisecond || d > 2500*time.Millisecond {
		t.Fatalf("hung step: %v after %v", err, d)
	}
	if got := <-budgets; got != 1200*time.Millisecond || len(c.Messages()) != 0 || len(debug) != 1 ||
		!strings.Contains(debug[0], "没做完，不等了，照常关机") {
		t.Fatalf("hung step: budget %v, warnings %q, debug %q", got, c.Messages(), debug)
	}

	if err := beforeShutdown(context.Background(), logx.Nop(), 3, 0, nil); err != nil {
		t.Fatalf("nil step: %v", err)
	}
	ran := false
	if err := beforeShutdown(context.Background(), logx.Nop(), 3, 10*time.Second, func(time.Duration) { ran = true }); err != nil || ran {
		t.Fatalf("no time left: %v, ran %v", err, ran)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	started = time.Now()
	err = beforeShutdown(ctx, logx.Nop(), 3, 0, func(time.Duration) { <-release })
	if errs.CodeOf(err) != errs.Canceled || time.Since(started) > time.Second {
		t.Fatalf("canceled: %v after %v", err, time.Since(started))
	}
}
