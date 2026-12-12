//go:build windows

package win

import (
	"testing"
	"unsafe"

	"modavd/internal/win/wintest"
)

// The cover is a child window of the emulator window: a move of the window takes it along at once, the title strip still
// open, while the overlay's thread is busy and looks at nothing (ModAVD/ModAVD#452: a cover that was a window of its own
// lagged a fast drag by up to about 210 pixels).
func TestBootCoverMovesWithItsWindowWhileTheOverlayIsBusy(t *testing.T) {
	f := startFakeEmulator(t)
	h := startOverlay(t, OverlayOptions{})
	const inset = 32
	var hwnd uintptr
	h.on(func(o *Overlay) {
		procSetPropW.Call(f.Main, uintptr(unsafe.Pointer(bootContentTop)), inset+1)
		o.Sync(specsFor(f))
		hwnd = o.CoverOf(f.Main)
		procSetPropW.Call(f.Main, uintptr(unsafe.Pointer(bootCoverAccepted)), hwnd)
		o.Sync(specsFor(f))
	})
	busy, release := make(chan struct{}), make(chan struct{})
	if !h.o.Post(func() { close(busy); <-release }) {
		t.Fatal("the overlay has ended")
	}
	<-busy
	for _, dx := range []int{180, -40, 260} {
		f.Move(wintest.X+dx, wintest.Y-dx, 640, 400)
		want := GeometryOf(f.Main).Client
		want.Top += inset
		if got := GeometryOf(hwnd).Frame; got != want {
			t.Errorf("moved by %d: cover %v, want %v", dx, got, want)
		}
	}
	close(release)
}

func TestBootCoverWaitsForGuestInputBeforeExposingTitleBar(t *testing.T) {
	f := startFakeEmulator(t)
	set := func(hwnd uintptr, key *uint16, value uintptr) {
		t.Helper()
		if ok, _, err := procSetPropW.Call(hwnd, uintptr(unsafe.Pointer(key)), value); ok == 0 {
			t.Fatal(err)
		}
		t.Cleanup(func() { procRemovePropW.Call(hwnd, uintptr(unsafe.Pointer(key))) })
	}
	set(f.Main, bootContentTop, 33)
	h := startOverlay(t, OverlayOptions{})
	sync := func() (rect Rect, cover uintptr, accepted, toolbarCovered bool) {
		h.on(func(o *Overlay) {
			o.Sync(specsFor(f))
			cover = o.CoverOf(f.Main)
			rect = GeometryOf(cover).Frame
			accepted = o.GuestInputBlocked(f.Main)
			toolbarCovered = GeometryOf(o.CoverOf(f.Tool)).Visible
		})
		return
	}
	client := GeometryOf(f.Main).Client
	rect, cover, accepted, sidebar := sync()
	if rect != client || accepted || !sidebar || windowProperty(cover, bootCoverTarget) != f.Main {
		t.Fatalf("before QEMU acknowledges: rect=%v accepted=%v toolbar covered=%v", rect, accepted, sidebar)
	}
	set(f.Main, bootCoverAccepted, cover)
	SetWindowEnabled(f.Tool, false)
	rect, _, accepted, sidebar = sync()
	client.Top += 32
	if !accepted || sidebar || rect != client {
		t.Fatalf("after QEMU acknowledges: rect=%v want=%v accepted=%v toolbar covered=%v", rect, client, accepted, sidebar)
	}
	SetWindowEnabled(f.Tool, true)
	if _, _, _, sidebar := sync(); !sidebar {
		t.Fatal("toolbar took input again without a cover")
	}
	h.on(func(o *Overlay) { o.SetPassThrough(true) })
	rect, _, accepted, _ = sync()
	if accepted || rect != client || windowProperty(cover, bootCoverTarget) != 0 {
		t.Fatalf("during fade: rect=%v accepted=%v", rect, accepted)
	}
}
