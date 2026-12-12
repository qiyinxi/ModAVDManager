//go:build windows

package win

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"modavd/internal/theme"
)

// Cover windows: the boot screen laid over the emulator's windows (ModAVD/ModAVD#259, emu overlay.go).
//
// The cover of an emulator window is a child window of it (WS_CHILD, made with the emulator window as its parent, across
// the two processes), over its client area and on top of its other child windows. The desktop composes a child with its
// parent, so a moved window takes its cover along in the same frame: a cover that was a window of its own lagged a fast
// drag by up to about 210 pixels whatever it did, because the two windows of two processes were moved in different frames
// (ModAVD/ModAVD#452). Sync, called at every window event of the emulator's process and every 100 ms, only sizes the
// cover to the client area (and the title strip it leaves open, BootContentTop), keeps it above the emulator's own child
// windows and shows or hides it as the window is shown or minimized.
//
// The cover is layered (WS_EX_LAYERED, opaque until SetAlpha): gfxstream presents the picture in a child window of its
// own, and a plain child window over it is drawn under that picture; a layered one is composed above it. Windows makes
// layered child windows only for a program whose manifest names Windows 8 or later (both exes' does, winres).
//
// What a child across two processes costs: Windows joins the input queues of the two window threads, and destroying the
// emulator window destroys the cover with it, which waits for the overlay's thread to answer (measured: DestroyWindow of
// the parent waits as long as the cover's thread does not pump). So nothing on this thread may block for long: it never
// sends to the emulator's windows or waits on them (EnableWindow and PrintWindow run on goroutines of their own, emu
// overlay.go and boot_header_windows.go), and the emulator's windows are only read here (GetWindowRect, GetProp). When
// the overlay's process ends, its windows go with it and the emulator window is untouched.
//
// The stand-alone cover of a restart (no emulator window, Owner 0) is a pop-up window of its own as before.
//
// A cover never takes the focus (MA_NOACTIVATE) and swallows the mouse until SetPassThrough turns it into a layer that
// only shows (WS_EX_TRANSPARENT | WS_EX_LAYERED, which hit-testing skips). All of it, the timer, the window-event hooks
// and the painting, runs on the one OS thread of RunOverlay; other goroutines reach it through Post and Quit. A request to
// end (Quit, WM_CLOSE, the end of the session) is a flag that the loop looks at on every turn, not only a posted message.
// The session's end reaches the overlay through its control window, a hidden top-level window (child windows do not get
// WM_QUERYENDSESSION).

// Rect is a rectangle in screen pixels (right and bottom are not part of it, as RECT).
type Rect struct{ Left, Top, Right, Bottom int32 }

// Width and Height of the rectangle.
func (r Rect) Width() int  { return int(r.Right - r.Left) }
func (r Rect) Height() int { return int(r.Bottom - r.Top) }

// Geometry of a window as the cover needs it, in physical pixels (the process is per-monitor DPI aware).
type Geometry struct {
	Exists    bool
	Visible   bool // IsWindowVisible
	Minimized bool // IsIconic
	Maximized bool // IsZoomed
	Frame     Rect // GetWindowRect
	Client    Rect // the client area on the screen
}

var (
	modgdi32 = syscall.NewLazyDLL("gdi32.dll")

	procEnableWindow        = moduser32.NewProc("EnableWindow")
	procGetWindowLongPtrW   = moduser32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW   = moduser32.NewProc("SetWindowLongPtrW")
	procSetLayeredAttrs     = moduser32.NewProc("SetLayeredWindowAttributes")
	procIsWindowEnabled     = moduser32.NewProc("IsWindowEnabled")
	procIsWindow            = moduser32.NewProc("IsWindow")
	procWindowFromPoint     = moduser32.NewProc("WindowFromPoint")
	procGetWindowRect       = moduser32.NewProc("GetWindowRect")
	procIsZoomed            = moduser32.NewProc("IsZoomed")
	procEnumDisplayMonitors = moduser32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = moduser32.NewProc("GetMonitorInfoW")
	procGetClientRect       = moduser32.NewProc("GetClientRect")
	procClientToScreen      = moduser32.NewProc("ClientToScreen")
	procSetWindowPos        = moduser32.NewProc("SetWindowPos")
	procShowWindow          = moduser32.NewProc("ShowWindow")
	procInvalidateRect      = moduser32.NewProc("InvalidateRect")
	procBeginPaint          = moduser32.NewProc("BeginPaint")
	procEndPaint            = moduser32.NewProc("EndPaint")
	procDrawTextW           = moduser32.NewProc("DrawTextW")
	procLoadCursorW         = moduser32.NewProc("LoadCursorW")
	procSetCursor           = moduser32.NewProc("SetCursor")
	procSetWinEventHook     = moduser32.NewProc("SetWinEventHook")
	procUnhookWinEvent      = moduser32.NewProc("UnhookWinEvent")
	procSetProcessDPICtx    = moduser32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware  = moduser32.NewProc("SetProcessDPIAware")
	procPrintWindow         = moduser32.NewProc("PrintWindow")
	procSetLastError        = modkernel32.NewProc("SetLastError")
	procGetGuiResources     = moduser32.NewProc("GetGuiResources")
	procCreateCompatibleDC  = modgdi32.NewProc("CreateCompatibleDC")
	procSelectObject        = modgdi32.NewProc("SelectObject")
	procDeleteObject        = modgdi32.NewProc("DeleteObject")
	procDeleteDC            = modgdi32.NewProc("DeleteDC")
	procBitBlt              = modgdi32.NewProc("BitBlt")
	procStretchDIBits       = modgdi32.NewProc("StretchDIBits")
	procCreateFontW         = modgdi32.NewProc("CreateFontW")
	procSetBkMode           = modgdi32.NewProc("SetBkMode")
	procSetTextColor        = modgdi32.NewProc("SetTextColor")
	procCreateDIBSection    = modgdi32.NewProc("CreateDIBSection")
	procGdiFlush            = modgdi32.NewProc("GdiFlush")
)

