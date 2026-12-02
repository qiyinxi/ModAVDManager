//go:build windows

package emu

import (
	"os"
	"time"

	"modavd/internal/win"
)

// overlayPID is this process: its windows (the covers) never count where the emulator's window is.
var overlayPID = uint32(os.Getpid())

// The emulator window's place in the z-order across the restart inside the bridge's startup task (ModAVD/ModAVD#327).
// Measured with 0.44.0 (12-02): when the old window goes, Windows activates another window (the one active before the
// emulator's) and lifts it to the top. The boot screen's stand-alone cover is never activated, so it was left under that
// window, and the new emulator window then showed under it too: a user who was looking at the emulator saw another
// program jump over the boot screen, and the emulator stay behind it. A user working in another program (the emulator
// under it) is to keep working there: nothing of the emulator's may come over that program.
//
// So, only while the task restarts the instance and the windows are not given back:
//   - every look at the old main window records where it is (win.ZSpotOf, passing over the emulator's and our own
//     windows): at the top (or it is the foreground window), or right under some window;
//   - while it has no window, the stand-alone cover stays there: above every window (put back when another comes over
//     it, never activated, not left topmost), or right under that window;
//   - once the new main window shows, the stand-alone cover stays up until the new window is in the old one's place,
//     so that no moment shows it uncovered over the other windows. Under a window: the new window goes right under the
//     stand-alone cover. At the top: measured, neither HWND_TOP nor a place right under the cover takes a window of
//     another process over the foreground window when this process may not set the foreground; only the topmost band
//     does. So the stand-alone cover goes into the topmost band for a moment, the new window is put through the band
//     to the top of the other windows (under the cover), and then the cover goes (the new window's own cover is right
//     over it by then). When the cover does not take the topmost band (seen in tests now and then), the window goes up
//     anyway and the cover is lifted back over it at the next look. It is also asked for the foreground once: Windows
//     grants it only to a process it lets set the foreground, and not getting it is not a failure. A few moves at
//     most, then it is left where it is;
//   - a user who takes another window in the meantime has the last word: from then on nothing is put anywhere. The same
//     when the window it was under goes.
//
// Nothing of it runs on a boot without a restart, and nothing after the windows are given back.
const (
	zGapGrace = 500 * time.Millisecond // the first foreground change after the old window goes is Windows', not the user's
	zHits     = 3                      // the new window seen at its place this many looks in a row: done
	zMoves    = 6                      // the most z-order moves of one new window
	zRetry    = 200 * time.Millisecond // a move is asynchronous: the next one only after this
	zSettle   = 5 * time.Second        // done at the latest this long after the new window showed
)

// bootForeground asks for the new window to be the foreground window (a variable: the tests never take the foreground).
var bootForeground = win.TryForeground

// bootZ is the keeping of the place (window thread only).
type bootZ struct {
	have  bool
	spot  win.ZSpot // where the main window of owner was at the last look
	owner qemuID
	main  uintptr // that window (its cover is where the stand-alone cover is first shown)
	gone  bool    // nothing is kept any more (the user took another window, the window above went)

	gapAt time.Time // the first look without the old window
	gapFg uintptr   // the foreground window then (the one Windows activated)

	placing  bool   // the new window of repl is being put back (the stand-alone cover stays up meanwhile)
	repl     qemuID // the new window being put
	seen     time.Time
	hits     int
	moves    int
	lastMove time.Time
	raised   bool // it was put through the topmost band (it must not stay there)
	pin      bool // the stand-alone cover is to be in the topmost band (the new window goes to the top under it)
	pinTried bool
	fgAsked  bool
}

// zSkip: h is one of the windows that do not count where the emulator's window is: the old or the new emulator's, or
// one of this process's (the covers).
func (r *overlayRun) zSkip(id qemuID) func(uintptr) bool {
	old, repl := r.z.owner.PID, r.z.repl.PID
	return func(h uintptr) bool {
		pid := win.WindowProcessID(h)
		return pid == id.PID || (old != 0 && pid == old) || (repl != 0 && pid == repl) || pid == overlayPID
	}
}

// zPlacing: the new window is being put back (maintain keeps the stand-alone cover up meanwhile).
func (r *overlayRun) zPlacing() bool { return r.z.placing }

// zBusy: the emulator has no window (seen after the restart began) or its new one is being put back.
func (r *overlayRun) zBusy() bool {
	return r.z.placing || (r.z.have && !r.z.gone && !r.z.gapAt.IsZero())
}

