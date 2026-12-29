package emu

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/avd"
	emuboot "modavd/internal/emu/boot"
	"modavd/internal/emu/contract"
	emudiag "modavd/internal/emu/diag"
	"modavd/internal/engine"
	"modavd/internal/errs"
	"modavd/internal/host"
	"modavd/internal/root"
)

// waitSDCard waits up to sdcardMountWait until a new file can be created in /sdcard (and removed again). Being
// mounted, or test -w, is not enough: right after the mount both say yes while creating a file still fails with
// EPERM. A timeout is only a warning: the emulator is usable, the caller's write fails visibly if it is still too early.
func (m *Manager) waitSDCard(ctx context.Context, i int) bool {
	return pollUntil(ctx, sdcardMountWait, 500*time.Millisecond, func() bool {
		return m.shell(ctx, i, sdcardProbe, statusAdbTimeout).Code == 0
	})
}

// sdcardProbe creates and removes a file in /sdcard as the shell user (whom apps and AUTO-MAS's adb push write as).
const sdcardProbe = "f=/sdcard/.modavd-sdcard-check; touch $f && rm -f $f"

// pollUntil calls ok (at least once) every interval until it returns true (true), limit has passed or ctx ends
// (false).
func pollUntil(ctx context.Context, limit, every time.Duration, ok func() bool) bool {
	deadline := time.Now().Add(limit)
	for {
		if ctx.Err() != nil {
			return false
		}
		if ok() {
			return true
		}
		if !time.Now().Before(deadline) || !sleepOrDone(ctx, every) {
			return false
		}
	}
}

// waitBoot supplies Manager-owned process, guest and progress hooks to the polling state machine.
func (m *Manager) waitBoot(ctx context.Context, i int, timeout time.Duration, emulator, adopted *host.Process,
	logPath string, prog *progressor, onQemu func(host.Process), stopSeen *bool, early func() bool, report *emuboot.PackagedBootReport) (host.Process, error) {
	k, ok := instanceEngine(m.Root, i)
	tick := bootTickInterval
	if prog != nil && prog.bootTick > 0 {
		tick = prog.bootTick
	}
	input := emuboot.Request{Index: i, Timeout: timeout, Tick: tick, Report: bootReportInterval, Poll: bootPollInterval, ReportPoll: bootReportPoll,
		RegisterEvery: bootRegisterEvery, AdbAfterBoot: adbAfterBootWait, Emulator: emulator, Adopted: adopted,
		LogPath: logPath, LogsDir: m.Root.LogsDir(), PackagedLauncher: ok && k.Runtime().Launch == engine.LaunchPackage}
	processes := emuboot.Processes{
		Find:     func() (host.Process, bool, error) { return waitBootFindQemu(m, i) },
		Stopped:  func(p host.Process) bool { return m.bootStopped(i, p) },
		Closing:  func(p host.Process) bool { return m.bootWindowClosingFor(i, p) },
		StopHeld: func() bool { return m.lockHeld(i, "stop") },
	}
	unauthorized := unauthorizedWatch{launched: emulator != nil && adopted == nil}
	device := emuboot.Device{
		Probe: func(ctx context.Context, reregister bool) (bool, bool) {
			return waitBootProbe(m, ctx, i, statusAdbTimeout, reregister)
		},
		Register:   func(ctx context.Context) bool { return registerBooted(ctx, m, i) },
		Authorized: func() { unauthorized.since = time.Time{} },
		Recover:    func(ctx context.Context) (bool, error) { return m.recoverUnauthorized(ctx, i, &unauthorized) },
		Unusable:   func(booted time.Time) error { return m.adbUnusableAfterBoot(i, booted) },
	}
	var transportSummary func() string
	recordTransport := func() {
		if transportSummary != nil {
			bootTiming(ctx).Event("adb-transport", transportSummary())
			transportSummary = nil
		}
	}
	if input.UseRegistrationHint() {
		serial := m.Root.Ports().Serial(i)
		if bootTiming(ctx) != nil {
			ctx, transportSummary = adb.ObserveBootTransport(ctx, serial)
			defer recordTransport() // timeout or cancellation without a first answer
		}
		watch, cancel := context.WithCancel(ctx)
		defer cancel()
		device.Registration = m.ADB.RegistrationHint(watch, serial)
		device.Restore = func(ctx context.Context, q host.Process) (attempted, sent bool) {
			if !unauthorized.since.IsZero() || unauthorized.restarted {
				return false, false
			}
			attempted, sent = m.ADB.RestoreBootTransport(ctx, serial, q)
			if sent {
				recordTransport()
				bootTiming(ctx).Event("adb-transport", "registration-sent")
			}
			return attempted, sent
		}
	}
	updates := emuboot.Reporting{
		ClassicReported:   func(p host.Process) bool { return emulatorReportedBoot(m.Root, i, p) },
		OnClassicReported: func() { m.Log.Infof("实例 %d 的模拟器已报告安卓开机完成，等私有 adb 连上", i) },
	}
	if report != nil && input.UseRegistrationHint() {
		updates.PackagedReported = report.Reported
	}
	if ok && k.Runtime().Process == engine.LinuxNextProcess {
		// KVM gives the guest IBT where the processor has it. A module that trips over it panics every boot
		// (ModAVD/ModAVD#1045): say so at once instead of waiting out the timeout.
		var checked time.Time
		updates.Crashed = func() error {
			if time.Since(checked) < bootCrashCheckEvery {
				return nil
			}
			checked = time.Now()
			return emudiag.GuestIBTPanicError(i, m.Root.LogsDir(), logPath)
		}
	}
	if trace := bootTiming(ctx); trace != nil {
		updates.FirstAnswer = func() {
			recordTransport()
			trace.Event("adb-first-answer", "observed")
		}
	}
	if prog != nil {
		updates.Progress = func(elapsed time.Duration, force bool) bool {
			done := emuboot.WaitDone(elapsed, prog.bootExpect)
			if done <= prog.last && !force {
				return false
			}
			prog.emit("boot", fmt.Sprintf("实例 %d 等安卓开机，已 %.0f 秒", i, elapsed.Seconds()), done)
			return true
		}
	}
	return emuboot.Wait(ctx, input, processes, device, updates, onQemu, stopSeen, early)
}

