package emu

// Guest-only reboots. `adb reboot`, Restart in the guest's power menu or a guest kernel panic restart Android inside
// the same qemu process. The per-boot tuning of afterBoot goes with the old kernel (dirty writeback back to the
// kernel's 3000 / 500, no ARM translation cpuinfo binding, no Vulkan fix mount, no fastpath / idlepoll daemons, the
// logcat capture ends), and modavd, which has no long-running process of its own, would not notice: afterBoot runs
// only in Start.
//
// So a start that finishes records the boot it set up (bootRecord: the qemu process and the guest kernel's boot_id,
// a new random UUID at every kernel boot) and leaves a boot watch: this executable again, detached like the emulator
// (`<exe> __bootwatch <root> <i> <qemu pid> <qemu created>`), living exactly as long as that qemu process. Every
// bootWatchInterval it compares the booted guest's boot_id with the record; another one means the guest rebooted under
// the same qemu, and the watch runs the start of an adopted instance on it (Start with StartOptions.watchQemu). That
// start sees the same mismatch and treats the boot as owed (setupOwed): the per-boot steps run again and the Vulkan
// fix is mounted while nobody uses the guest (owedMountGate). The one-time first-boot setup is not repeated
// (mas-avd.json initialized).
//
// The watch never waits: while another start or a stop runs it looks again at the next tick, and a start that sets up
// a boot writes its record, so a boot is never set up twice. Its messages go to <root>\logs\modavd-bootwatch.log (one
// JSON object per line, as `--json` on stderr).
//
// Being the one process that lives as long as the emulator, the watch also writes the emulator's memory to that log
// at start, on a large change and at least every ten minutes (watchMemory); in the first half hour after the emulator
// started, every minute, with what tells whether the computer ran short of memory (bootwatch_pressure.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/errs"
	"modavd/internal/host"
	"modavd/internal/hostmem"
	"modavd/internal/logx"
	"modavd/internal/root"
)

// BootWatchArg is the hidden subcommand both executables route to RunBootWatch.
const BootWatchArg = "__bootwatch"

// bootWatchInterval: how often the watch reads the guest's boot_id (one adb shell). A game started within this long
// after a guest reboot may still meet the kernel defaults. A variable for tests.
var bootWatchInterval = 5 * time.Second

const (
	bootWatchLogName = "modavd-bootwatch.log"
	// bootWatchLogMax: past this a watch about to start moves the log to .1 (one backup).
	bootWatchLogMax = 4 << 20
	// guestBootTimeout bounds the one adb shell of guestBoot.
	guestBootTimeout = statusAdbTimeout
	// bootWatchReregisterAfter: a guest-only reboot takes the instance off the private server for about a second, and
	// the emulator registers it again itself (10-29: offline, gone, offline, device 13 s after `adb reboot`); a
	// re-registration then only races it and warns. A server that was restarted has lost the instance for good: the
	// watch registers it again (which also restarts the logcat capture) once it has been missing this long, and then
	// at most this often. When the watch can tell that the server was restarted (ModAVD/ModAVD#292: a program ended
	// every adb.exe by name), it registers the instance at once instead (see tick).
	bootWatchReregisterAfter = 30 * time.Second
)

// guestBootScript prints sys.boot_completed and the guest kernel's boot_id; both readable without root.
const guestBootScript = "getprop sys.boot_completed; cat /proc/sys/kernel/random/boot_id"

// guestBootRead, when a test sets it, replaces the adb shell behind guestBoot.
var guestBootRead func(i int, reregister bool) (booted bool, bootID string, missing bool)

