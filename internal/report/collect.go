package report

// collect-info: port of collect-info.ps1, the diagnostics zip. Section by section in the script's order, each one on
// its own: a section that fails is written into summary.txt ("[本节出错] …") and the next one runs.

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"modavd/internal/appproxy"
	"modavd/internal/buildinfo"
	"modavd/internal/components"
	"modavd/internal/diagnostics"
	"modavd/internal/errs"
	"modavd/internal/instsettings"
	"modavd/internal/jsonord"
	"modavd/internal/root"
)

// The script's limits. Variables so tests can lower them.
var (
	logCapBytes     int64 = 300 * mb // emulator logs, logcats and bridge logs together
	masLogTailBytes int64 = 30 * mb  // $MasLogTailBytes: only the end of a longer AUTO-MAS log
	dumpMaxBytes    int64 = 100 * mb // $DumpMaxBytes: larger crash dumps are listed, not taken
	// modavd's own: the failed boots' directories (bootDiagDirs); not in the script
	bootDiagCapBytes       int64 = 100 * mb
	diagnosticLogCapBytes  int64 = diagnostics.CollectLogBytes
	diagnosticBootCapBytes int64 = diagnostics.CollectBootBytes
)

const (
	nativeTimeout   = 20 * time.Second // Invoke-Native -TimeoutSec default
	accelTimeout    = 30 * time.Second
	collectZipStart = "ModAVD-问题信息-"
)

// CollectOptions for Collect; the first three are the script's -OutDir, -StageDir and -KeepStage.
type CollectOptions struct {
	OutDir     string // where the zip goes; "" = the desktop
	StageDir   string // parent of the stage directory; "" = %TEMP%
	KeepStage  bool   // keep the stage directory
	NoExplorer bool   // do not open Explorer on the zip (tests, automation)
	Instances  []int  // nil collects every instance; an empty list collects only shared information
	// Progress gets the lines the script prints while it works ("正在收集：…").
	Progress func(msg string)
	Host     Host // nil: this computer

	// tests
	now               func() time.Time
	getenv            func(string) string
	pid               int
	explorer          func(path string) error
	beforeLogCopy     func()
	beforeBoundedOpen func()
	beforeBoundedRead func()
}

// CollectResult describes the zip that was written.
type CollectResult struct {
	ZipPath  string   `json:"zip_path"`
	ZipBytes int64    `json:"zip_bytes"`
	ZipSize  string   `json:"zip_size"` // as printed: 6.8 MB
	Entries  []string `json:"entries"`  // in zip order
	Stage    string   `json:"stage"`
	// StageKept: the stage directory is still there (KeepStage, or it could not be removed: StageError).
	StageKept  bool   `json:"stage_kept"`
	StageError string `json:"stage_error"`
	// Problems are the sections (and instances) that failed, "名称：原因", as in summary.txt.
	Problems    []string `json:"problems"`
	MasFound    bool     `json:"mas_found"` // the AUTO-MAS installation was found (its logs are in mas/)
	Summary     string   `json:"summary"`   // summary.txt (CRLF, without the BOM)
	PrivacyNote string   `json:"privacy_note"`
}

// Collect is collect-info.ps1: collects into a stage directory, writes summary.txt, zips the stage into OutDir and
// opens Explorer on the zip. Read-only apart from the stage directory (its own, removed afterwards) and the zip.
func Collect(ctx context.Context, r *root.Root, opt CollectOptions) (*CollectResult, error) {
	if !reportsAvailable {
		return nil, errs.New(errs.Unsupported, "收集问题信息目前只支持 Windows 和 Apple Silicon macOS")
	}
	for _, i := range opt.Instances {
		if !root.ValidIndex(i) {
			return nil, errs.Newf(errs.InvalidArgument, "无效的实例编号：%d", i)
		}
	}
	h := opt.Host
	if h == nil {
		var err error
		if h, err = newHost(); err != nil {
			return nil, err
		}
	}
	if native, ok := h.(nativeReporter); ok {
		return native.collect(ctx, r, opt)
	}
	return collect(ctx, r.Dir, h, opt)
}

// liveTarget is a running instance to take the live state of.
type liveTarget struct {
	name        string
	pid         uint32
	consolePort int
	inferred    bool // from the adb device list, the qemu command line being unreadable
}

type collector struct {
	ctx   context.Context
	root  string
	h     Host
	opt   CollectOptions
	stage string
	start time.Time

	lines    []string
	problems []string
	timings  []string

	instances         []string // every <name>.ini in avd\
	sdkDir            string   // as mas-avd.json / the root gives it (shown)
	sdkSource         string
	adbPort           int
	plan              root.PortPlan // mas-avd.json's portBase (ModAVD/ModAVD#75); the script's PORT_BASE otherwise
	running           []liveTarget
	liveSerials       []liveSerial // the instances live() reached, for the frame rate sample (extra.go)
	cmdlineUnreadable bool
	masFound          bool
	diagnostics       map[int]diagnostics.State
	diagnosticBytes   map[int]int64
	selectedMetadata  *jsonord.Value // filtered snapshot, used only for scoped reports
	stagedLogcats     []stagedLogcat // the logcats emulatorLogs copied into the package, for arknightsLaunches
	stageError        error          // a partial file could not be removed; do not pack it
}

func (c *collector) L(s string) { c.lines = append(c.lines, s) }

func (c *collector) section(title string) {
	c.L("")
	c.L("== " + title + " ==")
}

func (c *collector) progress(msg string) {
	if c.opt.Progress != nil {
		c.opt.Progress(msg)
	}
}

// step is Invoke-Step: runs one section, records its failure and how long it took.
func (c *collector) step(name string, fn func() error) {
	if c.ctx.Err() != nil {
		return
	}
	c.progress("正在收集：" + name)
	t0 := c.opt.now()
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("内部错误：%v", p)
			}
		}()
		return fn()
	}()
	if err != nil {
		msg := errText(err)
		c.L("[本节出错] " + name + "：" + msg)
		c.problems = append(c.problems, name+"："+msg)
	}
	c.timings = append(c.timings, fmt.Sprintf("%s：%s 秒", name, formatN(c.opt.now().Sub(t0).Seconds(), 1)))
}

// errText is the message of an error as summary.txt shows it.
func errText(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return err.Error()
}

// sdk is the SDK directory for reading files: sdkDir made absolute against the root.
func (c *collector) sdk() string { return absUnder(c.root, c.sdkDir) }

func collect(ctx context.Context, rootDir string, h Host, opt CollectOptions) (result *CollectResult, err error) {
	if opt.now == nil {
		opt.now = time.Now
	}
	if opt.getenv == nil {
		opt.getenv = os.Getenv
	}
	if opt.pid == 0 {
		opt.pid = os.Getpid()
	}
	if opt.explorer == nil {
		opt.explorer = openExplorer
	}
	rootDir = longPath(rootDir)
	start := opt.now()
	stamp := start.Format("20060102-150405")
	outDir := opt.OutDir
	if outDir == "" {
		d, err := desktopDir()
		if err != nil {
			return nil, err
		}
		outDir = d
	}
	stageDir := opt.StageDir
	if stageDir == "" {
		if stageDir = opt.getenv("TEMP"); stageDir == "" {
			stageDir = os.TempDir()
		}
	}
	stageDir, err = filepath.Abs(stageDir)
	if err != nil {
		return nil, errs.Wrap(errs.InvalidArgument, err, "暂存目录写法不对："+opt.StageDir)
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return nil, errs.Wrap(errs.Internal, err, "建不了暂存目录："+err.Error())
	}
	stageDir = longPath(stageDir)
	stage := filepath.Join(stageDir, "modavd-collect-"+stamp+"-"+strconv.Itoa(opt.pid))
	if err := os.Mkdir(stage, 0o755); err != nil {
		return nil, errs.Wrap(errs.Internal, err, "建不了暂存目录："+err.Error())
	}
	defer func() {
		// Cancellation before the ZIP is complete follows the same cleanup policy in every phase. Once zipStage
		// succeeds, the complete result stands even if Ctrl+C arrives while it is being printed.
		if err == nil || ctx.Err() == nil {
			return
		}
		e := errs.Wrap(errs.Canceled, ctx.Err(), "已取消")
		if opt.KeepStage {
			e.WithAdvice("收集到的文件留在：" + stage)
		} else {
			_ = os.RemoveAll(stage)
		}
		result, err = nil, e
	}()

	c := &collector{ctx: ctx, root: rootDir, h: h, opt: opt, stage: stage, start: start, adbPort: root.DefaultAdbServerPort}
	c.progress("ModAVD 问题信息收集")
	c.progress("ModAVD 目录：" + rootDir)
	c.L("ModAVD 问题信息")
	note := PrivacyNote
	if opt.Instances != nil {
		note = scopedPrivacyNote
	}
	c.L(note)
	c.L("生成时间：" + start.Format("2006-01-02 15:04:05 -07:00"))
	// the script names the PowerShell that ran it here
	c.L("modavd：" + buildinfo.Version + "（" + runtime.Version() + "）")

	metadata, diagErr := opt.metadata(&root.Root{Dir: c.root})
	if diagErr == nil {
		c.diagnostics, diagErr = diagnostics.Parse(metadata.Obj())
	}
	if opt.Instances != nil {
		c.selectedMetadata = metadata
	}
	if diagErr != nil {
		msg := "诊断模式状态未知，按普通规则收集：" + errText(diagErr)
		c.L(msg)
		c.problems = append(c.problems, msg)
	}
	c.step("ModAVD 目录与版本", c.rootAndVersions)
	c.step("Windows / CPU / 内存 / 显卡", c.computer)
	c.extra(sectionCoreClasses, c.coreClasses)
	c.step("虚拟化功能", c.features)
	c.step("加速检查（emulator -accel-check）", c.accelCheck)
	c.step("杀毒软件", c.antivirus)
	c.step("实例列表与实例文件", c.instanceFiles)
	c.step("正在运行的模拟器与 adb", c.runningAndAdb)
	c.extra(sectionAdbProcesses, c.adbProcesses)
	c.extra(sectionPortExcluded, c.portExclusions)
	c.step("模拟器日志", c.emulatorLogs)
	c.extra(sectionArknights, c.arknightsLaunches)
	c.extra(sectionManagerLogs, c.managerLogFiles)
	c.extra(sectionBootMemory, c.bootMemory)
	c.step("模拟器崩溃转储", c.crashDumps)
	if err := c.diagnosticDumps(); err != nil {
		msg := "诊断崩溃转储：" + errText(err)
		c.L("[本节出错] " + msg)
		c.problems = append(c.problems, msg)
	}
	c.step("AUTO-MAS 日志", c.autoMAS)
	c.step("系统事件日志", c.events)
	c.extra(sectionDiskEvents, c.diskEvents)
	c.step("现场截图与状态", c.live)
	c.extra(sectionFrameRate, c.frameRate)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.stageError != nil {
		return nil, packFailed(c.stageError, stage)
	}

	elapsed := opt.now().Sub(start).Seconds()
	c.section("收集过程")
	c.L("收集耗时：" + formatN(elapsed, 1) + " 秒")
	for _, t := range c.timings {
		c.L("  " + t)
	}
	if len(c.problems) > 0 {
		c.L("出错的节：")
		for _, p := range c.problems {
			c.L("  " + p)
		}
	} else {
		c.L("各节都没出错。")
	}
	if !c.masFound {
		c.L("")
		c.L("提示：" + MasMissingNote)
	}

	res := &CollectResult{Stage: stage, Problems: append([]string{}, c.problems...), MasFound: c.masFound,
		PrivacyNote: note, Entries: []string{}}
	res.Summary = strings.Join(c.lines, "\r\n") + "\r\n"
	if err := writeLinesBOM(filepath.Join(stage, "summary.txt"), c.lines); err != nil {
		return nil, packFailed(err, stage)
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, packFailed(err, stage)
	}
	zipPath := filepath.Join(outDir, collectZipStart+stamp+".zip")
	if exists(zipPath) {
		zipPath = filepath.Join(outDir, collectZipStart+stamp+"-"+strconv.Itoa(opt.pid)+".zip")
	}
	entries, err := zipStage(ctx, zipPath, stage)
	if err != nil {
		return nil, packFailed(err, stage)
	}
	res.ZipPath, res.Entries = zipPath, entries
	if fi, err := os.Stat(zipPath); err == nil {
		res.ZipBytes = fi.Size()
	}
	res.ZipSize = formatSize(float64(res.ZipBytes))

	if opt.KeepStage {
		res.StageKept = true
	} else if err := os.RemoveAll(stage); err != nil {
		res.StageKept, res.StageError = true, err.Error()
	}
	if !opt.NoExplorer {
		_ = opt.explorer(zipPath)
	}
	return res, nil
}

