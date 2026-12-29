package diag

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"modavd/internal/errs"
	"modavd/internal/testutil"
)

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
	got := LogTail(path, 8)
	parts := strings.Split(got, " | ")
	// the last 8 non-empty lines are "line " (k=6) ... (k=12) and "ERROR | last one", which contains the separator;
	// lines are kept as they are (trailing space included), blank ones dropped
	if len(parts) != 9 || parts[len(parts)-1] != "last one" || parts[0] != "line " || parts[1] != "line x" {
		t.Errorf("LogTail = %q", got)
	}
	if LogTail(filepath.Join(dir, "missing.log"), 8) != "" || LogTail("", 8) != "" {
		t.Error("missing file should give an empty tail")
	}

	// only the last 64 KiB are read
	big := filepath.Join(dir, "big.log")
	data := strings.Repeat("filler filler filler\n", 10000) + "tail-a\ntail-b\n"
	if err := os.WriteFile(big, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LogTail(big, 2); got != "tail-a | tail-b" {
		t.Errorf("big LogTail = %q", got)
	}

	// guest kernel console lines (the new engine runs with -show-kernel) stay out of the failure message
	kern := filepath.Join(dir, "kernel.log")
	data = "WARNING | Ignoring request for interrupt vector 0\r\n\r\n[    1.296517] Kernel panic - not syncing\r\n\r\n" +
		"[    1.310670] Kernel Offset: 0x35600000\r\n\r\nERROR   | WHPX: Unexpected VP exit code 4\r\n"
	if err := os.WriteFile(kern, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LogTail(kern, 8); got != "WARNING | Ignoring request for interrupt vector 0 | ERROR   | WHPX: Unexpected VP exit code 4" {
		t.Errorf("kernel LogTail = %q", got)
	}
}

func TestFileContains(t *testing.T) {
	path := filepath.Join(testutil.TempDir(t), "mas_1-x.log")
	text := "INFO    | something\nINFO    | modavd_ime: host input method pipe service registered\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if !FileContains(path, "modavd_ime: host input method pipe service registered") {
		t.Error("channel line not found")
	}
	if FileContains(path, "nothing like this") || FileContains("", "modavd_ime: host input method pipe service registered") {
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
		err := EmulatorExitedError(3, "1", path)
		e := errs.As(err)
		if e.Code != errs.InsufficientMemory || errs.ExitCode(err) != 10 || !strings.Contains(e.Message, "电脑内存不足") ||
			strings.Contains(e.Message, "退出码") || !strings.Contains(e.Output, "emulator.exe 退出码 1") || !strings.Contains(e.Advice, "关闭") {
			t.Errorf("%q -> %s %q %q", line, e.Code, e.Message, e.Advice)
		}
	}
	other := write("other.log", "INFO    | Android emulator version 36.1.9.0\nERROR   | Unknown AVD name [mas_3]\n")
	if err := EmulatorExitedError(3, "未知", other); errs.As(err).Code != errs.LaunchFailed || errs.As(err).Advice != "" ||
		errs.DetailsOf(err) != nil || errs.BootResultOf(err) != errs.BootResultEmulatorExitedBeforeBoot ||
		errs.As(err).Message != "ModAVD 实例 3 的模拟器启动后意外退出，没能识别原因" || errs.OutputOf(err) != "emulator.exe 退出码 未知\nINFO    | Android emulator version 36.1.9.0 | ERROR   | Unknown AVD name [mas_3]" {
		e := errs.As(err)
		t.Errorf("other exit -> %s %q %q bootResult=%q details=%v", e.Code, e.Message, e.Advice, errs.BootResultOf(err), errs.DetailsOf(err))
	}
	if err := EmulatorExitedError(3, "1", filepath.Join(dir, "missing.log")); errs.CodeOf(err) != errs.LaunchFailed ||
		errs.BootResultOf(err) != errs.BootResultEmulatorExitedBeforeBoot {
		t.Errorf("no log -> %s bootResult=%q", errs.CodeOf(err), errs.BootResultOf(err))
	}
	for code, want := range map[string]string{
		"3221225477": errs.BootResultEmulatorCrashedBeforeBoot, // access violation
		"3221226505": errs.BootResultEmulatorCrashedBeforeBoot, // fast fail, abort
		"4294930433": errs.BootResultEmulatorCrashedBeforeBoot, // crashpad: crash without a dump
		"0":          errs.BootResultEmulatorExitedBeforeBoot,
		"1":          errs.BootResultEmulatorExitedBeforeBoot,
		"3221225786": errs.BootResultEmulatorExitedBeforeBoot, // Ctrl+C
		"未知":         errs.BootResultEmulatorExitedBeforeBoot,
	} {
		err := EmulatorExitedError(3, code, other)
		if errs.CodeOf(err) != errs.LaunchFailed || errs.BootResultOf(err) != want ||
			errs.As(err).Message != "ModAVD 实例 3 的模拟器启动后意外退出，没能识别原因" {
			t.Errorf("exit code %s -> %s %q bootResult=%q, want %q", code, errs.CodeOf(err), errs.As(err).Message, errs.BootResultOf(err), want)
		}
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
		err := EmulatorExitedError(3, "1", path)
		e := errs.As(err)
		if e.Code != errs.LaunchFailed || errs.ExitCode(err) != 7 || errs.DetailsOf(err)[errs.Reason] != errs.HypervisorAccessDenied ||
			e.Message != "ModAVD 实例 3 启动失败：Windows 拒绝了创建虚拟机" ||
			!strings.Contains(e.Output, "emulator.exe 退出码 1") || !strings.Contains(e.Output, strings.TrimSpace(strings.Split(line, "\n")[0])) ||
			e.Advice != hypervisorDeniedAdvice || !strings.Contains(e.Advice, "请退出带反作弊的游戏") {
			t.Errorf("%q -> %s %q %q %v", line, e.Code, e.Message, e.Advice, errs.DetailsOf(err))
		}
		to := BootTimeoutError(3, 300*time.Second, `C:\r\logs`, path)
		te := errs.As(to)
		if te.Code != errs.Timeout || errs.ExitCode(to) != 6 || errs.DetailsOf(to)[errs.Reason] != errs.HypervisorAccessDenied ||
			!strings.Contains(te.Message, "ModAVD 实例 3 启动超时（300 秒）：Windows 拒绝了创建虚拟机") ||
			!strings.Contains(te.Output, `C:\r\logs`) || te.Advice != hypervisorDeniedAdvice {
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
		err := EmulatorExitedError(3, "1", path)
		if errs.DetailsOf(err)[errs.Reason] != "" || strings.Contains(errs.As(err).Message, "拒绝了创建虚拟机") ||
			errs.As(err).Advice == hypervisorDeniedAdvice {
			t.Errorf("%q taken for a refused virtual machine: %v", line, err)
		}
		to := BootTimeoutError(3, 300*time.Second, `C:\r\logs`, path)
		if errs.DetailsOf(to)[errs.Reason] != "" || errs.As(to).Message != `实例 3 启动超时：等待 300 秒后安卓仍未开机完成，没能识别原因` || errs.OutputOf(to) != `C:\r\logs` ||
			errs.As(to).Advice != "" {
			t.Errorf("timeout %q: %v %v", line, to, errs.DetailsOf(to))
		}
	}
	if e := errs.As(EmulatorExitedError(3, "1", write("oom.log", head+"PANIC: not enough memory\n"))); e.Code != errs.InsufficientMemory {
		t.Errorf("memory failure -> %s", e.Code)
	}
	if bootHypervisorDenied("") || bootHypervisorDenied(filepath.Join(dir, "missing.log")) {
		t.Error("no log: denied")
	}
}

func TestGuestIBTPanic(t *testing.T) {
	dir := testutil.TempDir(t)
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const ksu = "[    2.101010][    T1] KernelSU: initializing symbol resolver\r\n"
	const endbr = "[    2.101020][    T1] Missing ENDBR: kallsyms_on_each_match_symbol+0x0/0x110\r\n" +
		"[    2.101030][    T1] kernel BUG at arch/x86/kernel/cet.c:132!\r\n"
	const panicked = "[    2.101040][    T1] Kernel panic - not syncing: Fatal exception\r\n"
	const reboot = "[    0.000000][    T0] Linux version 6.12.81-android16-6\r\n"

	loop := write("loop.log", reboot+ksu+endbr+panicked+reboot+ksu+endbr+panicked)
	for name, err := range map[string]error{
		"while waiting": GuestIBTPanicError(3, "logs", loop),
		"on timeout":    BootTimeoutError(3, 300*time.Second, "logs", loop),
	} {
		e := errs.As(err)
		if e == nil || e.Code != errs.LaunchFailed || errs.BootResultOf(err) != errs.BootResultKernelSUSetupFailed ||
			!strings.Contains(e.Message, "KernelSU") || !strings.Contains(e.Advice, "next_kernelsu") ||
			e.Output != "Missing ENDBR: kallsyms_on_each_match_symbol+0x0/0x110\nlogs" {
			t.Errorf("%s: %+v", name, e)
		}
	}
	// Another module may trip over IBT too: KernelSU is not blamed for it.
	if e := errs.As(GuestIBTPanicError(3, "logs", write("other.log", reboot+endbr+panicked+ksu))); e == nil ||
		strings.Contains(e.Message+e.Advice, "KernelSU") || errs.BootResultOf(e) != "" {
		t.Errorf("without KernelSU: %+v", e)
	}
	for name, path := range map[string]string{
		"no log":           "",
		"missing log":      filepath.Join(dir, "missing.log"),
		"ordinary boot":    write("ok.log", reboot+ksu+"[    2.2][    T1] KernelSU: hook_manager\r\n"),
		"another panic":    write("panic.log", reboot+ksu+panicked),
		"only a warning":   write("warn.log", reboot+ksu+endbr),
		"panic before it":  write("before.log", panicked+reboot+endbr),
		"half-written log": write("half.log", reboot+ksu+"[    2.101020][    T1] Missing EN"),
	} {
		if err := GuestIBTPanicError(3, "logs", path); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