// guestBoot: whether Android has booted, and the kernel's boot_id ("" when it cannot be read). reregister as
// adb.RunOptions; missing: the private server does not know the instance (in the end, after any re-registration).
func (m *Manager) guestBoot(ctx context.Context, i int, reregister bool) (booted bool, bootID string, missing bool) {
	if guestBootRead != nil {
		return guestBootRead(i, reregister)
	}
	serial := m.Root.Ports().Serial(i)
	res := m.ADB.Run(ctx, adb.RunOptions{Serial: serial, Timeout: guestBootTimeout, Reregister: reregister}, "shell",
		guestBootScript)
	booted, bootID = parseGuestBoot(res.Out)
	return booted, bootID, res.Code != 0 && adb.DeviceMissing(serial, res.Out)
}

// parseGuestBoot reads guestBootScript's output: booted when its first line is "1" (getprop prints an empty line for
// an unset property), bootID the first line that is a UUID. adb's error texts give neither.
func parseGuestBoot(out string) (booted bool, bootID string) {
	lines := outputLines(out)
	for k, line := range lines {
		line = strings.TrimSpace(line)
		if k == 0 && line == "1" {
			booted = true
		}
		if bootID == "" && isUUID(line) {
			bootID = strings.ToLower(line)
		}
	}
	return booted, bootID
}

// isUUID: 8-4-4-4-12 hex digits.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for k, r := range s {
		switch k {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f' || 'A' <= r && r <= 'F') {
				return false
			}
		}
	}
	return true
}

// bootRecord is the content of bootRecordPath: the boot a finished start set up, i.e. its qemu process (PID +
// creation time) and the guest kernel's boot_id read right after Android had booted.
type bootRecord struct {
	QemuPID     uint32 `json:"qemu_pid"`
	QemuCreated uint64 `json:"qemu_created"`
	BootID      string `json:"boot_id"`
}

// names: q is the qemu process this record was written for.
func (r bootRecord) names(q host.Process) bool {
	return r.QemuPID != 0 && r.QemuCreated != 0 && r.QemuPID == q.PID && r.QemuCreated == q.Created
}

// guestRebooted: the record names q and the guest now runs another kernel boot (bootID; "" = unknown, no reboot).
func (r bootRecord) guestRebooted(q host.Process, bootID string) bool {
	return r.names(q) && r.BootID != "" && bootID != "" && bootID != r.BootID
}

// bootRecordPath is <root>\avd\.mas_<i>.boot.
func (m *Manager) bootRecordPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".boot")
}

// readBootRecord: ok=false when there is none or it cannot be parsed.
func (m *Manager) readBootRecord(i int) (bootRecord, bool) {
	var r bootRecord
	b, err := os.ReadFile(m.bootRecordPath(i))
	if err != nil || json.Unmarshal(b, &r) != nil {
		return bootRecord{}, false
	}
	return r, r.QemuPID != 0
}

// writeBootRecord replaces the record (temp file + rename). A failure is a warning: a guest-only reboot of this boot
// is then not noticed (or the next start sets the boot up as already running).
func (m *Manager) writeBootRecord(i int, r bootRecord) {
	b, err := json.Marshal(r)
	if err == nil {
		err = writeFileReplace(m.bootRecordPath(i), b, strconv.Itoa(os.Getpid()))
	}
	if err != nil {
		m.Log.Warnf("实例 %d 记不下这次开机的客体 boot_id（%v）：客体自己重启后不会自动补做开机调优", i, err)
	}
}

// shortBootID is the first block of a boot_id, for the messages.
func shortBootID(id string) string {
	if k := strings.IndexByte(id, '-'); k > 0 {
		return id[:k]
	}
	return orText(id, "?")
}

// bootWatchArgv is the watch's command line: this executable with BootWatchArg (tests replace it).
var bootWatchArgv = func(rootDir string, i int, q host.Process) ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return []string{exe, BootWatchArg, rootDir, strconv.Itoa(i), strconv.FormatUint(uint64(q.PID), 10),
		strconv.FormatUint(q.Created, 10)}, nil
}

