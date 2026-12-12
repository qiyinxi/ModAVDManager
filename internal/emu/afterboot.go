package emu

import (
	"context"
	"fmt"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"modavd/internal/adb"
	"modavd/internal/avd"
	"modavd/internal/errs"
	"modavd/internal/guest"
	"modavd/internal/host"
	"modavd/internal/instsettings"
	"modavd/internal/jsonord"
	"modavd/internal/root"
)

// allowInstallSourcesScript lets every app that asks for REQUEST_INSTALL_PACKAGES install APKs while that app op is
// still in its default mode (`android` itself excluded), printing who was allowed this time. Modes set otherwise
// (toggled by the user, or allowed at an earlier boot) are left alone; an app whose mode cannot be read
// (`appops get` non-zero) is not written and counts as failed. Enumeration failure exits 2; a failed app prints
// "failed: <package>", the rest go on, the exit code is then 1. dumpsys also exits 0 when the service is missing,
// so finding no package section counts as an enumeration failure.
//
// After a change the modes are written to /data/system/appops.xml at once (`appops write-settings`, a failure prints
// "write-settings failed" and exits 1): system_server only writes them about 30 minutes later, and the guest Vulkan
// fix (step 11) restarts system_server seconds after this step, so a new instance never kept them and the system
// installer, finding the mode back at default, set it to deny on the first APK install (11-15).
const allowInstallSourcesScript = `set -o pipefail; ` +
	`list=$(dumpsys package packages 2>/dev/null` +
	` | awk '/^  Package \[/ { n++; p = substr($2, 2, length($2) - 2) }` +
	` /android.permission.REQUEST_INSTALL_PACKAGES/ { if (p != "" && p != "android") print p }` +
	` END { if (n == 0) exit 3 }'` +
	` | sort -u) || { echo "dumpsys package failed"; exit 2; }; ` +
	`fail=0; changed=0; ` +
	`for p in $list; do` +
	` m=$(appops get "$p" REQUEST_INSTALL_PACKAGES 2>&1)` +
	` || { echo "failed: $p"; fail=1; continue; };` +
	` case "$m" in` +
	` *"REQUEST_INSTALL_PACKAGES: default"*) ;;` +
	` *"REQUEST_INSTALL_PACKAGES: "*) continue ;; esac;` +
	` if appops set "$p" REQUEST_INSTALL_PACKAGES allow; then echo "$p"; changed=1;` +
	` else echo "failed: $p"; fail=1; fi;` +
	` done; ` +
	`if [ $changed = 1 ] && ! appops write-settings >/dev/null 2>&1; then echo "write-settings failed"; fail=1; fi; ` +
	`exit $fail`

type afterBootResult struct {
	FirstBoot       bool
	HostIME         bool
	ZygoteRestarted bool
	LogcatFile      string
	LanguagePending bool
	// SetupPending: a guest library fix this boot still needs was left out (an app was in the foreground or an install
	// was running, see ensureGuestFixes); the setup marker has to stay so that a later start mounts it.
	SetupPending bool
	// SDCardChecked: the lanes waited for /sdcard alongside (waitSDCardUntil); SDCardReady is what came of it
	SDCardChecked, SDCardReady bool
}

// bootSetup is how much of a boot's one-time setup a start owes.
type bootSetup int

const (
	// setupAdopted: the instance was already running and nothing is owed: the guest library fixes are only checked
	// (the zygote restart of mounting them would end the game running there). Windows can identify the IME channel by
	// its build; other hosts cannot confirm it from an unverified old emulator log.
	setupAdopted bootSetup = iota
	// setupLaunched: this call launched qemu; nobody can have used the guest yet, so everything runs.
	setupLaunched
	// setupOwed: this call adopts the qemu of an earlier start that ended before finishing (the setup marker, see
	// Start). Everything runs as after a launch, except that the guest may be in use meanwhile: the guest library
	// fixes are mounted only while no app is in the foreground and no install holds the guest lock (owedMountGate).
	setupOwed
)

