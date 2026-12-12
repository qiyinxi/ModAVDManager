// Package emu is the instance lifecycle on one ModAVD root: list / info / create / update / delete, start (boot +
// the per-boot tuning + the one-time first-boot setup), stop (Android shutdown, falling back to sync + kill), host
// checks. The CLI and the MCP server are thin layers over Manager.
//
// Port of AUTO-MAS app/utils/common/emulator2/avd/{manager,precheck}.py, minus what belongs to AUTO-MAS itself
// (launching games, MAA / MaaFW wiring, the freeze watchdog of a long-running process, updates). Every step and
// timeout there was measured on real instances; the reasons are kept in the comments of the port.
//
// Concurrency: AUTO-MAS serializes open / close per instance in memory. modavd runs as separate processes, so the
// same rules use lock files in <root>\avd (see lockPath): a start waits for another start and for a stop to finish;
// a stop waits for another stop but not for a start (an instance can be stopped while it boots).
package emu

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/avd"
	"modavd/internal/errs"
	"modavd/internal/guest"
	"modavd/internal/host"
	"modavd/internal/logx"
	"modavd/internal/regional"
	"modavd/internal/root"
)

// bootPollInterval: how often the boot wait asks whether Android has booted (AUTO-MAS _wait_boot: every second). A
// variable for tests.
var bootPollInterval = time.Second

// Timeouts, from AUTO-MAS constants.py where they exist there.
const (
	DefaultBootTimeout = 300 * time.Second
	statusAdbTimeout   = 5 * time.Second
	// how long a start waits for an earlier start / stop of the same instance
	startLockWait = DefaultBootTimeout + 300*time.Second
	stopLockWait  = 60 * time.Second

	// Shutdown (the caller in AUTO-MAS gives close 30 s in all, so the worst case stays under stopBudget, 28 s), counted
	// from the first look for qemu:
	// graceful: 4 (the private server, registering the instance, bringing an offline one back) + HOME 2 (+ homeWait 2
	// when an app was in front) + sync 2, and Android shuts down until gracefulDeadline (24 s; at least 14 s after the
	// shutdown command, usually about 21 s after HOME and 23 s without; the look at the guest after a command that
	// came back with 0, at most shutdownProbeTimeout 2 s, is part of it), falling back to sync 2 + console kill (what
	// the sync leaves of the 4 s, at least 1 s) + terminate wait 1 => 4 + 2 + 2 + 2 + 14 + 2 + 1 + 1 = 28
	// (fallbackKillTimeout);
	// private adb unusable: 4 + console kill 3 + exit wait 12 + terminate wait 5 = 24; Force: 4 + sync 3 + 5 = 12.
	// Between prepare and HOME the graceful path records what it needs for ModAVD/ModAVD#89 (stop_record.go), within
	// what prepare left of those 4 s minus 1 s (beforeShutdownBudget), so the 14 s for Android and these sums stand.
	adbServerStartOnClose  = 4 * time.Second
	homeTimeout            = 2 * time.Second
	shutdownSyncTimeout    = 2 * time.Second
	gracefulDeadline       = 24 * time.Second
	syncTimeout            = 3 * time.Second
	consoleKillTimeout     = 3 * time.Second
	closeTimeout           = 12 * time.Second
	forceKillWait          = 5 * time.Second
	fallbackSyncTimeout    = 2 * time.Second
	fallbackKillMin        = 1 * time.Second
	fallbackKillMax        = 5 * time.Second
	fallbackForceKillWait  = 1 * time.Second
	minFreeDiskGBToBoot    = 8
	accelCheckTimeout      = 60 * time.Second
	vulkanProbeTimeout     = 30 * time.Second
	logKeepPerInstance     = 10
	logsDirMaxBytes        = 1 << 30
	guestDirtyExpireCs     = 200
	guestDirtyWritebackCs  = 100
	balloonReportingOrder  = 9
	guestTmpDir            = "/data/local/tmp"
	sdcardMountWait        = 60 * time.Second
	emulatorShmNamePrefix  = "SHM_videmulator"
	installLauncherTimeout = 180 * time.Second
)

// Manager works on one root. Log gets the progress messages.
type Manager struct {
	Root             *root.Root
	Log              *logx.Logger
	ADB              *adb.Client
	diagnosticReader *operationalDiagnostics
	hostLanguage     func() (string, error)
	hostTimeZone     func() (string, error)
}