// startBootWatch starts the boot watch of qemu q (RunBootWatch), detached and out of our process tree, unless one runs
// for this instance already (its lock is held: the watch of this same qemu, since a watch ends with its qemu). A
// failure is a warning.
func (m *Manager) startBootWatch(i int, q host.Process) {
	if m.lockHeld(i, "watch") {
		return
	}
	argv, err := bootWatchArgv(m.Root.Dir, i, q)
	if err == nil {
		logPath := filepath.Join(m.Root.LogsDir(), bootWatchLogName)
		rotateLog(logPath, bootWatchLogMax)
		var p host.Process
		if p, err = host.StartOrphan(argv[0], argv[1:], host.StartOptions{OutputPath: logPath}); err == nil {
			m.Log.Debugf("实例 %d 开机守护已起（pid %d，日志 %s）", i, p.PID, logPath)
			return
		}
	}
	m.Log.Warnf("实例 %d 开机守护没起来（客体自己重启后不会自动补做开机调优，要再 start 一次）: %v", i, err)
}

// rotateLog moves path to path.1 once it reaches max bytes. A rename that fails (another watch has the file open)
// is tried again at the next start.
func rotateLog(path string, max int64) {
	if st, err := os.Stat(path); err == nil && st.Size() >= max {
		os.Rename(path, path+".1")
	}
}

// RunBootWatch is `<exe> __bootwatch <root> <i> <qemu pid> <qemu created>` (see the comment at the top of this file),
// started by startBootWatch. It holds <root>\avd\.mas_<i>.watch.lock for its whole life (a second watch of the
// instance exits at once) and returns when that qemu process exits. Messages go to w (stderr: the watch log). Returns
// the exit code.
func RunBootWatch(args []string, w io.Writer) int {
	log := logx.NewFields(logx.JSONFieldSink(w, logx.Info))
	if len(args) != 4 {
		log.Errorf("开机守护的参数不对: %q", args)
		return 2
	}
	i, err1 := strconv.Atoi(args[1])
	pid, err2 := strconv.ParseUint(args[2], 10, 32)
	created, err3 := strconv.ParseUint(args[3], 10, 64)
	if err := errors.Join(err1, err2, err3); err != nil || !root.ValidIndex(i) || pid == 0 || created == 0 {
		log.Errorf("开机守护的参数不对: %q", args)
		return 2
	}
	r, err := root.New(args[0])
	if err != nil {
		log.Errorf("开机守护找不到根目录 %s: %v", args[0], err)
		return errs.ExitCode(err)
	}
	// the emulator's re-registration and logcat capture start detached processes through this executable too
	if exe, err := os.Executable(); err == nil {
		host.SetOrphanHelper(exe)
	}
	m := New(r, log)
	q := host.Process{PID: uint32(pid), Created: created}

	l, free, err := host.TryLock(m.lockPath(i, "watch"))
	if err != nil {
		log.Errorf("实例 %d 开机守护的锁文件打不开: %v", i, err)
		return 1
	}
	if !free {
		return 0 // the watch of this qemu runs already
	}
	defer l.Unlock()
	if !q.Alive() {
		return 0
	}
	// who this watch is and which qemu it is for: what the boot screen looks at before it disables the emulator's windows
	// (it only does when the watch that gives them back if everything else is gone is there)
	if me, ok := host.FindProcess(uint32(os.Getpid())); ok {
		m.writeWatchInfo(i, watchInfo{QemuPID: q.PID, QemuCreated: q.Created, WatchPID: me.PID, WatchCreated: me.Created})
		defer m.removeWatchInfo(i, me)
	}
	log.Infof("实例 %d 开机守护已起（qemu pid %d）：客体自己重启后补做开机后调优", i, q.PID)
	watch := &bootWatch{m: m, i: i, q: q, probe: &hostProbe{}}
	// Canceled as soon as qemu exits: a set-up the watch started after a guest reboot holds the start lock and would
	// otherwise wait out its adb timeouts against a gone guest (10-29: about 110 s after a stop), refusing delete and
	// start of the instance meanwhile.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for !q.Wait(time.Second) {
			if ctx.Err() != nil {
				return
			}
		}
		cancel()
	}()
	hostDone := make(chan struct{})
	go func() {
		defer close(hostDone)
		watch.watchHost(ctx)
	}()
	memoryDone := make(chan struct{})
	go func() {
		defer close(memoryDone)
		if runtime.GOOS != "windows" {
			return // these counters are not implemented on other hosts
		}
		defer watch.probe.close()
		if ctx.Err() == nil {
			watch.logMemory(time.Now())
		}
		// Start the timer after the first read, so its tenth tick is not just before that sample's ten-minute mark.
		ticker := time.NewTicker(bootWatchMemorySampleInterval)
		defer ticker.Stop()
		watch.watchMemory(ctx, ticker.C)
	}()
	shareDone := make(chan struct{})
	go func() {
		defer close(shareDone)
		ticker := time.NewTicker(bootWatchShareInterval)
		defer ticker.Stop()
		watch.shareDefaultAdb(ctx, ticker.C)
	}()
	scriptDone := make(chan struct{})
	go func() {
		defer close(scriptDone)
		ticker := time.NewTicker(bootWatchInterval)
		defer ticker.Stop()
		watch.watchScriptServer(ctx, ticker.C)
	}()
	// The layer of the boot screen (overlay.go) that does not depend on any other process being alive: windows an overlay
	// disabled and left behind are given back within a second or so, with nobody asking for the status.
	overlayDone := make(chan struct{})
	go func() {
		defer close(overlayDone)
		watch.watchOverlayMarks(ctx, overlayWatchRecoverEvery)
	}()
	for !q.Wait(bootWatchInterval) {
		watch.tick(ctx, time.Now())
	}
	cancel()
	<-shareDone
	<-scriptDone
	<-overlayDone
	<-hostDone
	<-memoryDone // write the summary before releasing the watch lock or ending the log
	m.Wait(10 * time.Second)
	log.Infof("实例 %d 的模拟器（qemu pid %d）已退出，开机守护结束", i, q.PID)
	return 0
}

