package emu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/avd"
	"modavd/internal/errs"
	"modavd/internal/host"
	"modavd/internal/instsettings"
	"modavd/internal/keymap"
	"modavd/internal/root"
	"modavd/internal/theme"
)

// adbServerStartTimeout is how long a launch waits for the private server (AUTO-MAS ensure_adb_server default).
const adbServerStartTimeout = 20 * time.Second

// buildLaunchArgs is the emulator.exe argument list: AUTO-MAS build_launch_args item for item, then no netsim (each
// switch was verified on real instances; the long reasons for AUTO-MAS's switches are in its docstring):
//   - cold boot (-no-snapshot), like MAS does with LDPlayer / MuMu every round;
//   - no boot animation (-no-boot-anim) without a window, and on Windows with one too: there the manager's boot
//     cover hides the window until the boot is done (overlay.go), so nobody sees it, and without it the boot
//     completes 1–2.5 s sooner (12-11, a windowed 4-core instance: 27.3–28.7 -> 26.2 s until start returns). The
//     cover is Windows only (overlay_other.go), so a window elsewhere keeps the animation as its only sign of
//     progress (skipBootAnim);
//   - -audio none and -feature -VirtioSndCard: no host sound and no guest sound card (the image's virtio-snd ignores
//     hw.audio*); qemu CPU on the 1999 main screen 147% -> 104%. Both are left out only for a boot that gets sound
//     (o.sound): the instance's sound mode (avd.SoundModeMeta; ModAVD/ModAVD#226, #373) is "always", or "window"
//     and this boot has the window; the emulator shows its volume button exactly when it was not started with
//     -audio none;
//   - -save-path: the folder the emulator's screenshot button saves to (o.savePath, screenshotSavePath;
//     ModAVD/ModAVD#231); left out when empty, and the emulator keeps its own default;
//   - -memory: the instance's own setting (avd.MemoryFor), hw.ramSize is left alone;
//   - the Windows balloon (free page reporting) is on; QuickbootFileBacked has to be off for it, or the guest RAM is
//     a file mapping whose pages qemu cannot drop;
//   - VulkanBatchedDescriptorSetUpdate: without it Endfield's render thread spent 67.5% in synchronous
//     vkAllocateDescriptorSets round trips;
//   - disk write-through: the guest sends no flushes, yet a hard kill keeps what was written (nobarrier broke 3/3
//     AVDs, this 6/6 survived). Everything after -qemu belongs to QEMU, so it comes last;
//   - no netsim (-WiFiPacketStream, -BluetoothEmulation, -Uwb): all emulators of a Windows user share one netsimd
//     (found in TMPDIR, else %LOCALAPPDATA%\Temp), and once it wedges no instance on the machine boots (ModAVDManager
//     #32). Wi-Fi then comes from the emulator's own hostapd and slirp, where it falls back when netsim is unreachable;
//     no Bluetooth, which the first boot turns off anyway. Uwb is on in the SDK defaults, only the image keeps it off.
//
// qemuExtra comes last, still inside the -qemu part: the manager's own QEMU arguments (syncIOQemuArgs).
//
// On Windows the guest kernel also gets tsc=nowatchdog (tscNoWatchdogArgs).
//
// The window is not an instance option: it is decided at boot by whoever starts it.
func buildLaunchArgs(avdName string, console, memoryMB int, o launchOptions, qemuExtra ...string) []string {
	args := []string{
		"-avd", avdName,
		"-no-snapshot",
		"-gpu", "host",
		"-ports", fmt.Sprintf("%d,%d", console, console+1),
		"-grpc", strconv.Itoa(console + 2),
		"-grpc-use-token",
	}
	if !o.sound {
		args = append(args, "-audio", "none")
	}
	args = append(args, "-memory", strconv.Itoa(memoryMB))
	if o.savePath != "" {
		args = append(args, "-save-path", o.savePath)
	}
	if o.headless {
		args = append(args, "-no-window")
	}
	if skipBootAnim(o.headless, root.CurrentPlatform().Windows()) {
		args = append(args, "-no-boot-anim")
	}
	if p := root.CurrentPlatform(); p.MirrorOS == "macos" && p.GuestABI == "arm64-v8a" {
		// API35 uses guest ANGLE over Vulkan/MoltenVK for GLES3.1 on Apple
		// Silicon. -gpu host alone selects the older host GLES translation path.
		args = append(args, "-feature", "GuestAngle,Vulkan")
	}
	args = append(args, "-feature", "-QuickbootFileBacked")
	if !o.sound {
		args = append(args, "-feature", "-VirtioSndCard")
	}
	args = append(args,
		"-feature", "VulkanBatchedDescriptorSetUpdate",
		"-feature", "-WiFiPacketStream",
		"-feature", "-BluetoothEmulation",
		"-feature", "-Uwb",
		"-qemu",
		"-global", "virtio-blk-device.write-cache=off",
		"-global", "virtio-blk-device.config-wce=off",
	)
	// Google's ARM64 QEMU does not implement ModAVD's custom balloon property.
	// Keep the Windows argv byte-for-byte; native macOS has no reporting balloon.
	if root.CurrentPlatform().MirrorOS != "macos" {
		args = append(args, "-device", "virtio-balloon-pci,free-page-reporting=on")
	}
	if root.CurrentPlatform().MirrorOS == "win" {
		args = append(args, tscNoWatchdogArgs...)
	}
	return append(args, qemuExtra...)
}