// packFailed: the zip could not be written; the collected files stay in the stage directory.
func packFailed(err error, stage string) error {
	return errs.Wrap(errs.Internal, err, "打包失败："+err.Error()).WithAdvice("收集到的文件留在：" + stage)
}

// ---- 1. ModAVD 目录与版本 ----------------------------------------------------------------------------------------

func (c *collector) rootAndVersions() error {
	c.section("ModAVD 目录")
	c.L("路径：" + c.root)
	if hasNonASCII(c.root) {
		c.L(`  警告：路径里有中文或其他非 ASCII 字符，模拟器可能起不来，请把 ModAVD 放到纯英文路径下（例如 D:\ModAVD）。`)
	}
	if !exists(c.root) {
		c.L("  警告：这个目录不存在。")
	}
	if d, err := c.h.Drive(pathRoot(c.root)); err == nil {
		c.L(fmt.Sprintf("所在盘：%s 剩余 %s / 共 %s（%s）", d.Name, formatSize(float64(d.Free)), formatSize(float64(d.Total)), d.Format))
	} else {
		c.L("所在盘剩余空间：读不到（" + errText(err) + "）")
	}

	// as the backend's read_metadata: missing, unreadable or not a JSON object all count as empty
	cfg, msg := readConfig(filepath.Join(c.root, root.MetadataFile))
	if msg != "" {
		c.L(msg)
	}

	// the port plan: modavd's mas-avd.json portBase (the scripts know only PORT_BASE 20000, so nothing is said for it)
	plan, problem := root.PortPlanOf(cfg)
	c.plan = plan
	if problem != "" {
		c.L(fmt.Sprintf("端口段：%d（%s；看状态时按 %d 算，modavd 不让开机）", plan.Base, problem, plan.Base))
	} else if plan.Base != root.DefaultPortBase {
		c.L(fmt.Sprintf("端口段：%d–%d（mas-avd.json 的 portBase；实例 i 的控制台端口是 %d + 10 × i）", plan.Base,
			plan.Last(), plan.Base))
	}

	// the adb server port: the backend's adb_server_port(), back to 20050 when not valid; never 5037
	raw := getCI(cfg, "adbServerPort")
	hasPort := hasCI(cfg, "adbServerPort")
	if port, ok := scriptPort(c.plan, raw); ok {
		c.adbPort = port
		c.L(fmt.Sprintf("adb server 端口：%d（mas-avd.json 的 adbServerPort）", port))
	} else {
		c.adbPort = root.DefaultAdbServerPort
		if hasPort {
			c.L(fmt.Sprintf("adb server 端口：%[1]d（mas-avd.json 的 adbServerPort = %[2]s 不合规：要 1024–65535 的整数、不是 5037、不占实例端口；按后端规则回到 %[1]d）",
				root.DefaultAdbServerPort, psJSON(raw)))
		} else {
			c.L(fmt.Sprintf("adb server 端口：%d（mas-avd.json 没有配置，按默认）", root.DefaultAdbServerPort))
		}
	}

	// the SDK: as the backend's runtime_sdk_dir(), mas-avd.json's sdkRoot (a non-blank string) first, else <root>\sdk
	if s := sdkRootOf(cfg); s != "" {
		c.sdkDir, c.sdkSource = s, "mas-avd.json 的 sdkRoot"
		c.L(fmt.Sprintf("SDK：%s（mas-avd.json 的 sdkRoot；后端优先用它，包内 sdk 不用）", s))
		if !exists(filepath.Join(c.sdk(), "emulator")) {
			c.L("  警告：sdkRoot 指向的目录里没有 emulator，后端照样会用它，模拟器起不来。")
		}
	} else {
		c.sdkDir, c.sdkSource = filepath.Join(c.root, root.SDKDir), "包内 sdk"
		c.L(fmt.Sprintf("SDK：%s（包内 sdk）", c.sdkDir))
		if !exists(filepath.Join(c.sdkDir, "emulator")) {
			c.L(`  警告：找不到 sdk\emulator，模拟器文件不全。`)
		}
	}

	if ksu := components.KernelSUStateForSDK(c.sdk()); ksu.LKMVerification != "" {
		c.L(fmt.Sprintf("KernelSU SDK 模块：source=%s verification=%s sha256=%s", orDash(ksu.Source), ksu.LKMVerification, ksu.LKMSHA256))
	}

	c.section("模拟器版本")
	emu, err := readProps(filepath.Join(c.sdk(), "emulator", "source.properties"))
	if err != nil {
		return err
	}
	c.L(fmt.Sprintf("emulator：Pkg.Revision=%s  Pkg.BuildId=%s", prop(emu, "Pkg.Revision"), prop(emu, "Pkg.BuildId")))
	pt, err := readProps(filepath.Join(c.sdk(), "platform-tools", "source.properties"))
	if err != nil {
		return err
	}
	c.L("platform-tools：Pkg.Revision=" + prop(pt, "Pkg.Revision"))
	sdk := c.sdk()
	imgs := findFiles(filepath.Join(sdk, "system-images"), func(name string) bool {
		return strings.EqualFold(name, "source.properties")
	})
	if len(imgs) == 0 {
		c.L(`系统镜像：没找到 system-images\…\source.properties`)
	}
	for _, f := range imgs {
		sp, err := readProps(f.path)
		if err != nil {
			return err
		}
		rel := filepath.Dir(f.path)
		if len(rel) >= len(sdk) {
			rel = strings.TrimLeft(rel[len(sdk):], `\`)
		}
		c.L(fmt.Sprintf("系统镜像 %s：Pkg.Revision=%s ApiLevel=%s Abi=%s TagId=%s Desc=%s", rel, prop(sp, "Pkg.Revision"),
			prop(sp, "AndroidVersion.ApiLevel"), prop(sp, "SystemImage.Abi"), prop(sp, "SystemImage.TagId"), prop(sp, "Pkg.Desc")))
	}
	return nil
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > 0x7f {
			return true
		}
	}
	return false
}

// pathRoot is [IO.Path]::GetPathRoot: `E:\` for a drive path, `\\server\share` for a UNC one.
func pathRoot(dir string) string {
	vol := filepath.VolumeName(dir)
	if len(vol) == 2 && vol[1] == ':' {
		return vol + `\`
	}
	return vol
}

// foundFile is one file of a recursive search.
type foundFile struct {
	path string
	info fs.FileInfo
}

// findFiles is Get-ChildItem -LiteralPath dir -Recurse -File -Filter …: in each directory its matching files, then
// its subdirectories one by one; hidden entries skipped; unreadable directories skipped (-ErrorAction
// SilentlyContinue).
func findFiles(dir string, match func(name string) bool) []foundFile {
	ents, err := listDir(dir, false)
	if err != nil {
		return nil
	}
	var out []foundFile
	for _, e := range ents {
		if !e.IsDir() && match(e.Name()) {
			out = append(out, foundFile{filepath.Join(dir, e.Name()), e})
		}
	}
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, findFiles(filepath.Join(dir, e.Name()), match)...)
		}
	}
	return out
}

// ---- 2. 本机 ----------------------------------------------------------------------------------------------------

func (c *collector) computer() error {
	c.section("本机")
	o, err := c.h.OS(c.ctx)
	if err != nil {
		return err
	}
	ubr := ""
	if cv, err := c.h.CurrentVersion(); err == nil {
		ubr = cv.UBR
	}
	c.L(fmt.Sprintf("Windows：%s  Version=%s  BuildNumber=%s  UBR=%s  %s", o.Caption, o.Version, o.BuildNumber, ubr, o.OSArchitecture))
	cpus, err := c.h.Processors(c.ctx)
	if err != nil {
		return err
	}
	for _, p := range cpus {
		c.L(fmt.Sprintf("CPU：%s  物理核 %s  逻辑核 %s  VirtualizationFirmwareEnabled=%s", netTrim(p.Name), optInt(p.Cores),
			optInt(p.Threads), optBool(p.VirtFirmware)))
	}
	if cs, err := c.h.ComputerSystem(c.ctx); err == nil {
		c.L(fmt.Sprintf("HypervisorPresent=%s（为 True 时 VirtualizationFirmwareEnabled 显示 False 是正常的）", optBool(cs.HypervisorPresent)))
	}
	c.L(fmt.Sprintf("内存：共 %s，可用 %s", formatSize(o.TotalVisibleKB*kb), formatSize(o.FreePhysicalKB*kb)))
	gpus, err := c.h.VideoControllers(c.ctx)
	if err != nil {
		return err
	}
	for _, g := range gpus {
		c.L(fmt.Sprintf("显卡：%s  DriverVersion=%s  DriverDate=%s", g.Name, g.DriverVersion, g.DriverDate))
	}
	return nil
}

// virtFeatures are the features collect-info.ps1 lists, in its order.
var virtFeatures = []string{"HypervisorPlatform", "VirtualMachinePlatform", "Microsoft-Hyper-V-All"}

func (c *collector) features() error {
	// with Hyper-V on, HypervisorPlatform shows as off and WHPX works anyway: the accel-check below decides
	c.section("虚拟化相关 Windows 功能（InstallState 1=已开 2=未开 3=缺失；仅供参考，能不能用看下一节 accel-check）")
	feats, err := c.h.OptionalFeatures(c.ctx)
	if err != nil {
		return err
	}
	state := map[string]*int64{}
	for _, f := range feats {
		state[strings.ToLower(f.Name)] = f.InstallState
	}
	for _, n := range virtFeatures {
		st, ok := state[strings.ToLower(n)]
		if !ok {
			c.L(n + "：没查到")
			continue
		}
		txt := "未知"
		if st != nil {
			switch *st {
			case 1:
				txt = "已开"
			case 2:
				txt = "未开"
			case 3:
				txt = "缺失"
			}
		}
		c.L(fmt.Sprintf("%s：InstallState=%s（%s）", n, optInt(st), txt))
	}
	return nil
}

func (c *collector) accelCheck() error {
	c.section("emulator -accel-check")
	if c.sdkDir == "" {
		c.L(`跳过：没有 sdk\emulator`)
		return nil
	}
	exe := filepath.Join(c.sdkDir, "emulator", "emulator.exe")
	if !exists(filepath.Join(c.sdk(), "emulator", "emulator.exe")) {
		c.L("跳过：没有 " + exe)
		return nil
	}
	r, err := c.h.Run(c.ctx, filepath.Join(c.sdk(), "emulator", "emulator.exe"), []string{"-accel-check"}, accelTimeout)
	if err != nil {
		return err
	}
	code := ""
	if r.TimedOut {
		c.L("超时（30 秒），已放弃")
	} else {
		code = strconv.Itoa(r.ExitCode)
	}
	c.L("退出码：" + code)
	for _, line := range splitCRLF(decodeText(r.Stdout) + "\n" + decodeText(r.Stderr)) {
		if netTrim(line) != "" {
			c.L("  " + netTrimEnd(line))
		}
	}
	return nil
}

func (c *collector) antivirus() error {
	c.section("杀毒软件（SecurityCenter2）")
	av, err := c.h.Antivirus(c.ctx)
	if err != nil {
		return err
	}
	if len(av) == 0 {
		c.L("没查到")
	}
	for _, a := range av {
		c.L(fmt.Sprintf("%s  productState=0x%06X", a.DisplayName, uint32(int32(a.ProductState))))
	}
	return nil
}

// ---- 3. 实例 ----------------------------------------------------------------------------------------------------

// avdFiles are the instance files collected; never the disk images, snapshots or data next to them.
var avdFiles = []string{"config.ini", "hardware-qemu.ini", "emulator-user.ini"}

func (c *collector) instanceFiles() error {
	c.section("实例")
	avdDir := filepath.Join(c.root, root.AvdDir)
	var available []int
	var inis []fs.FileInfo
	if exists(avdDir) {
		files, err := listFiles(avdDir)
		if err != nil {
			return err
		}
		for _, f := range files {
			if strings.HasSuffix(strings.ToLower(f.Name()), ".ini") {
				name := strings.TrimSuffix(f.Name(), filepath.Ext(f.Name()))
				if i, ok := diagnosticIndex(name); ok {
					available = append(available, i)
				}
				if c.opt.includesName(name) {
					inis = append(inis, f)
				}
			}
		}
	}
	for _, line := range c.opt.selectionSummary(available) {
		c.L(line)
	}
	if len(inis) == 0 && c.opt.Instances == nil {
		c.L("还没有实例（avd 目录不存在或里面没有 *.ini）。")
	}
	// every instance is registered first (its ini is there), so a broken one does not hide it from the live part
	c.instances = nil
	for _, ini := range inis {
		c.instances = append(c.instances, strings.TrimSuffix(ini.Name(), filepath.Ext(ini.Name())))
	}
	for k, ini := range inis {
		name := c.instances[k]
		if c.diagnostics != nil {
			if i, ok := diagnosticIndex(name); ok {
				state := c.diagnostics[i]
				if state.Enabled {
					since := state.Since
					if since == "" {
						since = "未记录"
					}
					c.L(fmt.Sprintf("%s：诊断模式 开，开启时间：%s", name, since))
				} else {
					c.L(name + "：诊断模式 关")
				}
			}
		}
		// one at a time: a broken instance is written down and the next one collected
		if err := c.instanceFilesOf(avdDir, ini, name); err != nil {
			c.L(fmt.Sprintf("%s：收集这台实例时出错：%s", name, errText(err)))
			c.problems = append(c.problems, "实例 "+name+"："+errText(err))
		}
	}
	cfgPath := filepath.Join(c.root, root.MetadataFile)
	if exists(cfgPath) {
		var err error
		dst := filepath.Join(c.stage, root.MetadataFile)
		if c.opt.Instances == nil {
			err = copyMetadata(cfgPath, dst)
		} else if c.selectedMetadata != nil && hasProxyPackages(c.selectedMetadata) {
			err = errMetadataWithheld
		} else if c.selectedMetadata != nil {
			err = os.WriteFile(dst, c.selectedMetadata.MarshalPython(), 0600)
		}
		if errors.Is(err, errMetadataWithheld) {
			c.L("未附 mas-avd.json：它解析不了，或者里面的应用清单去不掉")
		} else if err != nil {
			c.L("复制 mas-avd.json 失败：" + errText(err))
		}
	} else {
		c.L("没有 mas-avd.json")
	}
	return nil
}

func (c *collector) instanceFilesOf(avdDir string, ini fs.FileInfo, name string) error {
	if _, err := copyShared(filepath.Join(avdDir, ini.Name()), filepath.Join(c.stage, root.AvdDir, ini.Name()), 0); err != nil {
		return err
	}
	dir := filepath.Join(avdDir, name+".avd")
	if !exists(dir) {
		c.L(name + "：残缺——有 " + ini.Name() + "，但缺少 " + name + ".avd 目录")
		return nil
	}
	outDir := filepath.Join(c.stage, root.AvdDir, name+".avd")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	var present []string
	for _, fn := range avdFiles {
		if isFile(filepath.Join(dir, fn)) {
			present = append(present, fn)
		}
	}
	if len(present) == 0 {
		c.L(fmt.Sprintf("%[1]s：残缺——%[1]s.avd 里 config.ini、hardware-qemu.ini、emulator-user.ini 一个都没有（多半是删实例删到一半）", name))
	} else {
		cfg, err := readProps(filepath.Join(dir, "config.ini"))
		if err != nil {
			return err
		}
		c.L(fmt.Sprintf("%s：hw.ramSize=%s  hw.cpu.ncore=%s  hw.lcd=%sx%s density=%s  image.sysdir.1=%s", name,
			prop(cfg, "hw.ramSize"), prop(cfg, "hw.cpu.ncore"), prop(cfg, "hw.lcd.width"), prop(cfg, "hw.lcd.height"),
			prop(cfg, "hw.lcd.density"), prop(cfg, "image.sysdir.1")))
		if !containsFold(present, "config.ini") {
			c.L(fmt.Sprintf("  警告：%s.avd 里没有 config.ini", name))
		}
	}
	if isFile(filepath.Join(dir, "modavd-ramdisk.img")) {
		if isFile(filepath.Join(dir, "modavd-ramdisk.img.json")) {
			c.L("  KernelSU：有实例 ramdisk 和构建记录")
		} else {
			c.L("  KernelSU：找到没有构建记录的实例 ramdisk")
		}
	}
	if line := clocksourceLine(avdDir, name); line != "" {
		c.L("  " + line)
	}
	// the instance's settings file (ModAVD/ModAVD#491) is hand-edited and may hold anything, so it is not copied: the
	// report gets the tidied version (each known switch's value and where it came from, plus the warnings). Not in
	// avdFiles, which also decide whether the instance is broken
	if isFile(filepath.Join(dir, instsettings.FileName)) {
		if err := writeLinesBOM(filepath.Join(outDir, instsettings.EffectiveFileName), instsettings.Summary(dir, os.Getenv)); err != nil {
			c.L("  写 " + instsettings.EffectiveFileName + " 失败：" + errText(err))
		}
	}
	for _, fn := range present {
		if _, err := copyShared(filepath.Join(dir, fn), filepath.Join(outDir, fn), 0); err != nil {
			c.L("  复制 " + fn + " 失败：" + errText(err))
		}
	}
	// the file list: names and sizes only, never the contents
	items, err := listDir(dir, true)
	if err != nil {
		return err
	}
	var lst []string
	for _, it := range items {
		if it.IsDir() {
			lst = append(lst, padRight(it.Name(), 40)+" <DIR>")
		} else {
			lst = append(lst, padRight(it.Name(), 40)+" "+padLeft(formatN(float64(it.Size()), 0), 16)+"  "+
				it.ModTime().Local().Format("2006-01-02 15:04:05"))
		}
	}
	if len(lst) == 0 {
		lst = append(lst, "（空目录）")
	}
	return writeLinesBOM(filepath.Join(outDir, "_files.txt"), lst)
}

// clocksourceLine is the summary line of the instance's latest boot's clock source, from avd\.<name>.clocksource.json
// (written by modavd at the end of each start, see emu/clocksource.go; ModAVD/ModAVD#110). "" when there is no
// readable record (instances not started since, older modavd): no line then.
func clocksourceLine(avdDir, name string) string {
	b, err := root.ReadFileShared(filepath.Join(avdDir, "."+name+".clocksource.json"))
	if err != nil {
		return ""
	}
	var rec struct {
		At          string `json:"at"`
		Clocksource string `json:"clocksource"`
		Available   string `json:"available"`
		Arch        string `json:"arch"`
		X86         bool   `json:"x86"`
		KernelLog   string `json:"kernel_log"`
		Error       string `json:"error"`
	}
	if json.Unmarshal(b, &rec) != nil || rec.At == "" {
		return ""
	}
	at := rec.At
	if t, err := time.Parse(time.RFC3339, rec.At); err == nil {
		at = t.Local().Format("2006-01-02 15:04:05")
	}
	line := fmt.Sprintf("时钟源（最近一次开机，%s 读）：", at)
	switch {
	case rec.Clocksource == "":
		return line + "读不到"
	case !rec.X86 || rec.Clocksource == "tsc":
		return line + rec.Clocksource
	}
	line += rec.Clocksource + "，不是 tsc（可选 " + orDash(rec.Available) + "）"
	if rec.KernelLog != "" {
		return line + `，内核日志 logs\` + rec.KernelLog
	}
	return line + "，内核日志没存下"
}

func orDash(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

var (
	avdArg   = regexp.MustCompile(`(?i)(?:^|\s)-avd\s+"?([^\s"]+)`)
	portsArg = regexp.MustCompile(`(?i)(?:^|\s)-ports?\s+"?([0-9]+)`)
)

// otherRootsInstance excludes a same-named qemu on another root's console port, including from the default plan.
// A missing -port/-ports remains inconclusive and is kept, as in the original script.
func otherRootsInstance(plan root.PortPlan, avd string, port int) bool {
	if port == 0 {
		return false
	}
	i, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(avd), root.AvdNamePrefix))
	return err == nil && port != plan.Console(i)
}