// afterBoot is AUTO-MAS _after_boot: the per-boot tuning (gone after a reboot, also one of the guest alone: the boot
// watch then runs it again, see bootwatch.go) plus the one-time first-boot setup.
// Ordinary failures are only warnings; an unsupported host API stops the boot. ctx is checked between the steps
// (errs.Canceled then). mode
// says what this boot is owed (bootSetup); until is the deadline of its setup marker (zero without one), which the
// warning of a deferred guest library fix names. settings is the instance's modavd.toml as this start read it.
//
// Not done any more (as in AUTO-MAS): `gsm meter on|off` (each call makes the image's MeterService install a 2 GB
// test plan, i.e. it creates the limit), and /data nobarrier (replaced by disk write-through at launch).
func (m *Manager) afterBoot(ctx context.Context, inst *avd.Instance, settings instsettings.Settings, mode bootSetup, orientation string,
	until time.Time, logPath string,
	prog *progressor) (afterBootResult, error) {
	var r afterBootResult
	i := inst.Index
	ports := m.Root.Ports()
	port := ports.Console(i)
	cores, ok := inst.CPU()
	if !ok || cores <= 0 {
		cores = avd.DefaultCPU
	}
	spare := 0                       // set by step 1
	var chainBefore directChainState // set by step 0a-
	if err := ctxErr(ctx); err != nil {
		return r, err
	}
	p, running, err := afterBootFindQemu(m, i)
	if err != nil {
		return r, err
	}

	steps := []func(){
		// 0) the notification tone off, once per instance and not in the first boot of a new one (notifysound.go,
		//    ModAVD/ModAVD#280): first of all, before the guest posts a notification the sound would play for (the
		//    Safety Center's, about 18 s after the boot)
		func() { m.setupNotificationSound(ctx, i) },
		// 0a-) direct chaining for the games in modavd.toml's ndk_direct_chain (directchain.go, ModAVD/ModAVD#489): zygote
		//      reads the chainer's master switch when it starts, so before the zygote restart of 0a (a launched boot of
		//      an instance set up before has set it already, before earlyGuestFixes' restart). Every mode: an adopted
		//      instance gets an edited list too; reported after 0a, which may restart zygote
		func() { chainBefore = m.setDirectChain(ctx, inst, settings) },
		func() {
			// 0a) the guest library fixes (Vulkan driver, ARM translation layer, graphics library). A launched boot of an
			//     initialized instance has mounted them while it booted already (earlyGuestFixes): this only
			//     finds them mounted. Otherwise mounting them restarts zygote, system_server and every app, so it comes
			//     first: everything below then runs on the framework that stays, and a change the package manager
			//     writes with a delay (the stock launcher removed by the first-boot setup) is not lost with the restart.
			//     The progress step keeps its name vulkan_fix (API, GUI, create)
			prog.emit("vulkan_fix", fmt.Sprintf("实例 %d 客体库补丁（Vulkan 驱动、ARM 转译层、图形库）", i), progressVulkanFix)
			restarted, pending := m.ensureGuestFixes(ctx, inst, settings, mode, until)
			r.SetupPending = pending
			r.ZygoteRestarted = restarted
		},
		// 0a') the execution bridge's games from modavd.toml's bridge_games (bridgegames.go, ModAVD/ModAVD#506), and
		//      accurate-sigsegv off for the games in its ndk_fast_sigsegv (nosigsegv.go, ModAVD/ModAVD#488): the bridge
		//      reads both when a game's process starts, so right after the framework restart of 0a, before anything
		//      below can start a game. Every mode: an adopted instance gets an edited list too
		func() { m.setupBridgeGames(ctx, inst, settings) },
		func() { m.setupNoSigsegv(ctx, inst, settings) },
		func() { m.reportDirectChain(ctx, inst, settings, chainBefore) },
		func() {
			// the time zone this boot was to set once is set: later boots keep Android's (ModAVD/ModAVD#372)
			if err := m.applyZoneOnce(i, mode); err != nil {
				m.Log.Warnf("实例 %d 没能记下时区已设置，下次开机再设一次: %v", i, err)
			}
			if err := m.applyRegional(ctx, i, mode); err != nil {
				m.Log.Warnf("实例 %d 语言设置未完成，下次继续: %v", i, err)
				r.LanguagePending = true
			}
		},
		// 0) per-app proxy (appproxy.go): first, so the listed apps meet its rules from their first connection
		func() { m.setupAppProxy(ctx, i) },
		// 0b) the system's data warning and limit off, once per instance (quietnotifs.go, ModAVD/ModAVD#359).
		//     Next to the tone (0) in kind, but after 0a: its framework restart would kill the phone process the
		//     carrier config is set through; after the proxy, which it would otherwise hold up (up to its 60 s)
		func() { m.setupQuietNotifications(ctx, i) },
		// 0c) launch prefetch (prefetch.go, ModAVD/ModAVD#509): as early as it can, so that the replay is done before a
		//     script starts the game; after 0a and 0b, whose framework restarts would drop what it read through the
		//     FUSE view. Every mode: the script replays once per boot and starts no second watcher
		func() { m.setupLaunchPrefetch(ctx, inst, settings) },
		func() { prog.emit("tune", fmt.Sprintf("实例 %d 开机后调优", i), progressTune) },
	}

	// The tuning below runs after the framework restarts of 0a and 0b. Each step is a few adb round trips (an adb.exe,
	// a guest shell, often a Java command) that wait on nothing but the guest; run one after another they took about
	// 5 s of every boot (12-11, ModAVD/ModAVD#521). On an initialized instance they run in parallel lanes, a lane
	// keeping the order its steps need; the first boot of a new instance keeps the serial order of tail (its setup
	// installs, removes and restarts things the other steps would race with).
	tune := func() {
		// 1) host scheduling: priority, X3D pinning; what the host has left sizes the busy loops of 8b
		if !running {
			spare = planHost(nil, hostCPUs(host.L3Groups()), m.otherQemus(p, cores), cores).Spare
			return
		}
		note, plan := m.tuneHostScheduling(p, cores, settings)
		spare = plan.Spare
		m.Log.Infof("实例 %d 宿主调度: %s", i, note)
		if root.CurrentPlatform().Windows() {
			// hybrid cores or not (ModAVD/ModAVD#290): whether the line above matters on this host
			m.Log.Infof("实例 %d 宿主处理器核: %s", i, host.CoreClassesText(host.CoreClasses()))
		}
	}
	shot := func() {
		if !root.CurrentPlatform().Windows() {
			return
		}
		// 2) screenshot shared memory: SHM_videmulator<port> only exists while streaming, and a static screen
		//    stays black in it, so force one SurfaceFlinger repaint afterwards (1004 needs root)
		if _, err := adb.Console(ctx, port, "screenrecord webrtc start", 10*time.Second); err != nil {
			m.Log.Warnf("实例 %d 开启截图共享内存失败: %v", i, err)
		}
		m.shell(ctx, i, "su 0 service call SurfaceFlinger 1004", 0)
	}
	diskLog := func() {
		// 3) disk and screenshot channel state into the log (write_cache is root-only); after 2, whose memory it names
		wc := m.su(ctx, i, "cat /sys/block/vd*/queue/write_cache | sort -u", 0)
		if !root.CurrentPlatform().Windows() {
			m.Log.Infof("实例 %d 磁盘缓存: %s", i, orText(joinNonEmptyLines(wc.Out, " / "), "读不到"))
			return
		}
		shm := "缺失"
		if host.SharedMemoryExists(shmName(ports, i)) {
			shm = "在"
		}
		m.Log.Infof("实例 %d 磁盘缓存: %s；截图共享内存 %s: %s", i, orText(joinNonEmptyLines(wc.Out, " / "), "读不到"),
			shmName(ports, i), shm)
	}
	// 3b) data partition raised by `set --data-gb` or the automatic growth: the emulator grew the disk, grow the
	//     file system (online); then record /data's free space for the next start's automatic growth (autogrow.go)
	dataSpace := func() { m.checkDataSpace(ctx, i) }
	// 4) shorter guest dirty writeback (less lost on a hard kill; not persistent, so every boot)
	writeback := func() { m.setupGuestWriteback(ctx, i) }
	// 5) free page reporting: binding the driver resets the order to pageblock_order, set it afterwards
	balloon := func() { m.setupBalloon(ctx, i) }
	cpuinfo := func() {
		// 6) cpuinfo of the ARM translation layer: one entry per vCPU, or Unity picks the lowest quality
		if !bridgeGuestSupported(inst.Config) {
			return // native ARM64 guests have no x86-to-ARM translation layer
		}
		if remote, ok := m.pushGuestScript(ctx, i, guest.CPUInfoBind); ok {
			res := m.shell(ctx, i, "su 0 sh "+remote, 0)
			m.Log.Infof("实例 %d ARM 转译 cpuinfo: %s 核", i, orText(strings.TrimSpace(res.Out), "?"))
		}
	}
	// 7, 7b) crash dialogs hidden, NetworkWatchlistService off (persistent; one shell)
	persistent := func() { m.setupPersistentSettings(ctx, i) }
	installSources := func() {
		// 7c) installing APKs from any source (persistent; every boot covers newly installed apps): an emulator
		//     is no phone. Toggles the user changed stay; every install still asks in the system installer
		res := m.shell(ctx, i, allowInstallSourcesScript, 0)
		if res.Code != 0 {
			m.Log.Warnf("实例 %d 放开「安装未知应用」没做完（这些来源装 APK 仍会被拦）: %s",
				i, orText(tail(strings.Join(strings.Fields(res.Out), " "), 300), fmt.Sprintf("退出码 %d", res.Code)))
		} else if strings.TrimSpace(res.Out) != "" {
			m.Log.Debugf("实例 %d 本次允许安装未知应用: %s", i, strings.Join(strings.Fields(res.Out), " "))
		}
	}
	// 7d) host input method: install, enable, make it the default by the rules (every boot)
	// (logPath is this boot's emulator log unless the instance was simply adopted)
	ime := func() {
		r.HostIME = m.setupHostIme(ctx, i, mode != setupAdopted, logPath, prog)
		m.setupGuestInstaller(ctx, i)
		prog.readyStep(readyStepTune)
	}
	// 8) network: Wi-Fi always on (games then skip "not on Wi-Fi" prompts); fastpath sends bulk traffic over
	//    eth0 (the virtual Wi-Fi alone does about 6 MB/s). The Wi-Fi switch persists in /data: set every boot
	network := func() { m.setupNetwork(ctx, i) }
	// 8b) no vCPU halts while the data disk is busy with small requests (see the script's header); after 1 (spare)
	idlepoll := func() { m.setupIdlepoll(ctx, i, idlepollCap(cores, spare)) }
	logs := func() {
		// 9) guest logs follow the latest per-instance policy, including after a guest-only reboot.
		if _, err := m.applyDiagnosticGuest(ctx, i); err != nil {
			m.Log.Warnf("实例 %d 设置日志缓冲区失败: %v", i, err)
		}
		r.LogcatFile = m.ensureLogcat(ctx, i)
	}
	firstBoot := func() {
		if !m.initialized(i) {
			prog.needReady()
			prog.emit("first_boot", fmt.Sprintf("实例 %d 首次开机初始化", i), progressFirstBoot)
			m.firstBootInit(ctx, i)
			r.FirstBoot = true
			prog.readyStep(readyStepTune)
			return
		}
		// 9b) the stock launcher stays removed (pixellauncher.go): an older start lost its removal to a restart
		if mode != setupAdopted {
			m.ensurePixelLauncherRemoved(ctx, i)
		}
	}
	keepalive := func() {
		// Changing the switch while running takes effect after reboot. Adopting an
		// already configured boot must keep the current watcher and its timers.
		if mode != setupAdopted {
			m.setupAppKeepalive(ctx, i)
		}
	}
	// 10) A plain adopt keeps this boot's orientation, including a turn made after boot. After firstBoot in tail (it
	//     reads r.FirstBoot); in the lanes the instance is initialized, so r.FirstBoot stays false.
	orient := func() {
		if mode != setupAdopted || r.FirstBoot {
			m.setupOrientation(ctx, inst, orientation)
		}
	}
	// 10b) hand the clusters the guest freed back to the host, at most once a day (best effort, see autotrim.go)
	trim := func() { m.autoTrim(ctx, i, mode) }
	// 12) download disks (dldisk.go). After the guest library fixes (0a): the framework restart there remounts the
	//     shared storage, and a disk mounted on it before would be gone with it
	dlDisk := func() { m.setupDownloadDisk(ctx, i, settings) }
	// 12a) Arknights' resource files watched, and what they hold when the game cannot load them (reswatch.go,
	//      ModAVD/ModAVD#89). Also after 0a: a scene compares /data/media with the FUSE view, which the framework
	//      restart there mounts anew. Every mode, an adopted instance too: the script starts no second watcher. After 12
	resWatch := func() { m.setupResWatch(ctx, i, settings) }
	// 12b) listed games that have not chosen a display mode start in Vulkan (vkmode.go, ModAVD#222); after 12
	vkMode := func() { m.setupVulkanMode(ctx, i) }
	// 12c) the guest library fixes of 0a written into the instance's own overlay when it boots with a writable system
	//      image (guestbake.go, ModAVD/ModAVD#520): its next boots skip the mount and the zygote restart. After 0a;
	//      nothing else of this boot needs it, so a lane of its own
	bake := func() { m.bakeGuestFixes(ctx, inst, settings, mode) }
	// 13) the guest's clock source into the log, its kernel log's clock lines saved when an x86_64 guest is not on
	//     tsc (clocksource.go, ModAVD#110). Last: the later the one read, the more of a fallback during boot it sees
	clock := func() { m.recordClocksource(ctx, inst) }

	tail := []func(){tune, shot, diskLog, dataSpace, writeback, balloon, cpuinfo, persistent, installSources, ime,
		network, idlepoll, logs, firstBoot, keepalive, orient, trim, dlDisk, resWatch, vkMode, bake, clock}
	total := len(steps) + len(tail)
	for k, step := range steps {
		if m.bootStopped(i, p) {
			return r, errBootStopped
		}
		if err := ctxErr(ctx); err != nil {
			return r, err
		}
		prog.readyPercent(k, total)
		step()
	}
	if !afterBootParallel || !m.initialized(i) {
		for k, step := range tail {
			if m.bootStopped(i, p) {
				return r, errBootStopped
			}
			if err := ctxErr(ctx); err != nil {
				return r, err
			}
			prog.readyPercent(len(steps)+k, total)
			step()
		}
		prog.readyPercent(total, total)
		return r, ctxErr(ctx)
	}

	// Every lane holds the order its steps need: 8b sizes its loops by 1's spare; 3 names the memory 2 opened; the
	// download disk's first round (12) judges free space on the file system 3b grew; 12a and 12b come after 12. Steps
	// of different lanes have no order between them. The clock source (13) is read after all of them.
	lanes := [][]func(){
		{tune, idlepoll, writeback, balloon, trim},
		{shot, diskLog, cpuinfo},
		{persistent, installSources, ime, firstBoot, keepalive},
		{network},
		{logs},
		{orient},
		{dataSpace, dlDisk, resWatch, vkMode},
		{bake},
	}
	var (
		wg      sync.WaitGroup
		done    atomic.Int32
		stopped atomic.Bool
		latch   sync.Once
		stopErr error // why the lanes stopped, as first seen: a stop request taken back later still stopped them
	)
	done.Store(int32(len(steps)))
	halt := func() bool {
		if stopped.Load() {
			return true
		}
		var why error
		if err := ctxErr(ctx); err != nil {
			why = err
		} else if m.bootStopped(i, p) {
			why = errBootStopped
		}
		if why == nil {
			return false
		}
		latch.Do(func() { stopErr = why; stopped.Store(true) })
		return true
	}
	for _, lane := range lanes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, step := range lane {
				if halt() {
					return
				}
				step()
				prog.readyPercent(int(done.Add(1)), total)
			}
		}()
	}
	// /sdcard (see waitSDCard), alongside: the framework restarts that take it away (0a, 0b) are behind. Once the
	// lanes are done and it is still not there, the setup's record says that is what it waits for.
	sdcard := make(chan struct{})
	go func() {
		defer close(sdcard)
		r.SDCardReady = m.waitSDCardUntil(ctx, i, halt)
	}()
	r.SDCardChecked = true
	wg.Wait()
	select {
	case <-sdcard:
	default:
		if !halt() {
			prog.readySDCard()
		}
		<-sdcard
	}
	if stopped.Load() {
		return r, stopErr
	}
	// The answer the sdcard lane got may be seconds old: Android can restart under the same QEMU while the lanes run
	// (bootwatch.go). Ask once more now; only a no sends start back to its own timed wait.
	if r.SDCardReady && m.shell(ctx, i, sdcardProbe, statusAdbTimeout).Code != 0 {
		r.SDCardChecked, r.SDCardReady = false, false
	}
	if m.bootStopped(i, p) {
		return r, errBootStopped
	}
	if err := ctxErr(ctx); err != nil {
		return r, err
	}
	clock()
	prog.readyPercent(total, total)
	return r, ctxErr(ctx)
}