// skipBootAnim: the boot animation is left out without a window, and with one where the boot cover hides it (Windows).
func skipBootAnim(headless, bootCover bool) bool { return headless || bootCover }

// launchOptions are the per-boot choices of buildLaunchArgs. The zero value is a windowed boot without sound or
// screenshot folder.
type launchOptions struct {
	headless bool   // no window
	sound    bool   // this boot gets host sound and a guest sound card (avd.SoundMode.Card)
	savePath string // -save-path; "" leaves it out
}

// tscNoWatchdogArgs keeps the guest on the TSC clocksource for the whole run (ModAVD/ModAVD#110). WHPX gives the
// guest no kvm-clock, so when the kernel's clocksource watchdog drops the TSC the only clock left is the HPET, which
// QEMU emulates: every clock read exits to the host. The watchdog compares the TSC against that HPET and gives up on
// the TSC when an HPET read is slow three times in a row ("hpet read-back delay ..., attempt 3, marking unstable"),
// which a busy host eventually causes. On a production instance it happened after 13.8 hours; from then on
// Arknights' render thread spent 72% of its time in read_hpet and the game fell to about 5 fps until the next cold
// boot. tsc=nowatchdog only takes the TSC out of the watchdog; the boot-time TSC synchronization check still runs, so
// vCPUs whose TSCs really differ are still caught (unlike tsc=reliable, which skips that check too). "-append" after
// -qemu is merged into the kernel command line by the emulator, not passed on to QEMU as a replacement.
var tscNoWatchdogArgs = []string{"-append", "tsc=nowatchdog"}

// launchPlan is what prepareLaunch settled before emulator.exe is started.
type launchPlan struct {
	args     []string
	env      []string // added to emulatorEnv: KeepGuestTimeZoneEnv (regionalLaunch), modavd.toml's (EmulatorEnv), the keymap's
	logPath  string
	memoryMB int
}