func New(r *root.Root, log *logx.Logger) *Manager {
	if log == nil {
		log = logx.Nop()
	}
	m := &Manager{Root: r, Log: log, ADB: adb.New(r, log), diagnosticReader: &operationalDiagnostics{},
		hostLanguage: regional.HostLanguage, hostTimeZone: regional.HostTimeZone}
	m.ADB.Booting = func(serial string) bool {
		port, ok := consolePortOfSerial(serial)
		if !ok {
			return false
		}
		i, ok := m.Root.Ports().IndexOfConsole(port)
		return ok && m.booting(i)
	}
	m.ADB.OnReregistered = m.logcatAfterReregister
	return m
}

// withLog returns a copy of m whose logger also feeds sink (used to collect warnings of one call). Its adb client
// shares m's hook tracking, so m.Wait also waits for the hooks the copy started.
func (m *Manager) withLog(sink logx.Sink) *Manager {
	c := *m
	c.Log = m.Log.Tee(sink)
	c.ADB = m.ADB.Derive(c.Log, c.logcatAfterReregister)
	return &c
}

// Wait waits up to timeout for the background work of this Manager and of the copies it made for single calls: the
// hooks that restart the logcat capture after a re-registration (adb.Client.WaitHooks). A short-lived process (the
// CLI after a command, MCP once its client is gone) calls it before it exits; otherwise an exit between ending the
// old capture and starting the new one leaves the instance without a guest log until its next start.
func (m *Manager) Wait(timeout time.Duration) {
	if m.ADB != nil {
		m.ADB.WaitHooks(timeout)
	}
}

func consolePortOfSerial(serial string) (int, bool) {
	rest, ok := strings.CutPrefix(serial, "emulator-")
	if !ok || rest == "" {
		return 0, false
	}
	port := 0
	for _, ch := range rest {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		port = port*10 + int(ch-'0')
	}
	return port, true
}

// shmName is the screenshot shared memory of instance i: the emulator names it after its console port.
func shmName(plan root.PortPlan, i int) string {
	return emulatorShmNamePrefix + strconv.Itoa(plan.Console(i))
}

// ---- qemu processes ----------------------------------------------------------------------------------------------

// cmdlineMatches: "-avd <name>" and "-ports <console>,..." both present (AUTO-MAS _cmdline_matches). Neither alone
// is enough (an emulator started by another tool may use our ports under another name, or a mas_<i> name on other
// ports), and both together still do not tell roots apart: every root has the same names, and roots without portBase
// the same port plan. adb.QemuBelongsTo does that.
func cmdlineMatches(cmdline []string, avdName string, console int) bool {
	hasAvd, hasPort := false, false
	want := strconv.Itoa(console)
	for k := 0; k+1 < len(cmdline); k++ {
		next := cmdline[k+1]
		switch cmdline[k] {
		case "-avd":
			if next == avdName {
				hasAvd = true
			}
		case "-ports":
			if first, _, _ := strings.Cut(next, ","); first == want {
				hasPort = true
			}
		}
	}
	return hasAvd && hasPort
}

func isQemuName(name string) bool {
	n := strings.ToLower(name)
	q := strings.TrimSuffix(strings.ToLower(root.CurrentPlatform().QEMU), ".exe")
	return strings.HasPrefix(n, q) || strings.HasPrefix(n, "qemu-system")
}

// scanQemuOf finds, with one process snapshot, the qemu process (qemu-system-x86_64[-headless].exe) of each of the
// indexes whose command line matches (in the port plan of the root it belongs to) and that adb.QemuBelongsTo one of
// roots. The same-numbered instance of another root is not found: it is not ours to stop, re-register or adopt (a
// start then fails on its busy ports).
// Ordinary snapshot/command-line failures remain best effort; unsupported must reach the caller.
func scanQemuOf(roots []*root.Root, indexes []int) (map[int]host.Process, error) {
	found := map[int]host.Process{}
	if len(indexes) == 0 || len(roots) == 0 {
		return found, nil
	}
	procs, err := listQemuProcesses()
	if err != nil {
		if errs.CodeOf(err) == errs.Unsupported {
			return nil, err
		}
		return found, nil
	}
	if !adb.OwnershipSupported || !root.CurrentPlatform().Supported() {
		return nil, errs.New(errs.Unsupported, "当前平台尚不支持模拟器进程归属核验")
	}
	plans := make([]root.PortPlan, len(roots))
	for k, r := range roots {
		plans[k] = r.Ports()
	}
	for _, p := range procs {
		if !isQemuName(p.Name) {
			continue
		}
		cmdline, err := p.CommandLine()
		if err != nil {
			if errs.CodeOf(err) == errs.Unsupported {
				return nil, err
			}
			continue
		}
		for _, i := range indexes {
			for k, r := range roots {
				if cmdlineMatches(cmdline, root.AvdName(i), plans[k].Console(i)) && adb.QemuBelongsTo(r, p, i) {
					found[i] = p
					break
				}
			}
		}
	}
	return found, nil
}