// afterBootFindQemu is how afterBoot finds the qemu it tunes and checks for a stop (m.findQemu, the real scan; a
// variable for the tests).
var afterBootFindQemu = (*Manager).findQemu

// afterBootParallel: the tuning steps of afterBoot run in lanes (false: one after another, as before 12-11; a
// variable for the tests).
var afterBootParallel = true

// setupPersistentSettings is steps 7 and 7b in one guest shell: nobody taps crash / ANR dialogs on an unattended
// instance and they cover the game; NetworkWatchlistService hashes every APK in full once a day has passed since the
// last boot (about 4 GB into the page cache, the whole guest RAM then stays resident on the host), read when
// system_server starts, so effective from the next boot. Both persistent. The exit code is the watchlist's.
func (m *Manager) setupPersistentSettings(ctx context.Context, i int) {
	res := m.shell(ctx, i, persistentSettingsCommand, 0)
	if res.Code != 0 {
		m.Log.Warnf("实例 %d 关闭 NetworkWatchlistService 失败（下次开机仍会把安装包整个读一遍）: %s",
			i, orText(tail(res.Out, 200), fmt.Sprintf("退出码 %d", res.Code)))
	}
}

const persistentSettingsCommand = "settings put global hide_error_dialogs 1; settings put global network_watchlist_enabled 0"

