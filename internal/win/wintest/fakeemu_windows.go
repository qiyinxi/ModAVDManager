//go:build windows

// Package wintest is a stand-in for the emulator's windows, for tests of the boot screen (internal/win and internal/emu):
// a child process (the test binary again, started with Env set) that makes a main window and a side toolbar with the
// class names and titles of the emulator's, far off the screen (x = 20000), so nothing shows on the desktop and no
// real window is touched. Not imported by any program.
//
// rsrc_windows_amd64.syso (cmd/modavd-gui/winres) gives the test binaries that import this package the exes' manifest:
// the boot cover is a layered child window, which Windows makes only for a program whose manifest names Windows 8 or later.
package wintest

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// Env marks the child: a test binary that sees it in TestMain runs ChildMain instead of the tests.
const Env = "MODAVD_WINTEST_FAKE_EMULATOR"

// X and Y are where the windows are: far off any screen.
const X, Y = 20000, 20000

var (
	user32                 = syscall.NewLazyDLL("user32.dll")
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procGetModuleHandleW   = kernel32.NewProc("GetModuleHandleW")
	procGetCurrentThreadID = kernel32.NewProc("GetCurrentThreadId")
	procRegisterClassExW   = user32.NewProc("RegisterClassExW")
	procCreateWindowExW    = user32.NewProc("CreateWindowExW")
	procDestroyWindow      = user32.NewProc("DestroyWindow")
	procDefWindowProcW     = user32.NewProc("DefWindowProcW")
	procGetMessageW        = user32.NewProc("GetMessageW")
	procTranslateMessage   = user32.NewProc("TranslateMessage")
	procDispatchMessageW   = user32.NewProc("DispatchMessageW")
	procPostQuitMessage    = user32.NewProc("PostQuitMessage")
	procPostThreadMessageW = user32.NewProc("PostThreadMessageW")
	procShowWindow         = user32.NewProc("ShowWindow")
	procShowWindowAsync    = user32.NewProc("ShowWindowAsync")
	procSetWindowPos       = user32.NewProc("SetWindowPos")
	procGetClientRect      = user32.NewProc("GetClientRect")
)

// IsChild: this process is the stand-in.
func IsChild() bool { return os.Getenv(Env) != "" }

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	X, Y    int32
	Private uint32
}

// wmCommand wakes the stand-in's window thread for the next line read from its stdin (Emulator.Do).
const wmCommand = 0x8000 + 77 // WM_APP + 77