// bootWatch is the watch of qemu q of instance i.
type bootWatch struct {
	m *Manager
	i int
	q host.Process
	// missingSince: since when the private server has not known the instance (zero: it did at the last look), or
	// since the watch last registered it again (bootWatchReregisterAfter).
	missingSince time.Time
	// serverPID: who listened on the private server's port at the last look (0: unknown). Owned by tick.
	serverPID uint32
	// scriptSeen: the script server listened at the last look of watchScriptServer, which owns it.
	scriptSeen bool
	// Owned only by watchMemory, independently of guest reboot setup in tick.
	memory bootWatchMemory
	// shareFailing: the last registration with the default adb server failed (warned once). Owned by shareDefaultAdb.
	shareFailing bool
	// probe reads what the memory line adds about the host (bootwatch_pressure.go); nil: the plain memory line.
	// Owned by watchMemory.
	probe pressureProbe
}

const (
	bootWatchMemorySampleInterval = time.Minute
	bootWatchMemoryInterval       = 10 * time.Minute
	bootWatchMemoryChange         = 256 << 20
)

type bootWatchMemorySample struct {
	at time.Time
	pm host.ProcessMemory
}

type bootWatchMemory struct {
	last, logged             *bootWatchMemorySample
	samples, failures        uint64
	maxCommit, maxWorkingSet uint64
	readErr                  error
	pressure                 pressureState
}

// The memory counters behind logMemory; tests replace them.
var (
	processMemory = host.GetProcessMemory
	systemMemory  = host.GetSystemMemory
)

// watchMemory continues sampling after the initial read. Guest reboot setup may block tick for minutes, so it must
// not own this timer. Cancellation means qemu has exited; do not reopen a PID to try to recover final counters then.
func (w *bootWatch) watchMemory(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			w.logMemorySummary()
			return
		case <-ticks:
			if ctx.Err() == nil {
				w.logMemory(time.Now()) // the read time, not a queued tick's old timestamp after suspend or slow I/O
			}
		}
	}
}