// topMemoryCount: how many programs topMemory lists.
const topMemoryCount = 10

// topMemory lists the programs that hold the most memory, processes of one name added up, by commit: when the
// computer is short of memory the list says whether it is the emulator or something else. No section when no
// process's memory could be read.
func (c *collector) topMemory(procs []Process) {
	type sum struct {
		name               string
		n                  int
		commit, workingSet uint64
	}
	byName := map[string]*sum{}
	var total uint64
	for _, p := range procs {
		if p.CommitBytes == 0 {
			continue
		}
		key := strings.ToLower(p.Name)
		s := byName[key]
		if s == nil {
			s = &sum{name: p.Name}
			byName[key] = s
		}
		s.n++
		s.commit += p.CommitBytes
		s.workingSet += p.WorkingSetBytes
		total += p.CommitBytes
	}
	if len(byName) == 0 {
		return
	}
	sums := make([]*sum, 0, len(byName))
	for _, s := range byName {
		sums = append(sums, s)
	}
	sort.Slice(sums, func(a, b int) bool {
		if sums[a].commit != sums[b].commit {
			return sums[a].commit > sums[b].commit
		}
		return sums[a].name < sums[b].name
	})
	c.section(fmt.Sprintf("占内存最多的程序（按提交排，前 %d 个；同名进程合在一起）", topMemoryCount))
	for k, s := range sums {
		if k == topMemoryCount {
			break
		}
		count := ""
		if s.n > 1 {
			count = fmt.Sprintf("（%d 个进程）", s.n)
		}
		c.L(fmt.Sprintf("%s%s：提交 %s，工作集 %s", s.name, count, formatSize(float64(s.commit)), formatSize(float64(s.workingSet))))
	}
	c.L(fmt.Sprintf("读得到的 %d 个程序合计提交 %s", len(sums), formatSize(float64(total))))
}