// prepareLaunch is AUTO-MAS _launch up to the Popen: the root's ports, components, another root's instance on our
// ports, host checks against the memory -memory will get, then launchPlanFor. Errors stop the start.
func (m *Manager) prepareLaunch(ctx context.Context, inst *avd.Instance, settings instsettings.Settings, window bool,
	kernelSURamdisk ...string) (*launchPlan, error) {
	i := inst.Index
	// mas-avd.json's portBase and adb server ports (root.CheckPorts): nothing is started on ports that are not this
	// root's to use. Every boot comes through here: start, create's setup, the bridge's cold boot.
	if err := m.Root.CheckPorts(); err != nil {
		return nil, err
	}
	if err := m.prepareBridgeBackings(ctx, inst); err != nil {
		return nil, err
	}
	if missing := m.Root.Missing(); len(missing) > 0 {
		return nil, m.Root.MissingError(missing)
	}
	if err := m.checkImageProfile(inst); err != nil {
		return nil, err
	}
	ports := m.Root.Ports()
	// The same-numbered instance of another root without a port plan of its own (production D:\ModAVD next to a test
	// root that sets no portBase) runs on exactly our ports. Said before the host checks, which would otherwise fail
	// first with a message that does not name the real cause.
	if p, where, found := m.otherRootInstance(ports, i); found {
		return nil, otherRootBusy(i, p, where)
	}
	if err := m.precheckBeforeLaunch(ctx); err != nil {
		return nil, err
	}
	// 自动扩盘: an automatic data disk below the automatic size is raised now, the emulator grows the disk at this
	// launch (autogrow.go; never stops the start)
	m.applyAutoDisk(i)
	// -memory is the instance's own setting, not one guessed per game
	memoryMB := avd.MemoryFor(m.Root, i)
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	return m.launchPlanFor(ctx, inst, settings, memoryMB, window, kernelSURamdisk...)
}

// checkImageProfile validates the image selected by this AVD instead of
// assuming every instance uses the root's default API 34 image. Unknown image
// directories remain readable for externally created AVDs.
func (m *Manager) checkImageProfile(inst *avd.Instance) error {
	profile, ok := root.ImageProfileForSystemDir(inst.Config.Value("image.sysdir.1"))
	if !ok {
		return nil
	}
	if profile.MinEmulatorVersion != "" {
		got, gotOK := root.ParseEmuBuild(m.Root.EmulatorVersion())
		min, minOK := root.ParseEmuBuild(profile.MinEmulatorVersion)
		if !gotOK || !minOK || !got.AtLeast(min) {
			return errs.Newf(errs.NotReady, "%s 需要 Android 模拟器 %s 或更新版本，当前是 %s", profile.SystemImageName,
				profile.MinEmulatorVersion, m.Root.EmulatorVersion()).WithAdvice("先更新 ModAVD 的模拟器组件，再使用这个实验档位")
		}
	}
	imageDir := filepath.Join(m.Root.RuntimeSDK(), profile.SystemImageDir)
	missing := []string{}
	for _, name := range []string{"system.img", "vendor.img", "kernel-ranchu", "ramdisk.img"} {
		if !regularFile(filepath.Join(imageDir, name)) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return errs.Newf(errs.NotReady, "%s 不完整，缺少 %s", profile.SystemImageName, strings.Join(missing, "、")).
			WithAdvice(fmt.Sprintf("把 %s 解压到 %s", profile.ArchiveURL, imageDir))
	}
	return nil
}

