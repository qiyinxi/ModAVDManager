//go:build windows

package ui

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"modavd/internal/host"
	"modavd/internal/logx"
	"modavd/internal/theme"
	"modavd/internal/win"
)

// Window is the manager window that LaunchWindow opened.
type Window struct {
	// Edge is an Edge app window. Wails is the native child process. Both have
	// Done and PID when applicable. A default browser has neither.
	Edge    bool
	Wails   bool
	PID     uint32
	Started time.Time
	// Done is closed when the Edge process exits; nil for the default browser. An Edge that finds one already
	// running on the same profile hands the window to it and exits at once.
	Done <-chan struct{}
}

// LaunchWindow opens the login URL in the root's own Edge app window, or in the default browser when Edge
// is missing or does not start.
func LaunchWindow(rootDir, url string) (*Window, error) {
	return launchWindow(rootDir, url, nil)
}

// LaunchWindowLogged is LaunchWindow with one-line diagnostics for the Wails
// fallback path. The CLI uses it when opening a second window too.
func LaunchWindowLogged(rootDir, url string, log *logx.Logger) (*Window, error) {
	return launchWindow(rootDir, url, log)
}

func launchWindow(rootDir, pageURL string, log *logx.Logger) (*Window, error) {
	if os.Getenv("MODAVD_UI_WINDOW") == "edge" {
		if log != nil {
			log.Infof("MODAVD_UI_WINDOW=edge，按设置退回 Edge 窗口")
		}
	} else if !webview2Available() {
		if log != nil {
			log.Infof("没有满足要求的 WebView2 运行时，退回 Edge 窗口")
		}
	} else if w, err := launchWailsWindow(rootDir, pageURL); err == nil {
		return w, nil
	} else if log != nil {
		log.Infof("Wails 窗口启动失败（%v），退回 Edge 窗口", err)
	}
	if exe := FindEdge(); exe != "" {
		profile := edgeProfileDir(rootDir)
		markEdgeProfile(profile, rootDir) // best effort: without it the profile is only never cleaned up
		cmd := exec.Command(exe, edgeArgs(pageURL, profile)...)
		if err := cmd.Start(); err == nil {
			done := make(chan struct{})
			go func() {
				cmd.Wait()
				close(done)
			}()
			return &Window{Edge: true, Started: time.Now(), Done: done}, nil
		}
	}
	if err := shellOpen(pageURL); err != nil {
		return nil, fmt.Errorf("Edge 和默认浏览器都打不开: %w", err)
	}
	return &Window{Started: time.Now()}, nil
}

const (
	uiWindowArg = "__ui-window"
	// wailsWindowClass is Wails' default top-level window class (application.Options.Windows.WndClass);
	// internal/uiwindow does not override it.
	wailsWindowClass  = "WailsWebviewWindow"
	webview2ProductID = "{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"
	// Wails v3.1.0 uses Settings9 and CompositionController4 for the native
	// non-client regions. WebView2 documents their first supported runtime as
	// 131.0.2903.40.
	minimumWebView2Version = "131.0.2903.40"
	// wailsWindowWait caps how long launch waits for the Wails window to show.
	wailsWindowWait = 10 * time.Second
)