// listQemuProcesses is the host snapshot API; tests inject platform failures here.
var listQemuProcesses = host.ListProcesses

// scanQemu finds the qemu processes of the given indexes of m's root with one process snapshot.
func (m *Manager) scanQemu(indexes []int) (map[int]host.Process, error) {
	if m.Root == nil {
		return map[int]host.Process{}, nil
	}
	return scanQemuOf([]*root.Root{m.Root}, indexes)
}

// findQemu is the qemu process of instance i of m's root (always a real process scan, see qemuScan).
func (m *Manager) findQemu(i int) (host.Process, bool, error) {
	procs, err := m.scanQemu([]int{i})
	if err != nil {
		return host.Process{}, false, err
	}
	p, ok := procs[i]
	return p, ok, nil
}

// bootCompleted: `getprop sys.boot_completed` says 1. reregister=false while the instance is booting (it has not
// registered with the private server yet, which is normal then).
func (m *Manager) bootCompleted(ctx context.Context, i int, timeout time.Duration, reregister bool) bool {
	booted, _ := m.bootProbe(ctx, i, timeout, reregister)
	return booted
}

// bootProbe is bootCompleted plus answered: the getprop ran in the guest at all (adb exit 0), so the device was
// reachable even when it printed nothing.
func (m *Manager) bootProbe(ctx context.Context, i int, timeout time.Duration, reregister bool) (booted, answered bool) {
	res := m.ADB.Run(ctx, adb.RunOptions{Serial: m.Root.Ports().Serial(i), Timeout: timeout, Reregister: reregister},
		"shell", "getprop", "sys.boot_completed")
	return res.Code == 0 && strings.TrimSpace(res.Out) == "1", res.Code == 0
}

// ---- guest commands ----------------------------------------------------------------------------------------------

func (m *Manager) shell(ctx context.Context, i int, command string, timeout time.Duration) adb.Result {
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	return m.ADB.Shell(ctx, m.Root.Ports().Serial(i), command, timeout)
}

// su runs a guest script as root. These userdebug images allow `su 0` without `adb root` (which restarts adbd and
// drops the scripts' own adb connections, so it is never used). The script goes inside single quotes.
func (m *Manager) su(ctx context.Context, i int, script string, timeout time.Duration) adb.Result {
	if strings.Contains(script, "'") {
		return adb.Result{Code: -1, Out: "客体脚本里不能有单引号"}
	}
	return m.shell(ctx, i, "su 0 sh -c '"+script+"'", timeout)
}

// push copies a host file into the guest; a failure is logged as a warning.
func (m *Manager) push(ctx context.Context, i int, local, remote string) bool {
	res := m.ADB.Run(ctx, adb.RunOptions{Serial: m.Root.Ports().Serial(i), Timeout: 60 * time.Second, Reregister: true},
		"push", local, remote)
	if res.Code != 0 {
		m.Log.Warnf("实例 %d 推送 %s 失败: %s", i, filepath.Base(local), tail(res.Out, 300))
	}
	return res.Code == 0
}

// pushGuestScript writes an embedded guest script to a host temp file and pushes it to /data/local/tmp.
func (m *Manager) pushGuestScript(ctx context.Context, i int, name string) (string, bool) {
	local, err := guest.LocalFile(filepath.Join(os.TempDir(), "modavd-guest"), name)
	if err != nil {
		m.Log.Warnf("实例 %d 写客体脚本 %s 失败: %v", i, name, err)
		return "", false
	}
	remote := guest.Remote(name)
	return remote, m.push(ctx, i, local, remote)
}

// tail keeps the last n bytes of s (on a rune boundary), whitespace-trimmed.
func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := len(s) - n
	for cut < len(s) && (s[cut]&0xC0) == 0x80 {
		cut++
	}
	return s[cut:]
}

// ---- locks -------------------------------------------------------------------------------------------------------

// lockPath is <root>\avd\.mas_<i>.<kind>.lock, kind "start" (held for a whole start), "boot" (from launch until
// Android booted: no re-registration then), "stop", "watch" (bootwatch.go), or "logcat" (the capture writer's life).
func (m *Manager) lockPath(i int, kind string) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+"."+kind+".lock")
}