// logMemory samples once. Only a first/recovered sample, an absolute change >256 MiB from the last written commit,
// or ten minutes since that line writes process and system counters. Failed reads do not move either baseline.
// With a probe, every sample also reads the host (pressureSample), and a sample is also written in the first
// hostmem.DenseMinutes after qemu started and when the computer becomes short of memory or stops being so.
func (w *bootWatch) logMemory(now time.Time) {
	m := &w.memory
	pm, err := processMemory(w.q)
	if err != nil {
		m.failures++
		if m.readErr == nil {
			w.m.Log.Warnf("实例 %d 模拟器内存采样失败（qemu pid %d）：%v；一分钟后重试", w.i, w.q.PID, err)
		}
		m.readErr = err
		return
	}
	recovered := m.readErr != nil
	m.readErr = nil
	m.last = &bootWatchMemorySample{at: now, pm: pm}
	m.samples++
	m.maxCommit = max(m.maxCommit, pm.Commit)
	m.maxWorkingSet = max(m.maxWorkingSet, pm.WorkingSet)
	write := m.logged == nil || recovered || now.Sub(m.logged.at) >= bootWatchMemoryInterval ||
		max(pm.Commit, m.logged.pm.Commit)-min(pm.Commit, m.logged.pm.Commit) > bootWatchMemoryChange
	var sys *host.SystemMemory
	readSystem := func() {
		if sm, err := systemMemory(); err == nil {
			sys = &sm
		}
	}
	var sample hostmem.Sample
	var extra string
	if w.probe != nil {
		readSystem()
		sample, extra = w.pressureSample(now, pm, sys)
		tight := sample.System.Tight()
		write = write || w.dense(now) || tight != m.pressure.tight || sample.TopCPU != nil
		m.pressure.tight = tight
	}
	if !write {
		return
	}
	if w.probe == nil {
		readSystem()
	}
	m.logged = m.last
	const mb = 1 << 20
	msg := fmt.Sprintf("实例 %d 模拟器内存（qemu pid %d）：提交 %d MB（OS 提交峰值 %d MB），工作集 %d MB", w.i, w.q.PID,
		pm.Commit/mb, pm.PeakCommit/mb, pm.WorkingSet/mb)
	if sys != nil {
		msg += fmt.Sprintf("；电脑：物理内存可用 %d / %d MB，提交 %d / %d MB", sys.AvailPhys/mb, sys.TotalPhys/mb,
			sys.Committed/mb, sys.CommitLimit/mb)
	}
	if extra != "" {
		msg += "；" + extra
	}
	if recovered {
		msg += "；内存采样已恢复"
	}
	if w.probe == nil {
		w.m.Log.Infof("%s", msg)
		return
	}
	w.m.Log.LogFields(logx.Info, msg, logx.Fields{hostmem.Field: sample})
}

// logMemorySummary reports observations, not an exact lifetime peak. GetProcessMemoryInfo is not guaranteed to
// yield counters after exit, even with a retained process handle. The OS peak below is exact only up to last.at;
// sampled maxima can miss changes between samples. Neither includes an unobserved interval before exit.
func (w *bootWatch) logMemorySummary() {
	m := &w.memory
	msg := fmt.Sprintf("实例 %d 模拟器内存退出汇总（qemu pid %d）：成功采样 %d 次，读取失败 %d 次", w.i, w.q.PID,
		m.samples, m.failures)
	if m.last == nil {
		msg += "；没有成功样本"
	} else {
		const mb = 1 << 20
		pm := m.last.pm
		msg += fmt.Sprintf("；最后成功采样 %s：提交 %d MB，OS 提交峰值 %d MB，工作集 %d MB；采样最大提交 %d MB，工作集 %d MB",
			m.last.at.Format(time.RFC3339), pm.Commit/mb, pm.PeakCommit/mb, pm.WorkingSet/mb,
			m.maxCommit/mb, m.maxWorkingSet/mb)
	}
	if m.readErr != nil {
		msg += fmt.Sprintf("；最近读取失败：%v", m.readErr)
	}
	w.m.Log.Infof("%s；精确退出峰值未知", msg)
}