// launchPlanFor is the rest of prepareLaunch, once the checks passed: the instance's ports in the root's plan (free?),
// the private adb server, the selected display preset, old logs, the log file name, the emulator's arguments and the
// variables settings (the instance's modavd.toml) adds to its environment.
func (m *Manager) launchPlanFor(ctx context.Context, inst *avd.Instance, settings instsettings.Settings, memoryMB int, window bool,
	kernelSURamdisk ...string) (*launchPlan, error) {
	i := inst.Index
	port := m.Root.Ports().Console(i)
	busy, err := host.BusyPorts([]int{port, port + 1, port + 2})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, fmt.Sprintf("ModAVD 实例 %d 读不出系统的 TCP 监听表: %v", i, err))
	}
	if len(busy) > 0 {
		return nil, errs.WithDetails(errs.Newf(errs.Busy, "ModAVD 实例 %d 要用的端口 %s 已被占用，请先关闭占用它们的程序",
			i, joinInts(busy, ", ")), map[string]string{errs.Reason: "port_in_use"})
	}

	// The emulator registers with the private server once, at the end of its boot: it has to be up first.
	if ok, err := m.ADB.EnsureServer(ctx, adbServerStartTimeout); err != nil {
		return nil, err
	} else if !ok {
		m.Log.Warnf("私有 adb server（端口 %d）%.0f 秒内没起来，照常开机", m.Root.AdbServerPort(),
			adbServerStartTimeout.Seconds())
	}
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}

	wrote, err := avd.ApplyDisplay(m.Root, i)
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) {
			return nil, e
		}
		return nil, errs.Wrap(errs.Internal, err, fmt.Sprintf("实例 %d 写显示设置（config.ini）失败: %v", i, err))
	}
	if wrote {
		// Display normalizes the config read before the write the same way ApplyDisplay did
		w, h, dpi := inst.Display(avd.DPIMeta(m.Root.InstanceMeta(i)))
		m.Log.Infof("实例 %d 显示设为 %d×%d、DPI %d、不显示导航栏（已写入 config.ini）", i, w, h, dpi)
	}
	// ModAVD/ModAVD#286: a frame rate from before the three steps (36, 45 ...) is taken to its step now. A failure
	// only means this boot runs at the old rate: said, not stopping the start.
	if from, to, wrote, err := avd.ApplyFPS(m.Root, i); err != nil {
		m.Log.Warnf("实例 %d 的帧率没能调整到 15 / 30 / 60 中的一档（config.ini 里是 %d），这次照原样开机: %v", i, from, err)
	} else if wrote {
		m.Log.Infof("实例 %d 的%s，已写入 config.ini", i, avd.FPSAdjusted(from, to))
	}

	headless := !window
	// ModAVD/ModAVD#373: the sound mode and the way this boot runs decide whether it gets a sound card; config.ini's
	// hw.audio* say the same. A failed write only leaves those keys behind (the arguments are the real switch).
	soundMode := avd.SoundModeMeta(m.Root.InstanceMeta(i))
	sound := soundMode.Card(headless)
	if _, err := avd.ApplySound(m.Root, i, sound); err != nil {
		m.Log.Warnf("实例 %d 的声音设置没能写进 config.ini，这次照样按开机参数开机: %v", i, err)
	}
	args := buildLaunchArgs(inst.Name, port, memoryMB,
		launchOptions{headless: headless, sound: sound, savePath: m.screenshotSavePath()}, m.syncIOQemuArgs(inst, settings)...)
	regionalArgs, regionalEnv, err := m.regionalLaunch(i)
	if err != nil {
		return nil, err
	}
	args = slices.Insert(args, slices.Index(args, "-qemu"), regionalArgs...)
	if len(kernelSURamdisk) > 0 && kernelSURamdisk[0] != "" {
		args = slices.Insert(args, slices.Index(args, "-qemu"), "-ramdisk", kernelSURamdisk[0])
	} else if ksuArgs := m.kernelSULaunchArgsFor(inst); len(ksuArgs) > 0 {
		args = slices.Insert(args, slices.Index(args, "-qemu"), ksuArgs...)
	}
	m.pruneLogs(i)
	logPath, err := emulatorLogPath(m.Root.LogsDir(), inst.Name)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, "创建模拟器日志失败: "+err.Error())
	}

	mode := "带窗口"
	if headless {
		mode = "无头"
	}
	cpu := "?"
	if n, ok := inst.CPU(); ok {
		cpu = strconv.Itoa(n)
	}
	balloon := "气球开，"
	if root.CurrentPlatform().MirrorOS == "macos" {
		balloon = ""
	}
	card := "不带声卡"
	if sound {
		card = "带声卡"
	} else if soundMode == avd.SoundWindow {
		card = "不带声卡（声音只在带窗口时开启）"
	}
	// whpx_kernel_irqchip of modavd.toml (ModAVD/ModAVD#487, #491); ANDROID_EMU_WHPX_KERNEL_IRQCHIP set in modavd's own
	// environment is inherited as it is and adds nothing here
	settingsEnv := settings.EmulatorEnv(root.CurrentPlatform().Windows())
	extra := ""
	if added := append(slices.Clone(regionalEnv), settingsEnv...); len(added) > 0 {
		extra = "，" + strings.Join(added, "，")
	}
	m.Log.Infof("启动 ModAVD 实例 %d（%s，%dp %d Hz，%d MB / %s 核，%s%s，ANDROID_EMU_VK_HIDE_REBAR=%s%s）: emulator %s",
		i, mode, inst.Resolution(), inst.FPS(), memoryMB, cpu, balloon, card, hideRebar, extra, strings.Join(args, " "))
	env := append(append(regionalEnv, settingsEnv...), keymapLaunchEnv(m.Root, i, window)...)
	return &launchPlan{args: args, env: env, logPath: logPath, memoryMB: memoryMB}, nil
}