// bootCrashCheckEvery: how often the boot wait reads this boot's emulator log for a guest kernel that keeps panicking.
const bootCrashCheckEvery = 5 * time.Second

// bootReportPoll: how often the boot wait looks at bootcompleted.ini between two polls (a stat, no adb).
var bootReportPoll = 100 * time.Millisecond

// sleepUntilReported sleeps d, or less once reported says yes (looked at every bootReportPoll); false when ctx ended.
func sleepUntilReported(ctx context.Context, d time.Duration, reported func() bool) bool {
	return emuboot.SleepUntilReported(ctx, d, bootReportPoll, reported)
}

var (
	// adbAfterBootWait: how long the boot wait goes on once the emulator has reported Android booted while adb still
	// does not answer. adb normally answers before the boot completes; the rest of the timeout would only be waited
	// out (a user's create waited 300 s for an Android that had booted after 72 s).
	adbAfterBootWait = 60 * time.Second
	// bootRegisterEvery: how often the boot wait tries RegisterBooted meanwhile.
	bootRegisterEvery = 10 * time.Second
)

// emulatorReportedBoot: the emulator of qemu has reported Android booted. It deletes avd\mas_<i>.avd\bootcompleted.ini
// when it launches and writes it when the guest reports boot completion, so a file no older than qemu is this boot's.
var emulatorReportedBoot = func(r *root.Root, i int, qemu host.Process) bool {
	started := qemu.StartedAt()
	fi, err := os.Stat(filepath.Join(avd.Dir(r, i), "bootcompleted.ini"))
	return err == nil && !started.IsZero() && !fi.ModTime().Before(started)
}

// waitBootFindQemu is the boot wait's process scan (a variable for the tests).
var waitBootFindQemu = func(m *Manager, i int) (host.Process, bool, error) { return m.findQemu(i) }

// waitBootProbe is the boot wait's getprop (a variable for the tests).
var waitBootProbe = func(m *Manager, ctx context.Context, i int, timeout time.Duration, reregister bool) (bool, bool) {
	return m.ADB.BootStatus(ctx, m.Root.Ports().Serial(i), timeout, reregister)
}

// registerBooted is adb's RegisterBooted for instance i (a variable for the tests).
var registerBooted = func(ctx context.Context, m *Manager, i int) bool {
	return m.ADB.RegisterBooted(ctx, m.Root.Ports().Serial(i))
}