const (
	wsPopup            = 0x80000000
	wsChild            = 0x40000000
	wsClipSiblings     = 0x04000000
	wsExToolWindow     = 0x00000080
	wsExNoActivate     = 0x08000000
	wsExNoParentNotify = 0x00000004
	wsExTopmost        = 0x00000008
	swShowNoActivate   = 4
	gwlExStyle         = ^uintptr(19) // GWL_EXSTYLE (-20)
	wsExLayered        = 0x00080000
	wsExTransparent    = 0x00000020
	lwaAlpha           = 0x2
	htTransparent      = ^uintptr(0) // HTTRANSPARENT (-1)
	hwndTop            = 0
	hwndNoTopmost      = ^uintptr(1) // HWND_NOTOPMOST (-2)
	swpHideWindow      = 0x0080
	gwHwndNext         = 2
	gwHwndPrev         = 3
	swpNoSize          = 0x0001
	swpNoMove          = 0x0002
	swpNoZOrder        = 0x0004
	swpNoActivate      = 0x0010
	swpShowWindow      = 0x0040
	swpNoOwnerZOrder   = 0x0200
	swpAsyncWindowPos  = 0x4000
	wmPaint            = 0x000F
	wmEraseBkgnd       = 0x0014
	wmSetCursor        = 0x0020
	wmMouseActivate    = 0x0021
	wmNcHitTest        = 0x0084
	wmClose            = 0x0010
	wmNcDestroy        = 0x0082
	wmQueryEndSession  = 0x0011
	wmPrint            = 0x0317
	wmPrintClient      = 0x0318
	wmEndSession       = 0x0016
	htClient           = 1
	maNoActivate       = 3
	idcArrow           = 32512
	srcCopy            = 0x00CC0020
	biRGB              = 0
	dibRGBColors       = 0
	transparentBk      = 1
	dtCenter           = 0x1
	dtVCenter          = 0x4
	dtSingleLine       = 0x20
	dtNoPrefix         = 0x800
	dtEndEllipsis      = 0x8000
	dtWordBreak        = 0x10
	fwBold             = 700
	fwNormal           = 400
	antialiasedQual    = 4
	defaultCharset     = 1
	pwRenderFull       = 2

	// WinEvents: object show / hide / destroy / location change, and system minimize start / end
	eventObjectDestroy     = 0x8001
	eventObjectShow        = 0x8002
	eventObjectHide        = 0x8003
	eventObjectLocation    = 0x800B
	eventSystemForeground  = 0x0003
	eventSystemMinStart    = 0x0016
	eventSystemMinEnd      = 0x0017
	eventSystemMoveSizeEnd = 0x000B
	winEventOutOfContext   = 0x0000
	objidWindow            = 0

	coverClassName = "ModAVDBootCover"
	ctlClassName   = "ModAVDBootCoverCtl"
	timerID        = 1
	wmCoverWake    = wmApp + 10
	wmCoverCall    = wmApp + 11
)

type paintStruct struct {
	HDC      uintptr
	FErase   int32
	RcPaint  Rect
	FRestore int32
	FIncUpd  int32
	Reserved [32]byte
}

type bitmapInfoHeader struct {
	Size          uint32
	Width, Height int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPels, YPels  int32
	ClrUsed       uint32
	ClrImportant  uint32
}

// SetDPIAware makes this process per-monitor DPI aware (v2), so window rectangles and our own windows are in
// physical pixels on every monitor and scale setting. Call it before the first window is made.
func SetDPIAware() {
	if procSetProcessDPICtx.Find() == nil {
		neg4 := ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
		if r, _, _ := procSetProcessDPICtx.Call(neg4); r != 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		procSetProcessDPIAware.Call()
	}
}

// EmulatorWindows are the main window and the side toolbar of emulator process pid (the windows a cover goes over).
func EmulatorWindows(pid uint32) ([]uintptr, error) { return emulatorWindows(pid) }

func rectOf(p *syscall.LazyProc, hwnd uintptr) (Rect, bool) {
	var r Rect
	ok, _, _ := p.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return r, ok != 0
}

// GeometryOf reads hwnd's place and state.
func GeometryOf(hwnd uintptr) Geometry {
	if hwnd == 0 {
		return Geometry{}
	}
	if ok, _, _ := procIsWindow.Call(hwnd); ok == 0 {
		return Geometry{}
	}
	g := Geometry{Exists: true}
	if v, _, _ := procIsWindowVisible.Call(hwnd); v != 0 {
		g.Visible = true
	}
	if v, _, _ := procIsIconic.Call(hwnd); v != 0 {
		g.Minimized = true
	}
	if v, _, _ := procIsZoomed.Call(hwnd); v != 0 {
		g.Maximized = true
	}
	g.Frame, _ = rectOf(procGetWindowRect, hwnd)
	if cr, ok := rectOf(procGetClientRect, hwnd); ok {
		pt := [2]int32{cr.Left, cr.Top}
		procClientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&pt[0])))
		g.Client = Rect{pt[0], pt[1], pt[0] + cr.Right - cr.Left, pt[1] + cr.Bottom - cr.Top}
	}
	return g
}

// WindowProcessID is the process that owns hwnd; 0 when the window is gone.
func WindowProcessID(hwnd uintptr) uint32 {
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

// WindowIdentity is who hwnd is now: the process that owns it and its class name. pid 0: the window is gone. Nothing is
// sent to the window (a hung window cannot hold this up). A window handle can be reused by another window once the
// first is destroyed; whoever keeps a handle for later compares this with what it recorded.
func WindowIdentity(hwnd uintptr) (pid uint32, class string) {
	if hwnd == 0 {
		return 0, ""
	}
	if ok, _, _ := procIsWindow.Call(hwnd); ok == 0 {
		return 0, ""
	}
	return WindowProcessID(hwnd), windowText(procGetClassNameW, hwnd)
}

// SetWindowEnabled is EnableWindow: a disabled window takes no mouse or keyboard input. It reports whether the window
// is in the state asked for afterwards. EnableWindow sends WM_ENABLE to the window and waits for the answer, so on a
// window of another process that does not answer this does not return: callers that must not wait run it on a thread of
// their own with a deadline (emu overlay.go).
func SetWindowEnabled(hwnd uintptr, enabled bool) bool {
	v := uintptr(0)
	if enabled {
		v = 1
	}
	procEnableWindow.Call(hwnd, v)
	return IsWindowEnabled(hwnd) == enabled
}

// IsWindowEnabled: the window takes input right now. A window that is gone reads as not enabled.
func IsWindowEnabled(hwnd uintptr) bool {
	r, _, _ := procIsWindowEnabled.Call(hwnd)
	return r != 0
}

// WindowFromPoint is the top-most window at screen point (x, y), 0 when there is none.
func WindowFromPoint(x, y int32) uintptr {
	// POINT is passed by value as one 64-bit argument
	r, _, _ := procWindowFromPoint.Call(uintptr(uint64(uint32(x)) | uint64(uint32(y))<<32))
	return r
}

// CapturePixels asks hwnd to paint itself (PrintWindow) and returns the pixels, top-down RGBA; for evidence
// pictures of one window, not of the desktop. ok=false when the window cannot be captured.
func CapturePixels(hwnd uintptr, full bool) (*image.RGBA, bool) {
	g := GeometryOf(hwnd)
	w, h := g.Frame.Width(), g.Frame.Height()
	if !g.Exists || w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, false
	}
	src, ok := captureWindowBGRA(hwnd, full, w, h)
	if !ok {
		return nil, false
	}
	for k := 0; k < len(src); k += 4 {
		src[k], src[k+2], src[k+3] = src[k+2], src[k], 255
	}
	return &image.RGBA{Pix: src, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}, true
}

