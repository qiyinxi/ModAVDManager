package report

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/root"
	"modavd/internal/testutil"
)

// fakeLogcat builds a logcat in threadtime format, as modavd's __logcat writes it (made-up lines; the game's own
// messages are shortened from what it logs).
type fakeLogcat struct {
	lines []string
	day   string // of the lines added next ("11-29" when empty)
}

func (l *fakeLogcat) add(clock string, pid, tid int, level, tag, msg string) {
	day := l.day
	if day == "" {
		day = "11-29"
	}
	l.lines = append(l.lines, fmt.Sprintf("%s %s %5d %5d %s %-8s: %s", day, clock, pid, tid, level, tag, msg))
}

func (l *fakeLogcat) procStart(clock string, pid int, pkg, process string) {
	l.add(clock, 777, 834, "I", "am_proc_start", fmt.Sprintf("[0,%d,10193,%s,next-top-activity,{%s/com.u8.sdk.U8UnityContext}]", pid, process, pkg))
}

func (l *fakeLogcat) initFailed(clock string, pid int, frames ...string) {
	l.add(clock, pid, pid+50, "E", "Unity", "[ResourceManager] Init failed with error : ")
	l.add(clock, pid, pid+50, "E", "Unity", "System.NullReferenceException: Object reference not set to an instance of an object.")
	for _, f := range frames {
		l.add(clock, pid, pid+50, "E", "Unity", "  at "+f+" () [0x00000] in <00000000000000000000000000000000>:0 ")
	}
}

func (l *fakeLogcat) download(startClock, stopClock, pkg string, ms int) {
	l.add(startClock, 777, 1336, "I", "am_foreground_service_start", "[0,"+pkg+"/com.hypergryph.download.HGDownloadService,1,PROC_STATE_TOP,35,35,0,0,0,1,UNKNOWN,1]")
	if stopClock != "" {
		l.add(stopClock, 777, 4389, "I", "am_foreground_service_stop", fmt.Sprintf("[0,%s/com.hypergryph.download.HGDownloadService,1,PROC_STATE_TOP,35,35,0,0,%d,1,STOP_FOREGROUND,1]", pkg, ms))
	}
}

func (l *fakeLogcat) login(clock string, pid int) {
	l.add(clock, pid, pid, "D", "HypergryphSDK", "login with custom data")
}

// The bilibili server's SDK login (the official server prints "login with custom data" instead).
func (l *fakeLogcat) u8Login(clock string, pid int) {
	l.add(clock, pid, pid, "D", "U8SDK", "u8sdk begin to call login...")
}

// arkFakeUID is made up; the summary must never have it.
const arkFakeUID = "9999000011112222"

// The game's own login, as several tags write it at once (the first one's time is taken).
func (l *fakeLogcat) gameLogin(clock string, pid int) {
	for _, tag := range []string{"HypergryphSDK", "HG_GameBI", "HG_ExtConfig"} {
		l.add(clock, pid, pid+90, "D", tag, `setData extension with #code = 2, #param = {"action":"login","uid":"`+arkFakeUID+`","platform":1,"channel":"1"}`)
	}
}

func (l *fakeLogcat) home(clock string, pid int) {
	l.add(clock, pid, pid+90, "I", "Unity", "Torappu.UI.Home.HomeMainState:OnEnter()")
}

func (l *fakeLogcat) splash(clock string, pid int) {
	l.add(clock, pid, pid+90, "I", "Unity", "Torappu.SplashController:Start()")
}

func (l *fakeLogcat) loadAssets(clock string, pid int) {
	l.add(clock, pid, pid+90, "W", "Unity", "Torappu.GlobalInitializerAndUpdater:_LoadInitialAssetsImpl(Boolean)")
}

func (l *fakeLogcat) updateResult(clock string, pid int) {
	l.add(clock, pid, pid+90, "I", "Unity", `HGGameUpdateSDK.GetLatestGame():Action.execute():result: {"code":0,"version":"80.0.0","action":0}`)
}

func (l *fakeLogcat) forceStop(clock, pkg string, from int) {
	l.add(clock, 777, 882, "I", "ActivityManager", fmt.Sprintf("Force stopping %s appid=10194 user=0: from pid %d", pkg, from))
}

func (l *fakeLogcat) filler(clock string, n int) {
	for i := 0; i < n; i++ {
		l.add(clock, 713, 4330, "I", "resolv", fmt.Sprintf("res_nsend: used send_dg %d terrno: 0", i))
	}
}

func (l *fakeLogcat) watch(clock, msg string) { l.add(clock, 2500, 2500, "I", arkWatchTag, msg) }

func (l *fakeLogcat) text() string { return strings.Join(l.lines, "\n") + "\n" }

const (
	arkPkg      = "com.hypergryph.arknights"
	arkBiliPkg  = "com.hypergryph.arknights.bilibili"
	arkReload   = "Torappu.GlobalInitializerAndUpdater+<DoReloadAllMainAssets>d__15.MoveNext"
	arkChecked  = "Torappu.UI.Login.LoginController+<OnCheckPassed>d__42.MoveNext"
	arkAwake    = "Torappu.GlobalInitializerAndUpdater._DoInitInAwake"
	arkSoc      = "Torappu.DeviceInfo.GetAndroidSOCOrModelName"
	arkInitDeep = "Torappu.Resource.AB.ABResourceManager._DoInitIfNot"
)