// shmReporter is the Windows host's view of an emulator's screenshot region (SHM_videmulator<console port>): whether
// it exists and which other processes hold it. Hosts without it (macOS, the tests' fakes) print nothing.
type shmReporter interface {
	ScreenshotShm(name string) (exists bool, holders []Process, err error)
}

// staleScreenshotShm lists the screenshot regions of instances that are not running. Such a region outlives its
// emulator only while some program holds it, and the next boot on that port then cannot share frames at a new size
// (ModAVD/ModAVD#210). Printed only when there is one.
func (c *collector) staleScreenshotShm() {
	s, ok := c.h.(shmReporter)
	if !ok {
		return
	}
	var lines []string
	for _, name := range c.instances {
		rest, ok := strings.CutPrefix(name, "mas_")
		idx, err := strconv.Atoi(rest)
		if !ok || err != nil || idx < 0 || slices.ContainsFunc(c.running, func(t liveTarget) bool { return strings.EqualFold(t.name, name) }) {
			continue
		}
		shm := fmt.Sprintf("SHM_videmulator%d", c.plan.Console(idx))
		exists, holders, err := s.ScreenshotShm(shm)
		if !exists {
			continue
		}
		who := "没认出是哪个程序"
		if err != nil {
			who = "查不出是哪个程序：" + errText(err)
		} else if len(holders) > 0 {
			names := make([]string, 0, len(holders))
			for _, p := range holders {
				names = append(names, fmt.Sprintf("%s（pid %d）", p.Name, p.PID))
			}
			who = "拿着它的程序：" + strings.Join(names, "、")
		}
		lines = append(lines, fmt.Sprintf("%s：%s 还在（%s）", name, shm, who))
	}
	if len(lines) == 0 {
		return
	}
	c.section("没在运行的实例留下的截图共享内存（有程序还拿着它，下次开机截图共享可能开不起来）")
	for _, l := range lines {
		c.L(l)
	}
}

func (c *collector) runningAndAdb() error {
	c.section("正在运行的 qemu-system 进程")
	qs, err := c.h.Processes(func(name string) bool { return hasPrefixFold(name, "qemu-system") })
	if err != nil {
		return err
	}
	if len(qs) == 0 {
		c.L("没有")
	}
	var running []liveTarget
	for _, q := range qs {
		cmd := q.CommandLine
		avd := ""
		if m := avdArg.FindStringSubmatch(cmd); m != nil {
			avd = m[1]
		}
		port := 0
		if m := portsArg.FindStringSubmatch(cmd); m != nil {
			port, _ = strconv.Atoi(m[1])
		}
		if c.opt.Instances != nil && (!c.opt.includesName(avd) || otherRootsInstance(c.plan, avd, port)) {
			if cmd == "" && len(c.instances) > 0 {
				c.cmdlineUnreadable = true
			}
			continue
		}
		ct := ""
		if !q.Started.IsZero() {
			ct = q.Started.Local().Format("2006-01-02 15:04:05")
		}
		c.L(fmt.Sprintf("pid %d  启动于 %s", q.PID, ct))
		if q.CommitBytes != 0 {
			c.L(fmt.Sprintf("  内存：提交 %s，工作集 %s（每分钟采样，开机后头 30 分钟每分钟都记，之后变化超过 256 MiB 或满 10 分钟时记录，退出汇总见 modavd-bootwatch.log）",
				formatSize(float64(q.CommitBytes)), formatSize(float64(q.WorkingSetBytes))))
		}
		if cmd == "" {
			c.L("  qemu 命令行读不到（多半是模拟器以管理员身份运行），现场按 adb 设备列表推算")
			c.cmdlineUnreadable = true
			continue
		}
		c.L("  " + cmd)
		if avd != "" && containsFold(c.instances, avd) {
			if otherRootsInstance(c.plan, avd, port) {
				c.L(fmt.Sprintf("  端口 %d 不是本目录 %s 的（端口段 %d），是别的根目录的同名实例，跳过", port, avd, c.plan.Base))
				continue
			}
			running = append(running, liveTarget{name: avd, pid: q.PID, consolePort: port})
		}
	}
	c.running = running
	c.staleScreenshotShm()
	if all, err := c.h.Processes(func(string) bool { return true }); err == nil {
		c.topMemory(all)
	}

	c.section("正在监听的 adb server")
	ls, err := c.adbListeners()
	if err != nil {
		return err
	}
	if len(ls) == 0 {
		c.L("没有")
	}
	for _, a := range ls {
		p := a.path
		if p == "" {
			p = "（路径读不到）"
		}
		c.L(fmt.Sprintf("端口 %d（%s）  pid %d  %s", a.port, a.addr, a.pid, p))
	}
	return nil
}

// adbListener is one listening adb server.
type adbListener struct {
	port int
	pid  uint32
	addr string
	path string
}

// adbListeners is collect-info.ps1's Get-AdbListeners: the listening sockets owned by an adb.exe, once per
// port / pid, by port.
func (c *collector) adbListeners() ([]adbListener, error) {
	procs, err := c.h.Processes(func(name string) bool { return strings.EqualFold(name, "adb.exe") })
	if err != nil {
		return nil, err
	}
	byPID := map[uint32]Process{}
	for _, p := range procs {
		byPID[p.PID] = p
	}
	pairs, err := c.h.Listeners()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var list []adbListener
	for _, l := range pairs {
		p, ok := byPID[l.PID]
		if !ok {
			continue
		}
		key := fmt.Sprintf("%d/%d", l.Port, l.PID)
		if seen[key] {
			continue
		}
		seen[key] = true
		list = append(list, adbListener{port: l.Port, pid: l.PID, addr: l.Addr, path: p.ExePath})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].port < list[j].port })
	return list, nil
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// ---- 4. 日志 ----------------------------------------------------------------------------------------------------

var (
	logName       = regexp.MustCompile(`(?i)^(?:logcat-)?(.+)-[0-9]{8}-[0-9]{6}\.(?:log|txt)$`)
	bridgeLogName = regexp.MustCompile(`(?i)^modavd-bridge-([0-9]+)-[0-9]{8}-[0-9]{6}\.log$`)
	logStamp      = regexp.MustCompile(`^.*-([0-9]{8}-[0-9]{6})\..*$`)
	hangName      = regexp.MustCompile(`(?i)^startup-.*-hang-threads\.txt$`)
	hangTime      = regexp.MustCompile(`-([0-9]{8}-[0-9]{6})-`)
)

// logCandidate is one emulator log or logcat that may be copied.
type logCandidate struct {
	file     fs.FileInfo
	path     string
	kind     string // emu / logcat / bridge
	name     string // the instance of an emu log or logcat
	stamp    string
	len      int64
	instance int // -1 means the ordinary shared pool
}