func captureWindowBGRA(hwnd uintptr, full bool, w, h int) ([]byte, bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dc, _, _ := procCreateCompatibleDC.Call(0)
	if dc == 0 {
		return nil, false
	}
	defer procDeleteDC.Call(dc)
	bmi := bitmapInfoHeader{Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32, Compression: biRGB}
	bmi.Size = uint32(unsafe.Sizeof(bmi))
	var bits unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		return nil, false
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(dc, bmp)
	defer procSelectObject.Call(dc, old)
	flags := uintptr(0)
	if full {
		flags = pwRenderFull // what a GPU-drawn window needs; also draws what a window of ours did not ask for
	}
	if r, _, _ := procPrintWindow.Call(hwnd, dc, flags); r == 0 {
		return nil, false
	}
	procGdiFlush.Call()
	return append([]byte(nil), unsafe.Slice((*byte)(bits), w*h*4)...), true
}

// ---- the overlay ----------------------------------------------------------------------------------------------

// CoverSpec says where the cover of one emulator window goes.
type CoverSpec struct {
	Owner uintptr // the emulator window; zero is the stand-alone cover during a restart
	// Rect is where the stand-alone cover goes, in screen pixels. The cover of an owner is a child window of it over its
	// client area as Sync finds it, so Rect does not place it.
	Rect Rect
	Show bool // visible now (the owner is shown and not minimized)
	Main bool // the main window's cover (gets the boot screen), else a plain one
}

// OverlayOptions of RunOverlay. Every function runs on the overlay's thread.
type OverlayOptions struct {
	// Tick is called about every TickEvery (default 33 ms): look at what changed, Sync, Invalidate.
	Tick      func(o *Overlay)
	TickEvery time.Duration
	// Wake is called right after a window event of WatchPID (a window shown, hidden, moved, minimized), and once at the
	// start; nil: Tick does it all.
	Wake func(o *Overlay)
	// Paint draws one frame of a cover into c.
	Paint func(c *Canvas, main bool)
	// PaintDetached draws the stand-alone cover when the emulator has no window.
	PaintDetached func(c *Canvas)
	// Palette is the emulator title bar's colours now (theme.Follow), for the bar the cover draws itself where it has no
	// capture of the real one to show; nil: no bar is drawn, the boot picture covers the whole window then.
	Palette func() theme.Palette
	// Ended is called once when the loop ends, before the covers are destroyed (the session or the machine ends, Quit).
	Ended func()
	// OnClose is called on the overlay's thread, at once and before the answer, when something asks the overlay to end
	// the hard way: a close of one of its windows ("close"), the end of the session ("endsession"). The process may be
	// ended right after the answer to the end of the session, so whatever has to be put back is put back in here.
	OnClose func(why string)
	// OnGDIFailure is told of a drawing call that failed (the canvas could not be made, text could not be drawn, the frame
	// could not be put on the window); nil: they go unreported. Of each call the first failure is reported, then at most
	// one a minute, each with the count so far. The canvas that failed is made anew for the next frame.
	OnGDIFailure func(f GDIFailure)
}

// GDIFailure is one drawing call of the overlay that failed.
type GDIFailure struct {
	Op     string        // the call: "CreateDIBSection", "DrawTextW", "BitBlt", ...
	Err    syscall.Errno // the thread's last error right after it; 0: the call set none (most GDI calls do not)
	Count  int           // failures of this call so far, this one included
	Detail string        // what it was drawing: the size of the canvas
}

// gdiReporter passes the overlay's failed drawing calls on to OnGDIFailure, at most one of a kind a minute.
type gdiReporter struct {
	limit  failureLimiter
	report func(GDIFailure)
}

func (g *gdiReporter) fail(op string, errno syscall.Errno, detail string) {
	if g == nil || g.report == nil {
		return
	}
	if total, ok := g.limit.note(op, time.Now()); ok {
		g.report(GDIFailure{Op: op, Err: errno, Count: total, Detail: detail})
	}
}

// clearLastError clears the thread's last error before a drawing call, so the error read after it (errnoOf) is its own and
// not one left by an earlier call (most GDI calls set none when they fail). The callers run on a thread locked to the
// goroutine. The call itself stays at the caller, a LazyProc.Call with any pointer converted in its argument list: only
// there does Go keep what the pointer points to alive and in place for the call (a ...uintptr helper would not).
func clearLastError() { procSetLastError.Call(0) }

// errnoOf is the Errno of a LazyProc.Call's error (0 when there is none).
func errnoOf(err error) syscall.Errno {
	en, _ := err.(syscall.Errno)
	return en
}

// Overlay is the running set of covers. Methods marked "any goroutine" may be called from anywhere, the others only
// from the overlay's own functions.
type Overlay struct {
	header      bootHeader
	opt         OverlayOptions
	gdi         gdiReporter
	ctl         uintptr
	covers      map[uintptr]*cover
	calls       chan func()
	done        chan struct{}
	hooks       []uintptr
	wakePending bool // a Wake is already posted: the window events of a drag come by the hundred, one look is enough
	quit        atomic.Bool
	pass        bool  // the covers only show (SetPassThrough)
	alpha       uint8 // how opaque they are while they only show (SetAlpha)
	alphaSet    bool
}