// arkMas0 has one process of each kind and four resource watch blocks.
func arkMas0() string {
	var l fakeLogcat
	l.filler("15:59:59.000", 2)
	l.watch("15:59:59.500", "watching 12 files") // outside a block: not listed

	// B: reload after START, force-stopped by the tool that runs the game
	l.procStart("16:00:00.000", 3001, arkPkg, arkPkg)
	l.procStart("16:00:01.000", 3002, arkPkg, arkPkg+":GP7Service") // not a main process
	l.download("16:00:02.000", "16:00:02.323", arkPkg, 323)
	l.watch("16:00:04.000", "Init failed 现场 begin（第 1 块）")
	l.watch("16:00:04.001", "Init failed 现场 end（第 1 块）")
	l.initFailed("16:00:05.000", 3001, "Torappu.Resource.AB.ABResourceManager._InitBundleManager", arkInitDeep, arkReload)
	l.watch("16:00:05.100", "Init failed 现场 begin pid=3001")
	l.filler("16:00:05.101", 1) // another tag in between: not part of the block
	l.watch("16:00:05.102", "/data/user/0/"+arkPkg+"/files/AB/Android/hot_update_list.json size=12345 mtime=1764432000")
	l.watch("16:00:05.103", "Init failed 现场 end")
	l.add("16:00:06.000", 999, 999, "E", "Unity", "[ResourceManager] Init failed with error : ") // another app
	l.add("16:00:08.000", 777, 882, "I", "ActivityManager", "Force stopping "+arkPkg+" appid=10193 user=0: from pid 4384")

	// B2: reload after the update check; its download is still running when the next start comes
	l.procStart("16:01:00.000", 3101, arkPkg, arkPkg)
	l.initFailed("16:01:20.000", 3101, arkInitDeep, arkChecked)
	l.download("16:01:25.000", "", arkPkg, 0)

	// A: in Awake, with a resource watch block of more lines than are listed
	l.procStart("16:02:00.000", 3201, arkPkg, arkPkg)
	l.initFailed("16:02:03.000", 3201, arkInitDeep, arkAwake)
	l.watch("16:02:03.100", "Init failed 现场 begin pid=3201")
	for i := 0; i < 44; i++ {
		l.watch("16:02:03.101", fmt.Sprintf("file %02d", i))
	}
	l.watch("16:02:03.200", "Init failed 现场 end")

	// A-重试, then the kind beyond the 80 lines searched
	l.procStart("16:03:00.000", 3301, arkPkg, arkPkg)
	l.initFailed("16:03:03.000", 3301, arkSoc)
	l.procStart("16:04:00.000", 3401, arkPkg, arkPkg)
	l.initFailed("16:04:03.000", 3401)
	l.filler("16:04:03.001", 85)
	l.add("16:04:03.002", 3401, 3451, "E", "Unity", "  at "+arkReload+" ()")

	// a long download with a login: long download wins
	l.procStart("16:05:00.000", 3501, arkPkg, arkPkg)
	l.download("16:05:10.000", "16:07:46.299", arkPkg, 156299)
	l.login("16:08:00.000", 3501)

	// normal: a short download, a login (the one of another pid before it does not count)
	l.procStart("16:10:00.000", 3601, arkPkg, arkPkg)
	l.download("16:10:10.000", "16:10:10.367", arkPkg, 367)
	l.login("16:10:20.000", 4242)
	l.login("16:10:30.000", 3601)

	// no login, nothing else
	l.procStart("16:11:00.000", 3701, arkPkg, arkPkg)
	l.filler("16:11:01.000", 3)

	// a download still running when the log ends, and a resource watch block without its end
	l.procStart("16:12:00.000", 3801, arkPkg, arkPkg)
	l.download("16:12:10.000", "", arkPkg, 0)
	l.watch("16:12:20.000", "Init failed 现场 begin pid=3801")
	l.watch("16:12:20.001", "last line before the log stops")
	return l.text()
}

// arkMas1 has the bilibili server's game and the official one at once, each with its own events.
func arkMas1() string {
	var l fakeLogcat
	l.procStart("08:00:00.000", 5001, arkBiliPkg, arkBiliPkg)
	l.procStart("08:00:01.000", 5101, arkPkg, arkPkg)
	l.download("08:00:05.000", "08:00:05.500", arkBiliPkg, 500)
	l.login("08:00:10.000", 5001)
	l.add("08:00:20.000", 777, 882, "I", "ActivityManager", "Force stopping "+arkBiliPkg+" appid=10194 user=0: from pid 6000")
	return strings.ReplaceAll(l.text(), "\n", "\r\n") // CRLF too
}

func writeArk(t *testing.T, dir, name, text string) stagedLogcat {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return stagedLogcat{instance: strings.SplitN(strings.TrimPrefix(name, "logcat-"), "-", 2)[0], stamp: logStamp.ReplaceAllString(name, "$1"), path: p}
}