// otherRootInstance is the process listening on one of instance i's ports in plan (console, adb, gRPC) when it is the
// same-numbered instance of another root on the same ports: a qemu-system* whose command line has "-avd mas_<i>" and
// "-ports <console>,..." (cmdlineMatches) that adb.QemuBelongsTo does not give to m.Root. where names that instance:
// the avd.dir of its emulator runtime file (in adb.EmulatorDiscoveryDir, where qemu writes it and adb.QemuBelongsTo
// reads it), else its executable. found=false also when the listener table or a process cannot be read: the port
// check after the host checks still reports busy ports.
func (m *Manager) otherRootInstance(plan root.PortPlan, i int) (p host.Process, where string, found bool) {
	console := plan.Console(i)
	ls, err := host.Listeners()
	if err != nil {
		return host.Process{}, "", false
	}
	seen := map[uint32]bool{}
	for _, l := range ls {
		if l.Port < console || l.Port > console+2 || l.PID == 0 || seen[l.PID] {
			continue
		}
		seen[l.PID] = true
		q, ok := host.FindProcess(l.PID)
		if !ok {
			continue
		}
		cmdline, err := q.CommandLine()
		if err != nil {
			continue
		}
		if otherRootQemu(q, cmdline, i, console, func(q host.Process) bool { return adb.QemuBelongsTo(m.Root, q, i) }) {
			return q, qemuWhere(runtimeAvdDir(adb.EmulatorDiscoveryDir(), q), cmdline), true
		}
	}
	return host.Process{}, "", false
}

// otherRootQemu: q (with its command line) is instance i of some root by name and console port, and ours says it is
// not m.Root's.
func otherRootQemu(q host.Process, cmdline []string, i, console int, ours func(host.Process) bool) bool {
	return isQemuName(q.Name) && cmdlineMatches(cmdline, root.AvdName(i), console) && !ours(q)
}

// otherRootBusy is the error of a start whose ports the same-numbered instance of another root holds.
func otherRootBusy(i int, p host.Process, where string) *errs.Error {
	return errs.WithDetails(errs.Newf(errs.Busy, "ModAVD 实例 %d 的端口被另一个根目录的同编号实例占用（pid %d，%s）", i, p.PID, where).
		WithAdvice("先在那个根目录把它关掉再启动"), map[string]string{errs.Reason: "port_other_root"})
}

// qemuWhere names a qemu for the messages: avdDir when known, else its executable (argv[0]), else "路径读不到".
func qemuWhere(avdDir string, cmdline []string) string {
	if avdDir != "" {
		return avdDir
	}
	if len(cmdline) > 0 && cmdline[0] != "" {
		return cmdline[0]
	}
	return "路径读不到"
}