type cover struct {
	input bootInput
	hwnd  uintptr // 0 once the window is gone (its parent, the emulator window, took it along)
	owner uintptr
	// rect is where the cover is: in the owner's client coordinates for a child cover, on the screen for the stand-alone one
	rect   Rect
	shown  bool
	main   bool
	canvas Canvas
	dead   bool // it could not be made a layer that only shows: it stays hidden (a cover that cannot let the mouse through must not stay up)
}

var (
	overlayCur     atomic.Pointer[Overlay]
	overlayStartMu sync.Mutex
	coverProcCb    = sync.OnceValue(func() uintptr { return syscall.NewCallback(coverProc) })
	ctlProcCb      = sync.OnceValue(func() uintptr { return syscall.NewCallback(ctlProc) })
	winEventCb     = sync.OnceValue(func() uintptr { return syscall.NewCallback(winEventProc) })
	errOverlayRun  = errors.New("遮罩已经在这个进程里开着")
)

// RunOverlay runs the overlay on the calling goroutine's thread (locked to it) until Quit; one per process.
func RunOverlay(opt OverlayOptions) error {
	overlayStartMu.Lock()
	if overlayCur.Load() != nil {
		overlayStartMu.Unlock()
		return errOverlayRun
	}
	o := &Overlay{opt: opt, covers: map[uintptr]*cover{}, calls: make(chan func(), 64), done: make(chan struct{})}
	o.gdi = gdiReporter{limit: failureLimiter{every: time.Minute}, report: opt.OnGDIFailure}
	o.header.bar.gdi = &o.gdi
	overlayCur.Store(o)
	overlayStartMu.Unlock()
	defer overlayCur.Store(nil)
	defer close(o.done)

	runtime.LockOSThread()
	inst, _, _ := procGetModuleHandleW.Call(0)
	for _, c := range []struct {
		name string
		proc uintptr
	}{{coverClassName, coverProcCb()}, {ctlClassName, ctlProcCb()}} {
		cls, _ := syscall.UTF16PtrFromString(c.name)
		wc := wndClassEx{WndProc: c.proc, Instance: inst, ClassName: cls}
		wc.Size = uint32(unsafe.Sizeof(wc))
		if r, err := call(procRegisterClassExW, uintptr(unsafe.Pointer(&wc))); r == 0 && !errors.Is(err, errorClassAlreadyExists) {
			return errors.New("注册遮罩窗口类失败: " + err.Error())
		}
	}
	name, _ := syscall.UTF16PtrFromString(ctlClassName)
	// a hidden top-level window, not a message-only one: it gets the end of the session when every cover is a child window
	ctl, err := call(procCreateWindowExW, wsExToolWindow|wsExNoActivate, uintptr(unsafe.Pointer(name)), 0, wsPopup, 0, 0, 0, 0, 0, 0, inst, 0)
	if ctl == 0 {
		return errors.New("建遮罩控制窗口失败: " + err.Error())
	}
	o.ctl = ctl
	every := opt.TickEvery
	if every <= 0 {
		every = 33 * time.Millisecond
	}
	procSetTimer.Call(ctl, timerID, uintptr(every/time.Millisecond), 0)
	if opt.Wake != nil {
		opt.Wake(o)
	}

	var m winMsg
	for !o.quit.Load() {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	if opt.Ended != nil {
		opt.Ended()
	}
	o.Watch(0)
	procKillTimer.Call(ctl, timerID)
	for _, c := range o.covers {
		c.destroy()
	}
	o.covers = nil
	o.header.bar.release()
	procDestroyWindow.Call(ctl)
	return nil
}

// Watch makes the window events of process pid (shown, hidden, moved, minimized) wake the overlay at once; 0 stops
// watching. Only from the overlay's own functions.
func (o *Overlay) Watch(pid uint32) {
	for _, h := range o.hooks {
		procUnhookWinEvent.Call(h)
	}
	o.hooks = nil
	if pid == 0 {
		return
	}
	for _, r := range [][2]uintptr{{eventSystemMinStart, eventSystemMinEnd}, {eventObjectDestroy, eventObjectLocation},
		{eventSystemMoveSizeEnd, eventSystemMoveSizeEnd}, {eventSystemForeground, eventSystemForeground}} {
		if h, _, _ := procSetWinEventHook.Call(r[0], r[1], 0, winEventCb(), uintptr(pid), 0, winEventOutOfContext); h != 0 {
			o.hooks = append(o.hooks, h)
		}
	}
}

// Quit ends RunOverlay (any goroutine). The request is the flag first: the loop looks at it on every turn and the timer
// (every TickEvery) makes a turn at least that often, so a posted message that is lost does not lose the request.
func (o *Overlay) Quit() {
	if o.quit.Swap(true) {
		return
	}
	procPostMessageW.Call(o.ctl, wmClose, 0, 0)
}

// Quitting: an end was asked for (any goroutine).
func (o *Overlay) Quitting() bool { return o.quit.Load() }

// SetPassThrough turns every cover (and the covers made later) into a layer that only shows, which the mouse goes
// through to the window below (on) or back into a cover that takes the mouse (off). Only from the overlay's own functions.
// A cover that cannot be made one (the style does not take) is hidden for good: a cover that keeps taking the mouse when it
// was to let it through is worse than none.
func (o *Overlay) SetPassThrough(on bool) {
	o.pass = on
	for _, c := range o.covers {
		if c.hwnd == 0 {
			continue
		}
		if on {
			c.requestBootInput(false)
		}
		if !setPassThrough(c.hwnd, on, c.owner != 0) && on {
			c.dead = true
			procSetWindowPos.Call(c.hwnd, 0, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpHideWindow)
			c.shown = false
		}
	}
}

// SetAlpha makes the covers a, 0 to 255, opaque (the whole picture fades with it). Only once they only show (SetPassThrough(true));
// before that it is remembered for the covers made later and does nothing. Only from the overlay's own functions.
func (o *Overlay) SetAlpha(a uint8) {
	if o.alphaSet && o.alpha == a {
		return
	}
	o.alpha, o.alphaSet = a, true
	if !o.pass {
		return
	}
	for _, c := range o.covers {
		if !c.dead && c.hwnd != 0 {
			setCoverAlpha(c.hwnd, a)
		}
	}
}

func setCoverAlpha(hwnd uintptr, a uint8) {
	procSetLayeredAttrs.Call(hwnd, 0, uintptr(a), lwaAlpha)
}

// setExStyle is SetWindowLongPtr(GWL_EXSTYLE) (a variable: a test makes it fail).
var setExStyle = func(hwnd, style uintptr) { procSetWindowLongPtrW.Call(hwnd, gwlExStyle, style) }

// setPassThrough sets or clears the layer-that-only-shows style and reports whether the window has it (or not) afterwards.
// A child cover is layered all along (it would be drawn under gfxstream's picture otherwise): only WS_EX_TRANSPARENT
// comes and goes, and it is opaque again when it takes the mouse again.
func setPassThrough(hwnd uintptr, on, child bool) bool {
	bits, keep := uintptr(wsExLayered|wsExTransparent), uintptr(0)
	if child {
		bits, keep = wsExTransparent, wsExLayered
	}
	style := exStyleOf(hwnd)
	if on {
		style |= bits
	} else {
		style &^= bits
	}
	setExStyle(hwnd, style)
	got := exStyleOf(hwnd) & (wsExLayered | wsExTransparent)
	if !on && got != keep {
		return false
	}
	if on && got != wsExLayered|wsExTransparent {
		return false
	}
	if !on && !child {
		return true
	}
	r, _, _ := procSetLayeredAttrs.Call(hwnd, 0, 255, lwaAlpha)
	return r != 0
}

func exStyleOf(hwnd uintptr) uintptr {
	style, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle)
	return style
}