func (c *collector) emulatorLogs() error {
	c.section(`模拟器日志（logs\）`)
	logDir := filepath.Join(c.root, root.LogsDir)
	if !exists(logDir) {
		c.L("没有 logs 目录")
		return nil
	}
	all, err := listFiles(logDir)
	if err != nil {
		return err
	}
	var names []string
	addName := func(n string) {
		if c.opt.includesName(n) && !containsFold(names, n) {
			names = append(names, n)
		}
	}
	for _, n := range c.instances {
		addName(n)
	}
	for _, f := range all {
		if bridgeLogName.MatchString(f.Name()) {
			continue
		}
		if m := logName.FindStringSubmatch(f.Name()); m != nil {
			addName(m[1])
		}
	}
	sortCulture(names)
	var cand []logCandidate
	for _, n := range names {
		esc := regexp.QuoteMeta(n)
		emuRe := regexp.MustCompile(`(?i)^` + esc + `-[0-9]{8}-[0-9]{6}\.log$`)
		catRe := regexp.MustCompile(`(?i)^logcat-` + esc + `-[0-9]{8}-[0-9]{6}\.txt$`)
		// the time stamp in the name is the boot time: by name, descending, is newest first
		keep, instance := 8, -1
		if i, ok := diagnosticIndex(n); ok && c.diagnostics[i].Enabled {
			keep, instance = diagnostics.CollectKeep, i
		}
		emuLogs := newestByName(all, emuRe, keep)
		catLogs := newestByName(all, catRe, keep)
		for _, group := range []struct {
			kind  string
			files []fs.FileInfo
		}{{"emu", emuLogs}, {"logcat", catLogs}} {
			for _, f := range group.files {
				p := filepath.Join(logDir, f.Name())
				size, err := trueLength(p)
				if err != nil {
					return err
				}
				cand = append(cand, logCandidate{file: f, path: p, kind: group.kind, name: n, stamp: logStamp.ReplaceAllString(f.Name(), "$1"), len: size, instance: instance})
			}
		}
		c.L(fmt.Sprintf("%s：模拟器日志 %d 份，logcat %d 份（各取最新 %d 份）", n, len(emuLogs), len(catLogs), keep))
	}
	// Bridge logs belong to the numbered instance, not an invented instance named modavd-bridge-<i>.
	// Keep their original filenames in the archive and count them toward the same log budget.
	var bridges []string
	for _, f := range all {
		if m := bridgeLogName.FindStringSubmatch(f.Name()); m != nil && c.opt.includesName(root.AvdNamePrefix+m[1]) && !containsFold(bridges, m[1]) {
			bridges = append(bridges, m[1])
		}
	}
	sortCulture(bridges)
	for _, index := range bridges {
		re := regexp.MustCompile(`(?i)^modavd-bridge-` + regexp.QuoteMeta(index) + `-[0-9]{8}-[0-9]{6}\.log$`)
		logs := newestByName(all, re, 10)
		instance := -1
		if i, err := strconv.Atoi(index); err == nil && strconv.Itoa(i) == index && root.ValidIndex(i) && c.diagnostics[i].Enabled {
			instance = i
		}
		for _, f := range logs {
			p := filepath.Join(logDir, f.Name())
			n, err := trueLength(p)
			if err != nil {
				return err
			}
			cand = append(cand, logCandidate{file: f, path: p, kind: "bridge", stamp: logStamp.ReplaceAllString(f.Name(), "$1"), len: n, instance: instance})
		}
		c.L(fmt.Sprintf("mas_%s：执行桥日志 %d 份（取最新 10 份）", index, len(logs)))
	}
	pools := map[int][]logCandidate{}
	for _, k := range cand {
		pools[k.instance] = append(pools[k.instance], k)
	}
	c.diagnosticBytes = map[int]int64{}
	var copied int64
	count := 0
	var denied []string // emulator logs of boots whose virtual machine Windows refused (hypervisorDeniedLog)
	if c.opt.beforeLogCopy != nil {
		c.opt.beforeLogCopy()
	}
	ids := make([]int, 0, len(pools))
	for id := range pools {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		candidates := pools[id]
		capBytes := logCapBytes
		if id >= 0 {
			capBytes = diagnosticLogCapBytes
		}
		var total int64
		for _, k := range candidates {
			total += k.len
		}
		if total > capBytes {
			order := append([]logCandidate(nil), candidates...)
			sort.SliceStable(order, func(i, j int) bool {
				ki, kj := order[i].kind != "logcat", order[j].kind != "logcat"
				if ki != kj {
					return !ki
				}
				return cultureCompare(order[i].stamp, order[j].stamp) < 0
			})
			drop := map[string]bool{}
			for _, k := range order {
				if total <= capBytes {
					break
				}
				drop[strings.ToLower(k.path)] = true
				total -= k.len
			}
			kept := candidates[:0]
			for _, k := range candidates {
				if !drop[strings.ToLower(k.path)] {
					kept = append(kept, k)
				}
			}
			if id == -1 {
				c.L(fmt.Sprintf("原始总量超过 %s，丢掉了最旧的 %d 份", formatSize(float64(capBytes)), len(candidates)-len(kept)))
			} else {
				c.L(fmt.Sprintf("%s：诊断日志超过 %s，丢掉了最旧的 %d 份", root.AvdName(id), formatSize(float64(capBytes)), len(candidates)-len(kept)))
			}
			candidates = kept
		}
		var used int64
		for _, k := range candidates {
			limit := min(k.len, capBytes-used)
			staged := filepath.Join(c.stage, root.LogsDir, k.file.Name())
			got, end, err := c.copyBounded(k.path, staged, limit)
			if err != nil {
				c.L("  复制 " + k.file.Name() + " 失败：" + errText(err))
				continue
			}
			used += got
			copied += got
			count++
			if k.kind == "logcat" {
				// a running instance's logcat grows while it is copied: the copy ends where the file went on
				c.stagedLogcats = append(c.stagedLogcats, stagedLogcat{instance: k.name, stamp: k.stamp, path: staged, truncated: end.Size() > got})
			}
			if k.kind == "emu" && hypervisorDeniedLog(staged) {
				denied = append(denied, k.file.Name())
			}
		}
		if id >= 0 {
			c.diagnosticBytes[id] = used
		}
	}
	c.L(fmt.Sprintf("共复制 %d 份，%s", count, formatSize(float64(copied))))
	if len(denied) > 0 {
		sortCulture(denied)
		c.L("Windows 拒绝了创建虚拟机（WHPX hr=80070005，多半是开着带内核级反作弊的游戏或安全软件在阻止）的开机：" + strings.Join(denied, "、"))
	}

	// thread dumps of a start-up that hung, a dozen KB each: the newest 3 by the time in the name, outside the cap
	var hang []fs.FileInfo
	for _, f := range all {
		owner, _, _ := strings.Cut(strings.TrimPrefix(strings.ToLower(f.Name()), "startup-"), "-")
		if hangName.MatchString(f.Name()) && c.opt.includesName(owner) {
			hang = append(hang, f)
		}
	}
	hangKey := func(f fs.FileInfo) string {
		if m := hangTime.FindStringSubmatch(f.Name()); m != nil {
			return m[1]
		}
		return f.ModTime().Local().Format("20060102-150405")
	}
	sort.SliceStable(hang, func(i, j int) bool {
		if d := cultureCompare(hangKey(hang[i]), hangKey(hang[j])); d != 0 {
			return d > 0
		}
		return cultureCompare(hang[i].Name(), hang[j].Name()) > 0
	})
	if len(hang) > 3 {
		hang = hang[:3]
	}
	if len(hang) == 0 {
		c.L("启动卡死线程转储（startup-*-hang-threads.txt）：没有")
	} else {
		hn := 0
		var hangNames []string
		for _, f := range hang {
			hangNames = append(hangNames, f.Name())
			if _, err := copyShared(filepath.Join(logDir, f.Name()), filepath.Join(c.stage, root.LogsDir, f.Name()), 0); err != nil {
				c.L("  复制 " + f.Name() + " 失败：" + errText(err))
				continue
			}
			hn++
		}
		c.L(fmt.Sprintf("启动卡死线程转储（startup-*-hang-threads.txt）：取了最新 %d 份：%s", hn, strings.Join(hangNames, "、")))
	}

	c.hostSamples(logDir, all)
	c.clocksourceLogs(logDir, all)
	c.kernelLogs(logDir, all, names)

	// the component fetch log: which mirror, which step failed
	fc := filepath.Join(logDir, "fetch-components.log")
	if exists(fc) {
		if _, err := copyShared(fc, filepath.Join(c.stage, root.LogsDir, "fetch-components.log"), 0); err != nil {
			c.L("补全组件日志（fetch-components.log）：复制失败：" + errText(err))
		} else {
			c.L("补全组件日志（fetch-components.log）：已收")
		}
	} else {
		c.L("补全组件日志（fetch-components.log）：没有")
	}
	c.bootDiagDirs(logDir)
	return nil
}

// whpxAccessDenied is emu's pattern of the same name: the emulator's line when Windows refused to create the virtual
// machine with access denied (WHPX hr=80070005, ModAVD/ModAVD#301), seen while a game with kernel anti-cheat ran.
var whpxAccessDenied = regexp.MustCompile(`(?i)WHPX: Failed to (?:create|setup) partition, hr=(?:0x)?80070005\b`)

// hypervisorDeniedLog: the emulator log at path (a copy in the package) has whpxAccessDenied.
func hypervisorDeniedLog(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && whpxAccessDenied.Match(b)
}

var clocksourceLogName = regexp.MustCompile(`(?i)^(.+)-[0-9]{8}-[0-9]{6}-clocksource\.txt$`)

// clocksourceLogsKeep: saved guest kernel logs of a clock source fallback taken per instance.
const clocksourceLogsKeep = 3

// clocksourceLogs copies the guest kernel logs modavd saved when an x86_64 guest booted without tsc
// (logs\<instance>-<time>-clocksource.txt, at most 4 MB each, see emu/clocksource.go): the newest clocksourceLogsKeep
// per instance by the time in the name, outside the cap like the thread dumps. Nothing is said when there are none.
func (c *collector) clocksourceLogs(logDir string, all []fs.FileInfo) {
	byInstance := map[string][]fs.FileInfo{}
	var names []string
	for _, f := range all {
		m := clocksourceLogName.FindStringSubmatch(f.Name())
		if m == nil || !c.opt.includesName(m[1]) || !f.Mode().IsRegular() {
			continue
		}
		key := strings.ToLower(m[1])
		if _, ok := byInstance[key]; !ok {
			names = append(names, key)
		}
		byInstance[key] = append(byInstance[key], f)
	}
	if len(names) == 0 {
		return
	}
	sortCulture(names)
	var taken []string
	var total int64
	for _, n := range names {
		files := byInstance[n]
		sort.SliceStable(files, func(i, j int) bool { return cultureCompare(files[i].Name(), files[j].Name()) > 0 })
		for k, f := range files {
			if k == clocksourceLogsKeep {
				break
			}
			got, _, err := c.copyBounded(filepath.Join(logDir, f.Name()), filepath.Join(c.stage, root.LogsDir, f.Name()), f.Size())
			if err != nil {
				c.L("  复制 " + f.Name() + " 失败：" + errText(err))
				continue
			}
			total += got
			taken = append(taken, f.Name())
		}
	}
	c.L(fmt.Sprintf("时钟源不是 tsc 时存的客体内核日志（*-clocksource.txt）：取了 %d 份，%s：%s", len(taken),
		formatSize(float64(total)), strings.Join(taken, "、")))
}

var bootDiagName = regexp.MustCompile(`(?i)^(.+)-([0-9]{8}-[0-9]{6})-bootfail$`)