func TestArknightsLaunches(t *testing.T) {
	dir := testutil.TempDir(t)
	c := &collector{ctx: context.Background(), stage: dir}
	// given newest first: they are read oldest first
	c.stagedLogcats = []stagedLogcat{
		writeArk(t, dir, "logcat-mas_1-20261129-080000.txt", arkMas1()),
		writeArk(t, dir, "logcat-mas_0-20261129-170000.txt", "11-29 17:00:00.000   777   834 I am_proc_start: [0,9001,10193,"+arkPkg+",next-top-activity,{x}]\n"),
		writeArk(t, dir, "logcat-mas_0-20261129-155959.txt", arkMas0()),
		writeArk(t, dir, "logcat-mas_2-20261129-080000.txt", "11-29 08:00:00.000   777   834 I am_proc_start: [0,7001,10100,com.example.other,next-top-activity,{x}]\n"),
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	want := []string{
		"",
		"== " + sectionArknights + " ==",
		"每个游戏主进程一行（时间是 logcat 原文的客体时间，没有换算；重载失败的下次启动会整包重下，见 ModAVD/ModAVD#89）：",
		"  mas_0 11-29 16:00:00.000 pid 3001：重载失败；Init failed 16:00:05.000 B（点开始后的重载）；下载 16:00:02.000 0.3 秒；强停请求 16:00:08.000（pid 4384 发起）",
		"  mas_0 11-29 16:01:00.000 pid 3101：重载失败；Init failed 16:01:20.000 B2（检查更新后的重载）；下载 16:01:25.000 到进程结束没停",
		"  mas_0 11-29 16:02:00.000 pid 3201：启动时初始化失败；Init failed 16:02:03.000 A（Awake）",
		"  mas_0 11-29 16:03:00.000 pid 3301：启动时初始化失败；Init failed 16:03:03.000 A-重试",
		"  mas_0 11-29 16:04:00.000 pid 3401：启动时初始化失败；Init failed 16:04:03.000 类型不明",
		"  mas_0 11-29 16:05:00.000 pid 3501：长下载；下载 16:05:10.000 156.3 秒；进度：SDK 登录 16:08:00.000；登录 16:08:00.000",
		"  mas_0 11-29 16:10:00.000 pid 3601：正常；下载 16:10:10.000 0.4 秒；进度：SDK 登录 16:10:30.000；登录 16:10:30.000",
		"  mas_0 11-29 16:11:00.000 pid 3701：没到登录",
		"  mas_0 11-29 16:12:00.000 pid 3801：长下载；下载 16:12:10.000 到日志结束没停",
		"  mas_0 11-29 17:00:00.000 pid 9001：没到登录",
		"  mas_0 合计：正常 1、重载失败 2、启动时初始化失败 3、长下载 2、没到登录 2",
		"  mas_0 被请求强停 1 个，其中请求时已到游戏登录的 0 个",
		"  mas_1 11-29 08:00:00.000 pid 5001（bilibili 服）：正常；下载 08:00:05.000 0.5 秒；进度：SDK 登录 08:00:10.000；强停请求 08:00:20.000（pid 6000 发起，此时已到SDK 登录）；登录 08:00:10.000",
		"  mas_1 11-29 08:00:01.000 pid 5101：没到登录",
		"  mas_1 合计：正常 1、重载失败 0、启动时初始化失败 0、长下载 0、没到登录 1",
		"  mas_1 被请求强停 1 个，其中请求时已到游戏登录的 0 个",
		"客体资源守护（modavd-reswatch）记下的 Init failed 现场（每个实例最近 3 块，每块最多 40 行，原样）：",
		"  mas_0：logcat-mas_0-20261129-155959.txt 第 15 行起",
		"    11-29 16:00:05.100  2500  2500 I modavd-reswatch: Init failed 现场 begin pid=3001",
		"    11-29 16:00:05.102  2500  2500 I modavd-reswatch: /data/user/0/com.hypergryph.arknights/files/AB/Android/hot_update_list.json size=12345 mtime=1764432000",
		"    11-29 16:00:05.103  2500  2500 I modavd-reswatch: Init failed 现场 end",
		"  mas_0：logcat-mas_0-20261129-155959.txt 第 32 行起",
	}
	gotLines := c.lines
	if len(gotLines) < len(want) {
		t.Fatalf("%d lines, want at least %d", len(gotLines), len(want))
	}
	for i, w := range want {
		if gotLines[i] != w {
			t.Errorf("line %d:\n  got  %q\n  want %q", i, gotLines[i], w)
		}
	}
	rest := gotLines[len(want):]
	// the 46-line block: 40 listed, a note for the 6 others
	if len(rest) < 41 || !strings.HasSuffix(rest[39], "file 38") || rest[40] != `    ……这块后面还有 6 行没列，见 logs\logcat-mas_0-20261129-155959.txt` {
		t.Errorf("long block:\n%s", strings.Join(rest, "\n"))
	}
	tail := rest[41:]
	wantTail := []string{
		"  mas_0：logcat-mas_0-20261129-155959.txt 第 " + fmt.Sprint(len(strings.Split(arkMas0(), "\n"))-2) + " 行起",
		"    11-29 16:12:20.000  2500  2500 I modavd-reswatch: Init failed 现场 begin pid=3801",
		"    11-29 16:12:20.001  2500  2500 I modavd-reswatch: last line before the log stops",
		"    ……没有 end 行（日志在这里结束，或下一块开始了）",
	}
	if strings.Join(tail, "\n") != strings.Join(wantTail, "\n") {
		t.Errorf("tail:\n%s\nwant\n%s", strings.Join(tail, "\n"), strings.Join(wantTail, "\n"))
	}
	// the oldest block (of four) is not listed, nor the line outside a block
	if strings.Contains(got, "第 1 块") || strings.Contains(got, "watching 12 files") || strings.Contains(got, "res_nsend") {
		t.Errorf("listed what is not the newest blocks:\n%s", got)
	}
	if strings.Contains(got, "mas_2") {
		t.Errorf("an instance without the game has lines:\n%s", got)
	}
}

func TestArknightsLaunchesNone(t *testing.T) {
	dir := testutil.TempDir(t)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{writeArk(t, dir, "logcat-mas_0-20261129-080000.txt", "not a logcat line\n")}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.lines, "\n"); got != "\n== "+sectionArknights+" ==\nlogcat 里没有明日方舟的启动记录" {
		t.Errorf("got %q", got)
	}
	// no logcat at all (none there, or the emulator logs' section failed before copying one): not "none in them"
	c = &collector{ctx: context.Background(), stage: dir}
	if err := c.arknightsLaunches(); err != nil || strings.Join(c.lines, "\n") != "\n== "+sectionArknights+" ==\n没有拷进问题包的 logcat，没法归类" {
		t.Errorf("no logcats: %v %q", err, c.lines)
	}
}