// statusMarker separates what a guest script printed when started from its `status` output, the two run in one shell.
const statusMarker = "--modavd-status--"

// cutStatus splits the output of "<start>; echo statusMarker; <status>": before is the start's output, status the
// status's ("" when the marker is missing: the shell failed before it).
func cutStatus(out string) (before, status string) {
	before, status, found := strings.Cut(out, statusMarker)
	if !found {
		return out, ""
	}
	return before, strings.TrimLeft(status, "\r\n")
}

// withStatus is "<start>; echo statusMarker; su 0 sh <remote> status".
func withStatus(start, remote string) string {
	return start + "; echo " + statusMarker + "; su 0 sh " + remote + " status"
}

// waitSDCardUntil is waitSDCard that also gives up once halt says the boot is being stopped.
func (m *Manager) waitSDCardUntil(ctx context.Context, i int, halt func() bool) bool {
	return pollUntil(ctx, sdcardMountWait, 500*time.Millisecond, func() bool {
		return halt() || m.shell(ctx, i, sdcardProbe, statusAdbTimeout).Code == 0
	}) && !halt()
}

// affinityLockWait is how long tuneHostScheduling waits for the lock around read-choose-pin.
const affinityLockWait = 10 * time.Second

// affinityLockPath is that lock, %LOCALAPPDATA%\ModAVD\affinity.lock: instances booting at the same time (one modavd
// process each, or several roots) must not all read the same load and pick the same group. The same for every process
// of the user, elevated or not; other users' processes are not excluded.
func affinityLockPath() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
	}
	return filepath.Join(base, "ModAVD", "affinity.lock")
}