var (
	// adbUnauthorizedFor: how long a new-engine boot wait has to see the private adb server answer "unauthorized"
	// without a break before it restarts that server. A user build's adbd asks the host for its key; a moment of
	// "unauthorized" while adbd and the server settle is normal.
	adbUnauthorizedFor = 10 * time.Second
	// adbUnauthorizedAfterRestart: how long it may stay unauthorized after the restart before the wait gives up with an
	// explanation, instead of waiting out the whole boot timeout.
	adbUnauthorizedAfterRestart = 30 * time.Second
	// adbUnauthorizedEvery: how often the boot wait asks whether the answer is "unauthorized".
	adbUnauthorizedEvery = 5 * time.Second
)

// waitBootUnauthorized: `adb get-state` of instance i fails with "unauthorized" (a variable for the tests). waitBootProbe
// drops the output of its getprop, and every other failure looks the same there.
var waitBootUnauthorized = func(ctx context.Context, m *Manager, i int) bool {
	return m.ADB.BootUnauthorized(ctx, m.Root.Ports().Serial(i), statusAdbTimeout)
}

// restartPrivateAdb restarts the root's private adb server (a variable for the tests).
var restartPrivateAdb = func(ctx context.Context, m *Manager) (bool, error) { return m.ADB.RestartServer(ctx) }

// allowUSBDebugging answers "Allow USB debugging?" of instance i with Allow, through the emulator's console: adb is what
// Android refuses. The first dialog of a boot has nothing focused, so Tab goes to the check box, Cancel and Allow; one
// that follows a key press starts on the check box (a variable for the tests).
var allowUSBDebugging = func(ctx context.Context, m *Manager, i int, first bool) error {
	const tab, enter = "1:15:1 0:0:0 1:15:0 0:0:0 ", "1:28:1 0:0:0 1:28:0 0:0:0"
	tabs := 2
	if first {
		tabs = 3
	}
	_, err := adb.Console(ctx, m.Root.Ports().Console(i), "event send "+strings.Repeat(tab, tabs)+enter, 3*time.Second)
	return err
}

// otherInstanceOnline: another instance of this root answers "device" on the private adb server (a variable for the
// tests). One that does is a reason not to restart the server (that would interrupt it), not a sign that the key fits:
// the classic engine accepts the key without checking it (ModAVD/ModAVD#662).
var otherInstanceOnline = func(ctx context.Context, m *Manager, i int) bool {
	res := m.ADB.Run(ctx, adb.RunOptions{Timeout: statusAdbTimeout}, "devices")
	if res.Code != 0 {
		return false
	}
	mine := m.Root.Ports().Serial(i)
	for line := range strings.SplitSeq(res.Out, "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] != mine && f[1] == "device" && strings.HasPrefix(f[0], "emulator-") {
			return true
		}
	}
	return false
}

// unauthorizedWatch is what a new-engine boot wait knows about adb answering "unauthorized" (ModAVD/ModAVD#662): a
// private adb server may use another key, and Android also drops an authorization that has expired (ModAVD/ModAVD#866).
// Android asks on its screen whether to allow this computer, and the wait first says yes for an emulator it has just
// launched. That has to come before a restart of the private server, which is tried once: Android ignores an answer to
// the dialog of a connection that is gone. The boot wait's final error explains both causes.
type unauthorizedWatch struct {
	launched     bool      // this start launched the emulator: nobody uses its screen yet
	allowed      int       // how often Allow was pressed
	checked      time.Time // the last ask
	since        time.Time // unauthorized has been the answer without a break since then; zero when it is not
	restarted    bool      // the private server was restarted already (once per boot wait)
	lastRegister time.Time // the last RegisterBooted try after the restart
}

