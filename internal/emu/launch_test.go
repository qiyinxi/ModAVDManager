//go:build windows

package emu

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"modavd/internal/adb"
	"modavd/internal/errs"
	"modavd/internal/keymap"
	"modavd/internal/logx"
	"modavd/internal/root"
	"modavd/internal/testutil"
	"modavd/internal/theme"
	"modavd/internal/win"
)

// Reference lists printed by AUTO-MAS build_launch_args("mas_3", 20030, memory_mb=4096, headless=...), plus the three
// netsim switches before -qemu (ModAVDManager #32).
var (
	masArgsHeadless = []string{"-avd", "mas_3", "-no-snapshot", "-gpu", "host", "-ports", "20030,20031", "-grpc", "20032",
		"-grpc-use-token", "-audio", "none", "-memory", "4096", "-no-window", "-no-boot-anim",
		"-feature", "-QuickbootFileBacked", "-feature", "-VirtioSndCard", "-feature", "VulkanBatchedDescriptorSetUpdate",
		"-feature", "-WiFiPacketStream", "-feature", "-BluetoothEmulation", "-feature", "-Uwb",
		"-qemu", "-global", "virtio-blk-device.write-cache=off", "-global", "virtio-blk-device.config-wce=off",
		"-device", "virtio-balloon-pci,free-page-reporting=on", "-append", "tsc=nowatchdog"}
	masArgsWindow = []string{"-avd", "mas_3", "-no-snapshot", "-gpu", "host", "-ports", "20030,20031", "-grpc", "20032",
		"-grpc-use-token", "-audio", "none", "-memory", "4096", "-no-boot-anim",
		"-feature", "-QuickbootFileBacked", "-feature", "-VirtioSndCard", "-feature", "VulkanBatchedDescriptorSetUpdate",
		"-feature", "-WiFiPacketStream", "-feature", "-BluetoothEmulation", "-feature", "-Uwb",
		"-qemu", "-global", "virtio-blk-device.write-cache=off", "-global", "virtio-blk-device.config-wce=off",
		"-device", "virtio-balloon-pci,free-page-reporting=on", "-append", "tsc=nowatchdog"}
)

func TestBuildLaunchArgs(t *testing.T) {
	if got := buildLaunchArgs("mas_3", 20030, 4096, launchOptions{headless: true}); !reflect.DeepEqual(got, masArgsHeadless) {
		t.Errorf("headless:\n got %q\nwant %q", got, masArgsHeadless)
	}
	if got := buildLaunchArgs("mas_3", 20030, 4096, launchOptions{}); !reflect.DeepEqual(got, masArgsWindow) {
		t.Errorf("window:\n got %q\nwant %q", got, masArgsWindow)
	}
	// another instance: only the name, ports and memory move
	got := buildLaunchArgs("mas_0", 20000, 6144, launchOptions{headless: true})
	if got[1] != "mas_0" || got[6] != "20000,20001" || got[8] != "20002" || got[13] != "6144" {
		t.Errorf("mas_0: %q", got)
	}
}

// without drops every item of the pairs from args, each pair once.
func without(args []string, pairs ...[2]string) []string {
	out := append([]string(nil), args...)
	for _, p := range pairs {
		for k := 0; k+1 < len(out); k++ {
			if out[k] == p[0] && out[k+1] == p[1] {
				out = append(out[:k], out[k+2:]...)
				break
			}
		}
	}
	return out
}