// tuneHostScheduling raises the instance's qemu p to above normal priority and, on X3D parts, pins it to one of the L3
// groups (09-28 on a 7950X3D, Honkai: qemu CPU -20%, the game's main thread CPU per frame -25%; the high-clock CCD was
// no better than default). Only pinned when the L3 sizes differ; otherwise Windows decides. Which group: see planHost
// (ModAVD#34: pinning every instance to the big group left the other CCD idle). Only p is changed; every other qemu
// on the host, production's included, is only read. Returns the note for the log and the plan (its Spare sizes the
// busy loops of setupIdlepoll). settings says whether qemu's power throttling is turned off (qos_boost).
func (m *Manager) tuneHostScheduling(p host.Process, cores int, settings instsettings.Settings) (string, hostPlan) {
	if !root.CurrentPlatform().Windows() {
		plan := planHost(nil, hostCPUs(nil), m.otherQemus(p, cores), cores)
		return "使用系统默认调度", plan
	}
	var notes []string
	if err := host.SetAboveNormalPriority(p); err != nil {
		notes = append(notes, fmt.Sprintf("设优先级失败（%v）", err))
	} else {
		notes = append(notes, "优先级高于正常")
	}
	notes = append(notes, qosBoostNote(settings.QoSBoost, settings.Origin(instsettings.KeyQoSBoost),
		func() error { return host.DisableExecutionThrottling(p) }))
	groups := host.L3Groups()
	if hasBigL3(groups) {
		lock, ok, err := host.Lock(affinityLockPath(), affinityLockWait)
		if err != nil || !ok {
			notes = append(notes, "拿不到绑核锁，不绑核")
			plan := planHost(nil, hostCPUs(groups), m.otherQemus(p, cores), cores)
			return strings.Join(notes, "，"), plan
		}
		defer lock.Unlock()
	}
	plan := planHost(groups, hostCPUs(groups), m.otherQemus(p, cores), cores)
	if !hasBigL3(groups) {
		return strings.Join(notes, "，"), plan
	}
	if plan.Unread > 0 {
		notes = append(notes, fmt.Sprintf("%d 个 qemu 读不到绑核，按绑在大 L3 算", plan.Unread))
	}
	if plan.Group < 0 {
		notes = append(notes, fmt.Sprintf("各组 L3 空余核数 %v 都不够 %d 个 vCPU，不绑核", plan.Free, cores))
	} else if err := host.SetAffinity(p, plan.Mask); err != nil {
		notes = append(notes, fmt.Sprintf("绑核失败（%v）", err))
	} else {
		notes = append(notes, fmt.Sprintf("绑定 L3 %d MB 的核心 %s（各组空余核数 %v，本实例 %d 个 vCPU）",
			groups[plan.Group].Size>>20, cpuRanges(plan.Mask), plan.Free, cores))
	}
	return strings.Join(notes, "，"), plan
}

// The execution speed throttling of qemu is turned off by default (ModAVD/ModAVD#290): a headless or background
// instance is otherwise an EcoQoS candidate, which on hybrid processors means the efficiency cores and lower clocks for
// the translated game's main thread. MODAVD_QOS_BOOST=0 or qos_boost = false in the instance's modavd.toml
// (instsettings) leave it to Windows (A/B runs, and the way back).

// qosBoostNote runs disable (host.DisableExecutionThrottling) when on, and says what came of it for the scheduling
// line; off, why names what turned it off (instsettings.Settings.Origin). A Windows without the switch is no failure.
func qosBoostNote(on bool, why string, disable func() error) string {
	if !on {
		return "按 " + why + " 不关进程节流"
	}
	switch err := disable(); {
	case err == nil:
		return "已关进程节流"
	case errs.CodeOf(err) == errs.Unsupported:
		return "系统不支持关进程节流，跳过"
	default:
		return fmt.Sprintf("关进程节流失败（%v）", err)
	}
}

// hostCPUs is the logical processor count: those under an L3 group, at least runtime.NumCPU.
func hostCPUs(groups []host.L3Group) int {
	var all uint64
	for _, g := range groups {
		all |= g.Mask
	}
	return max(bits.OnesCount64(all), runtime.NumCPU())
}

// otherQemu is another qemu on the host as planHost counts it.
type otherQemu struct {
	Mask  uint64 // affinity mask; 0 when it could not be read
	Cores int    // vCPUs
}

// otherQemus reads (never changes) every qemu process on the host except self: this root's, another root's,
// production's. vCPUs: hw.cpu.ncore of this root's instance it runs, else "-cores N" on its command line, else cores
// (the vCPU count is in the AVD config, not on a modavd or AUTO-MAS command line).
func (m *Manager) otherQemus(self host.Process, cores int) []otherQemu {
	procs, err := host.ListProcesses()
	if err != nil {
		return nil
	}
	var insts []*avd.Instance
	var plan root.PortPlan
	if m.Root != nil {
		insts, _ = avd.List(m.Root)
		plan = m.Root.Ports()
	}
	var out []otherQemu
	for _, q := range procs {
		if q.PID == self.PID || !isQemuName(q.Name) {
			continue
		}
		o := otherQemu{Cores: cores}
		if mask, err := host.GetAffinity(q); err == nil {
			o.Mask = mask
		}
		if cmdline, err := q.CommandLine(); err == nil {
			o.Cores = m.qemuCores(q, cmdline, insts, plan, cores)
		}
		out = append(out, o)
	}
	return out
}

// qemuCores is the vCPU count of qemu q (see otherQemus); insts are this root's instances, plan its port plan.
func (m *Manager) qemuCores(q host.Process, cmdline []string, insts []*avd.Instance, plan root.PortPlan, def int) int {
	for _, in := range insts {
		if cmdlineMatches(cmdline, root.AvdName(in.Index), plan.Console(in.Index)) &&
			adb.QemuBelongsTo(m.Root, q, in.Index) {
			if n, ok := in.CPU(); ok && n > 0 {
				return n
			}
			break
		}
	}
	for k := 0; k+1 < len(cmdline); k++ {
		if cmdline[k] == "-cores" {
			if n, err := strconv.Atoi(cmdline[k+1]); err == nil && n > 0 {
				return n
			}
		}
	}
	return def
}

// hasBigL3 is true when the L3 groups differ in size (AMD X3D).
func hasBigL3(groups []host.L3Group) bool {
	if len(groups) < 2 {
		return false
	}
	lo, hi := groups[0].Size, groups[0].Size
	for _, g := range groups {
		lo, hi = min(lo, g.Size), max(hi, g.Size)
	}
	return hi > lo
}

// hostPlan is where an instance goes and what is left of the host.
type hostPlan struct {
	Group int    // index in the L3 group list; -1: not pinned
	Mask  uint64 // processors of Group
	Free  []int  // free logical processors per group before this instance (nil without differing L3 groups)
	// Spare is the logical processors left after every qemu's vCPUs, this instance's included: in Group when pinned,
	// on the whole host otherwise. May be negative.
	Spare  int
	Unread int // other qemu whose affinity could not be read
}