// place makes cover c sit at r (in its owner's client coordinates for a child cover, on the screen for the stand-alone
// one) and be shown or not, with one SetWindowPos on the cover (position, size, z-order and visibility together, never
// activating anything): nothing is called when the cover is already as it should be. A child cover is kept above the
// emulator window's own child windows (gfxstream's picture is one, and it can be made again); the stand-alone cover is put
// above the windows that are not topmost when it is shown, and left where focus changes put it after that.
func (o *Overlay) place(c *cover, r Rect, show bool) {
	w, h := r.Width(), r.Height()
	if w <= 0 || h <= 0 || c.dead {
		show = false
	}
	moved := r != c.rect && w > 0 && h > 0
	resized := moved && (w != c.rect.Width() || h != c.rect.Height())
	if !show {
		if c.shown || moved {
			flags := uintptr(swpNoActivate | swpNoZOrder)
			if c.shown {
				flags |= swpHideWindow
			}
			if !moved {
				flags |= swpNoMove | swpNoSize
			}
			procSetWindowPos.Call(c.hwnd, 0, uintptr(int(r.Left)), uintptr(int(r.Top)), uintptr(w), uintptr(h), flags)
			c.shown = false
		}
	} else {
		after, zOK := uintptr(hwndTop), true
		if c.owner != 0 {
			above, _, _ := procGetWindow.Call(c.hwnd, gwHwndPrev)
			zOK = above == 0
		} else if !c.shown {
			after, zOK = hwndNoTopmost, false
		}
		if c.shown && zOK && !moved {
			return
		}
		flags := uintptr(swpNoActivate | swpShowWindow)
		if !moved {
			flags |= swpNoMove | swpNoSize
		}
		if zOK {
			flags |= swpNoZOrder
		}
		procSetWindowPos.Call(c.hwnd, after, uintptr(int(r.Left)), uintptr(int(r.Top)), uintptr(w), uintptr(h), flags)
		c.shown = true
	}
	if moved {
		c.rect = r
		if resized {
			procInvalidateRect.Call(c.hwnd, 0, 0)
		}
	}
}

// requestClose is a close of a cover or the end of the session: the flag, then OnClose (which puts back what has to be
// put back, before the answer is given), then the loop ends.
func (o *Overlay) requestClose(why string) {
	o.quit.Store(true)
	if o.opt.OnClose != nil {
		o.opt.OnClose(why)
	}
	procPostQuitMessage.Call(0)
}

// Post runs f on the overlay's thread (any goroutine); false when the overlay has ended.
func (o *Overlay) Post(f func()) bool {
	select {
	case <-o.done:
		return false
	case o.calls <- f:
	}
	procPostMessageW.Call(o.ctl, wmCoverCall, 0, 0)
	return true
}

// CoverOf is the window of the cover over owner, 0 when there is none.
func (o *Overlay) CoverOf(owner uintptr) uintptr {
	if c := o.covers[owner]; c != nil {
		return c.hwnd
	}
	return 0
}

// Sync makes the covers what specs say: one per owner, in place, shown or hidden; covers of owners that are no longer
// listed are destroyed.
func (o *Overlay) Sync(specs []CoverSpec) {
	seen := map[uintptr]bool{}
	showToolbar := false
	for _, s := range specs {
		if s.Main && s.Owner != 0 && windowProperty(s.Owner, bootContentTop) != 0 {
			showToolbar = true
			break
		}
	}
	for _, s := range specs {
		seen[s.Owner] = true
		c := o.covers[s.Owner]
		if c != nil && c.hwnd == 0 { // the emulator window took its cover along: a new one if the window is still there
			c.destroy()
			delete(o.covers, s.Owner)
			c = nil
		}
		r := s.Rect
		if s.Owner != 0 {
			cr, _ := rectOf(procGetClientRect, s.Owner)
			r = Rect{Right: cr.Right, Bottom: cr.Bottom}
		}
		if c == nil {
			c = o.newCover(s.Owner, s.Main, r)
			if c == nil {
				continue
			}
			o.covers[s.Owner] = c
		}
		c.main = s.Main
		show := s.Show
		if s.Main && s.Owner != 0 {
			top := windowProperty(s.Owner, bootContentTop)
			c.requestBootInput(top != 0 && !o.pass)
			if top != 0 && top-1 <= uintptr(max(r.Height(), 0)) && (c.input.accepted || o.pass) {
				r.Top += int32(top - 1)
				if c.input.accepted && s.Show {
					o.header.remember(s.Owner, int32(top-1))
				}
			}
		} else if !s.Main && showToolbar && (o.pass || !IsWindowEnabled(s.Owner)) {
			show = false
		}
		o.place(c, r, show)
	}
	for owner, c := range o.covers {
		if !seen[owner] {
			c.destroy()
			delete(o.covers, owner)
		}
	}
}