// runtimeAvdDir is the avd.dir= of q's runtime file pid_<pid>.ini in dir; "" when there is no current one (missing,
// unreadable, without that line, or older than q: a leftover of an earlier process with that PID).
func runtimeAvdDir(dir string, q host.Process) string {
	path := filepath.Join(dir, "pid_"+strconv.FormatUint(uint64(q.PID), 10)+".ini")
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	if started := q.StartedAt(); !started.IsZero() && st.ModTime().Before(started) {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range outputLines(string(b)) {
		if key, value, ok := strings.Cut(line, "="); ok && strings.EqualFold(strings.TrimSpace(key), "avd.dir") {
			if v := strings.TrimSpace(value); v != "" {
				return v
			}
		}
	}
	return ""
}

// startEmulator starts emulator.exe with StartOrphan (AUTO-MAS launch_emulator): never as our child, so whoever ends
// modavd's process tree (an MCP client disconnecting, a job object) cannot cut the guest's power. Output goes to
// plan.logPath, the working directory is the emulator's own.
func (m *Manager) startEmulator(i int, plan *launchPlan) (host.Process, error) {
	exe := m.Root.EmulatorExe()
	cache := m.Root.ShaderCacheDir()
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return host.Process{}, errs.Wrap(errs.Internal, err, fmt.Sprintf("建着色器缓存目录 %s 失败: %v", cache, err))
	}
	if err := os.MkdirAll(filepath.Dir(plan.logPath), 0o755); err != nil {
		return host.Process{}, errs.Wrap(errs.Internal, err, fmt.Sprintf("建日志目录 %s 失败: %v",
			filepath.Dir(plan.logPath), err))
	}
	p, err := host.StartOrphan(exe, plan.args, host.StartOptions{
		Dir:        filepath.Dir(exe),
		Env:        m.emulatorEnv(i, cache, plan.env...),
		OutputPath: plan.logPath,
	})
	if err != nil {
		return host.Process{}, errs.Wrap(errs.LaunchFailed, err,
			fmt.Sprintf("ModAVD 实例 %d 启动失败（%s 没能运行）: %v", i, root.CurrentPlatform().Emulator, err))
	}
	return p, nil
}

// emulatorEnv is the private adb environment plus the emulator-only variables (AUTO-MAS launch_emulator):
//   - the host GPU driver's shader cache in <root>\shader-cache, apart from the user's other programs, so it can be
//     wiped by us (launcher -ShaderCache);
//   - ANDROID_EMU_VK_HIDE_REBAR=1: the host's "device local + host visible" memory type (NVIDIA ReBAR) is reported to
//     the guest as device local only. Endfield waited for write-combine drains on every vertex write there (title
//     screen 14.6 -> 60 fps); games that never touch that memory are unaffected, emulators before mas-27 ignore it.
//
// Darwin keeps unified memory host-visible and does not inject the NVIDIA cache
// settings. The backend keeps the last environment entry for each name, using
// the platform's case rules, so these override inherited values.
//
// extra is the launch's own (launchPlan.env, regionalLaunch). KeepGuestTimeZoneEnv is never inherited: only
// regionalLaunch decides it, so a boot that has to set the time zone does not get it from modavd's own environment.
func (m *Manager) emulatorEnv(i int, shaderCache string, extra ...string) []string {
	env := slices.DeleteFunc(m.ADB.Env(), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(key, KeepGuestTimeZoneEnv) || strings.HasPrefix(strings.ToUpper(key), "MODAVD_KEYMAP_")
	})
	env = append(env, emulatorGPUEnv(shaderCache)...)
	// Both the GUI and CLI handle the callback, even when --root points at
	// another installation which has an older CLI or no CLI of its own.
	exe, _ := os.Executable()
	// The title bar's theme is the manager's saved one, the same whoever starts the instance (the manager, the CLI,
	// AUTO-MAS through the CLI); it is read when the emulator starts (ModAVD/ModAVD#386).
	env = append(env, "MODAVD_CLI="+exe,
		root.EnvRoot+"="+m.Root.Dir, "MODAVD_INSTANCE_INDEX="+strconv.Itoa(i), theme.Env())
	return append(env, extra...)
}

