package emu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"modavd/internal/adb"
	"modavd/internal/avd"
	"modavd/internal/engine"
	"modavd/internal/errs"
	"modavd/internal/host"
	"modavd/internal/logx"
	"modavd/internal/root"
)

// Progress values: one scale for the whole call so they only ever grow (MCP requires strictly increasing progress).
// The boot wait spreads over bootProgressFrom..bootProgressTo by the instance's recent boot times (bootWaitDone).
const (
	progressTotal      = 1000
	progressLaunch     = 50
	bootProgressFrom   = 100
	bootProgressTo     = 600
	progressBooted     = 610
	progressVulkanFix  = 615
	progressTune       = 620
	progressIme        = 700
	progressFirstBoot  = 800
	bootReportInterval = 5 * time.Second
	// how long a start waits for a boot lock nobody should hold (the start lock is ours)
	bootLockWait = 10 * time.Second
)

// bootTickInterval: how often the boot wait moves the bar (it names the time waited at least every bootReportInterval
// when the bar stands still).
const bootTickInterval = time.Second

// progressor sends Progress to the caller with Done strictly increasing.
type progressor struct {
	fn   func(Progress)
	last int
	// ready, once the setup of the boot has begun (Start), is told which step of it is running (readyTracker);
	// lazyReady starts it for a take-over at the first real work (needReady)
	ready     *readyTracker
	lazyReady func() *readyTracker
	lastStep  string // the last of those steps that was emitted
	// pub, when set, publishes every value sent (bootprogress.go: the boot screen and status show the same bar), also
	// when fn is nil
	pub func(step string, done int)
	// bootExpect: how long the boot wait is expected to take (bootWaitDone); zero: defaultBootEstimate
	bootExpect time.Duration
	// bootTick: how often the boot wait moves the bar; zero: bootTickInterval
	bootTick time.Duration
	// mu: the after-boot setup runs its steps in parallel lanes (afterBoot), each of which may report
	mu sync.Mutex
}

// readyPercent tells the setup's record that done of total after-boot steps are done.
func (p *progressor) readyPercent(done, total int) {
	if p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.ready.percent(done, total)
	}
}

func (p *progressor) emit(step, msg string, done int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch step {
	case "vulkan_fix", "tune", "ime", "first_boot":
		p.lastStep = step
		p.ready.step(step)
	}
	if p.fn == nil && p.pub == nil {
		return
	}
	if done <= p.last {
		done = p.last + 1
	}
	if step != "done" && done >= progressTotal {
		done = progressTotal - 1
	}
	if done > progressTotal {
		done = progressTotal
	}
	p.last = done
	if p.pub != nil {
		p.pub(step, done)
	}
	if p.fn != nil {
		p.fn(Progress{Step: step, Message: msg, Done: done, Total: progressTotal})
	}
}

// startFindQemu is how Start looks for the instance's qemu (m.findQemu, always the real scan); a test replaces it to
// have Start find one running.
var startFindQemu = (*Manager).findQemu

// Start boots instance i (or adopts it when already running), runs the per-boot setup and, once, the first-boot
// setup, and returns when the instance is online. See StartOptions / StartResult.
//
// Port of AUTO-MAS AvdManager.open (without launching an app): one start per instance at a time, and a start waits
// for a stop of the same instance to finish first (otherwise it would take an instance that is shutting down for a
// running one). A guest that is powering off without a stop of ours (the window's ×, AUTO-MAS's own close) is waited
// for the same way: its qemu has to exit first, then the instance boots again (see guestShuttingDown). Already
// running: no launch; the boot wait and the per-boot steps run again, the guest library fixes are only checked
// (mounting them restarts zygote and would end the apps running on it). On cancel the emulator is left running: ending qemu without
// a guest shutdown is a power cut.
//
// Unlike AUTO-MAS (one long-running process), a start here can end before its setup is done: an MCP call cancelled,
// a boot slower than the timeout. A start that launches qemu therefore leaves the setup marker (setupMarkerPath) on
// disk until the whole after-boot setup has run; a later start that adopts that same qemu process before the marker's
// deadline (setupMarkerWindow after qemu started: the launching start's own boot timeout counts) does the setup as on
// a fresh boot, and the error of the interrupted start names that deadline. The guest may be in use by then all the
// same (AUTO-MAS adopted it and launched a game, an MCP client went on with shell / install_apk, a CLI user pressed
// Ctrl+C on a slow start --window and started playing), so that start mounts the guest library fixes (a zygote
// restart, ending every app) only while no app is in the foreground and no install holds the guest lock; otherwise it leaves the
// marker, warns and reports SetupPending.
//
// A start that finishes records the guest boot it set up and leaves a boot watch on its qemu (bootwatch.go): when
// the guest reboots on its own (qemu stays), the watch runs this start again, and so does any start that finds the
// recorded boot_id changed. The per-boot steps then run again and the guest library fixes are owed as above.
//
// With opt.Launch, the app is opened once all of that is done (launchapp.go). The name is checked first, so a bad one
// boots nothing; an app that cannot be opened leaves the instance up and is reported in StartResult.App.
func (m *Manager) Start(ctx context.Context, i int, opt StartOptions) (*StartResult, error) {
	if opt.Launch != nil {
		target := *opt.Launch
		if err := target.Validate(); err != nil {
			return nil, err
		}
		opt.Launch = &target
		opt.prefetchPackage = target.Package
	}
	res, err := startBootedStep(m, ctx, i, opt)
	if err != nil || opt.Launch == nil || res == nil {
		return res, err
	}
	res.App = m.openApp(ctx, i, *opt.Launch)
	return res, nil
}

// startBootedStep is the boot part of Start; a test replaces it.
var startBootedStep = (*Manager).startBooted

// startBridgeWanted uses the instance that passed requireBootableEngine. A second
// metadata read could silently turn a Next boot into a classic bridge decision.
func startBridgeWanted(inst *avd.Instance, opt StartOptions) bool {
	return opt.watchQemu == nil && !opt.NoBridge && bridgeGuestSupported(inst.Config) &&
		bridgeEnabled(inst.Engine, inst.BridgeDisabled)
}