// planHost is the pure decision. Without differing L3 groups nothing is pinned. Otherwise each other qemu loads the
// groups with its vCPUs in proportion to the processors its mask has in each (a mask inside one group loads that
// group only, one covering all of them spreads by group size); one whose mask could not be read counts as pinned to
// the big L3, as AUTO-MAS and older modavd pin. The instance goes to the group with the largest free share (free
// processors over the group's processors), the bigger L3 on a tie, then the lower mask: alone it gets the big L3 as
// before, also where the groups differ in processor count (Ryzen AI 300: 8 Zen5 threads with 16 MB, 16 Zen5c threads
// with 8 MB), and on equal groups (7950X3D) the share orders like the free count. A group with fewer free processors
// than cores is no option, and when none is left the instance is not pinned and Windows spreads it.
func planHost(groups []host.L3Group, hostCPUs int, others []otherQemu, cores int) hostPlan {
	plan := hostPlan{Group: -1, Spare: hostCPUs - cores}
	for _, o := range others {
		plan.Spare -= o.Cores
		if o.Mask == 0 {
			plan.Unread++
		}
	}
	if !hasBigL3(groups) {
		return plan
	}
	big := 0
	var all uint64
	for k, g := range groups {
		all |= g.Mask
		if g.Size > groups[big].Size || g.Size == groups[big].Size && g.Mask < groups[big].Mask {
			big = k
		}
	}
	load := make([]float64, len(groups))
	for _, o := range others {
		m := o.Mask & all
		if o.Mask == 0 {
			m = groups[big].Mask
		} else if m == 0 { // outside every group (another processor group): Windows' business, spread
			m = all
		}
		n := float64(bits.OnesCount64(m))
		for k, g := range groups {
			load[k] += float64(o.Cores) * float64(bits.OnesCount64(m&g.Mask)) / n
		}
	}
	plan.Free = make([]int, len(groups))
	total := make([]int, len(groups))
	for k, g := range groups {
		total[k] = bits.OnesCount64(g.Mask)
		plan.Free[k] = total[k] - int(math.Round(load[k]))
	}
	for k, g := range groups {
		if plan.Free[k] < cores {
			continue
		}
		c := plan.Group
		if c < 0 {
			plan.Group, plan.Mask = k, g.Mask
			continue
		}
		// free share: Free[k]/total[k] against Free[c]/total[c], without division
		share, other := plan.Free[k]*total[c], plan.Free[c]*total[k]
		if share > other || share == other &&
			(g.Size > groups[c].Size || g.Size == groups[c].Size && g.Mask < groups[c].Mask) {
			plan.Group, plan.Mask = k, g.Mask
		}
	}
	if plan.Group >= 0 {
		plan.Spare = plan.Free[plan.Group] - cores
	}
	return plan
}

// cpuRanges renders a mask as "0–15" / "0–7,16–23".
func cpuRanges(mask uint64) string {
	var parts []string
	for c := 0; c < 64; c++ {
		if mask>>c&1 == 0 {
			continue
		}
		e := c
		for e+1 < 64 && mask>>(e+1)&1 == 1 {
			e++
		}
		if e == c {
			parts = append(parts, strconv.Itoa(c))
		} else {
			parts = append(parts, fmt.Sprintf("%d–%d", c, e))
		}
		c = e
	}
	return strings.Join(parts, ",")
}

// setupGuestWriteback sets the guest dirty_expire / dirty_writeback to 200 / 100 cs and reads them back (10-04 hard
// kill tests, deleting then renaming the temp file came back 0 bytes up to 34 s after the write at
// the default 3000 / 500; 200 / 100 shrinks that to about 5 s for ~14% more host writes).
func (m *Manager) setupGuestWriteback(ctx context.Context, i int) {
	res := m.su(ctx, i, fmt.Sprintf("echo %d > /proc/sys/vm/dirty_expire_centisecs; "+
		"echo %d > /proc/sys/vm/dirty_writeback_centisecs; "+
		"cat /proc/sys/vm/dirty_expire_centisecs /proc/sys/vm/dirty_writeback_centisecs",
		guestDirtyExpireCs, guestDirtyWritebackCs), 0)
	expire, writeback, ok := parseWriteback(res.Out)
	if ok && expire == guestDirtyExpireCs && writeback == guestDirtyWritebackCs {
		m.Log.Infof("实例 %d 客体回写: dirty_expire %d cs、dirty_writeback %d cs", i, expire, writeback)
	} else {
		m.Log.Warnf("实例 %d 客体回写没设上（要 %d/%d）: %s", i, guestDirtyExpireCs, guestDirtyWritebackCs, tail(res.Out, 200))
	}
}

// parseWriteback reads the first two fields as integers (AUTO-MAS _int per field); ok=false when either is not one.
func parseWriteback(out string) (expire, writeback int, ok bool) {
	f := strings.Fields(out)
	if len(f) < 2 {
		return 0, 0, false
	}
	e, err1 := strconv.Atoi(f[0])
	w, err2 := strconv.Atoi(f[1])
	return e, w, err1 == nil && err2 == nil
}

func (m *Manager) setupBalloon(ctx context.Context, i int) {
	if root.CurrentPlatform().MirrorOS == "macos" {
		m.Log.Infof("实例 %d 当前 macOS 模拟器未启用空闲页上报气球", i)
		return
	}
	const param = "/sys/module/page_reporting/parameters/page_reporting_order"
	res := m.su(ctx, i, fmt.Sprintf("ls /sys/bus/virtio/drivers/virtio_balloon | grep -c virtio; echo %d > %s; cat %s",
		balloonReportingOrder, param, param), 0)
	bound, current, ok := balloonState(res.Out, balloonReportingOrder)
	if !ok {
		m.Log.Warnf("实例 %d 空闲页上报没就位：气球设备绑定 %s，page_reporting_order %s（要 %d）；模拟器要 sdk-mas19 起的自编 qemu",
			i, bound, current, balloonReportingOrder)
	} else {
		m.Log.Infof("实例 %d 空闲页上报: 气球设备绑定 %s，page_reporting_order %s", i, bound, current)
	}
}