// TestBuildLaunchArgsSound: the sound switch (ModAVD/ModAVD#226) takes out exactly -audio none and
// -feature -VirtioSndCard, windowed and headless; everything else stays as it is.
func TestBuildLaunchArgsSound(t *testing.T) {
	soundless := [][2]string{{"-audio", "none"}, {"-feature", "-VirtioSndCard"}}
	for _, c := range []struct {
		name string
		o    launchOptions
		base []string
	}{
		{"headless", launchOptions{headless: true, sound: true}, masArgsHeadless},
		{"window", launchOptions{sound: true}, masArgsWindow},
	} {
		got := buildLaunchArgs("mas_3", 20030, 4096, c.o)
		if want := without(c.base, soundless...); !reflect.DeepEqual(got, want) {
			t.Errorf("%s with sound:\n got %q\nwant %q", c.name, got, want)
		}
		for _, a := range got {
			if a == "none" || a == "-VirtioSndCard" {
				t.Errorf("%s with sound still has %q: %q", c.name, a, got)
			}
		}
	}
}

// TestBuildLaunchArgsSavePath: -save-path <dir> right after -memory (ModAVD/ModAVD#231); nothing when "".
func TestBuildLaunchArgsSavePath(t *testing.T) {
	dir := `X:\Pictures\ModAVD`
	got := buildLaunchArgs("mas_3", 20030, 4096, launchOptions{headless: true, savePath: dir})
	want := append(append(append([]string(nil), masArgsHeadless[:14]...), "-save-path", dir), masArgsHeadless[14:]...)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("save path:\n got %q\nwant %q", got, want)
	}
	got = buildLaunchArgs("mas_3", 20030, 4096, launchOptions{sound: true, savePath: dir})
	if k := slices.Index(got, "-save-path"); k < 0 || got[k+1] != dir {
		t.Errorf("save path with sound: %q", got)
	}
}

// lastEnv is the value the child sees for key: the last entry of that name, compared case-insensitively (what
// win.StartOrphan / StartDetached hand to the child).
func lastEnv(env []string, key string) (string, bool) {
	for k := len(env) - 1; k >= 0; k-- {
		name, value, _ := strings.Cut(env[k], "=")
		if strings.EqualFold(name, key) {
			return value, true
		}
	}
	return "", false
}

func TestEmulatorEnv(t *testing.T) {
	dir := testutil.TempDir(t)
	r, err := root.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	// a user's own values must not win
	t.Setenv("android_emu_vk_hide_rebar", "0")
	t.Setenv("__GL_SHADER_DISK_CACHE_PATH", `C:\elsewhere`)
	t.Setenv("MIMALLOC_PURGE_DELAY", "123")
	t.Setenv("MODAVD_THEME", "dark") // what the emulator gets is the saved choice, not whatever this process inherited
	local := testutil.TempDir(t)
	t.Setenv("LOCALAPPDATA", local) // where the theme is saved (theme.json): nothing there yet
	t.Setenv("XDG_CONFIG_HOME", local)
	m := &Manager{Root: r, Log: logx.Nop(), ADB: adb.New(r, logx.Nop())}
	cache := r.ShaderCacheDir()
	t.Setenv("MODAVD_CLI", filepath.Join(dir, "tools", root.CurrentPlatform().CLI()))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := m.emulatorEnv(3, cache)
	for key, want := range map[string]string{
		"__GL_SHADER_DISK_CACHE":              "1",
		"__GL_SHADER_DISK_CACHE_PATH":         filepath.Join(dir, "shader-cache"),
		"__GL_SHADER_DISK_CACHE_SKIP_CLEANUP": "1",
		"ANDROID_EMU_VK_HIDE_REBAR":           "1",
		"MIMALLOC_PURGE_DELAY":                "0",
		"MODAVD_CLI":                          exe,
		"MODAVD_ROOT":                         dir,
		"MODAVD_INSTANCE_INDEX":               "3",
		"MODAVD_THEME":                        "system", // nothing saved
		// the private adb environment underneath
		"ANDROID_AVD_HOME":        filepath.Join(dir, "avd"),
		"ANDROID_ADB_SERVER_PORT": strconv.Itoa(r.AdbServerPort()),
	} {
		if got, ok := lastEnv(env, key); !ok || got != want {
			t.Errorf("%s = %q (%v), want %q", key, got, ok, want)
		}
	}
	// the manager's saved theme, read at every start
	for _, p := range []string{theme.Light, theme.Dark, theme.System} {
		if err := theme.SavePreference(p); err != nil {
			t.Fatal(err)
		}
		if got, ok := lastEnv(m.emulatorEnv(3, cache), "MODAVD_THEME"); !ok || got != p {
			t.Errorf("saved %s: MODAVD_THEME = %q (%v)", p, got, ok)
		}
	}
}

