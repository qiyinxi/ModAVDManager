package emu

// start --launch: open one app once the instance is booted and its setup is done (StartOptions.Launch). The package
// and the activity go into guest shell command lines without any quoting, so they are checked here, before anything is
// booted, against the characters Java names are made of; what the guest itself prints (the resolved launcher
// component) is checked the same way before it is used.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/errs"
)

const (
	// AppLaunchTimeout is how long start --launch waits for the app to be the resumed activity.
	AppLaunchTimeout = 30 * time.Second
	appPollEvery     = 500 * time.Millisecond
	appMaxNameLen    = 255
)

// AppTarget is the app start --launch opens: a package, and optionally the activity (".Main" relative to the
// package, or the full class name); without one the package's launcher activity is looked up in the guest.
type AppTarget struct {
	Package  string
	Activity string
}

// ParseAppTarget reads "<package>" or "<package>/<activity>". The error is errs.InvalidArgument.
func ParseAppTarget(s string) (AppTarget, error) {
	pkg, act, hasAct := strings.Cut(s, "/")
	if !validAppPackage(pkg) {
		return AppTarget{}, errs.Newf(errs.InvalidArgument, "应用包名不对：「%s」（只能是 com.example.app 这样的 Java 包名，字母、数字、下划线和点）", s).
			WithAdvice("格式：<包名> 或 <包名>/<Activity>")
	}
	if hasAct && !validAppActivity(act) {
		return AppTarget{}, errs.Newf(errs.InvalidArgument, "Activity 名不对：「%s」（只能是类名，字母、数字、下划线和点，可以以点开头；不支持带 $ 的内部类）", act).
			WithAdvice("格式：<包名> 或 <包名>/<Activity>")
	}
	return AppTarget{Package: pkg, Activity: act}, nil
}

// Validate checks a target that did not come from ParseAppTarget.
func (a AppTarget) Validate() error {
	if !validAppPackage(a.Package) || a.Activity != "" && !validAppActivity(a.Activity) {
		s := a.Package
		if a.Activity != "" {
			s += "/" + a.Activity
		}
		_, err := ParseAppTarget(s)
		if err == nil {
			err = errs.Newf(errs.InvalidArgument, "应用包名不对：「%s」", s)
		}
		return err
	}
	return nil
}

func (a AppTarget) String() string {
	if a.Activity == "" {
		return a.Package
	}
	return a.Package + "/" + a.Activity
}

// validAppPackage: at least two dot-separated segments, each a letter followed by letters, digits and underscores.
func validAppPackage(s string) bool {
	if s == "" || len(s) > appMaxNameLen {
		return false
	}
	segs := strings.Split(s, ".")
	if len(segs) < 2 {
		return false
	}
	for _, seg := range segs {
		if !javaName(seg, false) {
			return false
		}
	}
	return true
}

// validAppActivity: a class name, as a manifest writes it: ".Main" (relative to the package) or "com.example.Main".
func validAppActivity(s string) bool {
	if s == "" || len(s) > appMaxNameLen {
		return false
	}
	s = strings.TrimPrefix(s, ".")
	for _, seg := range strings.Split(s, ".") {
		if !javaName(seg, true) {
			return false
		}
	}
	return true
}

// javaName: ASCII letters, digits and '_' (a class name may start with '_'; a package segment starts with a letter).
func javaName(s string, classStart bool) bool {
	if s == "" {
		return false
	}
	for k, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case r == '_' && (k > 0 || classStart):
		case r >= '0' && r <= '9' && k > 0:
		default:
			return false
		}
	}
	return true
}

// What AppLaunch.State says about how the app got to the front (only set when OK).
const (
	// AppLaunched: the app had no process before the request (a cold start), or that could not be read.
	AppLaunched = "launched"
	// AppResumed: the app had a process but was not in front; this request brought it back.
	AppResumed = "resumed"
	// AppAlreadyRunning: a package without an activity was asked for and it was the resumed activity already; no
	// am start was sent.
	AppAlreadyRunning = "already-running"
)