// balloonState: the bound virtio_balloon device count and the order read back ("?" when missing); ok when a device
// is bound and the order is the wanted one.
func balloonState(out string, order int) (bound, current string, ok bool) {
	parts := strings.Fields(out)
	bound, current = "?", "?"
	if len(parts) > 0 {
		bound = parts[0]
	}
	if len(parts) > 1 {
		current = parts[1]
	}
	ok = bound != "" && bound != "0" && bound != "?" && current == strconv.Itoa(order)
	return bound, current, ok
}

func (m *Manager) setupNetwork(ctx context.Context, i int) {
	remote, ok := m.pushGuestScript(ctx, i, guest.WifiFastpath)
	if !ok {
		m.shell(ctx, i, wifiEnableCommand, 0)
		return
	}
	// Wi-Fi on, fastpath on, its watcher, its status: one guest shell
	_, status := cutStatus(m.shell(ctx, i, withStatus(wifiEnableCommand+"; su 0 sh "+remote+" on; su 0 sh "+remote+" daemon",
		remote), 0).Out)
	if warn, msg := fastpathReport(i, status); warn {
		m.Log.Warnf("%s", msg)
	} else {
		m.Log.Infof("%s", msg)
	}
}

const wifiEnableCommand = "su 0 svc wifi enable"

// fastpathReport judges `mas-wifi-fastpath.sh status`: the IPv4 rule is in place, or at least the watcher runs
// (right after boot eth0 often has no routing table yet; the watcher adds the rule within 10 s once it has).
func fastpathReport(i int, status string) (warn bool, msg string) {
	lines := parseStatusLines(status)
	if strings.Contains(lines["rule4"], "lookup eth0") {
		return false, fmt.Sprintf("实例 %d 网络: WiFi 开，fastpath 生效（%s）", i, lines["rule4"])
	}
	if lines["watchers"] != "" {
		return false, fmt.Sprintf("实例 %d 网络: WiFi 开，fastpath 守护已起（pid %s），规则在 eth0 就绪后由守护补上", i, lines["watchers"])
	}
	return true, fmt.Sprintf("实例 %d fastpath 没起来: %s", i, tail(status, 300))
}

// idlepollCap is how many busy loops an instance with cores vCPUs may start: one per vCPU, but no more than the logical
// processors left after every qemu's vCPUs, this instance's included (spare, see hostPlan: in its L3 group when
// pinned, on the whole host otherwise), so the host keeps room for qemu's own threads and everything else on it.
// ModAVD#34 A/B on a 7950X3D, 8 KB write + fsync: one 6-vCPU instance does 15 MB/s with 6 loops, 14 with 4, 12.5 with
// 3, 11 with 1 or 2 and with none; four of them with one loop per vCPU whenever the vCPUs fit made each no faster
// while production ran beside them, with the host at 91-94% CPU instead of 67-88%. #34 itself was one loop per vCPU
// on three instances pinned to the same 16 processors, 18 saturated host threads. Fixed at boot: an instance starting
// later sees more load and gets fewer, so the loops of all running instances stay within what was spare.
func idlepollCap(cores, spare int) int {
	return max(0, min(cores, spare))
}

// guestPollsItself: the guest booted with the _CST table of syncIOQemuArgs and registered acpi_idle (driver is the
// content of /sys/devices/system/cpu/cpuidle/current_driver, "none" without the table). Its menu governor then
// busy-waits on the CPU whose task waits for I/O, for as long as that pays.
func guestPollsItself(driver string) bool {
	return strings.TrimSpace(driver) == "acpi_idle"
}

// setupIdlepoll starts the watcher with at most limit busy loops per burst, unless the guest busy-waits by itself:
// the loops then add nothing and keep every vCPU busy for the whole burst. 11-10, Arknights resource download on a
// 6-vCPU instance with the table: 10.4-11.8 MiB/s and 6.0 host cores for qemu with the loops, 11.3-12.1 MiB/s and
// 3.8 cores without.
func (m *Manager) setupIdlepoll(ctx context.Context, i int, limit int) {
	if guestPollsItself(m.shell(ctx, i, "cat /sys/devices/system/cpu/cpuidle/current_driver", 0).Out) {
		m.Log.Infof("实例 %d 密集读写加速: 客体等读写时自己忙等（acpi_idle），不起忙等守护", i)
		return
	}
	remote, ok := m.pushGuestScript(ctx, i, guest.IdlePoll)
	if !ok {
		return
	}
	started, status := cutStatus(m.shell(ctx, i, withStatus(fmt.Sprintf("su 0 sh %s daemon %d", remote, limit), remote), 0).Out)
	if warn, msg := idlepollReport(i, started, status); warn {
		m.Log.Warnf("%s", msg)
	} else {
		m.Log.Infof("%s", msg)
	}
}

// idlepollReport judges `mas-idlepoll.sh daemon` + `status`: running when a watcher pid is listed.
func idlepollReport(i int, started, status string) (warn bool, msg string) {
	lines := parseStatusLines(status)
	if lines["watchers"] != "" {
		return false, fmt.Sprintf("实例 %d 密集读写加速: 守护已起（pid %s，数据盘 %s，忙等上限 %s）", i, lines["watchers"],
			orText(lines["disk"], "?"), orText(lines["max"], "每个 vCPU 一个"))
	}
	return true, fmt.Sprintf("实例 %d 密集读写加速没起来: %s", i, tail(strings.TrimSpace(started)+" / "+status, 300))
}

// parseStatusLines maps "key: value" lines (key as is, value trimmed; a line without ':' maps to ""), later lines
// winning, like AUTO-MAS's dict over str.partition(":").
func parseStatusLines(out string) map[string]string {
	lines := map[string]string{}
	for _, line := range outputLines(out) {
		key, value, _ := strings.Cut(line, ":")
		lines[key] = strings.TrimSpace(value)
	}
	return lines
}