// startBooted sets up the boot, including launch prefetch, without opening the app.
func (m *Manager) startBooted(ctx context.Context, i int, opt StartOptions) (result *StartResult, retErr error) {
	if err := requireLifecycle(); err != nil {
		return nil, err
	}
	t0 := time.Now()
	inst, err := m.instance(i)
	if err != nil {
		return nil, err
	}
	// Every boot goes through here (manual start, create's setup and --resume, a
	// clone's start, the bridge's boots, the boot watch): refuse an engine this
	// version cannot boot before any file, overlay or state is touched.
	if err := requireBootableEngine(inst); err != nil {
		return nil, err
	}
	m.RecoverOverlay(i)
	if opt.installerXStockRecovery {
		if !m.installerXStockRecoveryReady(i) {
			return nil, installerXRecoveryError(i, "false", errInstallerXUnsafe)
		}
	} else if opt.watchQemu == nil {
		if err := m.installerXPendingError(i); err != nil {
			return nil, err
		}
	}
	if opt.creating && m.createCanceled(i) {
		return nil, errs.New(errs.Canceled, "新建初始化已被关机打断")
	}
	// A new instance boots only for create's own setup until that is done (createinit.go); the boot watch of that
	// boot's qemu may adopt it again.
	if !opt.creating && !opt.installerXStockRecovery && opt.watchQemu == nil {
		if err := m.notCreated(i, "不能开机"); err != nil {
			return nil, err
		}
	}
	col := &logx.Collector{}
	mm := m.withLog(col.Sink())
	// The execution bridge (bridge.go): an instance this start launches gets its boot marker first (bridgeMarker).
	bridge := startBridgeWanted(inst, opt)
	var ownTask *bridgeBoot // the task this start owns (not one it runs a boot of)
	if ownsBridgeTask(opt) && (bridge || m.lockHeld(i, bridgeTaskLock)) {
		// One startup task per instance (bridgeboot.go): a start waits for another one's task (its restarts, its boot
		// screen) to end. Only the task's own lock: a stop is not held up by it.
		lock, err := m.lock(ctx, i, bridgeTaskLock, startLockWait, "另一次开机任务尚未结束")
		if err != nil {
			return nil, err
		}
		defer lock.Unlock()
		if bridge {
			task := &bridgeBoot{m: m, i: i, state: bridgeBootState{Round: newRound(), Step: "launch"}, forward: opt.Progress}
			task.publish()
			defer func() {
				if result != nil {
					result.TotalSeconds = time.Since(t0).Seconds()
				}
				task.finish(result, retErr)
			}()
			opt.bridgeBoot, opt.Progress, ownTask = task, task.progress, task
			ctx = context.WithValue(ctx, bridgeBootContextKey{}, task)
		} else {
			// what a task whose start was killed left behind
			m.clearBridgeBoot(i)
			lock.Unlock()
		}
	}
	if ownTask != nil && m.bridgeRecoveryPending(i) {
		opt.retrySnapshot, err = ownTask.resumeUpdate(ctx)
		if err != nil {
			if ctx.Err() != nil && m.bridgeRecoveryPending(i) && !m.installerXPending(i) && errs.DetailsOf(err)[errs.BridgeRecovery] == "" {
				return nil, bridgeRecoveryError(i, err, "")
			}
			return nil, err
		}
		if snap := opt.retrySnapshot; snap != nil && snap.RetryBoot {
			return m.confirmBridgeBoot(ctx, i, opt, snap)
		}
	}
	opt.bridgeMarker = bridge
	// A launch that is known to be followed by the bridge's install and cold boots only prepares the instance: it is
	// headless, and the window comes with the last boot (afterStartBridge).
	opt.launchHeadless = bridgePrepLaunch(opt, bridge, regularFile(bridgeMarker(m.Root, i)))
	if ownTask != nil {
		ownTask.prep = opt.launchHeadless
	}
	res, err := mm.start(ctx, inst, opt, t0)
	if err != nil {
		if opt.retrySnapshot != nil {
			return launchedResult(res), bridgeRecoveryError(i, err, "")
		}
		return launchedResult(res), err
	}
	if snap := opt.retrySnapshot; snap != nil {
		if !res.Launched || bridgeGuestIDHook(m, ctx, i, false) != snap.Previous {
			return nil, m.bridgePendingError(i)
		}
		if err := m.finishBridgeUpdate(i, snap.Previous); err != nil {
			return nil, bridgeRecoveryError(i, err, "")
		}
		snap.Payload = m.bridgePayloadID()
	}
	res.Warnings = col.Messages()
	if res.nextRestart {
		if opt.nextRestarted {
			return res, errs.New(errs.LaunchFailed, "重启后仍未找到 KernelSU 或 ModAVD 模块，请检查启动日志")
		}
		if m.bootStopped(i, res.qemu) {
			return nil, errBootStopped
		}
		opt.nextRestarted = true
		if forward := opt.Progress; forward != nil && !opt.creating {
			last := progressIme
			opt.Progress = func(ev Progress) {
				ev.Done = progressIme + (progressTotal-progressIme)*ev.Done/progressTotal
				if ev.Done > last {
					last = ev.Done
					forward(ev)
				}
			}
		}
		restarted, err := m.coldRestart(ctx, i, opt, &res.qemu)
		if restarted != nil {
			restarted.TotalSeconds = time.Since(t0).Seconds()
			restarted.Warnings = append(res.Warnings, restarted.Warnings...)
		}
		return restarted, err
	}
	res, err = m.afterStartBridge(ctx, i, opt, bridge, res)
	if res != nil && m.bootStopped(i, res.qemu) {
		return nil, errBootStopped
	}
	return res, err
}

// bridgePrepLaunch: a launch of this start (opt; bridge: Start wants the execution bridge; marker: its boot marker is
// there already) is headless although the caller asked for a window, because the bridge is surely installed after it,
// with a cold boot or two: the marker is not there yet (the instance never had the bridge: this launch places it), or
// the caller knows (bridgePrep). With the marker there, whether the guest has the bridge is only known once it runs,
// so that launch has the window as asked.
func bridgePrepLaunch(opt StartOptions, bridge, marker bool) bool {
	return bridge && opt.Window && (opt.bridgePrep || !marker)
}

// afterStartBridge is the end of Start (res: its boot, set up): the execution bridge's install or update, and the
// last boot with the window asked for when the instance runs headless after them.
func (m *Manager) afterStartBridge(ctx context.Context, i int, opt StartOptions, bridge bool,
	res *StartResult) (*StartResult, error) {
	var err error
	switch {
	// The execution bridge (bridge.go): its marker is there and the guest still runs the stock translator. After the
	// whole setup, because installing takes a cold boot or two; and only on a boot this start launched, never on a
	// running instance it adopted (someone may be playing on it: the install restarts adbd and boots it cold).
	case bridge && res.Launched && m.bridgePending(ctx, i):
		if opt.bridgeLocked {
			res, err = m.installBridge(ctx, i, opt, res, bridgeInstallRounds)
		} else {
			res, err = m.finishBridge(ctx, i, opt, res)
		}
	// The bridge is installed: its files are updated when they are not this package's payload (the package was updated
	// since), also only on a boot this start launched. `modavd bridge <i> install` (bridgeLocked) updates by itself.
	case bridge && res.Launched && !opt.bridgeLocked:
		res, err = m.updateBridge(ctx, i, opt, res)
	}
	if err != nil || res == nil {
		return res, err
	}
	// Asked for the window, and the instance runs headless after the prep boots (or after a prep launch with nothing
	// to install after all): one more cold boot, after a normal shutdown, gives it the window. A running instance
	// does not switch (StartOptions.Window), so this is never an adopt.
	if opt.Window && res.Launched && !res.launchWindow {
		if !opt.bridgeLocked {
			lock, err := m.lockBridgeOperation(i)
			if err != nil {
				return res, err
			}
			defer lock.Unlock()
		}
		m.Log.Infof("ModAVD 实例 %d 准备阶段无头开机已做完，关机后按要求带窗口开机", i)
		if err := opt.bridgeBoot.restart(); err != nil {
			return nil, err
		}
		r, err := m.bridgeRestart(ctx, i, StartOptions{Window: true, Timeout: opt.Timeout, Progress: opt.Progress,
			creating: opt.creating, bridgeBoot: opt.bridgeBoot, prefetchPackage: opt.prefetchPackage})
		if err != nil {
			return nil, errs.Wrap(errs.As(err).Code, err, fmt.Sprintf("实例 %d 准备完以后带窗口开机失败: %v", i, err))
		}
		r.Warnings = append(append([]string{}, res.Warnings...), r.Warnings...)
		// The orchestration owns the bridge lock. Retry on this fresh boot if the headless rounds left the
		// bridge pending. A successful install may need one more windowed cold boot to load the payload.
		if bridge && r.Launched && m.bridgePending(ctx, i) {
			r, err = m.installBridge(ctx, i, opt, r, 1)
			if err != nil {
				return r, err
			}
		}
		res = r
	}
	return res, nil
}

