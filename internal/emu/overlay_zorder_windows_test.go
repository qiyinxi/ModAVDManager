//go:build windows

package emu

import (
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"modavd/internal/host"
	"modavd/internal/win"
	"modavd/internal/win/wintest"
)

// The z-order across the restart (overlay_zorder_windows.go), with stand-in windows far off the screen: a second
// stand-in plays the other program's window. Nothing here activates a window or takes the foreground (bootForeground is
// replaced); the z-order moves are the ones the product makes, on the stand-ins and the covers only.

var (
	zUser32        = syscall.NewLazyDLL("user32.dll")
	zGetWindow     = zUser32.NewProc("GetWindow")
	zSetWindowPos  = zUser32.NewProc("SetWindowPos")
	zEnumWindows   = zUser32.NewProc("EnumWindows")
	zGetClassNameW = zUser32.NewProc("GetClassNameW")
	zIsVisible     = zUser32.NewProc("IsWindowVisible")
	zEnumMu        sync.Mutex
	zEnumFound     []uintptr
	zEnumCb        = sync.OnceValue(func() uintptr {
		return syscall.NewCallback(func(h, _ uintptr) uintptr {
			if win.WindowProcessID(h) != uint32(os.Getpid()) {
				return 1
			}
			if v, _, _ := zIsVisible.Call(h); v == 0 {
				return 1
			}
			buf := make([]uint16, 64)
			zGetClassNameW.Call(h, uintptr(unsafe.Pointer(&buf[0])), 64)
			if syscall.UTF16ToString(buf) == "ModAVDBootCover" {
				zEnumFound = append(zEnumFound, h)
			}
			return 1
		})
	})
)

// zIsAbove: window a is above window b in the z-order.
func zIsAbove(a, b uintptr) bool {
	h := a
	for range 8192 {
		h, _, _ = zGetWindow.Call(h, 2) // GW_HWNDNEXT
		if h == 0 {
			return false
		}
		if h == b {
			return true
		}
	}
	return false
}

// zCoverAt is this process's shown cover whose rectangle is r (0: none).
func zCoverAt(r win.Rect) uintptr {
	zEnumMu.Lock()
	defer zEnumMu.Unlock()
	zEnumFound = nil
	zEnumWindows.Call(zEnumCb(), 0)
	for _, h := range zEnumFound {
		if win.GeometryOf(h).Frame == r {
			return h
		}
	}
	return 0
}