func keymapLaunchEnv(r *root.Root, index int, window bool) []string {
	if !window || !root.CurrentPlatform().Windows() {
		return nil
	}
	// Both Manager and CLI can handle the editor callback. Use the binary
	// that launched this window so --root can point at an older package.
	exe, _ := os.Executable()
	document := keymap.Path(r, index)
	// Bind the writable instance to its document. A standalone launch can
	// override any of the individual variables inherited from a managed window.
	owner, _ := json.Marshal(struct {
		Root     string `json:"root"`
		Instance int    `json:"instance"`
		Document string `json:"document"`
	}{r.Dir, index, document})
	return []string{
		"MODAVD_KEYMAP_DOCUMENT=" + document,
		"MODAVD_KEYMAP_MANAGED_CONTEXT=" + string(owner),
		"MODAVD_KEYMAP_CLI=" + exe,
		"MODAVD_KEYMAP_INSTANCE=" + strconv.Itoa(index),
		"MODAVD_KEYMAP_ROOT=" + r.Dir,
	}
}

const SaveUserOrientationArg = "__save-user-orientation"

// RunSaveUserOrientation handles the emulator's notification after a successful
// title-bar rotation. The same executable which launched it owns the protocol.
func RunSaveUserOrientation(args []string, stderr io.Writer) int {
	if len(args) != 3 || !filepath.IsAbs(args[0]) {
		return 2
	}
	i, err := strconv.Atoi(args[1])
	if err != nil || !root.ValidIndex(i) {
		return 2
	}
	r, err := root.New(args[0])
	if err == nil {
		m := New(r, nil)
		qemu, _ := host.FindProcess(uint32(os.Getppid()))
		err = m.saveUserOrientation(i, qemu, args[2])
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return errs.ExitCode(err)
	}
	return 0
}