// watchInfo is the content of watchInfoPath: the boot watch's own process and the qemu it is for.
type watchInfo struct {
	QemuPID      uint32 `json:"qemu_pid"`
	QemuCreated  uint64 `json:"qemu_created"`
	WatchPID     uint32 `json:"watch_pid"`
	WatchCreated uint64 `json:"watch_created"`
}

// watchInfoPath is <root>\avd\.mas_<i>.watchinfo.
func (m *Manager) watchInfoPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".watchinfo")
}

func (m *Manager) writeWatchInfo(i int, w watchInfo) {
	b, err := json.Marshal(w)
	if err == nil {
		err = writeFileReplace(m.watchInfoPath(i), b, strconv.Itoa(os.Getpid()))
	}
	if err != nil {
		m.Log.Warnf("实例 %d 开机守护记不下自己是谁（%v）：开机遮罩会因此不禁用模拟器窗口", i, err)
	}
}

// removeWatchInfo deletes the info when it is this watch's.
func (m *Manager) removeWatchInfo(i int, me host.Process) {
	if w, ok := m.readWatchInfo(i); ok && w.WatchPID == me.PID && w.WatchCreated == me.Created {
		os.Remove(m.watchInfoPath(i))
	}
}

func (m *Manager) readWatchInfo(i int) (watchInfo, bool) {
	var w watchInfo
	b, err := os.ReadFile(m.watchInfoPath(i))
	if err != nil || json.Unmarshal(b, &w) != nil {
		return watchInfo{}, false
	}
	return w, w.WatchPID != 0 && w.WatchCreated != 0 && w.QemuPID != 0 && w.QemuCreated != 0
}

// watchRunningFor: the boot watch of exactly this qemu (process and creation time) is running: its info names q, its
// process is alive, and it holds the instance's watch lock.
func (m *Manager) watchRunningFor(i int, q host.Process) bool {
	w, ok := m.readWatchInfo(i)
	return ok && w.QemuPID == q.PID && w.QemuCreated == q.Created &&
		(host.Process{PID: w.WatchPID, Created: w.WatchCreated}).Alive() && m.lockHeld(i, "watch")
}