func (m *Manager) start(ctx context.Context, inst *avd.Instance, opt StartOptions, t0 time.Time) (*StartResult, error) {
	i := inst.Index
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = DefaultBootTimeout
	}
	// how long after qemu started a marker this start writes stays good (a long timeout_s gives a later deadline)
	window := setupMarkerWindow(timeout)
	prog := &progressor{fn: opt.Progress}
	var stopBefore bootRecord

	if opt.watchQemu != nil {
		startLock, err := m.watchStartLock(i)
		if err != nil {
			return nil, err
		}
		defer startLock.Unlock()
		stopBefore = m.readStoppedQemu(i)
	} else {
		startLock, err := m.lock(ctx, i, "start", startLockWait, "正由另一次启动开机或做开机后设置")
		if err != nil {
			return nil, err
		}
		defer startLock.Unlock()
		stopLock, err := m.lock(ctx, i, "stop", stopLockWait, "正在关机")
		if err != nil {
			return nil, err
		}
		// Stop may have canceled this creation after Start's entry check. Check
		// under its lock; the cancellation watcher need not have run yet.
		if opt.creating && m.createCanceled(i) {
			stopLock.Unlock()
			return nil, errs.New(errs.Canceled, "新建初始化已被关机打断")
		}
		stopBefore = m.readStoppedQemu(i)
		stopLock.Unlock()
	}
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	// Check under the start lock too: an update or an interrupted restore may
	// have published a pending record while we waited for another boot.
	if !opt.bridgeRecovery && opt.retrySnapshot == nil && opt.watchQemu == nil && !opt.installerXStockRecovery {
		if err := m.bridgePendingError(i); err != nil {
			return nil, err
		}
	}
	// the instance's modavd.toml, once for this start: the launch and the after-boot setup go by it
	settings := m.bootSettings(inst)
	newStop := func() bool {
		stop := m.readStoppedQemu(i)
		// Use the recorded process even before this start has observed QEMU.
		return stop != stopBefore && m.bootStopped(i, host.Process{PID: stop.QemuPID, Created: stop.QemuCreated})
	}

	var res *StartResult
	var launchedAt time.Time
	// marker: this boot's after-boot setup is owed (this call launched qemu, or adopts the qemu of a start that ended
	// before finishing it); its one-time parts then run as on a fresh boot. nil = an ordinary adopt.
	var marker *setupMarker
	var mode bootSetup
	var qemu host.Process
	earlyRestarted := false   // earlyGuestFixes restarted zygote during the boot
	var earlyMounted []string // the fixes earlyGuestFixes mounted during the boot
	// The boot screen over the emulator's window (overlay.go): started once, by the first point at which this start knows
	// it works on a boot that has a window; the guard that goes with it ends with the start.
	// The round of this attempt is in the setup marker or the setup record before the overlay is started (overlay.go).
	roundID := newRound()
	var overlay *overlayHandle
	if opt.bridgeBoot != nil {
		roundID, overlay = opt.bridgeBoot.state.Round, opt.bridgeBoot.overlay
	} else {
		defer func() { overlay.release() }()
		// this start's bar, under its round, for the boot screen and status (bootprogress.go); the task publishes its own.
		// What a start that was killed left is gone before anything of this one is shown.
		m.clearBootProgress(i)
		prog.pub = func(step string, done int) { m.publishBootProgress(i, roundID, step, done) }
		defer m.clearBootProgress(i)
	}
	prog.bootExpect = m.bootEstimate(i)
	if opt.creating {
		// create's own bar goes by the emulator log's milestones, and its CLI prints a line per event: the old pace
		prog.bootTick = bootReportInterval
	}
	watching := false
	coverNote := false // the new engine's missing boot screen was mentioned
	// The boot watch of the qemu is the one process that lives as long as it, so the layer that gives the windows back
	// when the overlay and this start are both gone: it is started with the overlay (and again, harmlessly, at the end).
	watchQemu := func(q host.Process) {
		if overlay != nil && !watching && q.PID != 0 && q.Created != 0 {
			watching = true
			m.startBootWatch(i, q)
		}
	}
	// roundPublished: the round is in the setup marker or the record. Without it (the write failed) this round has no boot
	// screen: an overlay could not tell its round from none, and a cover that nothing tracks must not take the keyboard.
	roundPublished := true
	coverWindow := func(windowed bool, q host.Process) {
		// The boot screen covers the window process's windows: the new engine's
		// window program is not covered in this version (ENGINE-DESIGN §7.7, B6).
		if windowed && inst.Engine == engine.Next {
			if !coverNote {
				coverNote = true
				m.Log.Warnf("新引擎第一版还没有开机遮罩，实例 %d 的窗口不会被遮住", i)
			}
			watchQemu(q)
			return
		}
		if windowed && overlay == nil {
			if !roundPublished {
				m.Log.Warnf("实例 %d 这一轮的标记写不进去，这次不起开机遮罩（开机照常进行）", i)
				return
			}
			overlay = m.startBootOverlay(i, roundID)
			if opt.bridgeBoot != nil {
				opt.bridgeBoot.overlay = overlay
			}
		}
		watchQemu(q)
	}
	// owed: errors from here on leave a boot whose setup the next start finishes
	owed := func(err error) error {
		if marker == nil {
			return err
		}
		return withSetupAdvice(err, setupAdvice(marker.until(), time.Now()))
	}
	onQemu := func(q host.Process) {
		watchQemu(q)
		if marker == nil {
			return
		}
		if marker.QemuPID == 0 && q.Created != 0 {
			marker.QemuPID, marker.QemuCreated = q.PID, q.Created
			// only a launched boot gets here (an owed marker has its qemu recorded already): count from qemu itself
			if started := q.StartedAt(); mode == setupLaunched && !started.IsZero() {
				marker.ValidUntil = started.Add(window).Unix()
			}
			marker.AliveMS = readyClockMS()
			m.writeSetupMarker(i, *marker)
		} else if now := readyClockMS(); heartbeatDue(marker.AliveMS, now) {
			// the boot wait says it is alive: what status waits for before the setup's own record exists (bootready.go)
			marker.AliveMS = now
			m.writeSetupMarker(i, *marker)
		}
	}
	// the data prefetch of the launch (dataprefetch.go) ends with this start, whichever way it ends
	endDataPrefetch := func() {}
	defer func() { endDataPrefetch() }()
	// A second round only when the qemu the first one adopted exited before Android was up (errAdoptedGone).
	for round := 1; ; round++ {
		res, launchedAt, marker, mode = &StartResult{}, time.Time{}, nil, setupAdopted
		var emulator, adopted *host.Process
		var bootLock *host.FileLock
		var adoptedAt time.Time
		stopSeen := false // a stop of this instance held its lock while this round waited for an adopted qemu
		p, running, err := startFindQemu(m, i)
		if err != nil {
			return nil, err
		}
		if running && opt.watchQemu == nil && m.guestShuttingDown(ctx, i) {
			var err error
			if p, running, err = m.waitShutdown(ctx, i, p, prog); err != nil {
				return nil, err
			}
		}
		// A boot watch and a late verification after a timeout can only adopt
		// the observed qemu. An intervening shutdown must not launch another one.
		only := opt.watchQemu
		if only == nil && opt.bridgeBoot != nil {
			only = opt.bridgeBoot.confirmQemu
		}
		if only != nil && (!running || p.PID != only.PID || p.Created != only.Created) {
			return nil, errs.Newf(errs.LaunchFailed, "实例 %d 的模拟器（pid %d）已不在运行", i, only.PID)
		}
		// no switch between window and headless while it runs (StartOptions.Window); when that cannot be told, it is
		// adopted as it runs
		if running && opt.watchQemu == nil {
			if windowed, known := m.qemuWindowedOf(i, p); known {
				if inst.Engine == engine.Next && opt.Window && !windowed {
					// The new engine's window is a separate program: it can be added to a
					// running headless instance, no restart needed.
					m.attachWindow(ctx, inst, p)
				} else if err := windowConflict(i, opt, windowed); err != nil {
					return nil, err
				}
			}
		}
		if running {
			m.Log.Infof("ModAVD 实例 %d 已在运行（pid %d）", i, p.PID)
			prog.emit("launch", fmt.Sprintf("实例 %d 已在运行（pid %d），不重新开机", i, p.PID), progressLaunch)
			adopted, adoptedAt = &p, time.Now()
			mk, ok := m.readSetupMarker(i)
			now := time.Now()
			switch use, stale := setupMarkerUse(mk, ok, p, now); {
			case use:
				m.Log.Infof("实例 %d 这次开机后的设置还没做完（拉起它的那次启动被取消或超时了），这次接着做完", i)
				if mk.QemuPID == 0 {
					// matched by its parent emulator.exe: from now on by qemu itself
					mk.QemuPID, mk.QemuCreated = p.PID, p.Created
				}
				if mk.ValidUntil == 0 {
					// written by an older modavd: keep the deadline it was just judged by, so the messages can name it
					mk.ValidUntil = mk.deadline(p).Unix()
				}
				// this start works on the boot now: what status waits for until the setup's record comes (bootready.go)
				mk.AliveMS = readyClockMS()
				mk.Round = roundID
				roundPublished = m.writeSetupMarker(i, mk) == nil
				marker = &mk
				mode = setupOwed
				windowed, known := m.qemuWindowedOf(i, p)
				coverWindow(known && windowed, p)
				if regularFile(mk.LogFile) {
					res.LogFile = mk.LogFile // exactly this boot's emulator log (the IME channel is read from it)
				}
			case stale:
				// this boot has run long enough to be in use; the interrupted start is long past
				why := "读不出这次开机的时间"
				if d := mk.deadline(p); !d.IsZero() {
					why = "接着做设置的期限 " + clockText(d, now) + " 已过"
				}
				m.Log.Infof("实例 %d 的开机设置标记已过期（%s），按已在运行的实例处理，客体库补丁等下次开机再挂", i, why)
				m.removeSetupMarker(i)
			default:
				// absent, unreadable or naming another process (that boot is over): an ordinary adopt
				m.removeSetupMarker(i)
			}
			if res.LogFile == "" {
				// the output of the emulator that runs it, when it was started into <root>\logs (by modavd or AUTO-MAS)
				res.LogFile = openLogFile(m.Root.LogsDir(), inst.Name+"-", ".log")
			}
		} else {
			if newStop() {
				return nil, errBootStopped
			}
			if opt.installerXStockRecovery && !m.installerXStockRecoveryReady(i) ||
				!opt.installerXStockRecovery && m.installerXPending(i) {
				return nil, installerXRecoveryError(i, "false", errInstallerXUnsafe)
			}
			// no qemu: a marker left here names a boot that is over
			m.removeSetupMarker(i)
			m.removeReady(i)
			if opt.bridgeMarker {
				// the execution bridge (bridge.go): an instance about to be launched boots writable already, so the
				// install after the setup needs one cold boot fewer
				if err := writeBridgeMarker(m.Root, i); err != nil {
					m.Log.Warnf("实例 %d 没放上执行桥的开机标记: %v", i, err)
				}
			}
			launchWindow := opt.Window && !opt.launchHeadless
			if !launchWindow {
				// No engine is running here, so a window record on disk is the last boot's. The
				// window program can finish the shutdown itself, without the manager's cleanup,
				// and a headless boot writes no new record: the boot poll would take the old one
				// for this round's close and cancel the start.
				m.removeWindowRecord(i)
			}
			if opt.launchHeadless {
				m.Log.Infof("ModAVD 实例 %d 开机后要装 arm64 执行桥（要冷启动一到两次）：准备阶段无头开机，装好后再带窗口开机", i)
			}
			m.warnStaleScreenshotShm(i)
			plan, err := m.prepareLaunch(ctx, inst, settings, launchWindow, opt.kernelSURamdisk)
			if err != nil {
				return nil, err
			}
			if err := plan.addNextBridgeBootArgs(inst, opt.bridgeMarker, &settings); err != nil {
				return nil, err
			}
			if opt.retrySnapshot != nil {
				res.bridgeSnapshot = opt.retrySnapshot
			} else if opt.bridgeMarker && opt.bridgeBoot != nil && regularFile(filepath.Join(inst.Dir, "system.img.qcow2")) {
				res.bridgeSnapshot = opt.bridgeBoot.prepareBackup(ctx)
			}
			if err := ctxErr(ctx); err != nil {
				return nil, err
			}
			if newStop() {
				return nil, errBootStopped
			}
			// From here until Android has booted no modavd process re-registers it with the private server: the
			// emulator registers itself at the end of its boot (status polls would otherwise wait 5 s and warn).
			if bootLock, err = m.lock(ctx, i, "boot", bootLockWait, "正在开机"); err != nil {
				return nil, err
			}
			m.startDiagnosticArchive(i)
			// the data disk's start into the host's file cache while qemu starts (dataprefetch.go): not waited for
			endDataPrefetch()
			endDataPrefetch = m.startDataPrefetch(ctx, inst, settings)
			p, err := m.startEmulator(ctx, i, plan, newStop, host.StartOrphan)
			if err != nil {
				bootLock.Unlock()
				return nil, err
			}
			launchedAt = time.Now()
			emulator = &p
			res.Launched = true
			res.launcher = p
			res.launchWindow = launchWindow
			mode = setupLaunched
			res.LogFile = plan.logPath
			// written before qemu shows up (a cancel may come first): until then it names qemu by its parent
			// emulator.exe, and the deadline counts from the launch (qemu starts right after it; onQemu moves it to
			// qemu's own start). Before the overlay: the round is published first.
			marker = &setupMarker{EmulatorPID: p.PID, EmulatorCreated: p.Created, LogFile: plan.logPath,
				Orientation: inst.Orientation(), ValidUntil: launchedAt.Add(window).Unix(), AliveMS: readyClockMS(), Round: roundID}
			roundPublished = m.writeSetupMarker(i, *marker) == nil
			coverWindow(launchWindow, host.Process{})
			if launchWindow && inst.Engine == engine.Next {
				// The engine is headless; the window is the manager's own program. Not waited
				// for: the boot goes on whether it starts or not (a failure is only a warning).
				m.startWindowProgram(ctx, inst, p)
			}
			prog.emit("launch", fmt.Sprintf("实例 %d 的模拟器已拉起（pid %d），等安卓开机", i, p.PID), progressLaunch)
		}

		// A launched boot of an instance set up before mounts the guest library fixes while it boots; the
		// first boot of a new one leaves them to afterBoot (system_server's very first start is not cut short).
		waitCtx, cancelWait := context.WithCancelCause(ctx)
		var observed host.Process
		observe := func(q host.Process) {
			changed := q.PID != 0 && q.Created != 0 && (observed.PID == 0 || differentBootProcess(observed, q))
			if q.PID != 0 && q.Created != 0 {
				// What this round has seen, so that an error still names the boot it launched.
				res.qemu = q
			}
			if changed && opt.bridgeRecovery {
				opt.bridgeBoot.keepCloseEvent(q)
			}
			onQemu(q)
			if changed {
				observed = q
				m.watchBootProcess(waitCtx, i, q, cancelWait, false)
			}
		}
		var early func() bool
		if spec, _ := engine.For(inst.Engine); mode == setupLaunched && m.initialized(i) && spec.Features.GuestLibPatches {
			early = func() bool {
				done, restarted, mounted := m.earlyGuestFixes(waitCtx, inst, settings, prog)
				earlyRestarted = earlyRestarted || restarted
				earlyMounted = append(earlyMounted, mounted...)
				return done
			}
		}
		qemu, err = m.waitBoot(waitCtx, i, timeout, emulator, adopted, res.LogFile, prog, observe, &stopSeen, early)
		closing := err == errBootClosing || context.Cause(waitCtx) == errBootClosing || m.bootWindowClosingFor(i, observed)
		// The stop can finish before we first see QEMU or before the OS is done tearing down the process.
		stopped := err == errBootStopped || context.Cause(waitCtx) == errBootStopped || newStop()
		cancelWait(nil)
		bootLock.Unlock()
		if stopped {
			return launchedResult(res), errBootStopped
		}
		if closing {
			m.removeSetupMarker(i)
			return launchedResult(res), errBootClosing
		}
		if err == nil {
			break
		}
		if relaunchAfterAdoptedGone(round, only != nil, err, time.Since(adoptedAt), stopSeen) {
			// Most likely a guest that was powering off and no longer answered adb, so guestShuttingDown could not
			// tell: boot the instance as asked. Its setup marker, if any, names a boot that is over now.
			m.Log.Infof("ModAVD 实例 %d 接管的模拟器（pid %d）没等安卓开机完成就退出了（多半是正在关机），重新开机",
				i, adopted.PID)
			continue
		}
		return launchedResult(res), m.startFailure(ctx, i, owed(err), string(StatusStarting))
	}
	res.qemu = qemu
	if res.Launched {
		res.BootSeconds = time.Since(launchedAt).Seconds()
		if !opt.creating {
			// the estimate of the next boot waits (a new instance's first boots do the first-boot work: not counted)
			m.recordBootSeconds(i, res.BootSeconds)
		}
		prog.emit("boot", fmt.Sprintf("实例 %d 安卓已开机（%.1f 秒）", i, res.BootSeconds), progressBooted)
	} else {
		prog.emit("boot", fmt.Sprintf("实例 %d 安卓已开机", i), progressBooted)
	}

	// This context covers one boot. A bridge restart afterwards has its own
	// setup and keeps the caller's original context.
	startCtx := ctx
	ctx, cancelSetup := context.WithCancelCause(ctx)
	defer cancelSetup(nil)
	waitedQemu := qemu
	m.watchBootProcess(ctx, i, waitedQemu, cancelSetup, true)
	exited := func() error {
		m.removeSetupMarker(i)
		return errs.Newf(errs.LaunchFailed, "ModAVD 实例 %d 在开机后设置期间退出了（模拟器 pid %d）：%s", i,
			qemu.PID, orText(logTail(res.LogFile, 8), "日志见 "+m.Root.LogsDir()))
	}
	setupStopped := func() error {
		if context.Cause(ctx) == errBootStopped || newStop() {
			return errBootStopped
		}
		if context.Cause(ctx) == errBootClosing || m.bootWindowClosingFor(i, qemu) {
			m.removeSetupMarker(i)
			return errBootClosing
		}
		if qemu.PID != 0 && !qemu.Alive() {
			return exited()
		}
		return nil
	}
	if stopped := setupStopped(); stopped != nil {
		return launchedResult(res), stopped
	}

	// The guest boot this start sets up (bootRecord, written once the setup is done). An adopted qemu whose record
	// names another boot_id has had its guest reboot on its own since a start (or the boot watch) set it up: that
	// boot is owed its setup like one whose start was interrupted, with a marker of its own.
	_, bootID, _ := m.guestBoot(ctx, i, true)
	previous, _ := m.readBootRecord(i)
	// An edit to modavd.toml cannot change the ramdisk of a running QEMU.
	if inst.NextPlay() && mode != setupLaunched && previous.names(qemu) {
		if previous.NextRootOff {
			settings.NextKernelSU = "off"
		} else {
			settings.NextKernelSU = "on"
		}
	}
	rebooted := previous.guestRebooted(qemu, bootID)
	if mode == setupAdopted && rebooted {
		m.Log.Infof("实例 %d 的客体在模拟器没退出时自己重启过（boot_id %s → %s），这次开机后的设置按没做处理", i,
			shortBootID(previous.BootID), shortBootID(bootID))
		mode = setupOwed
		windowed, known := m.qemuWindowedOf(i, qemu)
		marker = &setupMarker{QemuPID: qemu.PID, QemuCreated: qemu.Created, LogFile: res.LogFile,
			ValidUntil: time.Now().Add(SetupMarkerGrace).Unix(), AliveMS: readyClockMS(), Round: roundID}
		roundPublished = m.writeSetupMarker(i, *marker) == nil
		// the record of the boot before names this same qemu and is done: it is of another round, and is taken away
		// before the overlay is started anyway
		m.removeReady(i)
		coverWindow(known && windowed, qemu)
	}

	// A boot this start sets up is "starting" for status until that is done (bootready.go); an adopt that owes
	// nothing only checks, and the instance stays online.
	// A take-over that finds it has real work to do (the first-boot setup, installing the host input method) starts
	// the record at that point (progressor.needReady).
	begin := func() *readyTracker { return m.beginReady(i, qemu, bootID, roundID) }
	if mode != setupAdopted || !m.initialized(i) {
		if mode == setupAdopted {
			// A failed first setup can be resumed even when another launcher started QEMU.
			marker = &setupMarker{QemuPID: qemu.PID, QemuCreated: qemu.Created, LogFile: res.LogFile,
				Orientation: inst.Orientation(), ValidUntil: time.Now().Add(SetupMarkerGrace).Unix(), AliveMS: readyClockMS(), Round: roundID}
			roundPublished = m.writeSetupMarker(i, *marker) == nil
		}
		prog.ready = begin()
		if prog.ready != nil && mode == setupAdopted {
			// a take-over that has the first-boot setup to do: the boot screen, after the record (a launched or owed boot has it
			// since before)
			windowed, known := m.qemuWindowedOf(i, qemu)
			coverWindow(known && windowed, qemu)
		}
	} else {
		// A take-over that finds real work to do (first-boot setup, installing the input method) on a boot with a window
		// gets the boot screen too, started after its record (a mere check shows nothing).
		prog.lazyReady = func() *readyTracker {
			t := begin()
			if t != nil {
				windowed, known := m.qemuWindowedOf(i, qemu)
				coverWindow(known && windowed, qemu)
			}
			return t
		}
	}
	defer func() { prog.ready.close() }()

	orientation := inst.Orientation()
	var owedUntil time.Time // the deadline the deferred-mount warning names
	if marker != nil {
		owedUntil = marker.until()
		if marker.Orientation != "" {
			orientation = marker.Orientation
		}
	}
	// This QEMU already finished a boot setup. Android keeps both the user's
	// rotation and the app policy across a guest-only reboot. A title-bar
	// click may have changed them since launch.
	if mode == setupOwed && previous.names(qemu) && marker.Orientation == "" {
		orientation = ""
	}
	if inst.Engine == engine.Next && mode == setupOwed && rebooted {
		mode = setupNextRebooted
	}
	ab, err := m.afterBoot(ctx, inst, settings, mode, orientation, owedUntil, res.LogFile, opt.prefetchPackage, prog)
	if stopped := setupStopped(); stopped != nil {
		return launchedResult(res), stopped
	}
	if err != nil {
		return launchedResult(res), m.startFailure(ctx, i, owed(err), unknownState)
	}
	if ab.nextRestart {
		res.nextRestart = true
		prog.emit("ksu-restart", fmt.Sprintf("实例 %d：已安装 KernelSU，正在关机再开机以启用模块", i), progressIme)
		return res, nil
	}
	if ab.LinkerAliasUnknown {
		// The linker64 alias mount was sent but not confirmed: the guest may have it. Reporting the instance as
		// ready would hide that, so this start ends as unknown; a retry checks again (a mount that is there reads
		// as mounted).
		return launchedResult(res), m.startFailure(ctx, i, errs.Newf(errs.Internal,
			"实例 %d 的 linker64 符号名补丁挂没挂上不确定（可能已经挂上）", i).
			WithAdvice("再运行一次 start 核对；还是不行就重启实例"), unknownState)
	}
	m.setupNextBridgeLists(ctx, inst, &settings, mode, opt, bootID)
	res.FirstBoot = ab.FirstBoot
	res.ZygoteRestarted = ab.ZygoteRestarted || earlyRestarted
	// what this boot mounted, the early pass and the setup pass together, a name at most once (the pass that did not
	// mount a fix reports it as already mounted, not as mounted again)
	seenFix := map[string]bool{}
	for _, name := range append(earlyMounted, ab.GuestFixes...) {
		if !seenFix[name] {
			seenFix[name] = true
			res.GuestFixes = append(res.GuestFixes, name)
		}
	}
	res.LogcatFile = ab.LogcatFile
	res.HostIME = ab.HostIME

	// The setup ran on adb alone, whose failures are only warnings: qemu may have gone meanwhile (a stop, which does
	// not wait for a start; a host GPU driver reset). Reporting online with the old PID would send the caller on to a
	// device that is not there; modavd has no watchdog that would correct it later (AUTO-MAS has).
	now, found, err := m.findQemu(i)
	if err != nil {
		return launchedResult(res), owed(err)
	}
	qemu, gone := qemuAfterSetup(qemu, now, found)
	if gone {
		if newStop() {
			return launchedResult(res), errBootStopped
		}
		if opt.bridgeRecovery && (context.Cause(ctx) == errBootClosing || m.bootWindowClosingFor(i, qemu)) {
			return launchedResult(res), errBootClosing
		}
		return launchedResult(res), exited()
	}
	if waitedQemu.PID == 0 || waitedQemu.Created == 0 {
		if opt.bridgeRecovery {
			opt.bridgeBoot.keepCloseEvent(qemu)
		}
		m.watchBootProcess(ctx, i, qemu, cancelSetup, true)
	}
	if !ab.SetupPending && !ab.LanguagePending {
		m.removeSetupMarker(i)
	}
	// Callers write to /sdcard right after start (10-31 measurements): it is not there yet at sys.boot_completed,
	// takes another 1–3 s to accept a new file after it is mounted, and the zygote restart of the guest library fixes
	// takes it
	// away again for about 7 s. The setup's lanes wait for it alongside, after those restarts (afterBoot); a serial
	// setup leaves it to here.
	sdcardReady := ab.SDCardReady
	if inst.Engine == engine.Next {
		// Not part of the new engine's first setup (ENGINE-DESIGN §3.3b): its
		// after-boot path does not touch /sdcard, so do not wait for it here.
		sdcardReady = true
	} else if !ab.SDCardChecked {
		prog.readySDCard()
		sdcardReady = m.waitSDCard(ctx, i)
	}
	if stopped := setupStopped(); stopped != nil {
		return launchedResult(res), stopped
	}
	if !sdcardReady {
		if err := ctxErr(ctx); err != nil {
			// cancelled in the middle of it: the setup is not done (no record of that, no boot record) and nobody does it now
			return launchedResult(res), m.startFailure(ctx, i, owed(err), unknownState)
		}
		m.Log.Warnf("实例 %d 开机后 /sdcard 在 %.0f 秒内一直写不进文件；先返回，稍后再写", i, sdcardMountWait.Seconds())
	}
	// The setup is done: status reports online from here, and the boot record below lets the boot watch register the
	// instance with the default adb server. A bridge task says starting first (bridgeboot.go): no online in between.
	opt.bridgeBoot.setUp()
	prog.ready.finish()
	res.SetupPending = ab.SetupPending
	res.LanguagePending = ab.LanguagePending
	// The boot read before the setup, so a guest that rebooted during it is set up again by the watch. Unknown (adb
	// failed): the old record stays, which at worst makes the watch set this boot up once more.
	if bootID != "" {
		m.writeBootRecord(i, bootRecord{QemuPID: qemu.PID, QemuCreated: qemu.Created, BootID: bootID, NextRootOff: inst.NextPlay() && settings.NextKernelSU == "off"})
	}
	// The boot watch re-runs a start after a guest-only reboot; the new engine's
	// first version does not use it (ENGINE-DESIGN §3.3b, to be verified on a device).
	if opt.watchQemu == nil && inst.Engine != engine.Next {
		m.startBootWatch(i, qemu)
	}
	// the setup is recorded as done: the boot screen gives the windows back within a look; not left to chance when this
	// start is about to return
	if opt.bridgeBoot == nil {
		overlay.confirm(overlayConfirmWait)
	}

	// the first-boot setup changed mas-avd.json (initialized, launcher, renderer): build the result from disk again.
	// An ordinary start is complete at ready, so use its caller's context.
	// A bridge update still has to verify the guest. Keep the close watcher
	// active while instanceInfo reads the native bridge property.
	if opt.bridgeRecovery {
		startCtx = ctx
	}
	if fresh, err := m.instance(i); err == nil {
		inst = fresh
	}
	booted := true
	res.Instance = m.instanceInfo(startCtx, inst, &qemu, &booted)
	if res.Instance.Busy == "starting" {
		// that start lock is ours, and this start is done
		res.Instance.Busy = ""
	}
	res.TotalSeconds = time.Since(t0).Seconds()
	res.qemu = qemu
	if opt.bridgeRecovery {
		if stopped := setupStopped(); stopped != nil {
			return launchedResult(res), stopped
		}
	} else if newStop() {
		return launchedResult(res), errBootStopped
	}
	prog.emit("done", fmt.Sprintf("实例 %d 已就绪（共 %.1f 秒）", i, res.TotalSeconds), progressTotal)
	return res, nil
}