// ChildMain makes the windows, prints "READY <pid> <main> <toolbar> <helper> <sub>" and pumps messages until its stdin
// is closed. Each line read from stdin before that is a command, run on the window thread and answered with one line:
// "destroy" (DestroyWindow on the main window, the process stays; "DESTROYED <ms>"), "hang <ms>" (the window thread
// stops answering for that long; "HANGING" first), "sub" (one more picture child window over the client area, on top of
// the others; "SUB <hwnd>").
func ChildMain() int {
	runtime.LockOSThread()
	inst, _, _ := procGetModuleHandleW.Call(0)
	var mainW uintptr
	destroying := false
	proc := syscall.NewCallback(func(hwnd, m, wparam, lparam uintptr) uintptr {
		if uint32(m) == 0x0002 && hwnd == mainW && !destroying { // WM_DESTROY
			procPostQuitMessage.Call(0)
		}
		r, _, _ := procDefWindowProcW.Call(hwnd, m, wparam, lparam)
		return r
	})
	for _, name := range []string{"Qt653QWindowIcon", "Qt653QWindowToolSaveBits", "Qt653ScreenChangeObserverWindow", "subWin"} {
		cls, _ := syscall.UTF16PtrFromString(name)
		wc := wndClassEx{WndProc: proc, Instance: inst, ClassName: cls}
		wc.Size = uint32(unsafe.Sizeof(wc))
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	}
	mk := func(class, title string, exStyle, style uintptr, x, y, w, h int, parent uintptr) uintptr {
		cls, _ := syscall.UTF16PtrFromString(class)
		ttl, _ := syscall.UTF16PtrFromString(title)
		hwnd, _, _ := procCreateWindowExW.Call(exStyle, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(ttl)), style,
			uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, 0, inst, 0)
		return hwnd
	}
	const (
		overlapped     = 0x00CF0000 // WS_OVERLAPPEDWINDOW
		clipChildren   = 0x02000000
		popup          = 0x80000000
		child          = 0x40000000
		visible        = 0x10000000
		disabled       = 0x08000000
		toolWindow     = 0x00000080
		noActivate     = 0x08000000
		noParentNotify = 0x00000004
		showNoAct      = 4
	)
	mainW = mk("Qt653QWindowIcon", "cover-test", 0, overlapped|clipChildren, X, Y, 640, 400, 0)
	tool := mk("Qt653QWindowToolSaveBits", "Emulator", toolWindow|noActivate, popup, X+660, Y, 60, 400, 0)
	// Qt's hidden helper window (no title, never shown, big): nothing may show, move or enable it
	helper := mk("Qt653ScreenChangeObserverWindow", "", 0, overlapped, X-3000, Y, 1920, 1023, 0)
	// the picture: gfxstream's child window over the client area (disabled: the mouse goes to the Qt window)
	sub := func() uintptr {
		var cr [4]int32
		procGetClientRect.Call(mainW, uintptr(unsafe.Pointer(&cr[0])))
		return mk("subWin", "sub", noParentNotify, child|visible|disabled, 0, 0, int(cr[2]), int(cr[3]), mainW)
	}
	firstSub := sub()
	procShowWindow.Call(mainW, showNoAct)
	procShowWindow.Call(tool, showNoAct)
	fmt.Printf("READY %d %d %d %d %d\n", os.Getpid(), mainW, tool, helper, firstSub)
	commands := make(chan string, 8)
	tid, _, _ := procGetCurrentThreadID.Call()
	go func() {
		in := bufio.NewScanner(os.Stdin)
		for in.Scan() {
			commands <- in.Text()
			procPostThreadMessageW.Call(tid, wmCommand, 0, 0)
		}
		procPostThreadMessageW.Call(tid, 0x0012, 0, 0) // the parent closing our stdin (or exiting) ends us: WM_QUIT
	}()
	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return 0
		}
		if m.Hwnd == 0 && m.Message == wmCommand {
			switch cmd := strings.Fields(<-commands); {
			case len(cmd) == 1 && cmd[0] == "destroy":
				destroying = true
				start := time.Now()
				procDestroyWindow.Call(mainW)
				fmt.Printf("DESTROYED %d\n", time.Since(start).Milliseconds())
			case len(cmd) == 2 && cmd[0] == "hang":
				ms, _ := strconv.Atoi(cmd[1])
				fmt.Println("HANGING")
				time.Sleep(time.Duration(ms) * time.Millisecond)
			case len(cmd) == 1 && cmd[0] == "sub":
				fmt.Printf("SUB %d\n", sub())
			default:
				fmt.Printf("UNKNOWN %q\n", cmd)
			}
			continue
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// Emulator is a started stand-in.
type Emulator struct {
	PID                uint32
	Main, Tool, Helper uintptr
	Sub                uintptr // the picture's child window of Main (gfxstream's), made with Main
	in                 io.Writer
	out                *bufio.Reader
}

// Start runs the stand-in (this test binary again) and waits for its windows; it ends with the test.
func Start(t testing.TB) *Emulator {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), Env+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
		}
	})
	r := bufio.NewReader(out)
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("fake emulator: %v", err)
	}
	e := &Emulator{in: in, out: r}
	if _, err := fmt.Sscanf(strings.TrimSpace(line), "READY %d %d %d %d %d", &e.PID, &e.Main, &e.Tool, &e.Helper, &e.Sub); err != nil {
		t.Fatalf("fake emulator said %q", line)
	}
	return e
}

// Do sends one command to the stand-in (see ChildMain) and returns its answer without the line end.
func (e *Emulator) Do(t testing.TB, cmd string) string {
	t.Helper()
	if _, err := fmt.Fprintln(e.in, cmd); err != nil {
		t.Fatalf("fake emulator %q: %v", cmd, err)
	}
	line, err := e.out.ReadString('\n')
	if err != nil {
		t.Fatalf("fake emulator %q: %v", cmd, err)
	}
	return strings.TrimSpace(line)
}

// Move puts the main window at (x, y) with size w x h.
func (e *Emulator) Move(x, y, w, h int) {
	procSetWindowPos.Call(e.Main, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0x0010|0x0004) // NOACTIVATE | NOZORDER
}

// Minimize and Restore the main window.
func (e *Emulator) Minimize() { procShowWindow.Call(e.Main, 6) }
func (e *Emulator) Restore()  { procShowWindow.Call(e.Main, 9) }

// Hide and Show the main window the way the boss key does (ShowWindowAsync).
func (e *Emulator) Hide() { procShowWindowAsync.Call(e.Main, 0) }
func (e *Emulator) Show() { procShowWindowAsync.Call(e.Main, 5) }