// A portrait instance lets apps request landscape; a landscape instance keeps
// its fixed display for automation. Reapply the policy because Android saves
// fixed-to-user-rotation across boots, including on older portrait instances.
//
// A failure is only a warning, as before: a slow or dropped adb shell right after boot must not fail the start.
// Each attempt holds the config lock for at most bootRotationTimeout, so a title-bar callback waiting for it
// (root's 10-second lock wait) still gets through.
func (m *Manager) setupOrientation(ctx context.Context, inst *avd.Instance, orientation string) {
	i := inst.Index
	if res := m.shell(ctx, i, "wm set-letterbox-style --isEducationEnabled false", 0); res.Code != 0 {
		m.Log.Warnf("实例 %d 方向没设好: %s", i, "关信箱引导: "+tail(res.Out, 200))
	}
	if orientation == "" {
		return // Only the letterbox setting is lost on a guest-only reboot.
	}
	var (
		rot   int
		fixed string
		err   error
	)
	for attempt := 1; attempt <= bootRotationAttempts; attempt++ {
		if ctx.Err() != nil {
			return
		}
		rot, fixed, err = m.applyBootRotation(ctx, inst, orientation)
		if err == nil {
			break
		}
	}
	if err != nil {
		m.Log.Warnf("%s", err.Error())
		return
	}
	rotation := m.shell(ctx, i, "dumpsys window displays | grep -m1 -oE mDisplayRotation=ROTATION_[0-9]+", 0)
	text := "横屏"
	if fixed == "disabled" {
		text = "竖屏"
	}
	m.Log.Infof("实例 %d 方向: %s，user_rotation=%d，fixed-to-user-rotation=%s，当前 %s", i, text, rot, fixed, parseRotation(rotation.Out))
}

const (
	bootRotationAttempts = 2
	bootRotationTimeout  = 5 * time.Second
)

// applyBootRotation is one attempt of setupOrientation under the config lock. A title-bar turn recorded in the
// setup marker of this qemu wins over the launch setting.
func (m *Manager) applyBootRotation(ctx context.Context, inst *avd.Instance, orientation string) (int, string, error) {
	i := inst.Index
	lock, err := m.Root.LockInstanceConfig(i)
	if err != nil {
		return 0, "", err
	}
	defer lock.Unlock()
	rot := bootUserRotation(inst, orientation)
	if marker, ok := m.readSetupMarker(i); ok && marker.ClickedRotation != nil {
		q, running, _ := startFindQemu(m, i)
		if n := *marker.ClickedRotation; running && marker.matches(q) && n >= 0 && n <= 3 {
			orientation, rot = marker.Orientation, n
		}
	}
	fixed, err := m.applyUserRotation(ctx, i, orientation, rot, bootRotationTimeout)
	return rot, fixed, err
}

func (m *Manager) applyUserRotation(ctx context.Context, i int, orientation string, rot int, timeout time.Duration) (string, error) {
	fixed := "enabled"
	if orientation == avd.OrientationPortrait {
		fixed = "disabled"
	}
	cmd := fmt.Sprintf("wm user-rotation lock %d && wm fixed-to-user-rotation %s", rot, fixed)
	if res := m.shell(ctx, i, cmd, timeout); res.Code != 0 {
		return "", errs.Newf(errs.NotReady, "实例 %d 方向没设好: %s", i, "设置方向: "+tail(res.Out, 200))
	}
	return fixed, nil
}

// hardware-qemu.ini describes the running canvas. Its initial orientation is the
// boot animation's orientation, so the target comes from the launch setting.
func bootUserRotation(inst *avd.Instance, orientation string) int {
	width, height, _ := inst.Display(0)
	if hw, err := avd.ReadIni(filepath.Join(inst.Dir, "hardware-qemu.ini")); err == nil {
		w, _ := strconv.Atoi(hw.Value("hw.lcd.width"))
		h, _ := strconv.Atoi(hw.Value("hw.lcd.height"))
		if w > 0 && h > 0 {
			width, height = w, h
		}
	}
	return userRotationFor(orientation, width, height)
}

// Match the emulator window: its skin turns in the opposite direction to Android.
func userRotationFor(orientation string, width, height int) int {
	if orientation == avd.OrientationPortrait && width > height {
		return 3
	}
	if orientation == avd.OrientationLandscape && height > width {
		return 1
	}
	return 0
}

// parseRotation takes the mDisplayRotation= line only: when grep -m1 exits early dumpsys adds a "Broken pipe" line.
func parseRotation(out string) string {
	for _, line := range outputLines(out) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "mDisplayRotation=") {
			_, v, _ := strings.Cut(line, "=")
			return v
		}
	}
	return "读不到"
}

// initialized: mas-avd.json instances.<i>.initialized is truthy (Python `if not meta.get("initialized")`).
func (m *Manager) initialized(i int) bool {
	meta := m.Root.InstanceMeta(i)
	if meta == nil {
		return false
	}
	return jsonTruthy(meta.Get("initialized"))
}

// jsonTruthy is Python's truth value of a JSON value.
func jsonTruthy(v *jsonord.Value) bool {
	switch v.Kind() {
	case jsonord.Bool:
		b, _ := v.BoolVal()
		return b
	case jsonord.Number:
		f, ok := v.Float()
		return !ok || f != 0
	case jsonord.String:
		s, _ := v.Str()
		return s != ""
	case jsonord.Array:
		return len(v.Items()) > 0
	case jsonord.Object:
		return v.Obj() != nil && v.Obj().Len() > 0
	}
	return false
}

// joinNonEmptyLines joins the trimmed non-empty lines of out.
func joinNonEmptyLines(out, sep string) string {
	var lines []string
	for _, line := range outputLines(out) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, sep)
}

// lastNonEmptyLine is the last trimmed non-empty line, "" when none.
func lastNonEmptyLine(out string) string {
	lines := outputLines(out)
	for k := len(lines) - 1; k >= 0; k-- {
		if line := strings.TrimSpace(lines[k]); line != "" {
			return line
		}
	}
	return ""
}

func orText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// pyList renders a list of strings the way AUTO-MAS's messages show one (Python repr): ['a', 'b'], so multi-line
// adb output stays on one line.
func pyList(items []string) string {
	quoted := make([]string, len(items))
	for k, s := range items {
		quoted[k] = pyRepr(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// pyRepr is Python's repr of a str: single quotes unless the text has a single and no double quote; backslash, the
// quote, \n \r \t and other control characters escaped; printable non-ASCII kept.
func pyRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == '\\' || r == rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}