// launchedResult is res when this call launched the emulator, nil otherwise. Only a call that launched a boot may
// hand its identity to a caller that shuts it down later; an adopt names a boot someone else started.
func launchedResult(res *StartResult) *StartResult {
	if res != nil && res.Launched {
		return res
	}
	return nil
}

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

// waitBoot polls sys.boot_completed every second until it is 1 (AUTO-MAS _wait_boot). An instance this call launched
// is not re-registered meanwhile (it has not registered with the private server yet, which is normal); an adopted
// one may have missed a server restart and is. Fails when the deadline passes, when emulator.exe has exited while
// no qemu is there, or when the adopted qemu is gone. onQemu, when set, is told the qemu process each time the scan
// finds it (the setup marker records it the first time). stopSeen, when set and a qemu was adopted, is set to true
// once a stop of this instance is seen holding its lock (relaunchAfterAdoptedGone). early, when set, runs each time
// adb answers before the boot has completed, until it returns true (earlyGuestFixes).
func (m *Manager) waitBoot(ctx context.Context, i int, timeout time.Duration, emulator, adopted *host.Process,
	logPath string, prog *progressor, onQemu func(host.Process), stopSeen *bool, early func() bool) (host.Process, error) {
	launched := emulator != nil
	// The new engine does not write the classic bootcompleted.ini: its boot is read
	// from sys.boot_completed alone (the getprop below), never from that file.
	nextEngine := false
	if k, ok := instanceEngine(m.Root, i); ok && k == engine.Next {
		nextEngine = true
	}
	started := time.Now()
	deadline := started.Add(timeout)
	tick := bootTickInterval
	if prog != nil && prog.bootTick > 0 {
		tick = prog.bootTick
	}
	nextTick, nextReport := started.Add(tick), started.Add(bootReportInterval)
	// booted: when the emulator was first seen to report Android booted; lastRegister: the last RegisterBooted try
	var booted, lastRegister time.Time
	wokeOnReport := false // the wait was cut short by bootcompleted.ini (see the sleep below)
	for {
		if err := ctxErr(ctx); err != nil {
			return host.Process{}, err
		}
		p, found, err := waitBootFindQemu(m, i)
		if err != nil {
			return host.Process{}, err
		}
		replaced := found && adopted != nil && differentBootProcess(*adopted, p)
		if replaced {
			found = false // neither register nor probe the replacement on the old boot's behalf
		}
		if found && onQemu != nil {
			// before the getprop, which may take seconds: a cancel then must find qemu already recorded
			onQemu(p)
		}
		answered := false
		if found {
			if m.bootStopped(i, p) {
				return host.Process{}, errBootStopped
			}
			if m.bootWindowClosingFor(i, p) {
				return host.Process{}, errBootClosing
			}
			var done bool
			done, answered = waitBootProbe(m, ctx, i, statusAdbTimeout, !launched)
			if context.Cause(ctx) == errBootStopped || m.bootStopped(i, p) {
				return host.Process{}, errBootStopped
			}
			if done {
				return p, nil
			}
			if answered && early != nil && early() {
				early = nil
				continue // ask getprop again right away
			}
		}
		if err := ctxErr(ctx); err != nil {
			return host.Process{}, err
		}
		// Android is up but adb does not answer: register the instance with a private server that came up (or was
		// restarted) after the emulator's own registration, and stop waiting once that has not helped for a while.
		if found {
			// (adb answering, only not booted yet, is the moment between the guest's report and the emulator's file)
			if booted.IsZero() && !answered && !nextEngine && emulatorReportedBoot(m.Root, i, p) {
				booted = time.Now()
				m.Log.Infof("实例 %d 的模拟器已报告安卓开机完成，等私有 adb 连上", i)
			}
			if !booted.IsZero() {
				if time.Since(lastRegister) >= bootRegisterEvery {
					lastRegister = time.Now()
					if registerBooted(ctx, m, i) {
						continue // ask getprop again right away
					}
				}
				if time.Since(booted) >= adbAfterBootWait {
					return host.Process{}, m.adbUnusableAfterBoot(i, booted)
				}
			}
		}
		if adopted != nil && stopSeen != nil && !*stopSeen && m.lockHeld(i, "stop") {
			*stopSeen = true
		}
		if adopted != nil && (replaced || !found && !adopted.Alive()) {
			return host.Process{}, errs.Wrap(errs.LaunchFailed, errAdoptedGone,
				fmt.Sprintf("ModAVD 实例 %d 的模拟器（pid %d）在等安卓开机时退出了", i, adopted.PID))
		}
		if !time.Now().Before(deadline) {
			if !booted.IsZero() {
				return host.Process{}, m.adbUnusableAfterBoot(i, booted)
			}
			return host.Process{}, bootTimeoutError(i, timeout, m.Root.LogsDir(), logPath)
		}
		if !found && emulator != nil && !emulator.Alive() {
			code := "未知"
			if c, ok := emulator.ExitCode(); ok {
				code = strconv.FormatUint(uint64(c), 10)
			}
			return host.Process{}, emulatorExitedError(i, code, logPath)
		}
		if now := time.Now(); !now.Before(nextTick) && prog != nil {
			// the bar by the instance's recent boot times (bootWaitDone), not by the timeout: moved when it grows, and the
			// wait is named at least every bootReportInterval
			elapsed := now.Sub(started)
			if done := bootWaitDone(elapsed, prog.bootExpect); done > prog.last || !now.Before(nextReport) {
				prog.emit("boot", fmt.Sprintf("实例 %d 等安卓开机，已 %.0f 秒", i, elapsed.Seconds()), done)
				nextReport = now.Add(bootReportInterval)
			}
			nextTick = now.Add(tick)
		}
		// the emulator writes bootcompleted.ini when the guest reports the boot done: asked again at once then, not up to
		// a poll later (half a second of every boot on average)
		// (once per boot: should getprop still say no, the polls go on at their pace)
		watch := !nextEngine && found && booted.IsZero() && !wokeOnReport
		if !sleepUntilReported(ctx, bootPollInterval, func() bool {
			if watch && emulatorReportedBoot(m.Root, i, p) {
				wokeOnReport = true
			}
			return wokeOnReport && watch
		}) {
			return host.Process{}, ctxErr(ctx)
		}
	}
}