// bootDiagDirs copies the guest state of failed boots (modavd start / create, logs\<instance>-<time>-bootfail\): the
// newest 3 by the time in the name, outside the cap like the thread dumps, but no more once they reach
// bootDiagCapBytes (the newest is always taken). collect-info.ps1 does not know them, so nothing is said when there
// are none.
func (c *collector) bootDiagDirs(logDir string) {
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return
	}
	var dirs []string
	for _, e := range entries {
		if m := bootDiagName.FindStringSubmatch(e.Name()); e.IsDir() && m != nil && c.opt.includesName(m[1]) {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) == 0 {
		return
	}
	stamp := func(n string) string { return bootDiagName.FindStringSubmatch(n)[2] }
	sort.SliceStable(dirs, func(i, j int) bool {
		if d := cultureCompare(stamp(dirs[i]), stamp(dirs[j])); d != 0 {
			return d > 0
		}
		return cultureCompare(dirs[i], dirs[j]) > 0
	})
	var ordinary []string
	diagTaken := map[int][]string{}
	diagBytes := map[int]int64{}
	for _, d := range dirs {
		m := bootDiagName.FindStringSubmatch(d)
		name := m[1]
		i, ok := diagnosticIndex(name)
		if !ok || !c.diagnostics[i].Enabled {
			ordinary = append(ordinary, d)
			continue
		}
		files, err := listFiles(filepath.Join(logDir, d))
		if err != nil {
			c.L("  读不了 " + d + "：" + errText(err))
			continue
		}
		var copiedDir bool
		for _, f := range files {
			if !f.Mode().IsRegular() {
				continue
			}
			if diagBytes[i] >= diagnosticBootCapBytes {
				c.L("  " + d + `\` + f.Name() + "：诊断开机现场预算不足，跳过")
				continue
			}
			if f.Size() > diagnosticBootCapBytes-diagBytes[i] {
				c.L("  " + d + `\` + f.Name() + "：诊断开机现场预算不足，截断")
			}
			got, _, err := c.copyBounded(filepath.Join(logDir, d, f.Name()), filepath.Join(c.stage, root.LogsDir, d, f.Name()), min(f.Size(), diagnosticBootCapBytes-diagBytes[i]))
			if err != nil {
				c.L("  复制 " + d + `\` + f.Name() + " 失败：" + errText(err))
				continue
			}
			diagBytes[i] += got
			copiedDir = true
		}
		if copiedDir {
			diagTaken[i] = append(diagTaken[i], d)
		}
	}
	ids := make([]int, 0, len(diagTaken))
	for i := range diagTaken {
		ids = append(ids, i)
	}
	sort.Ints(ids)
	for _, i := range ids {
		c.L(fmt.Sprintf("%s：诊断开机失败现场 %d 个，%s", root.AvdName(i), len(diagTaken[i]), formatSize(float64(diagBytes[i]))))
	}
	if len(ordinary) == 0 {
		return
	}
	var taken []string
	var total int64
	for _, d := range ordinary {
		if len(taken) == 3 || (len(taken) > 0 && total >= bootDiagCapBytes) {
			break
		}
		files, err := listFiles(filepath.Join(logDir, d))
		if err != nil {
			c.L("  读不了 " + d + "：" + errText(err))
			continue
		}
		for _, f := range files {
			got, _, err := c.copyBounded(filepath.Join(logDir, d, f.Name()), filepath.Join(c.stage, root.LogsDir, d, f.Name()), f.Size())
			if err != nil {
				c.L("  复制 " + d + `\` + f.Name() + " 失败：" + errText(err))
				continue
			}
			total += got
		}
		taken = append(taken, d)
	}
	c.L(fmt.Sprintf("开机失败时的客体现场（*-bootfail）：共 %d 个，取了最新 %d 个，%s：%s", len(ordinary), len(taken),
		formatSize(float64(total)), strings.Join(taken, "、")))
}

// newestByName: the files whose name matches re, by name descending (Sort-Object Name -Descending), at most n.
func newestByName(all []fs.FileInfo, re *regexp.Regexp, n int) []fs.FileInfo {
	var out []fs.FileInfo
	for _, f := range all {
		if re.MatchString(f.Name()) {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return cultureCompare(out[i].Name(), out[j].Name()) > 0 })
	if len(out) > n {
		out = out[:n]
	}
	return out
}

var crashDB = regexp.MustCompile(`(?i)^emu-crash-[0-9]+\.[0-9]+\.[0-9]+-mas\.db$`)

func (c *collector) crashDumps() error {
	c.section("模拟器崩溃转储")
	// a dump does not say which instance crashed, so it is a host source like the Windows events: collected the same
	// with or without a selection of instances (the scoped privacy note says it may be about other instances)
	c.L("收集范围：仅 ModAVD 的 emu-crash-<version>-mas.db；近 7 天内最新 3 份")
	var bases []string
	for _, b := range []struct{ env, sub string }{{"LOCALAPPDATA", `Temp\AndroidEmulator`}, {"TEMP", "AndroidEmulator"}} {
		v := c.opt.getenv(b.env)
		if v == "" {
			return fmt.Errorf("环境变量 %s 没有设置", b.env)
		}
		p := filepath.Join(v, b.sub)
		if exists(p) {
			// [IO.Path]::GetFullPath: also the 8.3 short names expanded, or a %TEMP% given as an 8.3 short name (PROFIL~1 style) would be
			// a second folder and every dump in it found twice
			full, err := filepath.Abs(p)
			if err != nil {
				full = p
			}
			full = longPath(full)
			if !containsFold(bases, full) {
				bases = append(bases, full)
			}
		}
	}
	since := c.opt.now().AddDate(0, 0, -7)
	type dump struct {
		path, db string
		info     fs.FileInfo
	}
	var dumps []dump
	for _, b := range bases {
		ents, err := listDir(b, false)
		if err != nil {
			continue
		}
		for _, db := range ents {
			if !db.IsDir() || !crashDB.MatchString(db.Name()) {
				continue
			}
			for _, f := range findFiles(filepath.Join(b, db.Name()), func(n string) bool { return strings.HasSuffix(strings.ToLower(n), ".dmp") }) {
				if !f.info.Mode().IsRegular() {
					continue
				}
				info, err := boundedSnapshot(f.path)
				if err != nil {
					c.L("  无法读取转储 " + f.path + "：" + errText(err))
					continue
				}
				if !info.ModTime().Before(since) {
					dumps = append(dumps, dump{path: f.path, db: db.Name(), info: info})
				}
			}
		}
	}
	sort.SliceStable(dumps, func(i, j int) bool { return dumps[i].info.ModTime().After(dumps[j].info.ModTime()) })
	if len(dumps) > 3 {
		dumps = dumps[:3]
	}
	if len(dumps) == 0 {
		c.L("近 7 天没有")
		return nil
	}
	for _, d := range dumps {
		info := fmt.Sprintf("%s  %s  %s", d.path, d.info.ModTime().Local().Format("2006-01-02 15:04:05"), formatSize(float64(d.info.Size())))
		if d.info.Size() > dumpMaxBytes {
			c.L(info + "（超过 " + formatSize(float64(dumpMaxBytes)) + "，没拿）")
			continue
		}
		dst := filepath.Join(c.stage, "crash", d.db, d.info.Name())
		n, opened, err := c.copyBounded(d.path, dst, d.info.Size())
		if err != nil {
			return err
		}
		if !sourceUnchanged(d.path, d.info, opened, n) {
			if err := c.discardStageFile(dst); err != nil {
				return err
			}
			c.L(info + "（复制期间文件变化，没拿）")
			continue
		}
		c.L(info)
	}
	return nil
}

// diagnosticDumps adds only flat regular dump files from enabled instances. Copies already present in the
// ordinary crashpad collection (or another diagnostic archive) are identified by their complete staged bytes.
func (c *collector) diagnosticDumps() error {
	ids := make([]int, 0, len(c.diagnostics))
	for i, state := range c.diagnostics {
		if state.Enabled && c.opt.includes(i) {
			ids = append(ids, i)
		}
	}
	sort.Ints(ids)
	if len(ids) == 0 {
		return nil
	}
	seen := map[[32]byte]bool{}
	ordinary := findFiles(filepath.Join(c.stage, "crash"), func(n string) bool { return strings.HasSuffix(strings.ToLower(n), ".dmp") })
	for _, f := range ordinary {
		if !f.info.Mode().IsRegular() || f.info.Size() > dumpMaxBytes {
			continue
		}
		h, err := c.fileDigest(f.path, f.info.Size())
		if err != nil {
			return err
		}
		seen[h] = true
	}
	var failures []error
	for _, i := range ids {
		err := func() error {
			dir := filepath.Join(c.root, root.LogsDir, root.AvdName(i)+"-crashdumps")
			info, err := os.Lstat(dir)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return fmt.Errorf("%s：诊断转储目录不是目录", root.AvdName(i))
			}
			files, err := listFiles(dir)
			if err != nil {
				return err
			}
			var snapshots []fs.FileInfo
			for _, f := range files {
				if !f.Mode().IsRegular() || !strings.HasSuffix(strings.ToLower(f.Name()), ".dmp") {
					continue
				}
				info, err := boundedSnapshot(filepath.Join(dir, f.Name()))
				if err != nil {
					return err
				}
				if !info.ModTime().Before(c.opt.now().Add(-diagnostics.MaxAge)) {
					snapshots = append(snapshots, info)
				}
			}
			sort.SliceStable(snapshots, func(a, b int) bool { return snapshots[a].ModTime().After(snapshots[b].ModTime()) })
			var taken, skipped, duplicates int
			for _, f := range snapshots {
				remaining := diagnosticLogCapBytes - c.diagnosticBytes[i]
				if f.Size() > remaining {
					skipped++
					c.L(fmt.Sprintf("  %s：诊断日志预算不足，跳过", filepath.Join(dir, f.Name())))
					continue
				}
				dst := filepath.Join(c.stage, root.LogsDir, root.AvdName(i)+"-crashdumps", f.Name())
				n, opened, err := c.copyBounded(filepath.Join(dir, f.Name()), dst, f.Size())
				if err != nil {
					return err
				}
				if !sourceUnchanged(filepath.Join(dir, f.Name()), f, opened, n) {
					if err := c.discardStageFile(dst); err != nil {
						return err
					}
					skipped++
					c.L("  " + f.Name() + "：复制期间文件变化，跳过")
					continue
				}
				h, err := c.fileDigest(dst, n)
				if err != nil {
					if cleanupErr := c.discardStageFile(dst); cleanupErr != nil {
						return cleanupErr
					}
					return err
				}
				if seen[h] {
					if err := c.discardStageFile(dst); err != nil {
						return err
					}
					duplicates++
					continue
				}
				seen[h] = true
				if err := os.Chtimes(dst, f.ModTime(), f.ModTime()); err != nil {
					if cleanupErr := c.discardStageFile(dst); cleanupErr != nil {
						return cleanupErr
					}
					return err
				}
				if c.diagnosticBytes == nil {
					c.diagnosticBytes = map[int]int64{}
				}
				c.diagnosticBytes[i] += n
				taken++
			}
			c.L(fmt.Sprintf("%s：近 30 天诊断转储 %d 份，重复 %d 份，预算或文件变化跳过 %d 份；诊断日志共 %s / %s", root.AvdName(i), taken, duplicates, skipped, formatSize(float64(c.diagnosticBytes[i])), formatSize(float64(diagnosticLogCapBytes))))
			return nil
		}()
		if err != nil {
			failures = append(failures, fmt.Errorf("%s：%w", root.AvdName(i), err))
		}
	}
	return errors.Join(failures...)
}

// FileInfo from directory listings may load its identity lazily on Windows. Pin dump identity
// at selection time so a replacement before copy cannot become the selected file retroactively.
func boundedSnapshot(path string) (fs.FileInfo, error) {
	f, err := openBoundedSource(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("不是常规文件：%s", path)
	}
	return info, nil
}

func sourceUnchanged(path string, before, opened fs.FileInfo, copied int64) bool {
	after, err := os.Lstat(path)
	return err == nil && after.Mode().IsRegular() && copied == before.Size() &&
		opened.Size() == before.Size() && opened.ModTime().Equal(before.ModTime()) && os.SameFile(before, opened) &&
		after.Size() == before.Size() && after.ModTime().Equal(before.ModTime()) && os.SameFile(opened, after)
}

func (c *collector) fileDigest(path string, size int64) ([32]byte, error) {
	var zero [32]byte
	f, err := root.OpenShared(path)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(zipReader{ctx: ctx, r: f}, size))
	if err != nil {
		return zero, err
	}
	if n != size {
		return zero, io.ErrUnexpectedEOF
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

var (
	masDisplayName = regexp.MustCompile(`(?i)^AUTO-MAS`)
	masLogZip      = regexp.MustCompile(`(?i)^app\..*\.log\.zip$`)
)

func (c *collector) autoMAS() error {
	c.section("AUTO-MAS")
	loc, ver := "", ""
	entries, _ := c.h.UninstallEntries()
	for _, e := range entries {
		if masDisplayName.MatchString(e.DisplayName) && e.InstallLocation != "" && exists(e.InstallLocation) {
			loc, ver = e.InstallLocation, e.DisplayVersion
			break
		}
	}
	how := "卸载注册表"
	if loc == "" {
		procs, err := c.h.Processes(func(name string) bool { return strings.EqualFold(name, "AUTO-MAS.exe") })
		if err != nil {
			return err
		}
		for _, p := range procs {
			if p.ExePath != "" {
				loc, how = filepath.Dir(p.ExePath), "正在运行的 AUTO-MAS.exe"
				break
			}
		}
	}
	if loc == "" {
		c.L("没找到 AUTO-MAS 安装目录（不用 AUTO-MAS 的不用管）")
		return nil
	}
	c.masFound = true
	if exe := filepath.Join(loc, "AUTO-MAS.exe"); ver == "" && exists(exe) {
		ver, _ = c.h.ProductVersion(exe)
	}
	c.L(fmt.Sprintf("安装目录：%s（来自%s）", loc, how))
	c.L("版本：" + ver)
	dbg := filepath.Join(loc, "debug")
	if !exists(dbg) {
		c.L("安装目录下没有 debug 文件夹")
		return nil
	}
	// the logs in debug\ only: config\ and data\ hold the (encrypted) account passwords, never taken
	for _, fn := range []string{"app.log", "frontend.log"} {
		src := filepath.Join(dbg, fn)
		if !exists(src) {
			c.L(fn + "：没有")
			continue
		}
		n, err := trueLength(src)
		var got int64
		if err == nil {
			got, err = copyShared(src, filepath.Join(c.stage, "mas", fn), masLogTailBytes)
		}
		switch {
		case err != nil:
			c.L("复制 " + fn + " 失败：" + errText(err))
		case n > masLogTailBytes:
			c.L(fmt.Sprintf("%s：%s，只取了最后 %s", fn, formatSize(float64(n)), formatSize(float64(got))))
		default:
			c.L(fmt.Sprintf("%s：%s", fn, formatSize(float64(got))))
		}
	}
	files, err := listFiles(dbg)
	if err != nil {
		return err
	}
	var zips []fs.FileInfo
	for _, f := range files {
		if masLogZip.MatchString(f.Name()) {
			zips = append(zips, f)
		}
	}
	sort.SliceStable(zips, func(i, j int) bool { return zips[i].ModTime().After(zips[j].ModTime()) })
	if len(zips) == 0 {
		c.L("没有轮转压缩包 app.*.log.zip")
		return nil
	}
	got, err := copyShared(filepath.Join(dbg, zips[0].Name()), filepath.Join(c.stage, "mas", zips[0].Name()), 0)
	if err != nil {
		return err
	}
	c.L(fmt.Sprintf("%s：%s", zips[0].Name(), formatSize(float64(got))))
	return nil
}

// eventHit is the script's filter: qemu, emulator, AUTO-MAS, or adb as a word (the hex hashes in WER report paths
// often contain "adb").
var eventHit = regexp.MustCompile(`(?i)qemu|emulator|AUTO-MAS`)

func (c *collector) events() error {
	c.section("近 7 天 Application 日志（ID 1000/1001/1002，含 qemu / emulator / adb / AUTO-MAS）")
	ev, err := c.h.AppEvents(c.ctx)
	if err != nil {
		return err
	}
	var hits []AppEvent
	for _, e := range ev {
		if eventHit.MatchString(e.Message) || containsWordFold(e.Message, "adb") {
			hits = append(hits, e)
			if len(hits) == 30 {
				break
			}
		}
	}
	if len(hits) == 0 {
		c.L("没有")
		return nil
	}
	for _, e := range hits {
		c.L(fmt.Sprintf("%s  ID %d  %s", e.Time, e.ID, e.Provider))
		n := 0
		for _, ln := range splitCRLF(e.Message) {
			if netTrim(ln) == "" {
				continue
			}
			c.L("    " + netTrim(ln))
			if n++; n == 6 {
				break
			}
		}
	}
	return nil
}

// ---- 5. 现场 ----------------------------------------------------------------------------------------------------

var (
	deviceLine = regexp.MustCompile(`(?i)^emulator-([0-9]+)[\s\p{Z}]+(\S+)`)
	focusLine  = regexp.MustCompile(`(?i)mCurrentFocus|mFocusedApp`)
)

// liveCommands are the commands run on each running instance, with the tag of their file. dmesg is not in
// collect-info.ps1 (the parity tests leave it out, goOnlyLiveTag): the guest kernel's view of the disks is wanted for
// every instance when a game finds its local files broken (ModAVD/ModAVD#89), not only with diagnostics on.
var liveCommands = []struct {
	tag, kind string
	args      []string
}{
	{"getprop", "shell", []string{"getprop"}},
	{"window-focus", "shell", []string{"dumpsys", "window"}},
	{"logcat-crash", "logcat", []string{"-d", "-b", "crash"}},
	{"dmesg", "shell", []string{"su 0 dmesg || dmesg"}},
}

func (c *collector) live() error {
	c.section("现场")
	if len(c.running) == 0 && !c.cmdlineUnreadable {
		c.L("没有实例在运行，跳过")
		return nil
	}
	// only a server that already listens; never one of our own, never 5037
	if c.adbPort == 5037 {
		c.L("adb 端口配置成了 5037，按规定不用，跳过")
		return nil
	}
	ls, err := c.adbListeners()
	if err != nil {
		return err
	}
	var server *adbListener
	for i := range ls {
		if ls[i].port == c.adbPort {
			server = &ls[i]
			break
		}
	}
	if server == nil {
		c.L(fmt.Sprintf("端口 %d 上没有 adb server 在监听，跳过（不自己起 server）", c.adbPort))
		return nil
	}
	// the script runs the server's own adb.exe here; the host protocol needs no client at all
	c.L(fmt.Sprintf("adb：按 adb 主机协议直接连 -P %d（pid %d 的 adb server；不调用 adb.exe，不会起 server）", c.adbPort, server.pid))
	liveDir := filepath.Join(c.stage, "live")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		return err
	}

	targets := append([]liveTarget(nil), c.running...)
	if c.cmdlineUnreadable {
		// fallback: the emulator-<port> serials of the device list, mapped to instance names with the port plan
		c.L("qemu 命令行读不到（多半是模拟器以管理员身份运行），现场按 adb 设备列表推算")
		res := c.adbDevicesCommand()
		if res.TimedOut {
			c.L("  adb devices：超时（20 秒），已放弃")
		} else {
			found := 0
			for _, line := range splitCRLF(string(res.Stdout)) {
				m := deviceLine.FindStringSubmatch(line)
				if m == nil {
					continue
				}
				found++
				cport, _ := strconv.Atoi(m[1])
				state := m[2]
				known := false
				for _, t := range targets {
					if t.consolePort == cport {
						known = true
					}
				}
				if known {
					continue
				}
				off := cport - c.plan.Base
				if off < 0 || off%root.PortStep != 0 {
					c.L(fmt.Sprintf("  emulator-%d：端口不符合 PORT_BASE=%d、PORT_STEP=%d，推算不出实例，跳过", cport, c.plan.Base, root.PortStep))
					continue
				}
				name := root.AvdNamePrefix + strconv.Itoa(off/root.PortStep)
				if !c.opt.includesName(name) {
					continue
				}
				source := "PORT_BASE、PORT_STEP 是后端 constants.py 的常量"
				if c.plan.Base != root.DefaultPortBase {
					source = "PORT_BASE 是 mas-avd.json 的 portBase，PORT_STEP 是后端 constants.py 的常量"
				}
				c.L(fmt.Sprintf("  emulator-%[1]d（%[2]s）→ %[3]s：按 (%[1]d - %[4]d) / %[5]d 推算（%[6]s）",
					cport, state, name, c.plan.Base, root.PortStep, source))
				if state != "device" {
					c.L("    状态不是 device，跳过")
					continue
				}
				if !containsFold(c.instances, name) {
					c.L("    本 ModAVD 目录的 avd 下没有这个实例，跳过")
					continue
				}
				targets = append(targets, liveTarget{name: name, consolePort: cport, inferred: true})
			}
			if found == 0 {
				c.L(fmt.Sprintf("  adb devices 里没有 emulator-* 设备（退出码 %d）", res.ExitCode))
			}
		}
	}
	if len(targets) == 0 {
		c.L("没有可采集的实例，跳过")
		return nil
	}

	proxied := appProxyInstances(filepath.Join(c.root, root.MetadataFile))
	for _, t := range targets {
		if t.consolePort == 0 {
			c.L(t.name + "：命令行里没有 -port / -ports，取不到序列号，跳过")
			continue
		}
		serial := "emulator-" + strconv.Itoa(t.consolePort)
		if t.inferred {
			c.L(fmt.Sprintf("%s（%s，实例名是推算的）：", t.name, serial))
		} else {
			c.L(fmt.Sprintf("%s（pid %d，%s）：", t.name, t.pid, serial))
		}
		c.liveSerials = append(c.liveSerials, liveSerial{name: t.name, serial: serial})
		if err := c.screenshot(filepath.Join(liveDir, "screen-"+t.name+".png"), serial); err != nil {
			c.L("  截图出错：" + errText(err))
		}
		for _, lc := range liveCommands {
			if err := c.liveCommand(liveDir, t.name, serial, lc.tag, lc.kind, lc.args); err != nil {
				c.L(fmt.Sprintf("  %s 出错：%s", lc.tag, errText(err)))
			}
		}
		if i, ok := diagnosticIndex(t.name); ok && c.diagnostics[i].Enabled {
			for _, lc := range diagnosticLiveCommands {
				if err := c.liveCommand(liveDir, t.name, serial, lc.tag, lc.kind, lc.args); err != nil {
					c.L(fmt.Sprintf("  %s 出错：%s", lc.tag, errText(err)))
				}
			}
		}
		// not in the script: the per-app proxy's guest state and log, for the instances that have one set
		if proxied[strings.ToLower(t.name)] {
			if err := c.liveCommand(liveDir, t.name, serial, "app-proxy", "shell", appProxyCommand); err != nil {
				c.L("  app-proxy 出错：" + errText(err))
			}
		}
	}
	return nil
}

// diagnosticIndex accepts only canonical instance names, so another instance cannot borrow its budget.
func diagnosticIndex(name string) (int, bool) {
	if !strings.HasPrefix(strings.ToLower(name), root.AvdNamePrefix) {
		return 0, false
	}
	i, err := strconv.Atoi(name[len(root.AvdNamePrefix):])
	return i, err == nil && root.ValidIndex(i) && strings.EqualFold(name, root.AvdName(i))
}

// copyBounded copies at most the size planned for this file, even if a live source grows.
// Failed partial files are removed so neither the budget nor the ZIP can contain unaccounted bytes.
func (c *collector) copyBounded(src, dst string, limit int64) (int64, fs.FileInfo, error) {
	if c.ctx != nil {
		if err := c.ctx.Err(); err != nil {
			return 0, nil, err
		}
	}
	pathInfo, err := os.Lstat(src)
	if err != nil {
		return 0, nil, err
	}
	if !pathInfo.Mode().IsRegular() {
		return 0, nil, fmt.Errorf("不是常规文件：%s", src)
	}
	// Pin the identity before any later path lookup. On Windows Lstat's file ID is lazy,
	// so SameFile(Lstat, opened) alone can identify a replacement instead of the original.
	pinned, err := openBoundedSource(src)
	if err != nil {
		return 0, nil, err
	}
	defer pinned.Close()
	pinnedInfo, err := pinned.Stat()
	if err != nil {
		return 0, nil, err
	}
	if !pinnedInfo.Mode().IsRegular() {
		return 0, nil, fmt.Errorf("不是常规文件：%s", src)
	}
	if limit < 0 {
		limit = 0
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return 0, nil, err
	}
	if c.opt.beforeBoundedOpen != nil {
		c.opt.beforeBoundedOpen()
	}
	in, err := root.OpenShared(src)
	if err != nil {
		return 0, nil, err
	}
	defer in.Close()
	opened, err := in.Stat()
	if err != nil {
		return 0, nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(pinnedInfo, opened) {
		return 0, nil, fmt.Errorf("源文件在打开前发生替换：%s", src)
	}
	out, err := os.Create(dst)
	if err != nil {
		return 0, nil, err
	}
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if c.opt.beforeBoundedRead != nil {
		c.opt.beforeBoundedRead()
	}
	snapshot := &io.LimitedReader{R: zipReader{ctx: ctx, r: in}, N: limit}
	var n int64
	if c.opt.Instances != nil && filepath.Dir(dst) == filepath.Join(c.stage, root.LogsDir) && hostSampleName.MatchString(filepath.Base(dst)) {
		n, err = c.opt.copyHostSample(out, snapshot)
	} else {
		n, err = io.Copy(out, snapshot)
	}
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil {
		opened, err = in.Stat()
	}
	if err != nil {
		if cleanupErr := c.discardStageFile(dst); cleanupErr != nil {
			return 0, nil, cleanupErr
		}
		return 0, nil, err
	}
	if read := limit - snapshot.N; opened.Size() > read {
		c.L(fmt.Sprintf("  %s：仅复制前 %d 字节，复制结束时源文件 %d 字节（快照截断）", src, read, opened.Size()))
	}
	return n, opened, nil
}

func (c *collector) discardStageFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.stageError = fmt.Errorf("删除未完成的暂存文件 %s 失败：%w", path, err)
		return c.stageError
	}
	return nil
}

var diagnosticLiveCommands = []struct {
	tag, kind string
	args      []string
}{
	{"logcat-all", "logcat", []string{"-d", "-b", "all"}},
	{"meminfo", "shell", []string{"cat /proc/meminfo"}},
	{"activity-processes", "shell", []string{"dumpsys activity processes | head -n 300"}},
}

// appProxyCommand reads the per-app proxy daemon's state and the end of its log, as the shell user (the daemon writes
// them 0644 into a directory modavd made as that user). One argument: adbLive joins a shell command's arguments as
// they are.
var appProxyCommand = []string{"cat " + appproxy.GuestDir + "/" + appproxy.StateName + "; echo; tail -n 200 " +
	appproxy.GuestDir + "/" + appproxy.LogName}

// appProxyInstances are the instances (lower-case names) that have instances.<i>.appProxy in mas-avd.json; none
// when it cannot be read.
func appProxyInstances(metadataPath string) map[string]bool {
	out := map[string]bool{}
	b, err := os.ReadFile(metadataPath)
	if err != nil {
		return out
	}
	v, err := jsonord.Parse(b)
	if err != nil {
		return out
	}
	insts := v.Obj().Get("instances").Obj()
	for _, k := range insts.Keys() {
		i, err := strconv.Atoi(k)
		if err == nil && root.ValidIndex(i) && insts.Get(k).Obj().Has(appproxy.MetaKey) {
			out[strings.ToLower(root.AvdName(i))] = true
		}
	}
	return out
}

// adbDevicesCommand is `adb -P <port> devices`: the list as adb.exe prints it.
func (c *collector) adbDevicesCommand() adbResult {
	ctx, cancel := context.WithTimeout(c.ctx, nativeTimeout)
	defer cancel()
	list, err := adbDevices(ctx, c.adbPort)
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return adbResult{TimedOut: true}
	case err != nil:
		return adbResult{ExitCode: 1, Stderr: "adb: " + err.Error() + "\n"}
	}
	return adbResult{Stdout: []byte("List of devices attached\n" + list + "\n")}
}

func (c *collector) screenshot(png, serial string) error {
	f, err := os.Create(png)
	if err != nil {
		return err
	}
	res := adbLive(c.ctx, c.adbPort, serial, nativeTimeout, f, "exec-out", "screencap", "-p")
	if err := f.Close(); err != nil {
		return err
	}
	fi, err := os.Stat(png)
	if err != nil {
		return err
	}
	ok := false
	if fi.Size() > 8 {
		if b, err := os.ReadFile(png); err == nil {
			ok = bytes.HasPrefix(b, []byte{0x89, 'P', 'N', 'G'})
		}
	}
	switch {
	case res.TimedOut:
		c.L("  截图：超时（20 秒），已放弃")
	case ok:
		c.L("  截图：" + formatSize(float64(fi.Size())))
	default:
		c.L(fmt.Sprintf("  截图：失败，退出码 %d %s", res.ExitCode, netTrim(res.Stderr)))
	}
	if !ok {
		_ = os.Remove(png)
	}
	return nil
}

// adbTextMode is what adb.exe makes of the guest's output on Windows: it writes stdout and stderr through the C
// runtime's text mode, which turns every LF into CRLF (a CRLF the guest sent becomes CR CR LF). The script gets that;
// the host protocol gets the guest's bytes as they are.
func adbTextMode(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

func (c *collector) liveCommand(liveDir, name, serial, tag, kind string, args []string) error {
	res := adbLive(c.ctx, c.adbPort, serial, nativeTimeout, nil, kind, args...)
	if res.TimedOut {
		c.L(fmt.Sprintf("  %s：超时（20 秒），已放弃", tag))
		return nil
	}
	res.Stderr = adbTextMode(res.Stderr)
	text := adbTextMode(decodeText(res.Stdout))
	if tag == "window-focus" {
		var keep []string
		for _, l := range splitCRLF(text) {
			if focusLine.MatchString(l) {
				keep = append(keep, netTrim(l))
			}
		}
		text = strings.Join(keep, "\r\n")
		for _, l := range keep {
			if l != "" {
				c.L("  " + l)
			}
		}
	}
	if netTrim(res.Stderr) != "" {
		text += "\r\n# stderr:\r\n" + res.Stderr
	}
	if err := os.WriteFile(filepath.Join(liveDir, name+"-"+tag+".txt"), []byte(text), 0o644); err != nil {
		return err
	}
	c.L(fmt.Sprintf("  %s：退出码 %d，%d 字符", tag, res.ExitCode, utf16Len(text)))
	return nil
}

// ---- 6. 打包 ----------------------------------------------------------------------------------------------------

// zipStage writes every file of the stage into dst: summary.txt first, then by entry name (Sort-Object order),
// names relative to the stage with '/'. Disk images, snapshots, user data and AUTO-MAS config / data are never
// staged; if one ever were, it is left out here too.
func zipStage(ctx context.Context, dst, stage string) ([]string, error) {
	return zipStageWithFile(ctx, dst, stage, nil)
}

// zipStageWithFile can retain an exclusively created archive handle throughout
// publication. A supplied file is closed on every path, just like a created one.
func zipStageWithFile(ctx context.Context, dst, stage string, opened *os.File) ([]string, error) {
	if opened != nil {
		defer opened.Close()
	}
	type item struct{ path, name string }
	var files []item
	queue := []item{{stage, ""}}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		it := queue[0]
		queue = queue[1:]
		ents, err := listDir(it.path, true)
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			if !e.IsDir() {
				files = append(files, item{filepath.Join(it.path, e.Name()), it.name + e.Name()})
			}
		}
		for _, e := range ents {
			if e.IsDir() {
				queue = append(queue, item{filepath.Join(it.path, e.Name()), it.name + e.Name() + "/"})
			}
		}
	}
	sort.SliceStable(files, func(i, j int) bool {
		si, sj := files[i].name == "summary.txt", files[j].name == "summary.txt"
		if si != sj {
			return si
		}
		return cultureCompare(files[i].name, files[j].name) < 0
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f := opened
	if f == nil {
		var err error
		f, err = os.Create(dst)
		if err != nil {
			return nil, err
		}
	}
	var err error
	zw := zip.NewWriter(f)
	var names []string
	for _, it := range files {
		if forbiddenEntry(it.name) {
			continue
		}
		if err = addZipFile(ctx, zw, it.path, it.name); err != nil {
			break
		}
		names = append(names, it.name)
	}
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		os.Remove(dst)
		return nil, err
	}
	return names, nil
}

func addZipFile(ctx context.Context, zw *zip.Writer, path, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	h, err := zip.FileInfoHeader(fi)
	if err != nil {
		return err
	}
	h.Name, h.Method = name, zip.Deflate
	// FileInfoHeader converts the timestamp to UTC; the package script stores local DOS fields.
	h.Modified = fi.ModTime().In(time.Local)
	w, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, zipReader{ctx: ctx, r: in})
	return err
}

// Wrapping the source also prevents io.Copy from taking os.File.WriteTo and bypassing the per-read cancel check.
type zipReader struct {
	ctx context.Context
	r   io.Reader
}

func (r zipReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// forbiddenEntry: disk images (*.img, *.qcow2), snapshots, user data and AUTO-MAS's config\ and data\.
func forbiddenEntry(name string) bool {
	l := strings.ToLower(name)
	if strings.HasSuffix(l, ".img") || strings.HasSuffix(l, ".qcow2") || strings.HasPrefix(l, "mas/config/") ||
		strings.HasPrefix(l, "mas/data/") {
		return true
	}
	for _, p := range strings.Split(l, "/") {
		if p == "snapshots" || strings.HasPrefix(p, "userdata") {
			return true
		}
	}
	return false
}