// recoverUnauthorized is called while a new-engine instance's adb does not answer the boot probe. Sees whether the
// private server says "unauthorized" (asked at most every adbUnauthorizedEvery); after adbUnauthorizedFor of that it
// restarts the server once, which loads this process's own keys, and registers the instance with it (the emulator
// registered only with the old one); when it is still unauthorized adbUnauthorizedAfterRestart later, that is the error.
// again: ask the boot probe right away.
func (m *Manager) recoverUnauthorized(ctx context.Context, i int, w *unauthorizedWatch) (again bool, err error) {
	if !w.checked.IsZero() && time.Since(w.checked) < adbUnauthorizedEvery {
		return false, nil
	}
	unauthorized := waitBootUnauthorized(ctx, m, i)
	w.checked = time.Now()
	if !unauthorized {
		w.since = time.Time{}
		// the restarted server knows nobody: register the instance with it until it answers
		if w.restarted && time.Since(w.lastRegister) >= bootRegisterEvery {
			w.lastRegister = time.Now()
			return registerBooted(ctx, m, i), nil
		}
		return false, nil
	}
	if w.since.IsZero() {
		w.since = w.checked
	}
	seen := w.checked.Sub(w.since)
	if w.restarted {
		if seen >= adbUnauthorizedAfterRestart {
			return false, m.adbUnauthorizedError(i, seen)
		}
		return false, nil
	}
	// Not at the first sight of it: a moment of "unauthorized" is normal, and the dialog needs time to show.
	if w.launched && w.allowed < 2 && seen > 0 {
		w.allowed++
		if err := allowUSBDebugging(ctx, m, i, w.allowed == 1); err != nil {
			m.Log.Warnf("实例 %d 没能自动点「允许 USB 调试」：%v", i, err)
		} else {
			m.Log.Infof("实例 %d 的安卓在问是否允许 USB 调试，已自动点「允许」", i)
		}
		return true, nil
	}
	if seen < adbUnauthorizedFor {
		return false, nil
	}
	if otherInstanceOnline(ctx, m, i) {
		return false, m.adbUnauthorizedOtherInstanceError(i)
	}
	w.restarted = true
	w.since = time.Time{}
	m.Log.Warnf("实例 %d 的 adb 拒绝了私有 adb server（unauthorized）；先重启一次私有 adb server（端口 %d），看能否重新取得授权。%s",
		i, m.Root.AdbServerPort(), adbKeyEnvNote())
	up, rerr := restartPrivateAdb(ctx, m)
	if rerr == nil && !up {
		rerr = errs.New(errs.Internal, "重启后私有 adb server 没有监听上")
	}
	if rerr != nil {
		return false, errs.WrapCause(errs.CodeOf(rerr), rerr, "实例 %d 的连接服务未能重新启动：%s", i)
	}
	w.lastRegister = time.Now()
	return registerBooted(ctx, m, i), nil
}

// adbKeyEnvNote names the environment variables that decide which adbkey the emulator hands to the guest and which
// one adb loads (empty when none is set).
func adbKeyEnvNote() string {
	var set []string
	for _, k := range []string{"ANDROID_EMULATOR_HOME", "ANDROID_PREFS_ROOT", "ANDROID_SDK_HOME", "ADB_VENDOR_KEYS"} {
		if v := os.Getenv(k); v != "" {
			set = append(set, k+"="+v)
		}
	}
	if len(set) == 0 {
		return ""
	}
	return "这台电脑上设了：" + strings.Join(set, "；")
}

// adbUnauthorizedError is the boot wait's error when the private adb server still refuses the instance after it
// was restarted. Android is up; the authorization may have expired, or the adbkey may differ. The instance is left
// running: every way we have to sync or shut Android down goes through adb, so ending it here would be a power cut
// (ModAVD/ModAVD#990). Android itself asks on its screen whether to allow this computer; that needs no restart.
func (m *Manager) adbUnauthorizedError(i int, seen time.Duration) error {
	return errs.Wrap(errs.Timeout, contract.ErrADBRefused, fmt.Sprintf("实例 %d 的安卓已开机，重新连接后仍连续 %.0f 秒拒绝管理器连接", i, seen.Seconds())).
		WithAdvice(adbRefusedAdvice()).WithOutput(fmt.Sprintf("adb: unauthorized, port %d (possible key expiry after 7 days, or different adbkey after restarting the private server)\n%s\n%s", m.Root.AdbServerPort(), m.Root.LogsDir(), adbKeyEnvNote()))
}

// adbUnauthorizedOtherInstanceError is the boot wait's error when adb refuses instance i while another instance of
// the same private server is online: a restart of the server would interrupt that one, so it is skipped.
func (m *Manager) adbUnauthorizedOtherInstanceError(i int) error {
	return errs.Wrap(errs.Timeout, contract.ErrADBRefused, fmt.Sprintf("实例 %d 拒绝管理器连接，为避免中断其他在线实例，未重启连接服务", i)).
		WithAdvice(adbRefusedAdvice()).WithOutput("adb: unauthorized\n" + m.Root.LogsDir())
}