// bootReportPoll: how often the boot wait looks at bootcompleted.ini between two polls (a stat, no adb).
var bootReportPoll = 100 * time.Millisecond

// sleepUntilReported sleeps d, or less once reported says yes (looked at every bootReportPoll); false when ctx ended.
func sleepUntilReported(ctx context.Context, d time.Duration, reported func() bool) bool {
	end := time.Now().Add(d)
	for {
		left := time.Until(end)
		if left <= 0 {
			return true
		}
		if !sleepOrDone(ctx, min(left, bootReportPoll)) {
			return false
		}
		if reported() {
			return true
		}
	}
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
var waitBootProbe = (*Manager).bootProbe

// registerBooted is adb's RegisterBooted for instance i (a variable for the tests).
var registerBooted = func(ctx context.Context, m *Manager, i int) bool {
	return m.ADB.RegisterBooted(ctx, m.Root.Ports().Serial(i))
}

// adbUnusableAfterBoot is the boot wait's error when Android has booted but adb never answered: says so, with the
// last line of the adb server's own log.
func (m *Manager) adbUnusableAfterBoot(i int, booted time.Time) error {
	msg := fmt.Sprintf("ModAVD 实例 %d 的安卓已经开好了（模拟器报告开机完成），但之后 %.0f 秒里私有 adb（端口 %d）一直用不了",
		i, time.Since(booted).Seconds(), m.Root.AdbServerPort())
	if last := adb.ServerLogLast(m.Root); last != "" {
		msg += "；adb 自己的日志最后一行：" + last
	}
	return errs.New(errs.Timeout, msg+"。日志见 "+m.Root.LogsDir())
}

var errBootClosing = errs.Wrap(errs.Canceled, context.Canceled, "已取消")
var errBootStopped = errs.WithDetail(errs.New(errs.Canceled, "开机被关机打断"), errs.Reason, "stopped")

// A managed shutdown or window-close request cancels both the boot probe and setup. An ordinary
// process exit during waitBoot follows its existing adoption/relaunch rules.
func (m *Manager) watchBootProcess(ctx context.Context, i int, q host.Process, cancel context.CancelCauseFunc, setup bool) {
	if q.PID == 0 || q.Created == 0 {
		return
	}
	go func() {
		for {
			if m.bootStopped(i, q) {
				cancel(errBootStopped)
				return
			}
			// The classic window's close event is cheap to poll here. The new engine's window
			// program is checked by the boot wait (once a second) and after qemu exits, not
			// four times a second.
			if k, ok := instanceEngine(m.Root, i); !ok || k != engine.Next {
				if bootWindowClosing(q) {
					cancel(errBootClosing)
					return
				}
			}
			if !q.Alive() {
				if setup {
					cancel(nil)
				}
				return
			}
			if !sleepOrDone(ctx, 250*time.Millisecond) {
				return
			}
		}
	}()
}

func differentBootProcess(old, now host.Process) bool {
	return old.PID != 0 && (old.PID != now.PID || old.Created != 0 && now.Created != 0 && old.Created != now.Created)
}

// A scan can supply a missing identity, but a replacement process cannot
// finish setup on behalf of the one that booted.
func qemuAfterSetup(old, now host.Process, found bool) (host.Process, bool) {
	if found {
		if differentBootProcess(old, now) {
			return old, true
		}
		if old.Created == 0 {
			return now, false
		}
	}
	return old, !old.Alive()
}

// errAdoptedGone is the cause of waitBoot's error when the qemu it adopted exited before Android was up.
var errAdoptedGone = errors.New("adopted qemu exited before boot completed")

// relaunchAfterAdoptedGone: the start boots the instance itself after the qemu it adopted exited before Android was
// up (err is errAdoptedGone). That is a guest which was powering off and no longer answered adb when the start looked
// (the window's ×, measured 11-02: adb goes about 1.3 s after the click, qemu 5–8 s), so only in the first round,
// never for the boot watch, only when the exit came within shutdownExitWait of the adopt, and only when no stop of
// this instance was seen meanwhile. A qemu adopted for longer, or ended by a stop (modavd stop, AUTO-MAS stopping a
// start it gave up on), was turned off on purpose: booting it again would overrule that.
func relaunchAfterAdoptedGone(round int, watch bool, err error, adoptedFor time.Duration, stopSeen bool) bool {
	return round == 1 && !watch && errors.Is(err, errAdoptedGone) && adoptedFor <= shutdownExitWait && !stopSeen
}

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
		return host.Process{}, false, errs.WithDetails(errs.Newf(errs.Busy, "ModAVD 实例 %d 正在关机，等了 %.0f 秒模拟器（pid %d）还没退出", i,
			shutdownExitWait.Seconds(), p.PID).WithAdvice(fmt.Sprintf("稍后再开机；一直关不掉的话先 modavd stop %d", i)), map[string]string{errs.Reason: "stopping"})
	}
	return m.findQemu(i)
}