// destroy ends the cover: the binding with QEMU, the window (unless its parent took it along already), the bitmaps.
func (c *cover) destroy() {
	c.requestBootInput(false)
	if c.hwnd != 0 {
		procDestroyWindow.Call(c.hwnd)
		c.hwnd = 0
	}
	c.canvas.release()
}

// Invalidate asks for a repaint of every shown cover.
func (o *Overlay) Invalidate() {
	for _, c := range o.covers {
		if c.shown && c.hwnd != 0 {
			procInvalidateRect.Call(c.hwnd, 0, 0)
		}
	}
}

// newCover makes the cover of owner, hidden (place shows it): a layered child window of owner at r (its client
// coordinates), opaque until it only shows; for owner 0 the stand-alone pop-up window at r on the screen, which has no
// taskbar button and does not activate. nil when Windows does not make it.
func (o *Overlay) newCover(owner uintptr, main bool, r Rect) *cover {
	inst, _, _ := procGetModuleHandleW.Call(0)
	cls, _ := syscall.UTF16PtrFromString(coverClassName)
	w, h := max(r.Width(), 1), max(r.Height(), 1)
	ex, style := uintptr(wsExToolWindow|wsExNoActivate), uintptr(wsPopup)
	if owner != 0 {
		// WS_EX_NOPARENTNOTIFY: Qt is told nothing about a window it did not make
		ex, style = wsExLayered|wsExNoParentNotify, wsChild|wsClipSiblings
	}
	hwnd, _ := call(procCreateWindowExW, ex, uintptr(unsafe.Pointer(cls)), 0, style,
		uintptr(int(r.Left)), uintptr(int(r.Top)), uintptr(w), uintptr(h), owner, 0, inst, 0)
	if hwnd == 0 {
		return nil
	}
	c := &cover{hwnd: hwnd, owner: owner, main: main}
	c.canvas.gdi = &o.gdi
	if owner != 0 {
		// a layered window shows nothing until it has its attributes
		if ok, _, _ := procSetLayeredAttrs.Call(hwnd, 0, 255, lwaAlpha); ok == 0 {
			procDestroyWindow.Call(hwnd)
			return nil
		}
	}
	if o.pass && !setPassThrough(hwnd, true, owner != 0) {
		c.dead = true
	} else if o.pass && o.alphaSet {
		setCoverAlpha(hwnd, o.alpha)
	}
	return c
}

func (o *Overlay) cover(hwnd uintptr) *cover {
	for _, c := range o.covers {
		if c.hwnd == hwnd {
			return c
		}
	}
	return nil
}

func ctlProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	o := overlayCur.Load()
	if o == nil {
		r, _, _ := procDefWindowProcW.Call(hwnd, msg, wparam, lparam)
		return r
	}
	switch uint32(msg) {
	case wmTimer:
		if o.quit.Load() {
			procPostQuitMessage.Call(0) // the request to end may have been a lost message: the timer finds the flag
			return 0
		}
		if o.opt.Tick != nil {
			o.opt.Tick(o)
		}
		return 0
	case wmCoverWake:
		o.wakePending = false
		if o.opt.Wake != nil && !o.quit.Load() {
			o.opt.Wake(o)
		}
		return 0
	case wmCoverCall:
		for {
			select {
			case f := <-o.calls:
				f()
			default:
				return 0
			}
		}
	case wmClose:
		procPostQuitMessage.Call(0)
		return 0
	case wmEndSession:
		if wparam != 0 {
			o.requestClose("endsession")
		}
		return 0
	case wmQueryEndSession:
		return 1
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wparam, lparam)
	return r
}

func winEventProc(_, event, _, idObject, _, _, _ uintptr) uintptr {
	o := overlayCur.Load()
	if o == nil || o.ctl == 0 || (idObject != objidWindow && uint32(event) != eventSystemMinStart && uint32(event) != eventSystemMinEnd) {
		return 0
	}
	// out-of-context hooks run on the overlay's thread: one Wake in the queue at a time
	if !o.wakePending {
		ok, _, _ := procPostMessageW.Call(o.ctl, wmCoverWake, 0, 0)
		o.wakePending = ok != 0
	}
	return 0
}

func coverProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	o := overlayCur.Load()
	switch uint32(msg) {
	case wmNcHitTest:
		if o != nil && o.pass {
			return htTransparent
		}
		return htClient
	case wmMouseActivate:
		return maNoActivate
	case wmNcDestroy:
		// a child cover goes with its parent, the emulator window (closed, or a new native window of Qt's): Sync makes a
		// new one when the window is still listed, and the handle is never used again
		if o != nil {
			if c := o.cover(hwnd); c != nil {
				c.hwnd, c.shown = 0, false
			}
		}
	case wmEraseBkgnd:
		return 1
	case wmSetCursor:
		cur, _, _ := procLoadCursorW.Call(0, idcArrow)
		procSetCursor.Call(cur)
		return 1
	case wmPaint:
		var ps paintStruct
		clearLastError()
		dc, _, e := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if o != nil && dc == 0 { // the frame is not drawn: whatever the window showed stays
			o.gdi.fail("BeginPaint", errnoOf(e), guiObjects())
		}
		if o != nil && dc != 0 {
			if c := o.cover(hwnd); c != nil && o.opt.Paint != nil {
				o.paintCover(dc, c)
			}
		}
		procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	case wmPrint, wmPrintClient:
		// PrintWindow (the evidence pictures) asks the window for its picture
		if o != nil && wparam != 0 {
			if c := o.cover(hwnd); c != nil && o.opt.Paint != nil {
				o.paintCover(wparam, c)
			}
		}
		return 0
	case wmClose:
		// something closes a cover (a tool that closes windows, Alt+F4 sent to it): the overlay ends the way it does when it
		// is told to, which puts the emulator's windows back first
		if o != nil {
			o.requestClose("close")
		}
		return 0
	case wmQueryEndSession:
		return 1 // the session may end; the overlay has nothing to save
	case wmEndSession:
		if o != nil && wparam != 0 {
			o.requestClose("endsession")
		}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wparam, lparam)
	return r
}