// adbRefusedAdvice: how to get out of a refusal without a restart. The next start finds the instance running, finishes
// its setup and turns the expiry off (disableNextADBAuthExpiry).
func adbRefusedAdvice() string {
	return "实例还开着，数据没有受影响。请在模拟器窗口的「允许 USB 调试吗？」里勾上那个选项，点「允许」，又出现一次就再点一次，然后再启动一次这个实例；没有窗口就先显示窗口，没看到这个提示就在安卓里关机后再开"
}

// adbUnusableAfterBoot is the boot wait's error when Android has booted but adb never answered: says so, with the
// last line of the adb server's own log.
func (m *Manager) adbUnusableAfterBoot(i int, booted time.Time) error {
	return errs.Newf(errs.Timeout, "实例 %d 的安卓已开机，但管理器等待 %.0f 秒仍未能连接", i, time.Since(booted).Seconds()).
		WithAdvice("请正常关闭该实例，再重新开机").WithOutput(fmt.Sprintf("adb: port %d\n%s\n%s", m.Root.AdbServerPort(), m.Root.LogsDir(), adb.ServerLogLast(m.Root)))
}

var errBootClosing = emuboot.ErrClosing
var errBootStopped = emuboot.ErrStopped

var errAdoptedGone = emuboot.ErrAdoptedGone

// shutdownExitWait is how long a start waits for the qemu of a guest that is powering off to exit. The emulator's own
// safe shutdown (the window's ×) gives Android 15 s and ends itself 25 s after the click at the latest; AUTO-MAS's
// close and modavd stop end it within 28 s. A variable for tests.
var shutdownExitWait = 30 * time.Second

// guestShuttingDown: the guest of instance i has been told to power off (sys.powerctl, see poweringOff) without a stop
// of ours: the window's × (the emulator asks Android to shut down and quits once it is off), AUTO-MAS's own close,
// another tool. qemu keeps running until Android is down (5 to 20 s) and sys.boot_completed stays 1 while adb still
// answers, so a start would otherwise adopt an instance that is about to vanish and report it online. false when adb
// does not answer.
func (m *Manager) guestShuttingDown(ctx context.Context, i int) bool {
	res := m.shell(ctx, i, "getprop sys.powerctl", statusAdbTimeout)
	return res.Code == 0 && poweringOff(res.Out)
}

// poweringOff: v, a value of sys.powerctl, powers the guest off ("shutdown" or "shutdown,<reason>"). A reboot keeps
// qemu running, and the boot wait sees it through.
func poweringOff(v string) bool {
	v = strings.TrimSpace(v)
	return v == "shutdown" || strings.HasPrefix(v, "shutdown,")
}

// waitShutdown waits up to shutdownExitWait for qemu p of instance i, whose guest is powering off, to exit and then
// scans for the instance's qemu again: found when someone launched it meanwhile (the start adopts that one). Busy when
// p is still there at the end.
func (m *Manager) waitShutdown(ctx context.Context, i int, p host.Process, prog *progressor) (host.Process, bool, error) {
	m.Log.Infof("ModAVD 实例 %d 正在关机（模拟器 pid %d 还没退出），等它关完再开机", i, p.PID)
	prog.emit("launch", fmt.Sprintf("实例 %d 正在关机，等它关完再开机", i), progressLaunch/2)
	if !waitQemuExit(ctx, p, shutdownExitWait) {
		if err := ctxErr(ctx); err != nil {
			return host.Process{}, false, err
		}
		return host.Process{}, false, errs.WithDetails(errs.Newf(errs.Busy, "实例 %d 正在关机，%.0f 秒后仍未退出", i,
			shutdownExitWait.Seconds()).WithOutput(fmt.Sprintf("pid %d", p.PID)).WithAdvice("请等实例关闭后再开机"), map[string]string{errs.Reason: "stopping"})
	}
	return m.findQemu(i)
}

// sleepOrDone sleeps d; false when ctx ended first.
func sleepOrDone(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// bootPollInterval: how often the boot wait asks whether Android has booted (AUTO-MAS _wait_boot: every second). A
// variable for tests.
var bootPollInterval = time.Second