// setupAdvice is added to the error of a start that ended after launching qemu (or adopting an unfinished boot). It
// names the marker's deadline (until; zero when unknown) as local time and the rules of the guest library fixes'
// zygote restart (owedMountGate), so nobody expects the next start to restart zygote under a running game or install, or to
// still finish the setup after the deadline (that start adopts the boot as an ordinary running instance).
func setupAdvice(until, now time.Time) string {
	const fix = "挂这些补丁要重启 zygote，只在前台没有应用、也没有安装正在进行时才挂（不然就留到之后再启动一次，或下次开机）"
	switch {
	case until.IsZero():
		return "模拟器没有关：再启动一次这个实例，就会接着做完这次开机后的设置，其中包括客体库补丁；" + fix
	case !now.Before(until):
		return "模拟器没有关；这次开机接着做设置的期限（" + clockText(until, now) + "）已过，客体库补丁等下次开机再挂"
	}
	return "模拟器没有关：在 " + clockText(until, now) + " 前再启动一次这个实例，就会接着做完这次开机后的设置，" +
		"过了这个时间客体库补丁就等下次开机再挂；" + fix
}

// clockText is t as local time for the messages: "15:04" on now's day, else with the date ("10 月 29 日 00:05"; a
// timeout_s near its maximum gives a deadline past midnight). Seconds are cut, so the time named is never later than
// t. "" for a zero t.
func clockText(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t, now = t.Local(), now.Local()
	if ty, tm, td := t.Date(); ty != now.Year() || tm != now.Month() || td != now.Day() {
		return fmt.Sprintf("%d 月 %d 日 %s", int(tm), td, t.Format("15:04"))
	}
	return t.Format("15:04")
}