// Keep the user's confirmed quarter-turn when boot setup and a click overlap.
// Both writers hold the instance config lock only for the orientation update.
func (m *Manager) saveUserOrientation(i int, qemu host.Process, orientation string) error {
	angle := os.Getenv("MODAVD_USER_ROTATION")
	if angle != "" && (len(angle) != 1 || angle[0] < '0' || angle[0] > '3') {
		return errs.New(errs.InvalidArgument, "标题栏旋转角度无效")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	lock, err := m.Root.LockInstanceConfig(i)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	marker, pending := m.readSetupMarker(i)
	_, recorded := m.readBootRecord(i)
	if angle == "" && !pending && !recorded && !isQemuName(qemu.Name) {
		// Older callers only asked to persist the setting.
		return avd.SaveUserOrientationLocked(m.Root, i, orientation)
	}
	current, running, err := startFindQemu(m, i)
	if err != nil {
		return err
	}
	if !running || qemu.Created == 0 || qemu.PID != current.PID || qemu.Created != current.Created {
		return errs.New(errs.NotReady, "发出旋转请求的模拟器已退出")
	}
	inst, err := avd.Get(m.Root, i)
	if err != nil {
		return err
	}
	rot := bootUserRotation(inst, orientation)
	if angle != "" {
		actual := int(angle[0] - '0')
		if rot%2 != actual%2 {
			return errs.New(errs.InvalidArgument, "标题栏旋转角度无效")
		}
		rot = actual
	}
	if err := avd.SaveUserOrientationLocked(m.Root, i, orientation); err != nil {
		return err
	}
	pending = pending && marker.matches(qemu)
	if angle == "" && !pending {
		return nil
	}
	if pending {
		marker.Orientation, marker.ClickedRotation = orientation, &rot
		if err := m.writeSetupMarkerLocked(i, marker); err != nil {
			return err
		}
	}
	// A click may have reached Android before boot setup, but its callback
	// acquired the config lock afterwards. Restore the exact turn in that case.
	_, err = m.applyUserRotation(ctx, i, orientation, rot, 3*time.Second)
	return err
}

// logTail is the last n non-empty lines of the emulator log joined by " | " (AUTO-MAS _log_tail), for the error when
// emulator.exe exits before qemu shows up. Only the last 64 KiB are read.
func logTail(path string, n int) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const window = 64 << 10
	if st, err := f.Stat(); err == nil && st.Size() > window {
		if _, err := f.Seek(st.Size()-window, io.SeekStart); err != nil {
			return ""
		}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	var lines []string
	for _, line := range outputLines(strings.ToValidUTF8(string(b), "\uFFFD")) {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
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
		if fileContains(logPath, marker) {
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
const hypervisorDeniedAdvice = "先退出带反作弊的游戏（比如用 EA AntiCheat 的），它的反作弊后台服务还在的话也关掉，再开机，不用重启电脑；" +
	"没开这类游戏的话，看看安全软件有没有拦着虚拟化"

// hypervisorDenied is e with hypervisorDeniedAdvice and the reason HypervisorAccessDenied, for callers (AUTO-MAS)
// that show it and try again later rather than count an ordinary failure.
func hypervisorDenied(e *errs.Error) error {
	return errs.WithDetail(e.WithAdvice(hypervisorDeniedAdvice), errs.Reason, errs.HypervisorAccessDenied)
}

// bootTimeoutError is the boot wait's error when Android did not finish booting within timeout: a timeout, which
// names Windows refusing the virtual machine when the emulator log of this boot says so (bootHypervisorDenied).
func bootTimeoutError(i int, timeout time.Duration, logsDir, logPath string) error {
	if bootHypervisorDenied(logPath) {
		return hypervisorDenied(errs.Newf(errs.Timeout, "ModAVD 实例 %d 启动超时（%.0f 秒内安卓没有启动完成）："+
			"模拟器日志里 Windows 拒绝了创建虚拟机（WHPX 返回拒绝访问，hr=80070005），多半是电脑上开着带内核级反作弊的游戏，或者安全软件在阻止；日志见 %s",
			i, timeout.Seconds(), logsDir))
	}
	return errs.Newf(errs.Timeout, "ModAVD 实例 %d 启动超时（%.0f 秒内安卓没有启动完成），日志见 %s", i, timeout.Seconds(), logsDir)
}

// emulatorExitedError is the error of a boot whose emulator.exe exited before qemu showed up (code: its exit code, or
// "未知"): Windows refusing the virtual machine (bootHypervisorDenied) or insufficient memory (bootOutOfMemory) when
// its log says so, else launch failed. Host memory is not checked before a boot, so this is where a boot that does
// not get its memory is told apart.
func emulatorExitedError(i int, code, logPath string) error {
	if bootHypervisorDenied(logPath) {
		return hypervisorDenied(errs.Newf(errs.LaunchFailed, "ModAVD 实例 %d 启动失败：Windows 拒绝了创建虚拟机（WHPX 返回拒绝访问，hr=80070005），"+
			"多半是电脑上开着带内核级反作弊的游戏，或者安全软件在阻止（emulator.exe 退出码 %s）：%s", i, code, logTail(logPath, 8)))
	}
	if bootOutOfMemory(logPath) {
		return errs.Newf(errs.InsufficientMemory, "ModAVD 实例 %d 启动失败：电脑内存不足，模拟器分不到实例的内存（emulator.exe 退出码 %s）：%s",
			i, code, logTail(logPath, 8)).WithAdvice("请关闭部分程序、调小实例内存，或调大虚拟内存（页面文件）")
	}
	return errs.Newf(errs.LaunchFailed, "ModAVD 实例 %d 启动失败（emulator.exe 退出码 %s）：%s", i, code, logTail(logPath, 8))
}

// fileContains reports whether the file holds needle (the emulator log's modavd_ime line).
func fileContains(path, needle string) bool {
	if path == "" {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b), needle)
}

func joinInts(v []int, sep string) string {
	s := make([]string, len(v))
	for k, n := range v {
		s[k] = strconv.Itoa(n)
	}
	return strings.Join(s, sep)
}

// outputLines splits like Python's str.splitlines for the separators adb output has (\r\n, \n, \r); no trailing
// empty element.
func outputLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func regularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}