func (m *Manager) lock(ctx context.Context, i int, kind string, wait time.Duration, what string) (*host.FileLock, error) {
	l, ok, err := m.tryOperationLock(i, kind)
	if err != nil {
		return nil, err
	}
	if ok {
		return l, nil
	}
	m.Log.Infof("实例 %d %s，等它做完再继续", i, what)
	deadline := time.Now().Add(wait)
	for {
		if err := ctx.Err(); err != nil {
			return nil, errs.Wrap(errs.Canceled, err, "已取消")
		}
		select {
		case <-ctx.Done():
			return nil, errs.Wrap(errs.Canceled, ctx.Err(), "已取消")
		case <-time.After(100 * time.Millisecond):
		}
		l, ok, err = m.tryOperationLock(i, kind)
		if err != nil {
			return nil, err
		}
		if ok {
			return l, nil
		}
		if time.Now().After(deadline) {
			return nil, errs.WithDetails(errs.Newf(errs.Busy, "实例 %d %s，等了 %.0f 秒仍没做完", i, what, wait.Seconds()), map[string]string{errs.Reason: "locked", errs.Lock: kind})
		}
	}
}

// booting: some modavd process is between launch and boot completion of instance i (holds its boot lock).
func (m *Manager) booting(i int) bool { return m.lockHeld(i, "boot") }

// stopping: some modavd process is stopping instance i.
func (m *Manager) stopping(i int) bool { return m.lockHeld(i, "stop") }

// setupMarkerPath is <root>\avd\.mas_<i>.setup: written by a start that launched qemu (it holds that qemu's PID and
// creation time) and removed once the whole after-boot setup is done. A later start that adopts the same qemu and
// finds the marker treats the boot as fresh: the cancelled / timed-out start never got to the one-time steps.
func (m *Manager) setupMarkerPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".setup")
}

// guestLockPath is <root>\avd\.mas_<i>.guest.lock, held while a modavd process does something in the guest that a
// zygote restart would break (InstallAPK). A start that owes the Vulkan fix of this boot (setup marker) mounts it, which
// restarts zygote, only when it can take this lock.
func (m *Manager) guestLockPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".guest.lock")
}

func (m *Manager) stoppedQemuPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".last-stop")
}

// removeLockFiles deletes the lock files, the setup marker, create's progress / cancellation files, the clock source
// record and the boot record (after Delete); best effort.
func (m *Manager) removeLockFiles(i int) {
	for _, kind := range []string{"start", "boot", "stop", "watch", "logcat", "bridge", "create", "proxy", "disk", "overlay", "overlaymark", "crash-copy"} {
		os.Remove(m.lockPath(i, kind))
	}
	os.Remove(m.stoppedQemuPath(i))
	os.Remove(m.setupMarkerPath(i))
	os.Remove(m.readyPath(i))
	os.Remove(m.overlayMarkPath(i))
	os.Remove(m.createProgressPath(i))
	os.Remove(m.bootProgressPath(i))
	os.Remove(m.bootHistoryPath(i))
	os.Remove(m.lockPath(i, bridgeTaskLock))
	os.Remove(m.lockPath(i, bridgeBootLock))
	os.Remove(m.createCancelPath(i))
	os.Remove(m.guestLockPath(i))
	os.Remove(m.localeBootPath(i))
	os.Remove(m.zoneBootPath(i))
	os.Remove(m.clocksourcePath(i))
	m.removeBootRecord(i)
}

// ---- instances ---------------------------------------------------------------------------------------------------

func (m *Manager) instance(i int) (*avd.Instance, error) {
	if !root.ValidIndex(i) {
		return nil, errs.Newf(errs.InvalidArgument, "实例编号 %d 不可用（只能是 0–9，5 除外）", i)
	}
	return avd.Get(m.Root, i)
}

// RootInfo describes the root without asking any instance.
func (m *Manager) RootInfo() RootInfo {
	info := RootInfo{
		RegionalSupported:   root.CurrentPlatform().Windows(),
		GameImportSupported: root.CurrentPlatform().Windows(),
		KeymapSupported:     root.CurrentPlatform().Windows(),
		HomepageSupported:   root.CurrentPlatform().Windows(),
		Root:                m.Root.Dir,
		SDK:                 m.Root.RuntimeSDK(),
		LocalSDK:            m.Root.LocalSDKRoot() != "",
		AdbExe:              m.Root.AdbExe(),
		AdbServerPort:       m.Root.AdbServerPort(),
		ScriptAdbServerPort: m.Root.ScriptAdbServerPort(),
		PortBase:            m.Root.Ports().Base,
		Version:             m.Root.VersionText(),
	}
	b, _ := m.Root.EmulatorBuild()
	info.SetBuild(b)
	return info
}

func ctxErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return errs.Wrap(errs.Canceled, err, "已取消")
	}
	return nil
}