func TestLogTail(t *testing.T) {
	dir := testutil.TempDir(t)
	path := filepath.Join(dir, "mas_0-20261028-150405.log")
	var b strings.Builder
	for k := 1; k <= 12; k++ {
		b.WriteString("line ")
		b.WriteString(strings.Repeat("x", k%3))
		b.WriteString("\r\n\r\n   \n")
	}
	b.WriteString("ERROR | last one")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	got := logTail(path, 8)
	parts := strings.Split(got, " | ")
	// the last 8 non-empty lines are "line " (k=6) ... (k=12) and "ERROR | last one", which contains the separator;
	// lines are kept as they are (trailing space included), blank ones dropped
	if len(parts) != 9 || parts[len(parts)-1] != "last one" || parts[0] != "line " || parts[1] != "line x" {
		t.Errorf("logTail = %q", got)
	}
	if logTail(filepath.Join(dir, "missing.log"), 8) != "" || logTail("", 8) != "" {
		t.Error("missing file should give an empty tail")
	}

	// only the last 64 KiB are read
	big := filepath.Join(dir, "big.log")
	data := strings.Repeat("filler filler filler\n", 10000) + "tail-a\ntail-b\n"
	if err := os.WriteFile(big, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := logTail(big, 2); got != "tail-a | tail-b" {
		t.Errorf("big logTail = %q", got)
	}
}

func TestOutputLines(t *testing.T) {
	cases := map[string][]string{
		"":             nil,
		"a":            {"a"},
		"a\r\nb\n":     {"a", "b"},
		"a\rb\r\n\nc":  {"a", "b", "", "c"},
		"x\n\n":        {"x", ""},
		"  k: v  \r\n": {"  k: v  "},
	}
	for in, want := range cases {
		if got := outputLines(in); !reflect.DeepEqual(got, want) {
			t.Errorf("outputLines(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFileContains(t *testing.T) {
	path := filepath.Join(testutil.TempDir(t), "mas_1-x.log")
	text := "INFO    | something\nINFO    | modavd_ime: host input method pipe service registered\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if !fileContains(path, hostImeChannelLine) {
		t.Error("channel line not found")
	}
	if fileContains(path, "nothing like this") || fileContains("", hostImeChannelLine) {
		t.Error("false positive")
	}
}

// TestEmulatorExitedError: an emulator that quit for lack of memory (each message it writes then) is
// insufficient_memory with the advice and exit code 10; any other exit stays launch_failed.
func TestEmulatorExitedError(t *testing.T) {
	dir := testutil.TempDir(t)
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for k, line := range []string{
		"ERROR: Insufficient RAM free for launching emulator.\nPlease free up memory (close other programs and files),\n",
		"qemu-system-x86_64.exe: cannot set up guest memory 'android.ram': Cannot allocate memory\n",
		"Failed to allocate memory: 1455\n",
		"PANIC: not enough memory\n",
	} {
		path := write("oom"+strconv.Itoa(k)+".log", "INFO    | Android emulator version 36.1.9.0\n"+line)
		err := emulatorExitedError(3, "1", path)
		e := errs.As(err)
		if e.Code != errs.InsufficientMemory || errs.ExitCode(err) != 10 || !strings.Contains(e.Message, "电脑内存不足") ||
			!strings.Contains(e.Message, "emulator.exe 退出码 1") || !strings.Contains(e.Advice, "页面文件") {
			t.Errorf("%q -> %s %q %q", line, e.Code, e.Message, e.Advice)
		}
	}
	other := write("other.log", "INFO    | Android emulator version 36.1.9.0\nERROR   | Unknown AVD name [mas_3]\n")
	if e := errs.As(emulatorExitedError(3, "未知", other)); e.Code != errs.LaunchFailed || e.Advice != "" ||
		e.Message != "ModAVD 实例 3 启动失败（emulator.exe 退出码 未知）：INFO    | Android emulator version 36.1.9.0 | ERROR   | Unknown AVD name [mas_3]" {
		t.Errorf("other exit -> %s %q %q", e.Code, e.Message, e.Advice)
	}
	if e := errs.As(emulatorExitedError(3, "1", filepath.Join(dir, "missing.log"))); e.Code != errs.LaunchFailed {
		t.Errorf("no log -> %s", e.Code)
	}
}

// TestHypervisorDenied (ModAVD/ModAVD#301): a boot whose virtual machine Windows refused with access denied
// (WHPX hr=80070005) fails as launch_failed (exit code 7) with the reason hypervisor_access_denied and the advice to
// quit the anti-cheat game; a boot timeout with that line keeps timeout and gets the same reason. Other WHPX failures,
// other hr values and the memory failures are not taken for it.
func TestHypervisorDenied(t *testing.T) {
	dir := testutil.TempDir(t)
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const head = "INFO    | Android emulator version 36.1.9.0\r\n" +
		"INFO    | Hypervisor compatibility: the requirements are met\r\n" +
		"INFO    | Windows Hypervisor Platform accelerator is operational\r\n"
	for k, line := range []string{
		"WHPX: Failed to setup partition, hr=80070005\r\nqemu-system-x86_64.exe: failed to initialize whpx: Function not implemented\r\n",
		"WHPX: Failed to create partition, hr=80070005\n",
		"whpx: failed to setup partition, hr=0x80070005\n",
	} {
		path := write("denied"+strconv.Itoa(k)+".log", head+line)
		err := emulatorExitedError(3, "1", path)
		e := errs.As(err)
		if e.Code != errs.LaunchFailed || errs.ExitCode(err) != 7 || errs.DetailsOf(err)[errs.Reason] != errs.HypervisorAccessDenied ||
			!strings.Contains(e.Message, "ModAVD 实例 3 启动失败：Windows 拒绝了创建虚拟机（WHPX 返回拒绝访问，hr=80070005）") ||
			!strings.Contains(e.Message, "反作弊") || !strings.Contains(e.Message, "emulator.exe 退出码 1") ||
			!strings.Contains(strings.ToLower(e.Message), "failed to") || e.Advice != hypervisorDeniedAdvice ||
			!strings.Contains(e.Advice, "先退出带反作弊的游戏") || !strings.Contains(e.Advice, "不用重启电脑") {
			t.Errorf("%q -> %s %q %q %v", line, e.Code, e.Message, e.Advice, errs.DetailsOf(err))
		}
		to := bootTimeoutError(3, 300*time.Second, `C:\r\logs`, path)
		te := errs.As(to)
		if te.Code != errs.Timeout || errs.ExitCode(to) != 6 || errs.DetailsOf(to)[errs.Reason] != errs.HypervisorAccessDenied ||
			!strings.Contains(te.Message, "ModAVD 实例 3 启动超时（300 秒内安卓没有启动完成）：模拟器日志里 Windows 拒绝了创建虚拟机") ||
			!strings.HasSuffix(te.Message, `日志见 C:\r\logs`) || te.Advice != hypervisorDeniedAdvice {
			t.Errorf("timeout %q -> %s %q %q %v", line, te.Code, te.Message, te.Advice, errs.DetailsOf(to))
		}
	}

	for k, line := range []string{
		"WHPX: Failed to setup partition, hr=80070057\n",               // invalid argument: another cause
		"WHPX: Failed to create partition, hr=c0350005\n",              // another hypervisor status
		"WHPX: Failed to setup partition, hr=800700050\n",              // not the same number
		"WHPX: No accelerator found, hr=80070005\n",                    // not the partition
		"WHPX: Failed to set partition processor count, hr=80070005\n", // a later step, not the creation refused
		"ERROR: Insufficient RAM free for launching emulator.\n",       // the memory failure keeps its own code
		"WHPX: Unexpected VP exit code 4\n",
	} {
		path := write("other"+strconv.Itoa(k)+".log", head+line)
		err := emulatorExitedError(3, "1", path)
		if errs.DetailsOf(err)[errs.Reason] != "" || strings.Contains(errs.As(err).Message, "拒绝了创建虚拟机") ||
			errs.As(err).Advice == hypervisorDeniedAdvice {
			t.Errorf("%q taken for a refused virtual machine: %v", line, err)
		}
		to := bootTimeoutError(3, 300*time.Second, `C:\r\logs`, path)
		if errs.DetailsOf(to)[errs.Reason] != "" || errs.As(to).Message != `ModAVD 实例 3 启动超时（300 秒内安卓没有启动完成），日志见 C:\r\logs` ||
			errs.As(to).Advice != "" {
			t.Errorf("timeout %q: %v %v", line, to, errs.DetailsOf(to))
		}
	}
	if e := errs.As(emulatorExitedError(3, "1", write("oom.log", head+"PANIC: not enough memory\n"))); e.Code != errs.InsufficientMemory {
		t.Errorf("memory failure -> %s", e.Code)
	}
	if bootHypervisorDenied("") || bootHypervisorDenied(filepath.Join(dir, "missing.log")) {
		t.Error("no log: denied")
	}
}

// TestOtherRootQemu: only a qemu that is instance i by name and ports and that the root check gives to another root.
func TestOtherRootQemu(t *testing.T) {
	c := root.PortPlan{Base: root.DefaultPortBase}.Console(3)
	ports := strconv.Itoa(c) + "," + strconv.Itoa(c+1)
	qemu := win.Process{PID: 4242, Name: "qemu-system-x86_64-headless.exe", Created: 1}
	exe := `D:\ModAVD\sdk\emulator\qemu\windows-x86_64\qemu-system-x86_64-headless.exe`
	args := []string{exe, "-avd", "mas_3", "-ports", ports, "-grpc", strconv.Itoa(c + 2)}
	notOurs := func(win.Process) bool { return false }
	ours := func(win.Process) bool { return true }
	cases := []struct {
		name    string
		q       win.Process
		cmdline []string
		ours    func(win.Process) bool
		want    bool
	}{
		{"another root's mas_3", qemu, args, notOurs, true},
		{"our own mas_3", qemu, args, ours, false},
		{"windowed qemu", win.Process{PID: 1, Name: "qemu-system-x86_64.exe"}, args, notOurs, true},
		{"not a qemu", win.Process{PID: 1, Name: "adb.exe"}, args, notOurs, false},
		{"another name", qemu, []string{exe, "-avd", "mas_4", "-ports", ports}, notOurs, false},
		{"other ports", qemu, []string{exe, "-avd", "mas_3", "-ports", "5554,5555"}, notOurs, false},
		{"no arguments", qemu, nil, notOurs, false},
	}
	for _, k := range cases {
		if got := otherRootQemu(k.q, k.cmdline, 3, c, k.ours); got != k.want {
			t.Errorf("%s: otherRootQemu = %v, want %v", k.name, got, k.want)
		}
	}
	// a root with a plan of its own: the default root's mas_3 is not on its ports
	if otherRootQemu(qemu, args, 3, root.PortPlan{Base: 21000}.Console(3), notOurs) {
		t.Error("plan 21000: the default root's mas_3 counted as on our ports")
	}
}

func TestOtherRootBusy(t *testing.T) {
	err := otherRootBusy(3, win.Process{PID: 4242}, `D:\ModAVD\avd\mas_3.avd`)
	if errs.DetailsOf(err)[errs.Reason] != "port_other_root" {
		t.Errorf("details: %v", errs.DetailsOf(err))
	}
	if err.Code != errs.Busy || err.Message != `ModAVD 实例 3 的端口被另一个根目录的同编号实例占用（pid 4242，D:\ModAVD\avd\mas_3.avd）` ||
		err.Advice == "" {
		t.Errorf("otherRootBusy = %+v", err)
	}
	exe := `D:\ModAVD\sdk\emulator\qemu\windows-x86_64\qemu-system-x86_64-headless.exe`
	if got := qemuWhere(`D:\ModAVD\avd\mas_3.avd`, []string{exe}); got != `D:\ModAVD\avd\mas_3.avd` {
		t.Errorf("qemuWhere with avd.dir = %q", got)
	}
	if got := qemuWhere("", []string{exe, "-avd", "mas_3"}); got != exe {
		t.Errorf("qemuWhere with argv[0] = %q", got)
	}
	if got := qemuWhere("", nil); got != "路径读不到" {
		t.Errorf("qemuWhere with nothing = %q", got)
	}
}

// TestRuntimeAvdDir: the avd.dir of the qemu's own runtime file; a file older than the process (a leftover of an
// earlier process with that PID) does not count.
func TestRuntimeAvdDir(t *testing.T) {
	self, ok := win.FindProcess(uint32(os.Getpid()))
	if !ok || self.Created == 0 {
		t.Fatal("cannot read our own process")
	}
	dir := testutil.TempDir(t)
	path := filepath.Join(dir, "pid_"+strconv.Itoa(os.Getpid())+".ini")
	if got := runtimeAvdDir(dir, self); got != "" {
		t.Errorf("no file: %q", got)
	}
	write := func(text string) {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("avd.name=mas_3\r\n avd.dir = D:\\ModAVD\\avd\\mas_3.avd \r\nport.serial=20030\r\n")
	if got := runtimeAvdDir(dir, self); got != `D:\ModAVD\avd\mas_3.avd` {
		t.Errorf("current file: %q", got)
	}
	old := self.StartedAt().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if got := runtimeAvdDir(dir, self); got != "" {
		t.Errorf("file older than the process: %q", got)
	}
	write("avd.name=mas_3\nport.serial=20030\n")
	if got := runtimeAvdDir(dir, self); got != "" {
		t.Errorf("file without avd.dir: %q", got)
	}
	// another process's file in the same directory is not ours
	other := win.Process{PID: self.PID + 4, Created: self.Created}
	write("avd.dir=D:\\ModAVD\\avd\\mas_3.avd\n")
	if got := runtimeAvdDir(dir, other); got != "" {
		t.Errorf("another PID: %q", got)
	}
}

// TestRuntimeAvdDirDiscoveryDir: otherRootInstance reads the directory adb.QemuBelongsTo reads
// (adb.EmulatorDiscoveryDir: under LOCALAPPDATA, TEMP never matters), so both see the same runtime file.
func TestRuntimeAvdDirDiscoveryDir(t *testing.T) {
	local := testutil.TempDir(t)
	t.Setenv("LOCALAPPDATA", local)
	t.Setenv("TEMP", testutil.TempDir(t))
	t.Setenv("TMP", testutil.TempDir(t))
	want := filepath.Join(local, "Temp", "avd", "running")
	if got := adb.EmulatorDiscoveryDir(); got != want {
		t.Fatalf("EmulatorDiscoveryDir = %q, want %q", got, want)
	}
	self, ok := win.FindProcess(uint32(os.Getpid()))
	if !ok {
		t.Fatal("cannot read our own process")
	}
	if err := os.MkdirAll(want, 0o755); err != nil {
		t.Fatal(err)
	}
	ini := filepath.Join(want, "pid_"+strconv.Itoa(os.Getpid())+".ini")
	if err := os.WriteFile(ini, []byte("avd.dir=D:\\ModAVD\\avd\\mas_3.avd\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := runtimeAvdDir(adb.EmulatorDiscoveryDir(), self); got != `D:\ModAVD\avd\mas_3.avd` {
		t.Errorf("runtimeAvdDir in the discovery dir = %q", got)
	}
}

// TestOtherRootInstanceFreshRoot runs the real listener / process scan for a root nothing on this machine belongs to:
// whatever it reports has to be a qemu on that instance's ports by name and ports (production instances, if any, are
// exactly that), and it never fails.
func TestOtherRootInstanceFreshRoot(t *testing.T) {
	// Looks at the emulators running on this machine (their lock / runtime files, a real adb server): opt in.
	if os.Getenv("MODAVD_TEST_LIVE") == "" {
		t.Skip("set MODAVD_TEST_LIVE=1 to run tests that look at live emulators or start a real adb server")
	}
	m := markerTestManager(t)
	plan := m.Root.Ports()
	for _, i := range []int{0, 1, 2, 3, 4, 6, 7, 8, 9} {
		p, where, found := m.otherRootInstance(plan, i)
		if !found {
			continue
		}
		cmdline, err := p.CommandLine()
		if !isQemuName(p.Name) || where == "" || (err == nil && !cmdlineMatches(cmdline, root.AvdName(i), plan.Console(i))) {
			t.Errorf("instance %d: reported %+v (%s)", i, p, where)
		}
		t.Logf("instance %d: another root's qemu pid %d at %s", i, p.PID, where)
	}
}

func TestJoinInts(t *testing.T) {
	if got := joinInts([]int{20030, 20032}, ", "); got != "20030, 20032" {
		t.Errorf("joinInts = %q", got)
	}
}

func TestKeymapWindowEnv(t *testing.T) {
	r, err := root.New(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{Root: r, ADB: adb.New(r, logx.Nop())}
	t.Setenv("modavd_keymap_document", "unrelated")
	t.Setenv("modavd_keymap_managed_context", "unrelated")
	if got := keymapLaunchEnv(r, 3, false); len(got) != 0 {
		t.Fatalf("headless launch has keymap environment: %v", got)
	}
	if env := m.emulatorEnv(3, r.ShaderCacheDir()); slices.ContainsFunc(env, func(kv string) bool {
		return strings.HasPrefix(strings.ToUpper(kv), "MODAVD_KEYMAP_")
	}) {
		t.Fatalf("emulator inherited a stale keymap")
	}
	window := keymapLaunchEnv(r, 3, true)
	if !root.CurrentPlatform().Windows() {
		if len(window) != 0 {
			t.Fatalf("non-Windows launch has keymap environment: %v", window)
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(r.Dir, "tools", "modavd.exe"), "old root-local CLI")
	env := m.emulatorEnv(3, r.ShaderCacheDir(), window...)
	for key, want := range map[string]string{
		"MODAVD_KEYMAP_DOCUMENT": keymap.Path(r, 3),
		"MODAVD_KEYMAP_CLI":      exe,
		"MODAVD_KEYMAP_INSTANCE": "3",
		"MODAVD_KEYMAP_ROOT":     r.Dir,
	} {
		if got, ok := lastEnv(env, key); !ok || got != want {
			t.Errorf("%s = %q (%v), want %q", key, got, ok, want)
		}
	}
	raw, _ := lastEnv(env, "MODAVD_KEYMAP_MANAGED_CONTEXT")
	var owner map[string]any
	if err := json.Unmarshal([]byte(raw), &owner); err != nil || owner["root"] != r.Dir ||
		owner["instance"] != float64(3) || owner["document"] != keymap.Path(r, 3) {
		t.Errorf("invalid managed keymap context %q: %v", raw, err)
	}
}
