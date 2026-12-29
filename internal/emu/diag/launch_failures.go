package diag

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"modavd/internal/emu/contract"
	"modavd/internal/errs"
	"modavd/internal/gpudriver"
)

// kernelConsoleLine is a guest kernel console line ("[    1.234567] ..."), which the new engine's log has
// (-show-kernel, launch_next.go). LogTail leaves them out: the diagnostic output keeps the engine's own lines, the
// kernel's stay in the log and the problem report.
var kernelConsoleLine = regexp.MustCompile(`^\s*\[\s*\d+\.\d+\]`)

// LogTail returns the last n non-empty non-kernel lines of the log, reading at most 64 KiB.
func LogTail(path string, n int) string {
	return LogTailFrom(path, 0, n)
}

// LogTailFrom is LogTail over what was appended at or after from (a launch's
// output, leaving an older log out). A file that did not grow past from has
// nothing to show: its old content is not this run's.
func LogTailFrom(path string, from int64, n int) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= from {
		return ""
	}
	const window = 64 << 10
	start := from
	if st.Size()-start > window {
		start = st.Size() - window
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return ""
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	var lines []string
	for _, line := range contract.OutputLines(strings.ToValidUTF8(string(b), "\uFFFD")) {
		if strings.TrimSpace(line) != "" && !kernelConsoleLine.MatchString(line) {
			lines = append(lines, line)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// LogSize is path's size now, 0 when it does not exist or cannot be read.
func LogSize(path string) int64 {
	if st, err := os.Stat(path); err == nil {
		return st.Size()
	}
	return 0
}

// emulatorMemoryMarkers are what the emulator writes before it quits for lack of host memory: util/oslib-win32.c and
// oslib-posix.c (the guest RAM does not fit in what the host can still commit), exec.c (the guest RAM could not be set
// up), qemu_oom_check and android/utils (any other allocation).
var emulatorMemoryMarkers = []string{
	"Insufficient RAM free for launching emulator",
	"cannot set up guest memory",
	"Failed to allocate memory",
	"PANIC: not enough memory",
}

// bootOutOfMemory: the emulator log of this boot (a new file per boot) says the host could not give it memory.
func bootOutOfMemory(logPath string) bool {
	for _, marker := range emulatorMemoryMarkers {
		if FileContains(logPath, marker) {
			return true
		}
	}
	return false
}

// whpxAccessDenied matches what the emulator writes when Windows refuses to create its virtual machine with access
// denied (ModAVD/ModAVD#301): qemu's WHPX setup, WHvCreatePartition or WHvSetupPartition returning E_ACCESSDENIED
// ("WHPX: Failed to setup partition, hr=80070005"). Seen while a game with kernel anti-cheat (EA AntiCheat) ran, the
// acceleration check passing; once the game had quit, the next boot worked. Other hr values of these calls have other
// causes and stay ordinary failures, as does every other WHPX message. report/collect.go has the same pattern.
var whpxAccessDenied = regexp.MustCompile(`(?i)WHPX: Failed to (?:create|setup) partition, hr=(?:0x)?80070005\b`)

// bootHypervisorDenied: the emulator log of this boot says Windows refused to create the virtual machine
// (whpxAccessDenied).
func bootHypervisorDenied(logPath string) bool {
	if logPath == "" {
		return false
	}
	b, err := os.ReadFile(logPath)
	return err == nil && whpxAccessDenied.Match(b)
}

// hypervisorDeniedAdvice is what to do about a boot whose virtual machine Windows refused: no setting of ours helps,
// and the user's games are left alone.
const hypervisorDeniedAdvice = "请退出带反作弊的游戏后再开机。没有开这类游戏时，请检查安全软件是否阻止了虚拟化"

// hypervisorDenied is e with hypervisorDeniedAdvice and the reason HypervisorAccessDenied, for callers (AUTO-MAS)
// that show it and try again later rather than count an ordinary failure.
func hypervisorDenied(e *errs.Error) error {
	return errs.WithDetail(e.WithAdvice(hypervisorDeniedAdvice), errs.Reason, errs.HypervisorAccessDenied)
}

// missingENDBR matches what the guest kernel prints when Indirect Branch Tracking (IBT) stops an indirect call, and
// the panic it ends in (arch/x86/kernel/cet.c, ModAVD/ModAVD#1045). The guest reboots into the same panic, so Android
// never comes up. Both lines are required: a kernel booted with ibt=warn goes on.
var missingENDBR = regexp.MustCompile(`(?s)(Missing ENDBR: [^\s]+).*?Kernel panic - not syncing`)

// GuestIBTPanicError is the error of a boot whose emulator log says the guest kernel panicked over IBT, nil for any
// other. KernelSU's module is named when it was being loaded: that is the known cause.
func GuestIBTPanicError(i int, logsDir, logPath string) error {
	if logPath == "" {
		return nil
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		return nil
	}
	m := missingENDBR.FindSubmatchIndex(b)
	if m == nil {
		return nil
	}
	output := string(b[m[2]:m[3]]) + "\n" + logsDir
	if !bytes.Contains(b[:m[0]], []byte("KernelSU: ")) {
		return errs.Newf(errs.LaunchFailed, "实例 %d 启动失败：安卓内核触发处理器的 IBT 防护后崩溃，一直在重启", i).
			WithAdvice("请关闭实例，并把这次的模拟器日志反馈给 ModAVD").WithOutput(output)
	}
	return errs.WithBootResult(
		errs.Newf(errs.LaunchFailed, "实例 %d 启动失败：KernelSU 模块触发了处理器的 IBT 防护，安卓内核崩溃，一直在重启", i).
			WithAdvice("请关闭实例，把实例目录中 modavd.toml 的 next_kernelsu 改为 off，再重新开机").WithOutput(output),
		errs.BootResultKernelSUSetupFailed)
}

// BootTimeoutError is the boot wait's error when Android did not finish booting within timeout: a guest kernel that
// keeps panicking over IBT (GuestIBTPanicError), else a timeout, which names Windows refusing the virtual machine when
// the emulator log of this boot says so (bootHypervisorDenied).
func BootTimeoutError(i int, timeout time.Duration, logsDir, logPath string) error {
	if err := GuestIBTPanicError(i, logsDir, logPath); err != nil {
		return err
	}
	if bootHypervisorDenied(logPath) {
		return hypervisorDenied(errs.Newf(errs.Timeout, "ModAVD 实例 %d 启动超时（%.0f 秒）：Windows 拒绝了创建虚拟机", i, timeout.Seconds()).
			WithOutput("WHPX hr=80070005\n" + logsDir + "\n" + LogTail(logPath, 8)))
	}
	return errs.Newf(errs.Timeout, "实例 %d 启动超时：等待 %.0f 秒后安卓仍未开机完成，没能识别原因", i, timeout.Seconds()).WithOutput(logsDir)
}

// gpuDriverRefused matches the new engine's last line when it quits over the graphics driver (goldfish
// emulator/launcher gpu_selection.cc). Only FATAL: the same words after "Falling back to software rendering" are not
// why it quit.
var gpuDriverRefused = regexp.MustCompile("FATAL\\s*\\|\\s*GPU driver is not supported to run avd: `[^`]*`\\. " +
	"Your `([^`]*)` GPU has Vulkan API version `([^`]*)`, driver version `([^`]*)` and is not supported for Vulkan")

// gpuDriverError is the error of a boot the engine refused over a driver below its minimum, nil for any other.
func gpuDriverError(i int, logPath string) *errs.Error {
	if logPath == "" {
		return nil
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		return nil
	}
	m := gpuDriverRefused.FindStringSubmatch(string(b))
	if m == nil {
		return nil
	}
	vendor, raw := loggedDriver(m[1], m[3])
	r := gpudriver.Refuse(vendor, m[1], raw)
	if vendor == 0 {
		return nil
	}
	reason := errs.GraphicsDriverTooOld
	if r.Required == "" {
		reason = errs.GraphicsCardTooOld
	}
	return errs.WithDetails(
		errs.Newf(errs.LaunchFailed, "ModAVD 实例 %d 启动失败：%s", i, r.Message()).WithAdvice(r.Advice()),
		map[string]string{errs.Reason: reason, errs.GraphicsCard: r.Card, errs.DriverCurrent: r.Current, errs.DriverRequired: r.Required})
}

// loggedDriver is the vendor of a card in the engine's log and its raw driver version: the engine puts the vendor
// before the name, and writes the version NVIDIA's way for NVIDIA and as a Vulkan version for the others.
func loggedDriver(card, version string) (vendor, raw uint32) {
	var a, b, c uint32
	if n, _ := fmt.Sscanf(version, "%d.%d.%d", &a, &b, &c); n != 3 {
		return 0, 0
	}
	switch name := strings.ToLower(card); {
	case strings.Contains(name, "nvidia"):
		return gpudriver.NVIDIA, a<<22 | b<<14 | c<<6
	case strings.Contains(name, "intel"):
		return gpudriver.Intel, a<<22 | b<<12 | c
	case strings.HasPrefix(name, "amd"):
		return gpudriver.AMD, a<<22 | b<<12 | c
	}
	return 0, 0
}

// crashExitCodes are the Windows exit codes that say a process crashed: those the new engine's launcher counts as a
// crash (goldfish emulator/launcher exit_classifier.cc), which itself exits with qemu's code. Being killed (1), Ctrl+C
// (0xC000013A) and an ordinary error exit are not among them.
var crashExitCodes = []uint64{
	0xC0000005, 0xC0000006, 0xC000001D, 0xC0000025, 0xC0000026, 0xC000008C, 0xC000008D, 0xC000008E, 0xC000008F,
	0xC0000090, 0xC0000091, 0xC0000092, 0xC0000093, 0xC0000094, 0xC0000095, 0xC0000096, 0xC00000FD, 0xC00002B4,
	0xC00002B5, 0xC0000374, 0xC0000409, 0xC0000417, 0xC000041D, 0xC0000420, 0xC0000602, 0xE06D7363, 0x80000001,
	0x80000002, 0x80000003, 0x40000015,
	0xFFFF7001, 0xFFFF7002, 0xFFFF7003, // crashpad
}

// exitedBootResult is the boot count's sub-code of an exit without a known reason (code as in EmulatorExitedError).
func exitedBootResult(code string) string {
	if n, err := strconv.ParseUint(code, 10, 32); err == nil && slices.Contains(crashExitCodes, n) {
		return errs.BootResultEmulatorCrashedBeforeBoot
	}
	return errs.BootResultEmulatorExitedBeforeBoot
}

// EmulatorExitedError is the error of a boot whose emulator.exe exited before qemu showed up (code: its exit code, or
// "未知"): Windows refusing the virtual machine (bootHypervisorDenied), insufficient memory (bootOutOfMemory) or a
// graphics driver below the engine's minimum (gpuDriverError) when its log says so, else launch failed. Host memory
// is not checked before a boot, so this is where a boot that does not get its memory is told apart.
func EmulatorExitedError(i int, code, logPath string) error {
	output := "emulator.exe 退出码 " + code
	if tail := LogTail(logPath, 8); tail != "" {
		output += "\n" + tail
	}
	if bootHypervisorDenied(logPath) {
		return hypervisorDenied(errs.Newf(errs.LaunchFailed, "ModAVD 实例 %d 启动失败：Windows 拒绝了创建虚拟机", i).WithOutput(output))
	}
	if bootOutOfMemory(logPath) {
		return errs.Newf(errs.InsufficientMemory, "ModAVD 实例 %d 启动失败：电脑内存不足，无法启动模拟器", i).
			WithAdvice("请关闭暂时不用的程序，或减少这个实例的内存，然后再开机").WithOutput(output)
	}
	if e := gpuDriverError(i, logPath); e != nil {
		return errs.WithBootResult(e.WithOutput(output), errs.DetailsOf(e)[errs.Reason])
	}
	return errs.WithBootResult(
		errs.Newf(errs.LaunchFailed, "ModAVD 实例 %d 的模拟器启动后意外退出，没能识别原因", i).WithOutput(output),
		exitedBootResult(code))
}

// FileContains reports whether the file holds needle (the emulator log's modavd_ime line).
func FileContains(path, needle string) bool {
	if path == "" {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b), needle)
}