// withSetupAdvice adds advice (setupAdvice) to err (a copy; the cause is kept). Not for LaunchFailed and
// InsufficientMemory: the emulator is gone.
func withSetupAdvice(err error, advice string) error {
	e := errs.As(err)
	if e == nil || e.Code == errs.LaunchFailed || e.Code == errs.InsufficientMemory {
		return err
	}
	c := *e
	if c.Advice == "" {
		c.Advice = advice
	} else {
		c.Advice += "；" + advice
	}
	return &c
}

// setupMarker is the content of setupMarkerPath: the boot whose after-boot setup is not finished. Written as soon
// as emulator.exe runs (qemu is not there yet, and a cancel can come first), completed with qemu once the boot wait
// finds it. Process identity is PID plus creation time, so a reused PID never matches.
type setupMarker struct {
	QemuPID         uint32 `json:"qemu_pid,omitempty"`
	QemuCreated     uint64 `json:"qemu_created,omitempty"`
	EmulatorPID     uint32 `json:"emulator_pid,omitempty"`
	EmulatorCreated uint64 `json:"emulator_created,omitempty"`
	LogFile         string `json:"log_file,omitempty"`         // the emulator output of that boot
	ClickedRotation *int   `json:"clicked_rotation,omitempty"` // Android quarter-turn supplied by the title bar
	Orientation     string `json:"orientation,omitempty"`      // launch setting; config.ini may already describe the next boot
	// ValidUntil (Unix seconds) is the deadline set by the start that launched the boot: qemu's start plus
	// setupMarkerWindow of that start's boot timeout. 0 in markers of an older modavd (SetupMarkerMaxAge then).
	ValidUntil int64 `json:"valid_until,omitempty"`
	// AliveMS (host.MonotonicMS): the last time a start working on this boot said so (written at the launch or the take-over
	// and refreshed during the boot wait). While no ready record of the boot exists, the marker holds status at starting
	// only for bootSetupCap after it (bootready.go). 0: not held.
	AliveMS int64 `json:"alive_ms,omitempty"`
	// Round: the start attempt that works on this boot (overlay.go, "The round"); written before that start's boot screen is
	// started. Status reads the setup record of this round only while that start holds the lock.
	Round string `json:"round,omitempty"`
}