// zRaise puts window h of another process at the top (through the topmost band, waiting for the window's thread to
// have done it, unlike the product's asynchronous moves) and checks it: what Windows does to the window it activates
// when the emulator's goes.
func zRaise(t *testing.T, h uintptr, over ...uintptr) {
	t.Helper()
	const flags = 0x0001 | 0x0002 | 0x0010                // SWP_NOSIZE | SWP_NOMOVE | SWP_NOACTIVATE
	zSetWindowPos.Call(h, ^uintptr(0), 0, 0, 0, 0, flags) // HWND_TOPMOST
	zSetWindowPos.Call(h, ^uintptr(1), 0, 0, 0, 0, flags) // HWND_NOTOPMOST
	deadline := time.Now().Add(3 * time.Second)
	for {
		ok := !win.IsTopmost(h)
		for _, o := range over {
			ok = ok && zIsAbove(h, o)
		}
		if ok {
			return
		}
		if time.Now().After(deadline) {
			fg := win.ForegroundWindow()
			fpid, fcls := win.WindowIdentity(fg)
			t.Fatalf("window %#x not raised: topmost %v, above %v; foreground %#x (pid %d %s, me %d), fg above h %v, h above fg %v, over[0] above fg %v", h, win.IsTopmost(h), func() (a []bool) {
				for _, o := range over {
					a = append(a, zIsAbove(h, o))
				}
				return
			}(), fg, fpid, fcls, os.Getpid(), zIsAbove(fg, h), zIsAbove(h, fg), len(over) > 0 && zIsAbove(over[0], fg))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// zRestart is placeRestart with hooks: before (the first window covered, the task restarting), gap (the old window
// hidden and its qemu gone, no new window yet), appear (the new window shown, before the overlay knows its qemu: where
// it comes out). It returns the fixture and the new stand-in.
func zRestart(t *testing.T, before, gap func(f *overlayFixture), appear func(second *wintest.Emulator)) (*overlayFixture, *wintest.Emulator) {
	t.Helper()
	f := newOverlayFixture(t)
	lock, free, err := host.TryLock(f.m.lockPath(f.i, bridgeTaskLock))
	if err != nil || !free {
		t.Fatalf("startup task lock: %v %v", free, err)
	}
	t.Cleanup(lock.Unlock)
	var current atomic.Pointer[host.Process]
	q0 := f.q
	current.Store(&q0)
	withVar(t, &qemuScan, func([]int) map[int]win.Process {
		if q := current.Load(); q != nil {
			return map[int]win.Process{f.i: *q}
		}
		return nil
	})
	f.run.find = func() (host.Process, bool, error) {
		if q := current.Load(); q != nil {
			return *q, true, nil
		}
		return host.Process{}, false, nil
	}
	job := &bridgeBoot{m: f.m, i: f.i, state: bridgeBootState{Round: testRound, Step: "bridge", Done: 600}}
	job.publish()
	f.emu.Move(wintest.X+40, wintest.Y+30, 640, 400)
	f.start()
	f.waitFor("first window covered", 5*time.Second, f.covered)
	if err := job.restart(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the overlay sees the restart and looks at the old window
	if before != nil {
		before(f)
		time.Sleep(300 * time.Millisecond)
	}
	f.emu.Hide()
	f.waitFor("old window hidden", 2*time.Second, func() bool { return !win.GeometryOf(f.emu.Main).Visible })
	current.Store(nil)
	time.Sleep(300 * time.Millisecond)
	if gap != nil {
		gap(f)
	}
	second := wintest.Start(t)
	second.Move(wintest.X+40, wintest.Y+30, 640, 400)
	if appear != nil {
		appear(second)
	}
	q, ok := host.FindProcess(second.PID)
	if !ok {
		t.Fatal("replacement process not found")
	}
	me := f.run.watch
	f.m.writeWatchInfo(f.i, watchInfo{QemuPID: q.PID, QemuCreated: q.Created, WatchPID: me.PID, WatchCreated: me.Created})
	current.Store(&q)
	f.q = q
	t.Cleanup(func() {
		f.boot.Store(&[2]bool{true, true})
		f.record(func(r *readyRecord) { r.Done = true })
		job.finish(nil, nil)
		f.wait("the overlay's end", 10*time.Second)
	})
	return f, second
}

// zForegroundAsks records the foreground the overlay asks for (never granted).
func zForegroundAsks(t *testing.T) func() []uintptr {
	var mu sync.Mutex
	var asked []uintptr
	withVar(t, &bootForeground, func(h uintptr) bool {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, h)
		return false
	})
	return func() []uintptr {
		mu.Lock()
		defer mu.Unlock()
		return append([]uintptr(nil), asked...)
	}
}

// The old window was at the top (the user looking at it). When it goes, another window comes over the boot screen (what
// Windows does to the window it activates): the stand-alone cover is put back over it, without being left topmost. The
// new window then comes out over that window too, under its cover, is not left topmost, and is asked for the foreground
// once. Once it is there, nothing is moved any more: another window put over it stays there.
func TestOverlayRunKeepsTheTopAcrossTheRestart(t *testing.T) {
	asked := zForegroundAsks(t)
	other := wintest.Start(t)
	other.Move(wintest.X+3000, wintest.Y, 640, 400)
	oldFrame := rectAt(wintest.X+40, wintest.Y+30, 640, 400)
	var detached uintptr
	f, second := zRestart(t, func(f *overlayFixture) {
		zRaise(t, f.emu.Main, other.Main) // the user's window: at the top
	}, func(f *overlayFixture) {
		f.waitFor("stand-alone cover up", 3*time.Second, func() bool { detached = zCoverAt(oldFrame); return detached != 0 })
		zRaise(t, other.Main, detached) // Windows activates another window and lifts it over the boot screen
		f.waitFor("stand-alone cover back over the other window", 3*time.Second, func() bool {
			return zIsAbove(detached, other.Main) && !win.IsTopmost(detached)
		})
		time.Sleep(300 * time.Millisecond)
		if win.IsTopmost(detached) || !zIsAbove(detached, other.Main) {
			t.Errorf("the stand-alone cover did not stay over the other window out of the topmost band (topmost %v)", win.IsTopmost(detached))
		}
	}, func(second *wintest.Emulator) {
		zRaise(t, other.Main, second.Main) // it comes out under the window Windows activated (measured)
	})
	f.waitFor("new window over the other window", 5*time.Second, func() bool {
		return zIsAbove(second.Main, other.Main) && !win.IsTopmost(second.Main)
	})
	f.waitFor("new window covered, the stand-alone cover gone", 5*time.Second, func() bool {
		c := zCoverAt(win.GeometryOf(second.Main).Client)
		return c != 0 && zIsAbove(c, second.Main) && zCoverAt(oldFrame) == 0
	})
	if got := asked(); len(got) != 1 || got[0] != second.Main {
		t.Errorf("foreground asked for %#x, want once for the new window %#x", got, second.Main)
	}
	if win.IsTopmost(second.Main) {
		t.Error("the new window was left topmost")
	}
	// done: a window put over it now (the user's doing) stays over it
	zRaise(t, other.Main, second.Main)
	time.Sleep(1500 * time.Millisecond)
	if !zIsAbove(other.Main, second.Main) {
		t.Error("the new window was put back over another window after the placing was done")
	}
}

// The old window was under another window (the user working in that one): the stand-alone cover stays under it while the
// emulator has no window, and the new window comes out under it, not asked for the foreground.
func TestOverlayRunKeepsItsPlaceUnderAnotherWindow(t *testing.T) {
	asked := zForegroundAsks(t)
	other := wintest.Start(t)
	other.Move(wintest.X+3000, wintest.Y, 640, 400)
	oldFrame := rectAt(wintest.X+40, wintest.Y+30, 640, 400)
	f, second := zRestart(t, func(f *overlayFixture) {
		zRaise(t, f.emu.Main, other.Main)
		zRaise(t, other.Main, f.emu.Main) // the other window right over the emulator's
	}, func(f *overlayFixture) {
		var detached uintptr
		f.waitFor("stand-alone cover up", 3*time.Second, func() bool { detached = zCoverAt(oldFrame); return detached != 0 })
		f.waitFor("stand-alone cover under the other window", 3*time.Second, func() bool { return zIsAbove(other.Main, detached) })
		time.Sleep(300 * time.Millisecond)
		if !zIsAbove(other.Main, detached) {
			t.Error("the stand-alone cover came over the other window")
		}
	}, func(second *wintest.Emulator) {
		zRaise(t, second.Main, other.Main) // it comes out over the other window
	})
	// it goes back under the other window
	f.waitFor("new window under the other window", 5*time.Second, func() bool {
		c := zCoverAt(win.GeometryOf(second.Main).Client)
		return zIsAbove(other.Main, second.Main) && c != 0 && zIsAbove(other.Main, c) && zCoverAt(oldFrame) == 0
	})
	time.Sleep(time.Second)
	if !zIsAbove(other.Main, second.Main) {
		t.Error("the new window came over the other window")
	}
	if got := asked(); len(got) != 0 {
		t.Errorf("foreground asked for %#x, want never", got)
	}
}

// A boot without a restart moves nothing in the z-order: another window over the emulator's stays there, and the
// emulator's over another stays there.
func TestOverlayRunLeavesTheZOrderOfAPlainBoot(t *testing.T) {
	asked := zForegroundAsks(t)
	f := newOverlayFixture(t)
	unlock := lockStart(t, f.m, f.i)
	defer unlock()
	other := wintest.Start(t)
	other.Move(wintest.X+3000, wintest.Y, 640, 400)
	f.start()
	f.waitFor("covered", 5*time.Second, f.covered)
	zRaise(t, other.Main, f.emu.Main)
	time.Sleep(time.Second)
	if !zIsAbove(other.Main, f.emu.Main) {
		t.Error("the emulator window was put over another window on a plain boot")
	}
	zRaise(t, f.emu.Main, other.Main)
	time.Sleep(time.Second)
	if !zIsAbove(f.emu.Main, other.Main) || win.IsTopmost(f.emu.Main) {
		t.Error("the emulator window was moved on a plain boot")
	}
	if got := asked(); len(got) != 0 {
		t.Errorf("foreground asked for %#x on a plain boot", got)
	}
	f.boot.Store(&[2]bool{true, true})
	f.record(func(r *readyRecord) { r.Done = true })
	f.wait("setup done", 10*time.Second)
}
