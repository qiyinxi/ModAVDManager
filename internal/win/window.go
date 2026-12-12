//go:build windows

package win

import (
	"fmt"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"modavd/internal/errs"
)

const (
	emulatorToolbarTitle = "Emulator"
	swHide               = 0
	swShow               = 5
	gwOwner              = 4
)

// windowSearch is the state of one EnumWindows pass. The callback is created once (syscall.NewCallback slots are
// never freed and limited in number), so the state is a package variable serialized by windowMu.
type windowSearch struct {
	pid   uint32
	found []uintptr
}

var (
	windowMu     sync.Mutex
	windowTarget windowSearch
	windowEnumCb = sync.OnceValue(func() uintptr { return syscall.NewCallback(enumWindowsProc) })
)

// windowText reads a class name or title (GetClassNameW / GetWindowTextW share the signature).
func windowText(p *syscall.LazyProc, hwnd uintptr) string {
	var buf [512]uint16
	n, _, _ := p.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 || n > uintptr(len(buf)) {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// enumWindowsProc collects the target's emulator windows (emulatorWindow). The process has many other hidden windows
// (OpenGL, IME, Qt's own) that must not be touched. Windows destroyed meanwhile just read as empty.
func enumWindowsProc(hwnd, _ uintptr) uintptr {
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid != windowTarget.pid {
		return 1
	}
	owner, _, _ := procGetWindow.Call(hwnd, gwOwner)
	if emulatorWindow(windowText(procGetClassNameW, hwnd), windowText(procGetWindowTextW, hwnd), owner != 0) {
		windowTarget.found = append(windowTarget.found, hwnd)
	}
	return 1
}

// emulatorWindow: a top-level window of the emulator process with this class, title and owner is its main window or
// its side toolbar.
//
// Qt names the window class of a QWindow "Qt<version>QWindow<kind>" (the emulator's main window is "Qt653QWindowIcon"),
// where the kind starts with Tool or Popup for those types; Qt's helper windows (the screen change observer) are named
// otherwise. The main window is the QWindow that is neither a tool nor a popup, has no owner and has a title, whatever
// the title says: the upstream "Android Emulator - <avd>:<console port>" may carry a mouse-capture prefix or the
// safe-shutdown suffix, and ModAVD/ModAVD#58 replaces it with the instance name. The caller already picked the qemu
// process, which has one main window. Two upstream windows look the same and are told apart by their fixed titles:
// Extended Controls and the "Display <n>" windows of extra displays. The side toolbar (full toolbar mode) is the tool
// window titled "Emulator".
func emulatorWindow(class, title string, owned bool) bool {
	_, kind, ok := strings.Cut(class, "QWindow")
	switch {
	case !ok || !strings.HasPrefix(class, "Qt") || title == "":
		return false
	case emulatorToolbar(class, title):
		return true
	case owned || strings.HasPrefix(kind, "Tool") || strings.HasPrefix(kind, "Popup"):
		return false
	}
	return !strings.Contains(title, "Extended Controls") && !displayTitle(title)
}

func emulatorToolbar(class, title string) bool {
	return title == emulatorToolbarTitle && strings.Contains(class, "QWindowTool")
}

// displayTitle: "Display <n>", the title of an extra display's window (emulator-qt-window.cpp).
func displayTitle(t string) bool {
	n, ok := strings.CutPrefix(t, "Display ")
	return ok && n != "" && strings.Trim(n, "0123456789") == ""
}

// emulatorWindows are the main window and the side toolbar of emulator process pid (emulatorWindow).
func emulatorWindows(pid uint32) ([]uintptr, error) {
	for _, p := range []*syscall.LazyProc{procEnumWindows, procGetWindowThreadProcessId, procGetClassNameW,
		procGetWindowTextW, procGetWindow, procShowWindowAsync, procIsWindowVisible} {
		if err := p.Find(); err != nil {
			return nil, errs.Wrap(errs.Unsupported, err, fmt.Sprintf("这台电脑上用不了窗口操作: %v", err))
		}
	}
	cb := windowEnumCb()
	windowMu.Lock()
	windowTarget = windowSearch{pid: pid}
	r, _, e := procEnumWindows.Call(cb, 0)
	found := windowTarget.found
	windowTarget = windowSearch{}
	windowMu.Unlock()
	if r == 0 {
		if en, ok := e.(syscall.Errno); ok && en != 0 {
			return nil, errs.Wrap(errs.Internal, e, fmt.Sprintf("枚举窗口失败: %v", e))
		}
	}
	return found, nil
}

// EmulatorWindowsShown: some window of emulator process pid (main window or side toolbar, emulatorWindow) is shown
// right now (IsWindowVisible), whoever showed or hid it. n is how many such windows it has; 0 for a headless
// instance.
func EmulatorWindowsShown(pid uint32) (shown bool, n int, err error) {
	if pid == 0 {
		return false, 0, nil
	}
	found, err := emulatorWindows(pid)
	if err != nil {
		return false, 0, err
	}
	for _, hwnd := range found {
		if r, _, _ := procIsWindowVisible.Call(hwnd); r != 0 {
			shown = true
		}
	}
	return shown, len(found), nil
}

var procGetForegroundWindow = moduser32.NewProc("GetForegroundWindow")

// WindowState is EmulatorWindowState's answer (host.WindowState has the same fields).
type WindowState struct {
	Windows    int
	Visible    bool
	Minimized  bool
	Foreground bool
}

// EmulatorWindowState reads emulator process pid's main window (the emulator window that is not the side toolbar):
// shown (IsWindowVisible), minimized (IsIconic), and whether some window of pid is the foreground window. Windows 0
// for a headless instance. Nothing is sent to the windows, so a busy emulator cannot hold this up.
func EmulatorWindowState(pid uint32) (WindowState, error) {
	if pid == 0 {
		return WindowState{}, nil
	}
	for _, p := range []*syscall.LazyProc{procIsIconic, procGetForegroundWindow} {
		if err := p.Find(); err != nil {
			return WindowState{}, errs.Wrap(errs.Unsupported, err, fmt.Sprintf("这台电脑上用不了窗口操作: %v", err))
		}
	}
	found, err := emulatorWindows(pid)
	if err != nil {
		return WindowState{}, err
	}
	s := WindowState{Windows: len(found)}
	main := uintptr(0)
	for _, hwnd := range found {
		if !IsEmulatorToolbar(hwnd) {
			main = hwnd
			break
		}
	}
	if main == 0 && len(found) > 0 {
		main = found[0]
	}
	if main != 0 {
		v, _, _ := procIsWindowVisible.Call(main)
		ic, _, _ := procIsIconic.Call(main)
		s.Visible, s.Minimized = v != 0, ic != 0
	}
	if fg, _, _ := procGetForegroundWindow.Call(); fg != 0 && len(found) > 0 {
		var fgPID uint32
		procGetWindowThreadProcessId.Call(fg, uintptr(unsafe.Pointer(&fgPID)))
		s.Foreground = fgPID == pid
	}
	return s, nil
}

// SetEmulatorWindowsVisible shows or hides (ShowWindowAsync SW_SHOW / SW_HIDE) the main window and the side toolbar of
// emulator process pid (emulatorWindow). Returns how many windows it touched; 0 for a headless instance.
//
// ShowWindowAsync only posts the change, so a busy emulator UI thread cannot block us (AUTO-MAS emulator_native).
// SW_HIDE leaves the window's position and size alone, and a hidden window has no taskbar button.
func SetEmulatorWindowsVisible(pid uint32, visible bool) (int, error) {
	if pid == 0 {
		return 0, nil
	}
	found, err := emulatorWindows(pid)
	if err != nil {
		return 0, err
	}
	cmd := uintptr(swHide)
	if visible {
		cmd = swShow
	}
	for _, hwnd := range found {
		procShowWindowAsync.Call(hwnd, cmd)
	}
	return len(found), nil
}