// until is ValidUntil as a time; zero when unset.
func (s setupMarker) until() time.Time {
	if s.ValidUntil == 0 {
		return time.Time{}
	}
	return time.Unix(s.ValidUntil, 0)
}

// deadline is when this marker stops being picked up for q's boot: ValidUntil, else (an older marker)
// SetupMarkerMaxAge after q started; zero when neither is known.
func (s setupMarker) deadline(q host.Process) time.Time {
	if u := s.until(); !u.IsZero() {
		return u
	}
	if started := q.StartedAt(); !started.IsZero() {
		return started.Add(SetupMarkerMaxAge)
	}
	return time.Time{}
}

// matches: q is the qemu process of the boot this marker names. Recorded qemu: same PID and creation time. Only the
// emulator.exe recorded: q is its child (emulator.exe waits for the qemu it starts) and not older than it.
func (s setupMarker) matches(q host.Process) bool {
	if q.PID == 0 || q.Created == 0 {
		return false
	}
	if s.QemuPID != 0 {
		return s.QemuPID == q.PID && s.QemuCreated == q.Created
	}
	return s.EmulatorPID != 0 && s.EmulatorCreated != 0 && q.PPID == s.EmulatorPID && q.Created >= s.EmulatorCreated
}

// SetupMarkerGrace is what a marker's deadline gives on top of the boot timeout of the start that wrote it: the
// after-boot setup plus time to call start again. A boot older than that has most likely been put to use (a game
// launched by AUTO-MAS, a user in the window), whatever the marker says.
const SetupMarkerGrace = 10 * time.Minute

// SetupMarkerMaxAge is the window of a start with the default boot timeout, and the fallback for markers without
// ValidUntil (written by an older modavd, which always used it).
const SetupMarkerMaxAge = DefaultBootTimeout + SetupMarkerGrace

// setupMarkerWindow is how long after qemu started the marker of a start with this boot timeout is picked up. A
// start with a longer timeout gives up later, so its marker has to last longer too (with a fixed 15 minutes a 30
// minute timeout_s would leave a marker that is stale before the start that wrote it has even timed out); a shorter
// one keeps the default window, so a quick timeout does not take away the time to call start again.
func setupMarkerWindow(timeout time.Duration) time.Duration {
	return max(timeout, DefaultBootTimeout) + SetupMarkerGrace
}

// setupMarkerUse decides what an adopting start does with the marker it read (ok=false: none). use: the marker names
// q's boot and now is before its deadline (setupMarker.deadline), so the setup is finished as on a fresh boot.
// stale: it names q's boot but the deadline has passed (or is unknown); it is deleted then, like a marker of another
// boot.
func setupMarkerUse(mk setupMarker, ok bool, q host.Process, now time.Time) (use, stale bool) {
	if !ok || !mk.matches(q) {
		return false, false
	}
	until := mk.deadline(q)
	if until.IsZero() || !now.Before(until) {
		return false, true
	}
	return true, false
}

// readSetupMarker reads the marker of instance i; ok=false when there is none or it cannot be parsed (a torn write
// counts as none: the start that wrote it cannot be matched any more).
func (m *Manager) readSetupMarker(i int) (setupMarker, bool) {
	var s setupMarker
	b, err := os.ReadFile(m.setupMarkerPath(i))
	if err != nil || json.Unmarshal(b, &s) != nil {
		return setupMarker{}, false
	}
	return s, s.QemuPID != 0 || s.EmulatorPID != 0
}

// setupMarkerWrite stores the marker file (a variable: the tests make it fail).
var setupMarkerWrite = writeFileReplace

// writeSetupMarker replaces the marker under the start lock (temp file + rename). A failure costs only the "finish it next time" path: a warning.
func (m *Manager) writeSetupMarker(i int, s setupMarker) error {
	lock, err := m.Root.LockInstanceConfig(i)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	// A heartbeat or PID update may have started before the click.
	if old, ok := m.readSetupMarker(i); ok && old.ClickedRotation != nil {
		sameQemu := s.QemuPID != 0 && s.QemuPID == old.QemuPID && s.QemuCreated == old.QemuCreated
		sameLauncher := s.EmulatorPID != 0 && s.EmulatorPID == old.EmulatorPID && s.EmulatorCreated == old.EmulatorCreated
		if sameQemu || sameLauncher {
			s.Orientation, s.ClickedRotation = old.Orientation, old.ClickedRotation
		}
	}
	return m.writeSetupMarkerLocked(i, s)
}

func (m *Manager) writeSetupMarkerLocked(i int, s setupMarker) error {
	b, err := json.Marshal(s)
	if err == nil {
		err = setupMarkerWrite(m.setupMarkerPath(i), b, strconv.Itoa(os.Getpid()))
	}
	if err != nil {
		m.Log.Warnf("实例 %d 记不下「这次开机后的设置还没做完」（%v）：这次启动要是被打断，再启动一次补不上客体库补丁", i, err)
	}
	return err
}

// removeSetupMarker deletes the marker of instance i. A marker left behind after a finished setup would make the
// next start of this boot run the one-time parts again (harmless while the guest library fixes are mounted: the
// script finds the mounts; otherwise only with no app in the foreground, no install running and before its deadline), so a failure
// is a warning.
func (m *Manager) removeSetupMarker(i int) {
	lock, err := m.Root.LockInstanceConfig(i)
	if err != nil {
		m.Log.Warnf("实例 %d 删不掉开机设置标记 %s: %v", i, m.setupMarkerPath(i), err)
		return
	}
	defer lock.Unlock()
	path := m.setupMarkerPath(i)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.Log.Warnf("实例 %d 删不掉开机设置标记 %s: %v", i, path, err)
	}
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