// AppLaunch is what start --launch did (StartResult.App). OK means the app is the resumed activity; otherwise Code
// (errs.AppNotInstalled, errs.AppLaunchFailed, errs.Timeout, errs.Canceled), Message and Advice say why. The instance
// itself is up either way.
type AppLaunch struct {
	Package string `json:"package"`
	// Component is the activity that was started, "<package>/<class>"; empty when none was found, and when the app was
	// in front already (State already-running: nothing was looked up or started).
	Component string `json:"component,omitempty"`
	OK        bool   `json:"ok"`
	// State is how the app got to the front: AppLaunched, AppResumed or AppAlreadyRunning. Only set when OK.
	State   string  `json:"state,omitempty"`
	Seconds float64 `json:"seconds"`
	Code    string  `json:"code,omitempty"`
	Message string  `json:"message,omitempty"`
	Advice  string  `json:"advice,omitempty"`
}

// Err is the failure as an error (nil when OK).
func (a *AppLaunch) Err() error {
	if a == nil || a.OK {
		return nil
	}
	return errs.New(a.Code, a.Message).WithAdvice(a.Advice)
}

// appGuest is how launchApp reaches the guest; tests use a fake. Every call carries the context it must stop with.
type appGuest struct {
	shell func(ctx context.Context, command string, timeout time.Duration) adb.Result
	// timeout is how long the app has to become the resumed activity; poll is the pause between two looks.
	timeout time.Duration
	poll    time.Duration
}

// appGuestOf is how openApp reaches the guest; a test replaces it with a fake guest.
var appGuestOf = (*Manager).appGuest

func (m *Manager) appGuest(i int) appGuest {
	return appGuest{
		shell: func(ctx context.Context, command string, timeout time.Duration) adb.Result {
			return m.shell(ctx, i, command, timeout)
		},
		timeout: AppLaunchTimeout,
		poll:    appPollEvery,
	}
}

// foregroundTopScript prints "top: " and the first topResumedActivity / mResumedActivity line of dumpsys (see
// foregroundProbeScript).
const foregroundTopScript = `echo "top: $(dumpsys activity activities | grep -m1 -E 'topResumedActivity|mResumedActivity')"`

// appProbeScript prints "pid: " and the pids of pkg (nothing when it has no process), then foregroundTopScript's
// line: one guest call answers both questions launchApp asks before it starts anything. pkg is a checked package name.
func appProbeScript(pkg string) string {
	return `echo "pid: $(pidof ` + pkg + `)"; ` + foregroundTopScript
}

// parseAppPid reads the "pid:" line of appProbeScript: running when it lists pids; ok=false when the line is missing
// or holds something that is no pid list (adb or the shell failed).
func parseAppPid(out string) (running, ok bool) {
	for _, line := range outputLines(out) {
		v, found := strings.CutPrefix(strings.TrimSpace(line), "pid:")
		if !found {
			continue
		}
		fields := strings.Fields(v)
		for _, f := range fields {
			for _, r := range f {
				if r < '0' || r > '9' {
					return false, false
				}
			}
		}
		return len(fields) > 0, true
	}
	return false, false
}