// watchOverlayMarks looks for the mark of a boot-screen overlay that is gone, of this watch's qemu (process and creation
// time, not only the instance number), every interval until ctx ends (qemu exited), and gives the windows it left disabled
// back (in the background: a window that does not answer does not hold the look up, and is tried again at the next).
func (w *bootWatch) watchOverlayMarks(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if k, ok := w.m.readOverlayMark(w.i); ok && k.QemuPID == w.q.PID && k.QemuCreated == w.q.Created {
			w.m.RecoverOverlay(w.i)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// bootWatchShareInterval: how often the watch makes sure the default adb server (5037) knows the instance. A tool that
// starts that server finds the instance at most this long after.
var bootWatchShareInterval = 30 * time.Second

// shareDefaultAdbServer is adb.ShareWithDefaultServer; tests replace it.
var shareDefaultAdbServer = adb.ShareWithDefaultServer

// shareDefaultAdb registers the instance with the default adb server now and at every tick, until ctx ends (qemu
// exited). Its own goroutine: tick may block for minutes in a guest reboot setup. Skipped while a stop runs, before a
// start has finished on q, and when mas-avd.json turns it off; a failure is logged once until it works again.
func (w *bootWatch) shareDefaultAdb(ctx context.Context, ticks <-chan time.Time) {
	for {
		if ctx.Err() != nil {
			return
		}
		w.shareDefaultAdbOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// shareDefaultAdbOnce is one look of shareDefaultAdb; it reports whether it asked the default server.
func (w *bootWatch) shareDefaultAdbOnce(ctx context.Context) bool {
	m, i := w.m, w.i
	rec, ok := m.readBootRecord(i)
	if !ok || !rec.names(w.q) || m.stopping(i) || !m.Root.ShareDefaultAdbServer() {
		return false
	}
	console := m.Root.Ports().Console(i)
	registered, err := shareDefaultAdbServer(ctx, console)
	switch {
	case err != nil:
		if !w.shareFailing && ctx.Err() == nil {
			m.Log.Warnf("实例 %d 没能登记到默认的 adb server（端口 %d），别的工具里可能看不到它: %v", i,
				adb.DefaultServerPort, err)
		}
		w.shareFailing = true
	case registered:
		m.Log.Infof("实例 %d 已登记到默认的 adb server（端口 %d），那边是 emulator-%d", i, adb.DefaultServerPort, console)
		w.shareFailing = false
	default:
		w.shareFailing = false
	}
	return true
}

// privateServerIdentity: how many private servers this process has started so far, and who listens on the private
// server's port now (0: the system table does not say); tests replace it.
var privateServerIdentity = func(m *Manager) (starts uint64, pid uint32) {
	if m.ADB == nil {
		return 0, 0
	}
	return m.ADB.ServerStarts(), m.ADB.ServerPID()
}

// serverRestarted: the private server was restarted since the last look, as far as the watch can tell: its own adb
// command of this look started it (startsBefore is the count before that command), or another process did (another
// PID listens than at the last look). Remembers the PID for the next look.
func (w *bootWatch) serverRestarted(startsBefore uint64) bool {
	starts, pid := privateServerIdentity(w.m)
	restarted := starts != startsBefore || (w.serverPID != 0 && pid != 0 && pid != w.serverPID)
	if pid != 0 {
		w.serverPID = pid
	}
	return restarted
}

// The side effects of watchScriptServer; tests replace them.
var (
	scriptServerUp     = func(m *Manager) (bool, error) { return m.ADB.ScriptServerUp() }
	ensureScriptServer = func(ctx context.Context, m *Manager) (bool, error) {
		return m.ADB.EnsureScriptServer(ctx, scriptServerWait)
	}
	shareScriptServer = func(ctx context.Context, m *Manager, console int) (bool, error) {
		return m.ADB.ShareWithScriptServer(ctx, console)
	}
)

// watchScriptServer looks at the script server (scriptAdbServerPort) now and at every tick, until ctx ends (qemu
// exited). Its own goroutine: tick may block for minutes in a guest reboot setup.
func (w *bootWatch) watchScriptServer(ctx context.Context, ticks <-chan time.Time) {
	for {
		if ctx.Err() != nil {
			return
		}
		w.scriptServerOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// scriptServerOnce is one look of watchScriptServer (ModAVD/ModAVD#292). Nobody else brings the script server back
// when a program ends it (every adb.exe ended by name): a script then finds nothing on its port, or a server its own
// adb client started, which knows no instance. So a server that listened at the last look and is gone now is started
// again (detached, as `modavd servers` does) and the instance registered with it, as emulator-<console>. One that
// never listened is left alone: the watch starts no server nobody uses. Skipped while a stop runs and before a start
// has finished on q; one try per disappearance.
func (w *bootWatch) scriptServerOnce(ctx context.Context) {
	m, i := w.m, w.i
	rec, ok := m.readBootRecord(i)
	if !ok || !rec.names(w.q) || m.stopping(i) {
		return
	}
	up, err := scriptServerUp(m)
	if err != nil {
		return // something else holds the port: `modavd servers` says so; not the watch's to mend
	}
	seen := w.scriptSeen
	w.scriptSeen = up
	if up || !seen {
		return
	}
	port := m.Root.ScriptAdbServerPort()
	m.Log.Warnf("实例 %d：脚本专用 adb server（端口 %d）刚才还在，现在没了（可能被别的程序结束），重新起来", i, port)
	if up, err := ensureScriptServer(ctx, m); err != nil || !up {
		m.Log.Warnf("实例 %d：脚本专用 adb server（端口 %d）没能重新起来: %s", i, port, orText(errText(err), "没监听上"))
		return
	}
	w.scriptSeen = true
	console := m.Root.Ports().Console(i)
	if registered, err := shareScriptServer(ctx, m, console); err != nil {
		m.Log.Warnf("实例 %d：没能登记到重新起来的脚本专用 adb server（端口 %d）: %v", i, port, err)
	} else if registered {
		m.Log.Infof("实例 %d 已登记到重新起来的脚本专用 adb server（端口 %d），那边是 emulator-%d", i, port, console)
	}
}

// errText is err's message, "" for nil.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// tick is one look of the watch at now: nothing while a start or a stop of the instance runs, or while the record does
// not name q (no start has finished on it); otherwise, once Android has booted with another boot_id than the
// record's, the start that sets the boot up again.
func (w *bootWatch) tick(ctx context.Context, now time.Time) {
	m, i, q := w.m, w.i, w.q
	if m.stopping(i) || m.lockHeld(i, "start") {
		return
	}
	rec, ok := m.readBootRecord(i)
	if !ok || !rec.names(q) {
		return
	}
	reregister := !w.missingSince.IsZero() && now.Sub(w.missingSince) >= bootWatchReregisterAfter
	startsBefore, _ := privateServerIdentity(m)
	booted, bootID, missing := m.guestBoot(ctx, i, reregister)
	if w.serverRestarted(startsBefore) && missing && !reregister {
		// The server has lost the instance for good, and nobody else will register it: no need to wait (see
		// bootWatchReregisterAfter). A guest-only reboot keeps the server, and the wait.
		m.Log.Infof("实例 %d：私有 adb server 刚重启过，不认识这台实例，马上替它重新登记", i)
		reregister = true
		booted, bootID, missing = m.guestBoot(ctx, i, true)
	}
	switch {
	case !missing:
		w.missingSince = time.Time{}
	case reregister || w.missingSince.IsZero():
		w.missingSince = now
	}
	if !booted || !rec.guestRebooted(q, bootID) {
		return
	}
	m.Log.Infof("实例 %d 的客体自己重启过（模拟器 pid %d 没变，boot_id %s → %s），补做开机后调优", i, q.PID,
		shortBootID(rec.BootID), shortBootID(bootID))
	res, err := m.Start(ctx, i, StartOptions{watchQemu: &q})
	switch {
	case errs.CodeOf(err) == errs.Busy:
		m.Log.Infof("实例 %d 正在开机或关机，开机后调优等它做完再看", i)
	case err != nil:
		m.Log.Warnf("实例 %d 补做开机后调优没做完: %v", i, err)
	default:
		m.Log.Infof("实例 %d 客体重启后的开机后调优已补做（%.1f 秒，%d 条警告）", i, res.TotalSeconds, len(res.Warnings))
	}
}

// removeBootRecord deletes the record of instance i (after Delete); best effort.
func (m *Manager) removeBootRecord(i int) {
	if err := os.Remove(m.bootRecordPath(i)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.Log.Debugf("实例 %d 删不掉开机记录: %v", i, err)
	}
}

// watchStartLock takes the start lock for the watch's start without waiting, and checks that no stop runs: errs.Busy
// otherwise (the watch looks again later).
func (m *Manager) watchStartLock(i int) (*host.FileLock, error) {
	path := m.lockPath(i, "start")
	l, free, err := host.TryLock(path)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, "实例锁文件打不开: "+path)
	}
	if !free {
		return nil, errs.WithDetails(errs.Newf(errs.Busy, "实例 %d 正由另一次启动开机或做开机后设置", i), map[string]string{errs.Reason: "locked", errs.Lock: "start"})
	}
	if m.stopping(i) {
		l.Unlock()
		return nil, errs.WithDetails(errs.Newf(errs.Busy, "实例 %d 正在关机", i), map[string]string{errs.Reason: "locked", errs.Lock: "stop"})
	}
	return l, nil
}