// The capture restarted within one boot: the later file replays the guest's ring buffer, so a process and a resource
// watch block are in both. Each is listed and counted once, the copy with more of it.
func TestArknightsLaunchesReplayedBuffer(t *testing.T) {
	dir := testutil.TempDir(t)
	var a fakeLogcat
	// in both, the earlier copy with less: the capture restarted during the download
	a.procStart("14:37:00.000", 3001, arkPkg, arkPkg)
	a.download("14:37:05.000", "", arkPkg, 0)
	// in both, the later copy with less: the main buffer had rolled over (the login is gone, the start is not)
	a.procStart("14:30:00.000", 2901, arkBiliPkg, arkBiliPkg)
	a.login("14:30:30.000", 2901)
	a.watch("14:37:06.000", arkPkg+" Init failed scene begin gamepid=3001 trigger: x")
	a.watch("14:37:06.001", arkPkg+" Init failed scene end (took 10 ms)")
	var b fakeLogcat
	b.procStart("14:37:00.000", 3001, arkPkg, arkPkg)
	b.download("14:37:05.000", "14:41:55.000", arkPkg, 290000)
	b.procStart("14:30:00.000", 2901, arkBiliPkg, arkBiliPkg)
	b.watch("14:37:06.000", arkPkg+" Init failed scene begin gamepid=3001 trigger: x")
	b.watch("14:37:06.001", arkPkg+" Init failed scene end (took 10 ms)")
	b.login("14:42:00.000", 3001)
	// only in the later one
	b.procStart("14:50:00.000", 3101, arkPkg, arkPkg)
	b.initFailed("14:50:05.000", 3101, arkReload)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{
		writeArk(t, dir, "logcat-mas_3-20261129-143721.txt", b.text()),
		writeArk(t, dir, "logcat-mas_3-20261129-143712.txt", a.text()),
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	for _, w := range []string{
		"\n  mas_3 11-29 14:37:00.000 pid 3001：长下载；下载 14:37:05.000 290.0 秒；进度：SDK 登录 14:42:00.000；登录 14:42:00.000\n",
		"\n  mas_3 11-29 14:30:00.000 pid 2901（bilibili 服）：正常；进度：SDK 登录 14:30:30.000；登录 14:30:30.000\n",
		"\n  mas_3 11-29 14:50:00.000 pid 3101：重载失败；Init failed 14:50:05.000 B（点开始后的重载）\n",
		"\n  mas_3 合计：正常 1、重载失败 1、启动时初始化失败 0、长下载 1、没到登录 0\n",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q", w)
		}
	}
	if n := strings.Count(got, "pid 3001："); n != 1 {
		t.Errorf("pid 3001 listed %d times", n)
	}
	if n := strings.Count(got, "Init failed scene begin"); n != 1 {
		t.Errorf("the block listed %d times", n)
	}
}

// The resource watch's blocks as part A writes them: the end is the Init failed's, not a lone "end" in the body (here
// the tail of the kernel log).
func TestArknightsWatchBlockEnd(t *testing.T) {
	dir := testutil.TempDir(t)
	var l fakeLogcat
	l.watch("10:00:00.000", arkPkg+" Init failed scene begin gamepid=3001 trigger: E Unity : [ResourceManager] Init failed with error : ")
	l.watch("10:00:00.010", arkPkg+" scene media files/AB/Android/hot_update_list.json size=12345 mtime=1764432000 md5=0123456789abcdef0123456789abcdef, last pass: same")
	l.watch("10:00:00.020", arkPkg+" scene kernel: <6>[  100.000000] binder: 3001:3051 transaction failed, still active at end of process")
	l.watch("10:00:00.030", arkPkg+" scene kernel: <6>[  100.100000] lowmemorykiller: none")
	l.watch("10:00:00.040", arkPkg+" Init failed scene end (took 40 ms)")
	l.watch("10:00:00.050", arkPkg+": baseline files/AB/Android/end.idx size=1 mtime=1 md5=0") // after the block
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{writeArk(t, dir, "logcat-mas_0-20261129-100000.txt", l.text())}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	if !strings.Contains(got, "lowmemorykiller: none\n    11-29 10:00:00.040  2500  2500 I modavd-reswatch: "+arkPkg+" Init failed scene end (took 40 ms)") ||
		strings.Contains(got, "没有 end 行") || strings.Contains(got, "end.idx") {
		t.Errorf("block:\n%s", got)
	}
}

// A cut copy: the note goes on the process still running at its end, not on one that had gone quiet long before.
func TestArknightsCutOnlyRunning(t *testing.T) {
	dir := testutil.TempDir(t)
	var l fakeLogcat
	l.procStart("09:00:00.000", 3001, arkBiliPkg, arkBiliPkg)
	l.login("09:00:30.000", 3001) // its last line
	l.procStart("11:00:00.000", 3101, arkPkg, arkPkg)
	l.add("11:58:30.000", 3101, 3101, "I", "Unity", "still running")
	l.filler("12:00:00.000", 3)
	lf := writeArk(t, dir, "logcat-mas_0-20261129-090000.txt", l.text())
	lf.truncated = true
	c := &collector{ctx: context.Background(), stage: dir, stagedLogcats: []stagedLogcat{lf}}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	if !strings.Contains(got, "\n  mas_0 11-29 09:00:00.000 pid 3001（bilibili 服）：正常；进度：SDK 登录 09:00:30.000；登录 09:00:30.000\n") ||
		!strings.Contains(got, "\n  mas_0 11-29 11:00:00.000 pid 3101：没到登录（这份 logcat 拷进问题包时截断在这个进程里，后面的记录没有）\n") {
		t.Errorf("got:\n%s", got)
	}
}

// A cancel is seen inside a long file, not only between files.
func TestArknightsScanCancel(t *testing.T) {
	dir := testutil.TempDir(t)
	var l fakeLogcat
	l.filler("10:00:00.000", arkCtxLines+10)
	lf := writeArk(t, dir, "logcat-mas_0-20261129-100000.txt", l.text())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var s arkScan
	if err := arkScanFile(ctx, &s, "mas_0", lf); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	c := &collector{ctx: ctx, stage: dir, stagedLogcats: []stagedLogcat{lf}}
	if err := c.arknightsLaunches(); !errors.Is(err, context.Canceled) {
		t.Errorf("section err %v", err)
	}
}

// Many starts: the newest arkShownProcs listed, all counted.
func TestArknightsLaunchesMany(t *testing.T) {
	dir := testutil.TempDir(t)
	var l fakeLogcat
	for i := 0; i < arkShownProcs+2; i++ {
		l.procStart(fmt.Sprintf("10:%02d:00.000", i), 3000+i, arkPkg, arkPkg)
	}
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{writeArk(t, dir, "logcat-mas_0-20261129-100000.txt", l.text())}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	if !strings.Contains(got, "\n  mas_0：更早的 2 个进程不逐个列，只算进合计\n  mas_0 11-29 10:02:00.000 pid 3002：") ||
		strings.Contains(got, "pid 3001：") || !strings.Contains(got, "没到登录 32") {
		t.Errorf("got:\n%s", got)
	}
}