// zMain looks at the main window h of qemu id, shown, while the task restarts the instance; det is the stand-alone
// cover (0: there is none).
func (r *overlayRun) zMain(id qemuID, h, det uintptr, now time.Time) {
	z := &r.z
	if !z.have || z.owner == id {
		if spot, ok := win.ZSpotOf(h, r.zSkip(id)); ok {
			z.have, z.spot, z.owner, z.main = true, spot, id, h
		}
		// it is here (again); a window the user keeps on top of the others (topmost) is left to the cover's following
		z.gone, z.gapAt, z.gapFg = win.IsTopmost(h), time.Time{}, 0
		return
	}
	if z.repl != id {
		*z = bootZ{have: true, spot: z.spot, owner: z.owner, main: z.main, gone: z.gone, gapAt: z.gapAt, gapFg: z.gapFg, repl: id, seen: now}
		z.placing = !z.gone
		switch {
		case z.gone:
		case z.spot.Top:
			r.log.Infof("实例 %d 重启后的新窗口出来了：放回最上面", r.i)
		default:
			r.log.Infof("实例 %d 重启后的新窗口出来了：放回原来那个窗口下面", r.i)
		}
	}
	if z.raised && win.ClearBootTopmost(h) {
		return // the second half of a move through the topmost band did not take yet: nothing else until it has
	}
	if z.gone || (!z.spot.Top && !z.spot.AboveHere()) || r.zUserTookOver(win.ForegroundWindow(), id) {
		r.zAdopt(id, h)
		return
	}
	spot, ok := win.ZSpotOf(h, r.zSkip(id))
	at := ok && spot.Top && !win.IsTopmost(h)
	if !z.spot.Top {
		at = ok && spot.Above == z.spot.Above && (det == 0 || win.ZBelow(h, det))
	}
	if at {
		if z.hits++; z.hits >= zHits {
			r.log.Infof("实例 %d 新窗口在原来的层次上了（挪了 %d 次）", r.i, z.moves)
			r.zAdopt(id, h)
		}
		return
	}
	z.hits = 0
	if z.moves >= zMoves || now.Sub(z.seen) >= zSettle {
		r.log.Infof("实例 %d 新窗口没放回原来的层次（挪了 %d 次），不再管", r.i, z.moves)
		r.zAdopt(id, h)
		return
	}
	if now.Sub(z.lastMove) < zRetry {
		return
	}
	r.lastWindow = time.Time{} // the next tick looks again (the moves are asynchronous)
	if z.spot.Top && det != 0 && !win.IsTopmost(det) {
		if !z.pinTried {
			z.pin, z.pinTried = true, true // this look's Sync puts the stand-alone cover into the topmost band; the window goes up at the next
			return
		}
		// it did not take (seen now and then, the call succeeding): the window goes up without it, and the stand-alone
		// cover is lifted back over it at the next look (Lift)
		z.pin = false
	}
	z.moves++
	z.lastMove = now
	if !z.spot.Top {
		under := det
		if under == 0 {
			under = z.spot.Above
		}
		win.PutBootWindowZ(h, under, false)
		return
	}
	win.PutBootWindowZ(h, 0, true)
	z.raised = true
	if !z.fgAsked {
		z.fgAsked = true
		i, log := r.i, r.log
		go func() { // never on the window thread: whatever SetForegroundWindow does, the boot screen goes on
			if bootForeground(h) {
				log.Infof("实例 %d 新窗口拿到了前台", i)
			} else {
				log.Infof("实例 %d 新窗口没拿到前台（Windows 不让这个进程设前台）", i)
			}
		}()
	}
}

// zUserTookOver: the old window was at the top and the user has since taken another window (fg, not the emulator's
// or ours, not the one Windows activated when the old window went).
func (r *overlayRun) zUserTookOver(fg uintptr, id qemuID) bool {
	z := &r.z
	return z.spot.Top && fg != 0 && z.gapFg != 0 && fg != z.gapFg && !r.zSkip(id)(fg)
}

// zAdopt ends the putting of the new window h of qemu id: from now on it is the window whose place is recorded (the
// stand-alone cover goes at the next look). A window put through the topmost band is not left there.
func (r *overlayRun) zAdopt(id qemuID, h uintptr) {
	if r.z.raised {
		win.ClearBootTopmost(h)
	}
	r.z = bootZ{owner: id, repl: id}
}

// zDetached says where the stand-alone cover s stays while the emulator has no window, or its new one is being put
// back (the task restarts it). coverOf is the overlay's cover of a window (the old window's: where s is first shown).
func (r *overlayRun) zDetached(s win.CoverSpec, coverOf func(uintptr) uintptr, now time.Time) win.CoverSpec {
	z := &r.z
	if !z.have || z.gone {
		return s
	}
	if z.main != 0 {
		s.Seed = coverOf(z.main)
	}
	if z.gapAt.IsZero() {
		z.gapAt = now
		if z.spot.Top {
			r.log.Infof("实例 %d 重启：旧窗口在最上面，遮罩留在最上面", r.i)
		} else {
			r.log.Infof("实例 %d 重启：旧窗口在别的窗口下面，遮罩留在那个窗口下面", r.i)
		}
	}
	if fg := win.ForegroundWindow(); fg != 0 && !r.zSkip(z.owner)(fg) {
		switch {
		case z.gapFg == 0 || now.Sub(z.gapAt) < zGapGrace:
			z.gapFg = fg
		case z.spot.Top && fg != z.gapFg:
			r.log.Infof("实例 %d 重启：用户换了别的窗口，遮罩和新窗口不再放回最上面", r.i)
			z.gone, z.placing = true, false
			return s
		}
	}
	switch {
	case z.spot.Top:
		s.Lift, s.Pin = true, z.pin
	case z.spot.AboveHere():
		s.Under = z.spot.Above
	default:
		r.log.Infof("实例 %d 重启：旧窗口上面那个窗口没了，不再管层次", r.i)
		z.gone, z.placing = true, false
	}
	return s
}