func launchWailsWindow(rootDir, pageURL string) (*Window, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	themeName := "light"
	if theme.IsDark(theme.Preference()) {
		themeName = "dark"
	}
	profile := filepath.Join(AppDataDir(), rootWebviewProfilePrefix+host.ManagerRootKey(rootDir))
	if err := markEdgeProfile(profile, rootDir); err != nil {
		// The child can still use the directory. Marker cleanup is best effort.
	}
	cmd := exec.Command(exe, uiWindowArg, pageURL, host.ManagerRootKey(rootDir), strconv.Itoa(os.Getpid()), themeName)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	waitErr := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		waitErr <- err
		close(done)
	}()
	// A child which cannot initialize WebView2 exits with the reserved code, and that can
	// come later than any fixed guess. Wails shows the window only after the page loaded,
	// so wait for the visible window, with a cap for a very slow page.
	w := &Window{Wails: true, PID: uint32(cmd.Process.Pid), Started: time.Now(), Done: done}
	deadline := time.Now().Add(wailsWindowWait)
	for {
		if wailsWindowVisible(w.PID) {
			return w, nil
		}
		select {
		case err := <-waitErr:
			if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 73 {
				return nil, errors.New("WebView2 窗口起不来")
			}
			if err == nil {
				return w, nil // closed before it showed: nothing to fall back to
			}
			return nil, err
		default:
		}
		if time.Now().After(deadline) {
			return w, nil // still loading: keep it rather than open a second window
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// wailsWindowVisible reports whether the Wails child has shown its top-level window.
// Wails shows it after the page has loaded, so a WebView2 failure never shows one.
func wailsWindowVisible(pid uint32) bool {
	windows, err := win.ProcessWindows(pid, wailsWindowClass)
	if err != nil {
		return false
	}
	for _, w := range windows {
		if w.Visible() {
			return true
		}
	}
	return false
}

func webview2Available() bool {
	for _, key := range []syscall.Handle{syscall.HKEY_CURRENT_USER, syscall.HKEY_LOCAL_MACHINE} {
		for _, view := range []uint32{0x0100, 0x0200} {
			version := regValue(key, `SOFTWARE\Microsoft\EdgeUpdate\Clients\`+webview2ProductID, "pv", view)
			if version != "" && compareVersions(version, minimumWebView2Version) >= 0 {
				return true
			}
		}
	}
	return false
}

func compareVersions(a, b string) int {
	parse := func(s string) []int {
		parts := strings.SplitN(s, ".", 4)
		out := make([]int, 4)
		for i, p := range parts {
			out[i], _ = strconv.Atoi(p)
		}
		return out
	}
	aa, bb := parse(a), parse(b)
	for i := range aa {
		if aa[i] < bb[i] {
			return -1
		}
		if aa[i] > bb[i] {
			return 1
		}
	}
	return 0
}

// AppDataDir is %LOCALAPPDATA%\ModAVD (the manager's state files and Edge profile).
func AppDataDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base, _ = os.UserCacheDir()
	}
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "ModAVD")
}

// edgeArgs is the msedge.exe command line of the manager window on profile. A profile of its own is not enough: on a
// new profile Edge signs in with the Windows account by itself (the msImplicitSignin feature), sync then installs the
// user's extensions there, and their welcome pages open in a full browser window next to the manager. So the window
// also runs without sign-in, sync and extensions; the last two hold even if a later Edge renames the feature.
//
// And when the window closes, startup boost (msEdgeStartupBoost) starts "msedge --no-startup-window", which knows
// nothing of --user-data-dir: an Edge on the user's own profile, with their extensions, even if they had not opened
// Edge. Edge reads only the last --disable-features, so both features go in one.
//
// Each root has a profile of its own, and Edge downloads its components (a few hundred MB) into every profile; the
// manager page needs none of them, so component updates are off.
func edgeArgs(url, profile string) []string {
	return []string{"--app=" + url, "--user-data-dir=" + profile, "--no-first-run", "--no-default-browser-check",
		"--disable-features=" + edgeDisabledFeatures, "--disable-sync", "--disable-extensions",
		"--disable-component-update", "--window-size=1180,760"}
}

const edgeDisabledFeatures = "msImplicitSignin,msEdgeStartupBoost"

// edgeProfileDir uses the same root identity as the manager lock so each tray controls its own Edge windows.
func edgeProfileDir(rootDir string) string {
	return filepath.Join(AppDataDir(), "ui-edge2-"+host.ManagerRootKey(rootDir))
}

// Edge profiles of older managers under AppDataDir; name+".deleting" is the same folder while it is being deleted.
const (
	oldEdgeProfile       = "ui-edge"  // managers up to 0.3.0
	oldSharedEdgeProfile = "ui-edge2" // shared by every root until profiles were split per root
)

// rootEdgeProfilePrefix + host.ManagerRootKey(root) is a root's own profile; edgeProfileRootFile in it names the root.
const (
	rootEdgeProfilePrefix    = "ui-edge2-"
	rootWebviewProfilePrefix = host.WebviewProfilePrefix
	edgeProfileRootFile      = "modavd-root.txt"
	// A profile whose root is gone is kept this long after Edge last used it: the root may only be on a drive that
	// is not plugged in.
	orphanEdgeProfileAge = 30 * 24 * time.Hour
)

// profileLog holds the log lines of removeEdgeProfile for one kind of profile (literal, so that they get translated).
type profileLog struct{ inUse, busy, unreadable string }

var oldProfileLog = profileLog{
	inUse:      "旧版管理器的 Edge 配置 %s 还在用（还开着旧版管理器？），下次打开时再删",
	busy:       "旧版管理器的 Edge 配置 %s 还在用，下次打开时再删: %v",
	unreadable: "看不了旧版管理器的 Edge 配置 %s: %v",
}

var orphanProfileLog = profileLog{
	inUse:      "已不在的根目录的 Edge 配置 %s 还在用，下次打开时再删",
	busy:       "已不在的根目录的 Edge 配置 %s 还在用，下次打开时再删: %v",
	unreadable: "看不了已不在的根目录的 Edge 配置 %s: %v",
}

// removeOldEdgeProfiles runs after the manager window of rootDir opened. It deletes the profiles no manager uses any
// more: ui-edge (managers up to 0.3.0; it may hold copies of the user's favourites, history and passwords that sync
// brought in), the shared ui-edge2 (before profiles were split per root; see removeSharedEdgeProfile), and the profiles
// of roots that are gone (see removeOrphanEdgeProfiles). Failures are only logged; the next start tries again.
func removeOldEdgeProfiles(appData, rootDir string, log *logx.Logger) {
	if removeEdgeProfile(filepath.Join(appData, oldEdgeProfile), oldProfileLog, log) {
		log.Infof("删掉了旧版管理器的 Edge 配置 %s（里面是以前同步进去的收藏夹、历史、密码的副本）",
			filepath.Join(appData, oldEdgeProfile))
	}
	now := time.Now()
	removeSharedEdgeProfile(appData, now, log)
	removeOrphanEdgeProfiles(appData, host.ManagerRootKey(rootDir), now, log)
}

// removeSharedEdgeProfile deletes appData\ui-edge2 only once Edge has not used it for orphanEdgeProfileAge: managers
// of roots not yet updated on this computer still open their window on it, and deleting it each time such a window is
// closed would lose their theme and view and have Edge download its components again. Deletion is that of
// removeEdgeProfile (a profile in use stays); a ui-edge2.deleting left by a deletion cut short is finished at once.
func removeSharedEdgeProfile(appData string, now time.Time, log *logx.Logger) {
	dir := filepath.Join(appData, oldSharedEdgeProfile)
	if st, err := os.Lstat(dir); err == nil && plainDir(st) && now.Sub(edgeProfileUsed(dir)) < orphanEdgeProfileAge {
		removePlainDir(dir+".deleting", log)
		log.Infof("旧版共用的 Edge 配置 %s 30 天内还用过（可能还有旧版管理器在用），先不删", dir)
		return
	}
	if removeEdgeProfile(dir, oldProfileLog, log) {
		log.Infof("删掉了旧版管理器共用的 Edge 配置 %s", dir)
	}
}

// removeEdgeProfile deletes the Edge profile dir and nothing else; true when it deleted one. It leaves the folder
// alone while an Edge runs on it (the window of another manager still open): Edge then holds the profile's lockfile,
// and Windows does not rename a folder with a file open in it. The folder is renamed to dir.deleting first, so an
// Edge that a manager starts meanwhile gets a new profile rather than a half-deleted one, and a deletion cut short is
// finished on the next start.
func removeEdgeProfile(dir string, msg profileLog, log *logx.Logger) bool {
	trash := dir + ".deleting"
	if !removePlainDir(trash, log) {
		return false
	}
	if _, err := os.Lstat(filepath.Join(dir, "lockfile")); err == nil {
		log.Infof(msg.inUse, dir)
		return false
	}
	if st, err := os.Lstat(dir); err != nil || !plainDir(st) {
		if err == nil {
			log.Warnf("%s 不是普通文件夹，不删", dir)
		} else if !errors.Is(err, fs.ErrNotExist) {
			log.Warnf(msg.unreadable, dir, err)
		}
		return false
	}
	if err := os.Rename(dir, trash); err != nil {
		log.Infof(msg.busy, dir, err)
		return false
	}
	return removePlainDir(trash, log)
}

// removeOrphanEdgeProfiles deletes appData\ui-edge2-<key> profiles of other roots whose root folder is gone. Only
// folders named exactly like that are looked at, and one is deleted only when all of these hold: its edgeProfileRootFile
// names an absolute root whose key is that <key>, the root does not exist, and Edge has not used the profile for
// orphanEdgeProfileAge. A profile without the file (made before it was written) is only logged. Deletion is that of
// removeEdgeProfile, so a profile in use stays; a ui-edge2-<key>.deleting left by a deletion cut short is finished.
func removeOrphanEdgeProfiles(appData, ownKey string, now time.Time, log *logx.Logger) {
	entries, err := os.ReadDir(appData)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Warnf("看不了 %s: %v", appData, err)
		}
		return
	}
	for _, e := range entries {
		name := e.Name()
		if base, ok := strings.CutSuffix(name, ".deleting"); ok {
			if key, ok := rootProfileKey(base); ok && key != ownKey {
				removePlainDir(filepath.Join(appData, name), log)
			}
			continue
		}
		key, ok := rootProfileKey(name)
		if !ok || key == ownKey {
			continue
		}
		dir := filepath.Join(appData, name)
		if st, err := os.Lstat(dir); err != nil || !plainDir(st) {
			continue
		}
		rootDir, err := readEdgeProfileRoot(dir)
		if err != nil {
			log.Infof("Edge 配置 %s 里没有可用的根目录记录，不知道是哪个根目录的，不删: %v", dir, err)
			continue
		}
		if host.ManagerRootKey(rootDir) != key {
			log.Warnf("Edge 配置 %s 记的根目录 %s 和目录名对不上，不删", dir, rootDir)
			continue
		}
		if _, err := os.Stat(rootDir); !errors.Is(err, fs.ErrNotExist) {
			continue // the root is there (or cannot be told apart from being there): its manager may open it again
		}
		if used := edgeProfileUsed(dir); now.Sub(used) < orphanEdgeProfileAge {
			log.Infof("根目录 %s 已不在，它的 Edge 配置 %s 30 天内还用过（根目录可能在没插上的盘上），先不删", rootDir, dir)
			continue
		}
		if removeEdgeProfile(dir, orphanProfileLog, log) {
			log.Infof("删掉了已不在的根目录 %s 的 Edge 配置 %s", rootDir, dir)
		}
	}
}

// rootEdgeProfileKey is <key> of a folder named exactly ui-edge2-<key>, key being 16 lower-case hex digits as
// host.ManagerRootKey makes it.
func rootEdgeProfileKey(name string) (string, bool) {
	return rootProfileKeyWithPrefix(name, rootEdgeProfilePrefix)
}

func rootProfileKey(name string) (string, bool) {
	if key, ok := rootProfileKeyWithPrefix(name, rootEdgeProfilePrefix); ok {
		return key, true
	}
	return rootProfileKeyWithPrefix(name, rootWebviewProfilePrefix)
}

func rootProfileKeyWithPrefix(name, prefix string) (string, bool) {
	key, ok := strings.CutPrefix(name, prefix)
	if !ok || len(key) != 16 {
		return "", false
	}
	for _, c := range key {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return "", false
		}
	}
	return key, true
}

// readEdgeProfileRoot is the absolute root folder that markEdgeProfile wrote into profile.
func readEdgeProfileRoot(profile string) (string, error) {
	f, err := os.Open(filepath.Join(profile, edgeProfileRootFile))
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 4<<10))
	if err != nil {
		return "", err
	}
	rootDir := strings.TrimSpace(string(b))
	if !filepath.IsAbs(rootDir) {
		return "", fmt.Errorf("不是绝对路径: %q", rootDir)
	}
	return rootDir, nil
}

// edgeProfileUsed is when Edge last used profile: the newest change time of the folder, its Local State (Edge
// rewrites it while running and on exit) and the root file.
func edgeProfileUsed(profile string) time.Time {
	var t time.Time
	for _, p := range []string{profile, filepath.Join(profile, "Local State"), filepath.Join(profile, edgeProfileRootFile)} {
		if st, err := os.Lstat(p); err == nil && st.ModTime().After(t) {
			t = st.ModTime()
		}
	}
	return t
}

// markEdgeProfile writes the root folder into its profile, for removeOrphanEdgeProfiles to tell later whether the root
// is gone. It writes only when the file is missing or names something else.
func markEdgeProfile(profile, rootDir string) error {
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return err
	}
	p := filepath.Join(profile, edgeProfileRootFile)
	if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) == abs {
		return nil
	}
	if err := os.MkdirAll(profile, 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(abs+"\n"), 0o644)
}

// removePlainDir removes dir if it is a plain folder (not a link or junction); true when it is gone or was never
// there.
func removePlainDir(dir string, log *logx.Logger) bool {
	st, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true
	case err != nil:
		log.Warnf("看不了 %s: %v", dir, err)
		return false
	case !plainDir(st):
		log.Warnf("%s 不是普通文件夹，不删", dir)
		return false
	}
	if err := os.RemoveAll(dir); err != nil {
		log.Warnf("没删完 %s，下次打开时再删: %v", dir, err)
		return false
	}
	return true
}

func plainDir(st fs.FileInfo) bool {
	return st.IsDir() && st.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0
}

// FindEdge is msedge.exe from the App Paths registration (per user, then per machine, both registry views), else
// the usual install folders; "" when there is none.
func FindEdge() string {
	const appPath = `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\msedge.exe`
	const wow64_64, wow64_32 = 0x0100, 0x0200
	for _, key := range []syscall.Handle{syscall.HKEY_CURRENT_USER, syscall.HKEY_LOCAL_MACHINE} {
		for _, view := range []uint32{wow64_64, wow64_32} {
			if p := regDefault(key, appPath, view); p != "" && isFile(p) {
				return p
			}
		}
	}
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		if dir := os.Getenv(env); dir != "" {
			if p := filepath.Join(dir, `Microsoft\Edge\Application\msedge.exe`); isFile(p) {
				return p
			}
		}
	}
	return ""
}

// regDefault reads the default value (REG_SZ / REG_EXPAND_SZ) of a registry key, "" when absent.
func regDefault(root syscall.Handle, path string, view uint32) string {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	var k syscall.Handle
	if syscall.RegOpenKeyEx(root, p, 0, syscall.KEY_QUERY_VALUE|view, &k) != nil {
		return ""
	}
	defer syscall.RegCloseKey(k)
	var typ, size uint32
	if syscall.RegQueryValueEx(k, nil, nil, &typ, nil, &size) != nil || size < 2 || size > 64<<10 {
		return ""
	}
	if typ != syscall.REG_SZ && typ != syscall.REG_EXPAND_SZ {
		return ""
	}
	buf := make([]uint16, size/2+1)
	if syscall.RegQueryValueEx(k, nil, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size) != nil {
		return ""
	}
	s := strings.Trim(strings.TrimSpace(syscall.UTF16ToString(buf)), `"`)
	if typ == syscall.REG_EXPAND_SZ {
		s = expandEnv(s)
	}
	return s
}

// regValue reads a named REG_SZ / REG_EXPAND_SZ value from a registry key.
func regValue(root syscall.Handle, path, name string, view uint32) string {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	value, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return ""
	}
	var k syscall.Handle
	if syscall.RegOpenKeyEx(root, p, 0, syscall.KEY_QUERY_VALUE|view, &k) != nil {
		return ""
	}
	defer syscall.RegCloseKey(k)
	var typ, size uint32
	if syscall.RegQueryValueEx(k, value, nil, &typ, nil, &size) != nil || size < 2 || size > 64<<10 {
		return ""
	}
	if typ != syscall.REG_SZ && typ != syscall.REG_EXPAND_SZ {
		return ""
	}
	buf := make([]uint16, size/2+1)
	if syscall.RegQueryValueEx(k, value, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size) != nil {
		return ""
	}
	s := strings.Trim(strings.TrimSpace(syscall.UTF16ToString(buf)), `"`)
	if typ == syscall.REG_EXPAND_SZ {
		s = expandEnv(s)
	}
	return s
}

// expandEnv expands %NAME% like ExpandEnvironmentStrings.
func expandEnv(s string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '%')
		if i < 0 {
			break
		}
		j := strings.IndexByte(s[i+1:], '%')
		if j < 0 {
			break
		}
		name := s[i+1 : i+1+j]
		b.WriteString(s[:i])
		if v, ok := os.LookupEnv(name); ok && name != "" {
			b.WriteString(v)
		} else {
			b.WriteString(s[i : i+2+j])
		}
		s = s[i+2+j:]
	}
	b.WriteString(s)
	return b.String()
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

var (
	modshell32          = syscall.NewLazyDLL("shell32.dll")
	modole32            = syscall.NewLazyDLL("ole32.dll") // a KnownDLL: always mapped from System32
	procShellExecuteW   = modshell32.NewProc("ShellExecuteW")
	procCoInitializeEx  = modole32.NewProc("CoInitializeEx")
	procCoUninitialize  = modole32.NewProc("CoUninitialize")
	coinitApartmentOle1 = uintptr(0x2 | 0x4) // COINIT_APARTMENTTHREADED | COINIT_DISABLE_OLE1DDE
)

// shellOpen is ShellExecuteW "open": a folder opens in Explorer, a URL in the default browser. It runs on a locked
// thread with COM initialized, since ShellExecute may hand the verb to shell extensions over COM.
func shellOpen(target string) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if procCoInitializeEx.Find() == nil {
			if hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentOle1); int32(hr) >= 0 {
				defer procCoUninitialize.Call()
			}
		}
		done <- shellExecute(target)
	}()
	return <-done
}

func shellExecute(target string) error {
	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if err := procShellExecuteW.Find(); err != nil {
		return err
	}
	const swShowNormal = 1
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, 0,
		swShowNormal)
	if r <= 32 { // ShellExecute's "success" is any value above 32
		return fmt.Errorf("ShellExecute 返回 %d", r)
	}
	return nil
}