// A running instance's logcat goes on while it is copied, so the copy ends inside the game's process (here in a
// download, its stop written after the copy started, and the half line the copy ended in): classified from the copy,
// and said to be cut.
func TestArknightsLaunchesTruncatedCopy(t *testing.T) {
	r := testutil.TempDir(t)
	dir := filepath.Join(r, root.LogsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var l fakeLogcat
	l.procStart("09:00:00.000", 3001, arkPkg, arkPkg)
	l.download("09:00:10.000", "", arkPkg, 0)
	head := l.text() + "11-29 09:00:11.000   713  4330 I resolv  : res_nse" // the line being written
	l.lines = nil
	l.filler("09:00:11.000", 50)
	l.add("09:05:00.000", 777, 4389, "I", "am_foreground_service_stop", "[0,"+arkPkg+"/com.hypergryph.download.HGDownloadService,1,PROC_STATE_TOP,35,35,0,0,290000,1,STOP_FOREGROUND,1]")
	l.login("09:06:00.000", 3001)
	later := "nd: used send_dg 0 terrno: 0\n" + l.text()
	src := filepath.Join(dir, "logcat-mas_0-20261129-090000.txt")
	if err := os.WriteFile(src, []byte(head), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &collector{ctx: context.Background(), root: r, stage: testutil.TempDir(t), instances: []string{"mas_0"}}
	c.opt.beforeBoundedRead = func() {
		f, err := os.OpenFile(src, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		if _, err := f.WriteString(later); err != nil {
			t.Error(err)
		}
	}
	if err := c.emulatorLogs(); err != nil {
		t.Fatal(err)
	}
	if len(c.stagedLogcats) != 1 || !c.stagedLogcats[0].truncated {
		t.Fatalf("staged %+v", c.stagedLogcats)
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	want := "  mas_0 11-29 09:00:00.000 pid 3001：长下载；下载 09:00:10.000 到日志结束没停（这份 logcat 拷进问题包时截断在这个进程里，后面的记录没有）"
	if !strings.Contains(got, want+"\n") {
		t.Errorf("want %q in\n%s", want, got)
	}
}

// The kernel logs saved before shutdown: the newest kernelLogsKeep per instance, each cut to kernelLogMaxBytes, a
// line for every instance, and no instance of their own among the emulator logs.
func TestCollectKernelLogs(t *testing.T) {
	r := testutil.TempDir(t)
	dir := filepath.Join(r, root.LogsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	saved := kernelLogMaxBytes
	t.Cleanup(func() { kernelLogMaxBytes = saved })
	kernelLogMaxBytes = 64
	big := "# 实例 0 关机前的客体内核日志\n\n" + strings.Repeat("[    1.000000] line\n", 10)
	files := map[string]string{
		"mas_0-20261129-100000-kernel.txt":      "oldest",
		"mas_0-20261129-110000-kernel.txt":      "b",
		"mas_0-20261129-120000-kernel.txt":      "c",
		"mas_0-20261129-130000-kernel.txt":      big,
		"mas_3-20261129-100000-kernel.txt":      "gone instance",
		"mas_0-20261129-100000.log":             "emulator log",
		"logcat-mas_0-20261129-100000.txt":      "logcat",
		"mas_0-20261129-100000-clocksource.txt": "clock",
	}
	for n, text := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := &collector{ctx: context.Background(), root: r, stage: testutil.TempDir(t), instances: []string{"mas_0", "mas_1"}}
	if err := c.emulatorLogs(); err != nil {
		t.Fatal(err)
	}
	out := strings.Join(c.lines, "\n")
	for _, w := range []string{
		"mas_0：模拟器日志 1 份，logcat 1 份（各取最新 8 份）",
		"mas_1：模拟器日志 0 份，logcat 0 份（各取最新 8 份）",
		"mas_0：关机前的内核日志 3 份（取最新 3 份）",
		"mas_1：关机前的内核日志没有",
		"mas_3：关机前的内核日志 1 份（取最新 3 份）",
		"时钟源不是 tsc 时存的客体内核日志（*-clocksource.txt）：取了 1 份",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in:\n%s", w, out)
		}
	}
	if strings.Contains(out, "kernel：") || strings.Contains(out, "mas_3：模拟器日志") {
		t.Errorf("a kernel log taken for an instance's emulator log:\n%s", out)
	}
	for n, text := range files {
		if !strings.HasSuffix(n, "-kernel.txt") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(c.stage, root.LogsDir, n))
		switch {
		case n == "mas_0-20261129-100000-kernel.txt":
			if err == nil {
				t.Errorf("%s copied, it is the fourth newest", n)
			}
		case err != nil:
			t.Errorf("%s: %v", n, err)
		case text == big && string(b) != big[:64]:
			t.Errorf("%s: %d bytes copied, want the first 64", n, len(b))
		case text != big && string(b) != text:
			t.Errorf("%s: %q", n, b)
		}
	}
	if len(c.stagedLogcats) != 1 || c.stagedLogcats[0].instance != "mas_0" {
		t.Errorf("staged logcats %+v", c.stagedLogcats)
	}
}

// ModAVD/ModAVD#518: the bilibili server has no "login with custom data"; its SDK login is the U8SDK line, and both
// servers get the game's own login and the main screen. The summary says how far each start got.
func TestArknightsProgress(t *testing.T) {
	dir := testutil.TempDir(t)
	var l fakeLogcat
	// official: all the way to the main screen
	l.procStart("10:00:00.000", 3001, arkPkg, arkPkg)
	l.splash("10:00:01.000", 3001)
	l.loadAssets("10:00:03.000", 3001)
	l.updateResult("10:00:05.000", 3001)
	l.login("10:00:10.000", 3001)
	l.gameLogin("10:00:11.000", 3001)
	l.home("10:00:20.000", 3001)
	// bilibili: the game's login, then killed
	l.procStart("10:10:00.000", 5001, arkBiliPkg, arkBiliPkg)
	l.splash("10:10:01.000", 5001)
	l.loadAssets("10:10:03.000", 5001)
	l.updateResult("10:10:05.000", 5001)
	l.u8Login("10:10:10.000", 5001)
	l.gameLogin("10:10:11.000", 5001)
	l.forceStop("10:10:30.000", arkBiliPkg, 6000)
	// bilibili: the update check came back, then killed (another pid's U8 login does not count)
	l.procStart("10:20:00.000", 5101, arkBiliPkg, arkBiliPkg)
	l.splash("10:20:01.000", 5101)
	l.loadAssets("10:20:03.000", 5101)
	l.u8Login("10:20:04.000", 4000)
	l.updateResult("10:20:05.000", 5101)
	l.forceStop("10:20:30.000", arkBiliPkg, 6001)
	// bilibili: on the main screen (the first time of each is kept; another pid's game login does not count)
	l.procStart("10:30:00.000", 5201, arkBiliPkg, arkBiliPkg)
	l.gameLogin("10:30:05.000", 4242)
	l.u8Login("10:30:10.000", 5201)
	l.gameLogin("10:30:11.000", 5201)
	l.home("10:30:20.000", 5201)
	l.home("10:30:40.000", 5201)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{writeArk(t, dir, "logcat-mas_5-20261129-100000.txt", l.text())}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	want := []string{
		"  mas_5 11-29 10:00:00.000 pid 3001：正常；进度：主页 10:00:20.000；登录 10:00:10.000；游戏登录 10:00:11.000；主页 10:00:20.000",
		"  mas_5 11-29 10:10:00.000 pid 5001（bilibili 服）：正常；进度：游戏登录 10:10:11.000；强停请求 10:10:30.000（pid 6000 发起，此时已到游戏登录）；登录 10:10:10.000；游戏登录 10:10:11.000",
		"  mas_5 11-29 10:20:00.000 pid 5101（bilibili 服）：没到登录；进度：检查更新返回 10:20:05.000；强停请求 10:20:30.000（pid 6001 发起，此时已到检查更新返回）",
		"  mas_5 11-29 10:30:00.000 pid 5201（bilibili 服）：正常；进度：主页 10:30:20.000；登录 10:30:10.000；游戏登录 10:30:11.000；主页 10:30:20.000",
		"  mas_5 合计：正常 3、重载失败 0、启动时初始化失败 0、长下载 0、没到登录 1",
		"  mas_5 被请求强停 2 个，其中请求时已到游戏登录的 1 个",
	}
	for _, w := range want {
		if !strings.Contains(got, "\n"+w+"\n") && !strings.HasSuffix(got, "\n"+w) {
			t.Errorf("no %q", w)
		}
	}
	// the account is in the game's login line and must not get into the summary
	if strings.Contains(got, arkFakeUID) || strings.Contains(got, "uid") {
		t.Errorf("the account in the summary:\n%s", got)
	}
}

// A start with no step of the progress and no forced-stop sender has no progress clause; a start with no forced stop
// has no forced-stop sentence in its total.
func TestArknightsProgressNone(t *testing.T) {
	dir := testutil.TempDir(t)
	var l fakeLogcat
	l.procStart("10:00:00.000", 3001, arkBiliPkg, arkBiliPkg)
	l.add("10:00:30.000", 777, 882, "I", "ActivityManager", "Force stopping "+arkBiliPkg+" appid=10194 user=0")
	l.procStart("10:10:00.000", 3101, arkBiliPkg, arkBiliPkg)
	l.splash("10:10:01.000", 3101)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{writeArk(t, dir, "logcat-mas_6-20261129-100000.txt", l.text())}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	for _, w := range []string{
		"\n  mas_6 11-29 10:00:00.000 pid 3001（bilibili 服）：没到登录；强停请求 10:00:30.000\n",
		"\n  mas_6 11-29 10:10:00.000 pid 3101（bilibili 服）：没到登录；进度：Splash 10:10:01.000\n",
		"\n  mas_6 被请求强停 1 个，其中请求时已到游戏登录的 0 个",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
	c = &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{writeArk(t, dir, "logcat-mas_6-20261129-100000.txt", "11-29 10:00:00.000   777   834 I am_proc_start: [0,9001,10193,"+arkPkg+",next-top-activity,{x}]\n")}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.lines, "\n"); strings.Contains(got, "强停") {
		t.Errorf("a forced-stop sentence with none forced:\n%s", got)
	}
}

// The progress markers pass the cheap pre-filter, and a replayed process keeps the copy with more of them.
func TestArknightsProgressReplayed(t *testing.T) {
	for _, line := range []string{
		"12-11 17:37:57.070 30789 30789 D U8SDK   : u8sdk begin to call login...",
		`12-11 17:02:04.571  4245  4391 D HG_GameBI: setData extension with #code = 2, #param = {"action":"login","uid":"x"}`,
		"12-11 17:02:16.265  4245  4391 I Unity   : Torappu.UI.Home.HomeMainState:OnEnter()",
		"12-11 17:01:12.232  4245  4391 I Unity   : Torappu.SplashController:Start()",
		"12-11 17:01:20.111  4245  4391 W Unity   : Torappu.GlobalInitializerAndUpdater:_LoadInitialAssetsImpl(Boolean)",
		`12-11 17:01:21.928  4245  4391 I Unity   : HGGameUpdateSDK.GetLatestGame():Action.execute():result: {"code":0}`,
	} {
		if !arkInteresting(line) {
			t.Errorf("not interesting: %s", line)
		}
	}
	dir := testutil.TempDir(t)
	var a fakeLogcat // the earlier copy: 2901 with more, 2902 with less
	a.procStart("14:30:00.000", 2901, arkBiliPkg, arkBiliPkg)
	a.u8Login("14:30:30.000", 2901)
	a.gameLogin("14:30:31.000", 2901)
	a.home("14:30:40.000", 2901)
	a.procStart("14:40:00.000", 2902, arkBiliPkg, arkBiliPkg)
	a.splash("14:40:01.000", 2902)
	var b fakeLogcat // the later: the buffer rolled over for 2901, 2902 went on
	b.procStart("14:30:00.000", 2901, arkBiliPkg, arkBiliPkg)
	b.splash("14:30:01.000", 2901)
	b.procStart("14:40:00.000", 2902, arkBiliPkg, arkBiliPkg)
	b.splash("14:40:01.000", 2902)
	b.u8Login("14:40:30.000", 2902)
	b.gameLogin("14:40:31.000", 2902)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{
		writeArk(t, dir, "logcat-mas_7-20261129-143800.txt", b.text()),
		writeArk(t, dir, "logcat-mas_7-20261129-143000.txt", a.text()),
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	for _, w := range []string{
		"\n  mas_7 11-29 14:30:00.000 pid 2901（bilibili 服）：正常；进度：主页 14:30:40.000；登录 14:30:30.000；游戏登录 14:30:31.000；主页 14:30:40.000\n",
		"\n  mas_7 11-29 14:40:00.000 pid 2902（bilibili 服）：正常；进度：游戏登录 14:40:31.000；登录 14:40:30.000；游戏登录 14:40:31.000\n",
		"\n  mas_7 合计：正常 2、",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
}

// The capture restarted within one boot and the process is in both files, each with a part of it: the first has the
// early steps, the second (its main buffer rolled over there) the later steps and the forced stop. Merged, it is one
// start with all of it.
func TestArknightsProgressSplitAcrossFiles(t *testing.T) {
	dir := testutil.TempDir(t)
	var a, b fakeLogcat
	a.procStart("12:00:00.000", 7001, arkBiliPkg, arkBiliPkg)
	a.splash("12:00:01.000", 7001)
	a.loadAssets("12:00:03.000", 7001)
	a.updateResult("12:00:05.000", 7001)
	a.u8Login("12:00:10.000", 7001)
	b.procStart("12:00:00.000", 7001, arkBiliPkg, arkBiliPkg)
	b.u8Login("12:00:10.000", 7001) // in both
	b.gameLogin("12:00:11.000", 7001)
	b.home("12:00:20.000", 7001)
	b.forceStop("12:00:30.000", arkBiliPkg, 6000)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{
		writeArk(t, dir, "logcat-mas_8-20261129-120100.txt", b.text()),
		writeArk(t, dir, "logcat-mas_8-20261129-115900.txt", a.text()),
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	for _, w := range []string{
		"\n  mas_8 11-29 12:00:00.000 pid 7001（bilibili 服）：正常；进度：主页 12:00:20.000；强停请求 12:00:30.000（pid 6000 发起，此时已到主页）；登录 12:00:10.000；游戏登录 12:00:11.000；主页 12:00:20.000\n",
		"\n  mas_8 合计：正常 1、重载失败 0、启动时初始化失败 0、长下载 0、没到登录 0\n  mas_8 被请求强停 1 个，其中请求时已到游戏登录的 1 个",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
	if n := strings.Count(got, "pid 7001"); n != 1 {
		t.Errorf("pid 7001 listed %d times", n)
	}
}

// Android writes the Force stopping line before it deals with the process, so a step can come after the line: the
// request is said to have found only what was there before it.
func TestArknightsStopRequestSnapshot(t *testing.T) {
	dir := testutil.TempDir(t)
	var l fakeLogcat
	l.procStart("12:10:00.000", 7101, arkBiliPkg, arkBiliPkg)
	l.splash("12:10:01.000", 7101)
	l.u8Login("12:10:10.000", 7101)
	l.forceStop("12:10:30.000", arkBiliPkg, 6000)
	l.gameLogin("12:10:30.020", 7101) // after the line
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{writeArk(t, dir, "logcat-mas_9-20261129-121000.txt", l.text())}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	for _, w := range []string{
		"\n  mas_9 11-29 12:10:00.000 pid 7101（bilibili 服）：正常；进度：游戏登录 12:10:30.020；强停请求 12:10:30.000（pid 6000 发起，此时已到SDK 登录）；登录 12:10:10.000；游戏登录 12:10:30.020\n",
		"\n  mas_9 被请求强停 1 个，其中请求时已到游戏登录的 0 个",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
	if strings.Contains(got, "此时已到游戏登录") {
		t.Errorf("a step after the request counted as before it:\n%s", got)
	}
}

// The copy that has the stop request has none of the steps before it (they are in the other copy): the request is
// still said to have found them, but not the step that came after the line.
func TestArknightsStopRequestStepsInOtherCopy(t *testing.T) {
	dir := testutil.TempDir(t)
	var a, b fakeLogcat
	a.procStart("12:20:00.000", 7201, arkBiliPkg, arkBiliPkg)
	a.splash("12:20:01.000", 7201)
	a.loadAssets("12:20:03.000", 7201)
	a.updateResult("12:20:05.000", 7201)
	a.u8Login("12:20:10.000", 7201)
	b.procStart("12:20:00.000", 7201, arkBiliPkg, arkBiliPkg)
	b.forceStop("12:20:30.000", arkBiliPkg, 6000)
	b.gameLogin("12:20:30.020", 7201)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{
		writeArk(t, dir, "logcat-mas_a-20261129-122100.txt", b.text()),
		writeArk(t, dir, "logcat-mas_a-20261129-121900.txt", a.text()),
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	for _, w := range []string{
		"\n  mas_a 11-29 12:20:00.000 pid 7201（bilibili 服）：正常；进度：游戏登录 12:20:30.020；强停请求 12:20:30.000（pid 6000 发起，此时已到SDK 登录）；登录 12:20:10.000；游戏登录 12:20:30.020\n",
		"\n  mas_a 被请求强停 1 个，其中请求时已到游戏登录的 0 个",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
}

// The system writes the Force stopping line before it deals with the process, so the game's login can come in the
// same millisecond after it. A copy that has both lines knows the order; two copies merged do not, and a step within
// the request's millisecond is not counted as found by it.
func TestArknightsStopRequestSameMillisecond(t *testing.T) {
	dir := testutil.TempDir(t)
	var one, a, b fakeLogcat
	steps := func(l *fakeLogcat, pid int) {
		l.procStart("13:00:00.000", pid, arkBiliPkg, arkBiliPkg)
		l.splash("13:00:01.000", pid)
		l.u8Login("13:00:10.000", pid)
	}
	steps(&one, 7301)
	one.forceStop("13:00:30.000", arkBiliPkg, 6000)
	one.gameLogin("13:00:30.000", 7301)
	steps(&a, 7302) // two copies, both with the stop and the login after it
	a.forceStop("13:00:30.000", arkBiliPkg, 6000)
	a.gameLogin("13:00:30.000", 7302)
	b.procStart("13:00:00.000", 7302, arkBiliPkg, arkBiliPkg)
	b.forceStop("13:00:30.000", arkBiliPkg, 6000)
	b.gameLogin("13:00:30.000", 7302)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{
		writeArk(t, dir, "logcat-mas_b-20261129-130000.txt", one.text()),
		writeArk(t, dir, "logcat-mas_c-20261129-130100.txt", b.text()),
		writeArk(t, dir, "logcat-mas_c-20261129-125900.txt", a.text()),
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	for _, w := range []string{
		"\n  mas_b 11-29 13:00:00.000 pid 7301（bilibili 服）：正常；进度：游戏登录 13:00:30.000；强停请求 13:00:30.000（pid 6000 发起，此时已到SDK 登录）；登录 13:00:10.000；游戏登录 13:00:30.000\n",
		"\n  mas_b 被请求强停 1 个，其中请求时已到游戏登录的 0 个",
		"\n  mas_c 11-29 13:00:00.000 pid 7302（bilibili 服）：正常；进度：游戏登录 13:00:30.000；强停请求 13:00:30.000（pid 6000 发起，此时已到SDK 登录）；登录 13:00:10.000；游戏登录 13:00:30.000\n",
		"\n  mas_c 被请求强停 1 个，其中请求时已到游戏登录的 0 个",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
}

// Across midnight: the request at 23:59:59.990, the login 20 ms later, on the next day, which as a clock reading is
// the earlier one.
func TestArknightsStopRequestAcrossMidnight(t *testing.T) {
	dir := testutil.TempDir(t)
	var a, b fakeLogcat
	a.procStart("23:59:50.000", 7401, arkBiliPkg, arkBiliPkg)
	a.splash("23:59:51.000", 7401)
	a.u8Login("23:59:55.000", 7401)
	b.procStart("23:59:50.000", 7401, arkBiliPkg, arkBiliPkg)
	b.forceStop("23:59:59.990", arkBiliPkg, 6000)
	b.day = "11-30"
	b.gameLogin("00:00:00.010", 7401)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{
		writeArk(t, dir, "logcat-mas_d-20261129-235930.txt", b.text()),
		writeArk(t, dir, "logcat-mas_d-20261129-235900.txt", a.text()),
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	for _, w := range []string{
		"\n  mas_d 11-29 23:59:50.000 pid 7401（bilibili 服）：正常；进度：游戏登录 00:00:00.010；强停请求 23:59:59.990（pid 6000 发起，此时已到SDK 登录）；登录 23:59:55.000；游戏登录 00:00:00.010\n",
		"\n  mas_d 被请求强停 1 个，其中请求时已到游戏登录的 0 个",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
}

// The Init faileds and the downloads of two copies are merged each on its own: one copy has the classified Init failed
// (and the other the same one, its stack cut off) and the SDK login, the other a short download. One of each is not
// a tie to break by the count.
func TestArknightsMergeInitFailedAndDownloads(t *testing.T) {
	dir := testutil.TempDir(t)
	var a, b fakeLogcat
	a.procStart("14:00:00.000", 7501, arkBiliPkg, arkBiliPkg)
	a.initFailed("14:00:05.000", 7501, arkInitDeep, arkReload)
	a.u8Login("14:00:10.000", 7501)
	b.procStart("14:00:00.000", 7501, arkBiliPkg, arkBiliPkg)
	b.download("14:00:02.000", "14:00:02.300", arkBiliPkg, 300)
	b.initFailed("14:00:05.000", 7501) // the same one, no stack
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{
		writeArk(t, dir, "logcat-mas_e-20261129-140100.txt", b.text()),
		writeArk(t, dir, "logcat-mas_e-20261129-135900.txt", a.text()),
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	want := "\n  mas_e 11-29 14:00:00.000 pid 7501（bilibili 服）：重载失败；Init failed 14:00:05.000 B（点开始后的重载）；下载 14:00:02.000 0.3 秒；进度：SDK 登录 14:00:10.000；登录 14:00:10.000\n"
	if !strings.Contains(got, want) {
		t.Errorf("no %q in:\n%s", want, got)
	}
}

// Two copies with different stop requests of one start (the later copy's buffer has lost the first): the first request
// is the one listed, with its own sender and what it found; the second one's steps are not its.
func TestArknightsTwoStopRequests(t *testing.T) {
	dir := testutil.TempDir(t)
	var a, b fakeLogcat
	a.procStart("12:30:00.000", 7601, arkBiliPkg, arkBiliPkg)
	a.splash("12:30:01.000", 7601)
	a.u8Login("12:30:05.000", 7601)
	a.forceStop("12:30:10.000", arkBiliPkg, 6000)
	b.procStart("12:30:00.000", 7601, arkBiliPkg, arkBiliPkg)
	b.gameLogin("12:30:20.000", 7601)
	b.forceStop("12:30:30.000", arkBiliPkg, 6001)
	c := &collector{ctx: context.Background(), stage: dir}
	c.stagedLogcats = []stagedLogcat{
		writeArk(t, dir, "logcat-mas_f-20261129-123100.txt", b.text()),
		writeArk(t, dir, "logcat-mas_f-20261129-122900.txt", a.text()),
	}
	if err := c.arknightsLaunches(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.lines, "\n")
	t.Logf("section:\n%s", got)
	for _, w := range []string{
		"\n  mas_f 11-29 12:30:00.000 pid 7601（bilibili 服）：正常；进度：游戏登录 12:30:20.000；强停请求 12:30:10.000（pid 6000 发起，此时已到SDK 登录）；登录 12:30:05.000；游戏登录 12:30:20.000\n",
		"\n  mas_f 被请求强停 1 个，其中请求时已到游戏登录的 0 个",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
}