// launchApp opens t in the guest and waits for it to be in front. It never returns an error: a failure is the result.
func launchApp(ctx context.Context, g appGuest, t AppTarget) *AppLaunch {
	start := time.Now()
	res := &AppLaunch{Package: t.Package}
	fail := func(code, msg, advice string) *AppLaunch {
		res.OK, res.Code, res.Message, res.Advice = false, code, msg, advice
		res.Seconds = time.Since(start).Seconds()
		if ctx.Err() != nil {
			res.Code, res.Message, res.Advice = errs.Canceled, "已取消", ""
		}
		return res
	}

	// pm path is exact (pm list packages matches by prefix) and prints nothing for a package that is not there.
	out := g.shell(ctx, "pm path "+t.Package, 20*time.Second)
	switch installed, ok := parsePmPath(out); {
	case installed:
	case ok:
		return fail(errs.AppNotInstalled, fmt.Sprintf("实例里没有安装应用 %s", t.Package),
			"先装上这个应用（modavd install <i> <apk>，或在实例里自己装），再用 --launch 打开")
	default:
		return fail(errs.AppLaunchFailed, fmt.Sprintf("查不出应用 %s 装没装：%s", t.Package, tail(out.Out, 200)), "")
	}

	// One look before anything is started: is there a process, and what is in front. A process that cannot be read
	// counts as none (state launched: the caller waits for the app to load, the safe side).
	probe := g.shell(ctx, appProbeScript(t.Package), 15*time.Second)
	if ctx.Err() != nil {
		return fail(errs.Canceled, "已取消", "")
	}
	running, _ := parseAppPid(probe.Out)
	// A package alone that is in front already needs nothing else, not even its launcher entry (an app without one,
	// opened some other way, is no failure then).
	if top, _, topOK, _ := parseForegroundProbe(probe.Out); topOK && t.Activity == "" {
		if pkg, none, ok := resumedPackage(top); ok && !none && pkg == t.Package {
			res.OK, res.State = true, AppAlreadyRunning
			res.Seconds = time.Since(start).Seconds()
			return res
		}
	}

	component := ""
	if t.Activity != "" {
		component = t.Package + "/" + t.Activity
	} else {
		out := g.shell(ctx, "cmd package resolve-activity --brief -a android.intent.action.MAIN -c android.intent.category.LAUNCHER "+
			t.Package, 20*time.Second)
		c, ok := parseLauncherComponent(t.Package, out.Out)
		if !ok {
			return fail(errs.AppLaunchFailed, fmt.Sprintf("应用 %s 没有桌面启动入口，或查不出来：%s", t.Package, tail(out.Out, 200)),
				"知道 Activity 的话用 --launch 包名/Activity 直接指定")
		}
		component = c
	}
	res.Component = component
	state := AppLaunched
	if running {
		state = AppResumed
	}

	if failed, why := amStartFailed(g.shell(ctx, "am start -n "+component, 30*time.Second)); failed {
		return fail(errs.AppLaunchFailed, fmt.Sprintf("打开 %s 失败：%s", component, why), "")
	}

	// One deadline for the whole wait, and every look carries it: a look that hangs ends with it, and what comes back
	// after the deadline or a cancel is not taken as the app being in front.
	dctx, stop := context.WithTimeout(ctx, g.timeout)
	defer stop()
	front := ""
	for dctx.Err() == nil {
		probe := g.shell(dctx, foregroundTopScript, 10*time.Second)
		if dctx.Err() != nil {
			break
		}
		if top, _, topOK, _ := parseForegroundProbe(probe.Out); topOK {
			if pkg, none, ok := resumedPackage(top); ok && !none {
				front = pkg
				if pkg == t.Package {
					res.OK, res.State = true, state
					res.Seconds = time.Since(start).Seconds()
					return res
				}
			}
		}
		pause := time.NewTimer(g.poll)
		select {
		case <-dctx.Done():
		case <-pause.C:
		}
		pause.Stop()
	}
	if front == "" {
		front = "读不出来"
	}
	return fail(errs.Timeout, fmt.Sprintf("已发出打开 %s 的请求，但 %.0f 秒内它没有到前台（前台是：%s）",
		component, g.timeout.Seconds(), front),
		"应用可能还在弹权限或更新窗口，到实例里看一眼；也可能没起来，用 modavd shell 看 logcat")
}

// parsePmPath reads `pm path <pkg>`: installed when a "package:" line is there; ok=false when the output is neither
// that nor empty (adb or pm itself failed).
func parsePmPath(r adb.Result) (installed, ok bool) {
	text := strings.TrimSpace(r.Out)
	for _, line := range outputLines(text) {
		if strings.HasPrefix(strings.TrimSpace(line), "package:") {
			return true, true
		}
	}
	return false, text == ""
}

// parseLauncherComponent reads the last line of `cmd package resolve-activity --brief`: "<pkg>/<class>". The guest
// printed it, so it is checked like a name from the command line before it is put in a command.
func parseLauncherComponent(pkg, out string) (string, bool) {
	var last string
	for _, line := range outputLines(out) {
		if l := strings.TrimSpace(line); l != "" {
			last = l
		}
	}
	p, class, found := strings.Cut(last, "/")
	if !found || p != pkg || !validAppActivity(class) {
		return "", false
	}
	return last, true
}

// amStartFailed: `am start` printed an error (it does not always exit non-zero). Only the diagnostic lines count
// ("Error: ...", "Error type N", "Exception occurred while executing ...", a SecurityException, "Permission Denial"):
// the "Starting: Intent { cmp=... }" line echoes the activity name, which may well contain a word like Exception, and
// the "Warning: Activity not started, its current task has been brought to the front" of an app that was running
// already is no failure.
func amStartFailed(r adb.Result) (bool, string) {
	text := strings.TrimSpace(r.Out)
	for _, line := range outputLines(text) {
		l := strings.TrimSpace(line)
		for _, prefix := range []string{"Error:", "Error type ", "Exception occurred", "java.lang.SecurityException", "Permission Denial"} {
			if strings.HasPrefix(l, prefix) {
				return true, tail(text, 300)
			}
		}
	}
	if r.Code != 0 {
		if text == "" {
			text = fmt.Sprintf("am start 退出码 %d", r.Code)
		}
		return true, tail(text, 300)
	}
	return false, ""
}