// ---- painting -------------------------------------------------------------------------------------------------

// Canvas is what Paint draws on: one frame, double-buffered, shown when Paint returns. The frame is a top-down 32-bit DIB
// section selected into a memory DC: pictures and fills are written straight into its pixels (every pixel of the frame,
// every frame, so nothing of an earlier frame can show through), text is drawn on it with GDI. A drawing call that fails
// is reported (gdi) and the frame is made anew for the next paint.
type Canvas struct {
	w, h   int
	dc     uintptr        // memory DC with the frame bitmap
	bmp    uintptr        // the DIB section
	old    uintptr        // the bitmap the DC came with
	bits   unsafe.Pointer // the DIB's pixels, w*h*4 bytes of BGRA, top row first
	fonts  map[int]uintptr
	gdi    *gdiReporter // where failed drawing calls go (nil: nowhere)
	stale  bool         // a drawing call failed: the next ensure makes the frame anew
	frames int          // pictures laid on this canvas so far (Image), for the reports
}

func (cv *Canvas) release() {
	cv.freeFrame()
	for _, f := range cv.fonts {
		procDeleteObject.Call(f)
	}
	cv.fonts = nil
}

func (cv *Canvas) freeFrame() {
	if cv.dc != 0 {
		procSelectObject.Call(cv.dc, cv.old)
		procDeleteObject.Call(cv.bmp)
		procDeleteDC.Call(cv.dc)
	}
	cv.dc, cv.bmp, cv.old, cv.bits = 0, 0, 0, nil
}

// fail reports a failed drawing call and has the frame made anew for the next paint.
func (cv *Canvas) fail(op string, errno syscall.Errno) {
	cv.failDetail(op, errno, "")
}

// failDetail is fail with more of what was being drawn.
func (cv *Canvas) failDetail(op string, errno syscall.Errno, more string) {
	cv.stale = true
	d := fmt.Sprintf("画布 %dx%d，第 %d 帧，%s", cv.w, cv.h, cv.frames, guiObjects())
	if more != "" {
		d = more + "，" + d
	}
	cv.gdi.fail(op, errno, d)
}

// guiObjects says how many GDI and USER objects this process holds now (a leak runs into the limit of 10 000 per process,
// after which drawing calls fail).
func guiObjects() string {
	gdi, user := GUIObjects()
	return fmt.Sprintf("GDI 对象 %d、USER 对象 %d", gdi, user)
}

// GUIObjects are the numbers of GDI and USER objects this process holds (GetGuiResources; -1 when they cannot be read).
func GUIObjects() (gdi, user int) {
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return -1, -1
	}
	g, _, _ := procGetGuiResources.Call(uintptr(self), 0)
	u, _, _ := procGetGuiResources.Call(uintptr(self), 1)
	return int(g), int(u)
}

func (cv *Canvas) ensure(dc uintptr, w, h int) bool {
	if cv.dc != 0 && !cv.stale && cv.w == w && cv.h == h {
		return true
	}
	cv.freeFrame()
	cv.stale = false
	cv.w, cv.h = w, h
	if w <= 0 || h <= 0 {
		return false
	}
	clearLastError()
	mem, _, e := procCreateCompatibleDC.Call(dc)
	if mem == 0 {
		cv.fail("CreateCompatibleDC", errnoOf(e))
		return false
	}
	bmi := bitmapInfoHeader{Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32, Compression: biRGB}
	bmi.Size = uint32(unsafe.Sizeof(bmi))
	var bits unsafe.Pointer
	clearLastError()
	bmp, _, e := procCreateDIBSection.Call(mem, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		if bmp != 0 {
			procDeleteObject.Call(bmp)
		}
		procDeleteDC.Call(mem)
		cv.fail("CreateDIBSection", errnoOf(e))
		return false
	}
	clearLastError()
	old, _, e := procSelectObject.Call(mem, bmp)
	if old == 0 || old == hgdiError {
		procDeleteObject.Call(bmp)
		procDeleteDC.Call(mem)
		cv.fail("SelectObject", errnoOf(e))
		return false
	}
	cv.dc, cv.bmp, cv.old, cv.bits = mem, bmp, old, bits
	return true
}

// hgdiError is HGDI_ERROR, what SelectObject returns for a region it could not select.
const hgdiError = ^uintptr(0)

// pixels are the frame's pixels (nil when there is no frame), after GDI has finished what it batched: text drawn with GDI
// may still be in the thread's batch, and a write to the pixels before it is done would be drawn over.
func (cv *Canvas) pixels() []byte {
	if cv.dc == 0 || cv.bits == nil {
		return nil
	}
	clearLastError()
	if r, _, e := procGdiFlush.Call(); r == 0 {
		cv.fail("GdiFlush", errnoOf(e))
	}
	return unsafe.Slice((*byte)(cv.bits), cv.w*cv.h*4)
}

// blit copies the frame to (x, y) of the DC dst (a window's); a failure is reported and the frame is made anew next time.
func (cv *Canvas) blit(dst uintptr, x, y int) {
	clearLastError()
	if r, _, e := procBitBlt.Call(dst, uintptr(x), uintptr(y), uintptr(cv.w), uintptr(cv.h), cv.dc, 0, 0, srcCopy); r == 0 {
		cv.fail("BitBlt", errnoOf(e))
	}
}

// Size of the frame in pixels.
func (cv *Canvas) Size() (int, int) { return cv.w, cv.h }

// Image draws img (its size is the frame's; another size is scaled to it) over the whole frame. False: it was not drawn
// (there is no frame, or img is empty), which is reported; the caller then paints the frame some other way, so that
// nothing of an earlier frame stays (ModAVD/ModAVD#472).
func (cv *Canvas) Image(img *image.RGBA) bool {
	cv.frames++
	px := cv.pixels()
	if px == nil {
		cv.failDetail("Image", 0, "没有画布")
		return false
	}
	if !copyRGBAToBGRA(px, cv.w, cv.h, img) {
		src := "源图为空"
		if img != nil {
			src = fmt.Sprintf("源 %dx%d（每行 %d 字节，%d 字节）", img.Bounds().Dx(), img.Bounds().Dy(), img.Stride, len(img.Pix))
		}
		cv.failDetail("Image", 0, src)
		return false
	}
	return true
}

