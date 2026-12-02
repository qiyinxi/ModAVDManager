//go:build windows

package win

import (
	"os"
	"syscall"
	"unsafe"
)

// The emulator window's place in the z-order across the restart of the bridge's startup task (ModAVD/ModAVD#327, emu
// overlay_zorder_windows.go). Measured (0.44.0, 12-02): when the old window goes, Windows activates another window
// (the one active before it) and lifts it to the top; the boot screen, a window that is never activated, stays where
// it was and is covered, and the new emulator window then shows under the window that was lifted. So the boot screen
// remembers where the old window was (at the top, or right under some window) and puts its stand-alone cover and the new
// window back there.

var (
	moddwmapi                 = syscall.NewLazyDLL("dwmapi.dll")
	procDwmGetWindowAttribute = moddwmapi.NewProc("DwmGetWindowAttribute")
)

const (
	dwmaCloaked = 14  // DWMWA_CLOAKED: the window is not shown (another virtual desktop, a suspended app)
	zWalkMost   = 512 // the most windows looked at above one window
)

// ZSpot is where a window is in the z-order, among the windows that count: shown, not minimized, not cloaked, not
// topmost, and not skipped (the caller's own: the emulator's windows, the boot screen's covers).
type ZSpot struct {
	Top        bool    // it is the foreground window (or one of the skipped ones is), or no window that counts is above it
	Above      uintptr // else the first window that counts above it
	abovePID   uint32
	aboveClass string
}

// counts: the window is one a user sees as a window in the z-order (not hidden, minimized, cloaked or topmost).
func counts(h uintptr) bool {
	if v, _, _ := procIsWindowVisible.Call(h); v == 0 {
		return false
	}
	if v, _, _ := procIsIconic.Call(h); v != 0 {
		return false
	}
	if exStyleOf(h)&wsExTopmost != 0 {
		return false
	}
	var cloaked uint32
	if r, _, _ := procDwmGetWindowAttribute.Call(h, dwmaCloaked, uintptr(unsafe.Pointer(&cloaked)), 4); r == 0 && cloaked != 0 {
		return false
	}
	r, ok := rectOf(procGetWindowRect, h)
	return ok && r.Width() > 0 && r.Height() > 0
}

// ForegroundWindow is the window the user works in now (0: none).
func ForegroundWindow() uintptr {
	r, _, _ := procGetForegroundWindow.Call()
	return r
}

// ZSpotOf is where hwnd is now; skip says which windows do not count (they are passed over). Nothing is sent to any
// window. ok is false when hwnd is not a window.
func ZSpotOf(hwnd uintptr, skip func(h uintptr) bool) (ZSpot, bool) {
	if ok, _, _ := procIsWindow.Call(hwnd); ok == 0 {
		return ZSpot{}, false
	}
	if fg := ForegroundWindow(); fg == hwnd || (fg != 0 && skip(fg)) {
		return ZSpot{Top: true}, true
	}
	h := hwnd
	for range zWalkMost {
		h, _, _ = procGetWindow.Call(h, gwHwndPrev)
		if h == 0 {
			return ZSpot{Top: true}, true
		}
		if exStyleOf(h)&wsExTopmost != 0 { // the topmost windows are all above the others: nothing that counts is left
			return ZSpot{Top: true}, true
		}
		if skip(h) || !counts(h) {
			continue
		}
		pid, class := WindowIdentity(h)
		return ZSpot{Above: h, abovePID: pid, aboveClass: class}, true
	}
	return ZSpot{}, false // too many windows to tell
}

// AboveHere: the window spot.Above is still the window it was (not a reused handle) and still counts.
func (s ZSpot) AboveHere() bool {
	if s.Above == 0 {
		return false
	}
	pid, class := WindowIdentity(s.Above)
	return pid != 0 && pid == s.abovePID && class == s.aboveClass && counts(s.Above)
}

// NewZSpot is a spot under window above (tests: the identity is read now).
func NewZSpot(top bool, above uintptr) ZSpot {
	if top || above == 0 {
		return ZSpot{Top: true}
	}
	pid, class := WindowIdentity(above)
	return ZSpot{Above: above, abovePID: pid, aboveClass: class}
}

// PutBootWindowZ puts the emulator's window hwnd right under window under (0: at the top of the windows that are not
// topmost), without activating it, moving it or waiting on its thread (asynchronous: a hung emulator window cannot hold
// the caller up). up: it is to go up, over the foreground window perhaps. Measured: HWND_TOP (or a place over the
// foreground window) from a process that may not set the foreground leaves the window under the foreground window, so
// it goes through the topmost band: made topmost first, then put where it belongs, which takes it out of the band again
// (the caller checks that it did: ClearBootTopmost).
func PutBootWindowZ(hwnd, under uintptr, up bool) {
	const flags = swpNoMove | swpNoSize | swpNoActivate | swpAsyncWindowPos
	if up {
		procSetWindowPos.Call(hwnd, hwndTopmost, 0, 0, 0, 0, flags)
	}
	after := under
	if after == 0 {
		after = hwndNoTopmost
	}
	procSetWindowPos.Call(hwnd, after, 0, 0, 0, 0, flags)
}

// ZBelow: hwnd is right under window above (only this process's windows, or ones that do not count, in between).
func ZBelow(hwnd, above uintptr) bool {
	h := above
	for range zWalkMost {
		h, _, _ = procGetWindow.Call(h, gwHwndNext)
		if h == 0 {
			return false
		}
		if h == hwnd {
			return true
		}
		if WindowProcessID(h) != ownPID && counts(h) {
			return false
		}
	}
	return false
}

// IsTopmost: hwnd is in the topmost band.
func IsTopmost(hwnd uintptr) bool { return exStyleOf(hwnd)&wsExTopmost != 0 }

// ClearBootTopmost takes the emulator's window hwnd out of the topmost band (asynchronously), where PutBootWindowZ may
// have left it; it reports whether it was there.
func ClearBootTopmost(hwnd uintptr) bool {
	if !IsTopmost(hwnd) {
		return false
	}
	procSetWindowPos.Call(hwnd, hwndNoTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpAsyncWindowPos)
	return true
}

// TryForeground asks for hwnd to be the foreground window; Windows grants it only to a process allowed to set the
// foreground (else the window's taskbar button flashes). It reports whether it was granted.
func TryForeground(hwnd uintptr) bool {
	r, _, _ := procSetForegroundWindow.Call(hwnd)
	return r != 0
}

// ownPID is this process (its windows, the covers, never count where a cover is to go).
var ownPID = uint32(os.Getpid())

// coverAtTop: no window that counts (not this process's) is above the cover.
func coverAtTop(cover uintptr) bool {
	h := cover
	for range zWalkMost {
		h, _, _ = procGetWindow.Call(h, gwHwndPrev)
		if h == 0 || exStyleOf(h)&wsExTopmost != 0 {
			return true
		}
		if WindowProcessID(h) != ownPID && counts(h) {
			return false
		}
	}
	return true
}

// coverUnder: the cover is right under window under (only windows that do not count, or this process's, in between).
func coverUnder(cover, under uintptr) bool {
	h := under
	for range zWalkMost {
		h, _, _ = procGetWindow.Call(h, gwHwndNext)
		if h == 0 {
			return false
		}
		if h == cover {
			return true
		}
		if WindowProcessID(h) != ownPID && counts(h) {
			return false
		}
	}
	return false
}