// openApp is the end of Start with StartOptions.Launch: the instance is up, so a failure here is the result's, not
// the call's.
func (m *Manager) openApp(ctx context.Context, i int, t AppTarget) *AppLaunch {
	m.Log.Infof("实例 %d 正在打开应用 %s", i, t)
	r := launchApp(ctx, appGuestOf(m, i), t)
	if r.OK {
		m.Log.Infof("实例 %d 已打开应用 %s（%.1f 秒）", i, orText(r.Component, r.Package), r.Seconds)
	} else {
		m.Log.Warnf("实例 %d 没能打开应用 %s：%s", i, t, r.Message)
	}
	return r
}

// LaunchResult is what `modavd launch` returns: the instance and what became of the app.
type LaunchResult struct {
	Instance int        `json:"instance"`
	App      *AppLaunch `json:"app"`
}

// LaunchApp opens t on a running instance (`modavd launch <i> <package>[/<activity>]`) and never boots anything: the
// start --launch app step without the start. The name is checked first, before the instance is looked at.
// errs.Unsupported when the instance does not run; errs.Busy while a start of it is not through (its boot, the
// after-boot setup, the execution bridge's install with its restarts, a creation's setup) or a stop is under way: the
// app would be ended by what comes next. Like Shell, it holds no lock itself: it reads the locks once and goes on, and
// a stop that begins afterwards ends the app with the instance, as it would for a shell command.
// A failure to open the app is the result's (App.Code), not an error: the instance is up either way.
func (m *Manager) LaunchApp(ctx context.Context, i int, t AppTarget) (*LaunchResult, error) {
	if err := t.Validate(); err != nil {
		return nil, err
	}
	if _, err := m.instance(i); err != nil {
		return nil, err
	}
	// Before the process check: while a start is booting the instance, qemu may not run yet, and "busy" is the truth.
	// A start is more than its one boot: the first start of an instance goes on after that boot (and after the start
	// lock is let go) with the execution bridge's install, which shuts the instance down and boots it again once or
	// twice, all of it under bridgeTaskLock (bridgeboot.go); `modavd bridge`, Play Store and GLES 3.2 changes restart it
	// under the bridge lock, and a new instance boots for its setup under create's. Between two of those boots qemu runs
	// and no start lock is held, but the app would not survive the next restart: the same locks and creation state
	// that status reads for busy are what is read here.
	switch {
	case m.stopping(i):
		return nil, errs.WithDetails(errs.Newf(errs.Busy, "ModAVD 实例 %d 正在关机，不能打开应用", i),
			map[string]string{errs.Reason: "locked", errs.Lock: "stop"})
	case m.lockHeld(i, "start"):
		return nil, errs.WithDetails(errs.Newf(errs.Busy, "ModAVD 实例 %d 正在开机或做开机后设置，不能打开应用", i),
			map[string]string{errs.Reason: "locked", errs.Lock: "start"})
	case m.lockHeld(i, bridgeTaskLock):
		return nil, errs.WithDetails(errs.Newf(errs.Busy, "ModAVD 实例 %d 的开机流程还没走完（在装执行桥，中间会关机再开机），不能打开应用", i).
			WithAdvice("等 modavd status 里的 busy 没有了再试"), map[string]string{errs.Reason: "locked", errs.Lock: bridgeTaskLock})
	case m.lockHeld(i, "bridge"):
		return nil, errs.WithDetails(errs.Newf(errs.Busy, "ModAVD 实例 %d 正在装卸执行桥、Google Play 商店或改 GLES 3.2 开关，不能打开应用", i).
			WithAdvice("等 modavd status 里的 busy 没有了再试"), map[string]string{errs.Reason: "locked", errs.Lock: "bridge"})
	}
	if _, running, err := m.qemuOf(i); err != nil {
		return nil, err
	} else if !running {
		return nil, errs.Newf(errs.Unsupported, "ModAVD 实例 %d 没有在运行", i)
	}
	// a new instance that boots for its setup (busy), or whose setup failed (not_ready), is no place for an app yet
	if err := m.notCreated(i, "不能打开应用"); err != nil {
		return nil, err
	}
	app := m.openApp(ctx, i, t)
	return &LaunchResult{Instance: i, App: app}, nil
}