// Fill paints the whole frame one colour (0xRRGGBB).
func (cv *Canvas) Fill(rgb uint32) {
	cv.FillRect(Rect{Right: int32(cv.w), Bottom: int32(cv.h)}, rgb)
}

// FillRect paints one rectangle in canvas coordinates (0xRRGGBB).
func (cv *Canvas) FillRect(r Rect, rgb uint32) {
	if px := cv.pixels(); px != nil {
		fillBGRA(px, cv.w, cv.h, int(r.Left), int(r.Top), int(r.Right), int(r.Bottom), rgb)
	}
}

func (cv *Canvas) font(px int, bold bool) uintptr {
	key := px
	if bold {
		key = -px
	}
	if f, ok := cv.fonts[key]; ok {
		return f
	}
	face, _ := syscall.UTF16PtrFromString("Segoe UI")
	weight := uintptr(fwNormal)
	if bold {
		weight = fwBold
	}
	clearLastError()
	f, _, e := procCreateFontW.Call(uintptr(-px&0xFFFFFFFF), 0, 0, 0, weight, 0, 0, 0, defaultCharset, 0, 0, antialiasedQual, 0,
		uintptr(unsafe.Pointer(face)))
	if f == 0 {
		cv.gdi.fail("CreateFontW", errnoOf(e), fmt.Sprintf("%d px", px)) // not kept: the next text tries again
		return 0
	}
	if cv.fonts == nil {
		cv.fonts = map[int]uintptr{}
	}
	cv.fonts[key] = f
	return f
}

// Text draws one centred line of s, px pixels high, colour 0xRRGGBB, in the rectangle.
func (cv *Canvas) Text(s string, r Rect, px int, rgb uint32, bold bool) {
	cv.TextAligned(s, r, px, rgb, bold, false)
}

// TextAligned is Text, at the left of the rectangle when left is set.
func (cv *Canvas) TextAligned(s string, r Rect, px int, rgb uint32, bold, left bool) {
	if s == "" || cv.dc == 0 || px < 6 {
		return
	}
	u, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return
	}
	var old uintptr
	if f := cv.font(px, bold); f != 0 { // without the font the text is drawn in the DC's own
		old, _, _ = procSelectObject.Call(cv.dc, f)
	}
	procSetBkMode.Call(cv.dc, transparentBk)
	procSetTextColor.Call(cv.dc, uintptr(rgb&0xFF)<<16|uintptr(rgb>>8&0xFF)<<8|uintptr(rgb>>16&0xFF))
	flags := uintptr(dtCenter | dtVCenter | dtNoPrefix | dtEndEllipsis | dtSingleLine)
	if left {
		flags = dtVCenter | dtNoPrefix | dtEndEllipsis | dtSingleLine // DT_LEFT is 0
	}
	clearLastError()
	if n, _, e := procDrawTextW.Call(cv.dc, uintptr(unsafe.Pointer(u)), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags); n == 0 {
		cv.fail("DrawTextW", errnoOf(e))
	}
	if old != 0 {
		procSelectObject.Call(cv.dc, old)
	}
}

func (o *Overlay) paintCover(dc uintptr, c *cover) {
	if c.main && !c.input.accepted && !o.pass && o.header.paintWithHeader(dc, c, o.opt.Paint, o.opt.Palette) {
		return
	}
	w, h := c.rect.Width(), c.rect.Height()
	if w <= 0 || h <= 0 {
		return
	}
	cv := &c.canvas
	if !cv.ensure(dc, w, h) {
		return
	}
	if c.owner == 0 && o.opt.PaintDetached != nil {
		o.opt.PaintDetached(cv)
	} else {
		o.opt.Paint(cv, c.main)
	}
	cv.blit(dc, 0, 0)
}

// MoveBootWindow puts the replacement window at rect's top left corner, and gives it rect's size when size is set,
// without waiting on the emulator's message loop (the emulator then follows the move as if the user had made it).
func MoveBootWindow(hwnd uintptr, rect Rect, size bool) {
	flags := uintptr(swpNoActivate | swpNoZOrder | swpAsyncWindowPos)
	if !size {
		flags |= swpNoSize
	}
	procSetWindowPos.Call(hwnd, 0, uintptr(int(rect.Left)), uintptr(int(rect.Top)),
		uintptr(rect.Width()), uintptr(rect.Height()), flags)
}

// WorkAreas are the work areas of the displays now (the screen less the taskbar), in physical pixels; nil when they
// cannot be read.
func WorkAreas() []Rect {
	workAreaMu.Lock()
	defer workAreaMu.Unlock()
	workAreaFound = nil
	procEnumDisplayMonitors.Call(0, 0, workAreaCb(), 0)
	out := workAreaFound
	workAreaFound = nil
	return out
}

// The EnumDisplayMonitors callback is created once (syscall.NewCallback slots are never freed); its result is a
// package variable serialized by workAreaMu.
var (
	workAreaMu    sync.Mutex
	workAreaFound []Rect
	workAreaCb    = sync.OnceValue(func() uintptr { return syscall.NewCallback(enumWorkAreas) })
)

func enumWorkAreas(mon, _, _, _ uintptr) uintptr {
	// MONITORINFO: cbSize, rcMonitor, rcWork, dwFlags
	var mi struct {
		Size    uint32
		Monitor Rect
		Work    Rect
		Flags   uint32
	}
	mi.Size = uint32(unsafe.Sizeof(mi))
	if ok, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); ok != 0 {
		workAreaFound = append(workAreaFound, mi.Work)
	}
	return 1
}

// IsEmulatorToolbar: hwnd is the emulator's side toolbar (the tool window titled "Emulator"), not its main window.
func IsEmulatorToolbar(hwnd uintptr) bool {
	return emulatorToolbar(windowText(procGetClassNameW, hwnd), windowText(procGetWindowTextW, hwnd))
}
