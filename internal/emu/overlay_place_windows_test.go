//go:build windows

package emu

import (
	"sync/atomic"
	"testing"
	"time"

	"modavd/internal/host"
	"modavd/internal/win"
	"modavd/internal/win/wintest"
)

func rectAt(x, y, w, h int32) win.Rect { return win.Rect{Left: x, Top: y, Right: x + w, Bottom: y + h} }

// One display, as the machine measured: 2560x1440 with a 48 px taskbar.
var placeWork = []win.Rect{{Right: 2560, Bottom: 1392}}

// placeLook is one look at the replacement window: at frame, after elapsed.
type placeLook struct {
	at    time.Duration
	frame win.Rect
}

// placeRun feeds the looks to a bootPlace and returns the moves it asked for, by look.
func placeRun(p *bootPlace, t0 time.Time, looks []placeLook) map[int]win.Rect {
	moves := map[int]win.Rect{}
	for k, l := range looks {
		if to, _, move := p.next(t0.Add(l.at), l.frame, placeWork); move {
			moves[k] = to
		}
	}
	return moves
}

// The emulator's own start (measured on 0.44.0): the window shows at the middle of the screen, then moves itself to
// (100, 100). The first move is undone by that one; the window is put back, and once it has stayed there it is the
// window's own: a later move (the user's, after the cover) is not undone.
func TestBootPlaceUndoneByTheEmulatorOnce(t *testing.T) {
	target := rectAt(900, 200, 854, 512)
	t0 := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	p := newBootPlace(qemuID{PID: 7, Created: 1}, target)
	centre, own := rectAt(853, 440, 854, 512), rectAt(100, 100, 854, 512)
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	looks := []placeLook{
		{0, centre},      // 0: first sight, at the middle: put
		{ms(30), centre}, // 1: the move has not landed yet: no second move this soon
		{ms(90), own},    // 2: the emulator's own move: still too soon after the first
		{ms(260), own},   // 3: put again
		{ms(300), target},
		{ms(700), target},
		{ms(1000), target},
		{ms(1300), target},                      // 7: there for a second, three looks: done
		{ms(2000), rectAt(1500, 150, 854, 512)}, // 8: moved away after: left where it is
		{ms(5000), rectAt(1500, 150, 854, 512)},
	}
	moves := placeRun(p, t0, looks)
	if len(moves) != 2 || moves[0] != target || moves[3] != target {
		t.Fatalf("moves %v, want the target at looks 0 and 3", moves)
	}
	if !p.done {
		t.Fatal("not done after a second at the place")
	}
	if to, sized, move := p.next(t0.Add(ms(6000)), own, placeWork); move || sized || to != (win.Rect{}) {
		t.Errorf("done, yet a move to %v", to)
	}
}

// A portrait instance: the old window is portrait, the new one starts landscape and turns some 15 s later. The
// landscape window is never given the portrait size (the emulator would fit the guest screen into it and come out
// smaller after the turn): its middle goes on the old window's middle at its own size. After the turn it is given the
// old place and size.
func TestBootPlaceWaitsForTheTurn(t *testing.T) {
	target := rectAt(287, 0, 480, 886)
	t0 := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	p := newBootPlace(qemuID{PID: 7, Created: 1}, target)
	land := rectAt(100, 100, 854, 512)
	to, sized, move := p.next(t0, land, placeWork)
	want := rectAt(100, 187, 854, 512) // middle (527, 443), as the old window's
	if !move || sized || to != want {
		t.Fatalf("landscape window: move %v to %v sized %v, want %v unsized", move, to, sized, want)
	}
	// it stays there, landscape, for 15 s: no move, not done (the turn is awaited)
	for s := 1; s <= 15; s++ {
		if _, _, move := p.next(t0.Add(time.Duration(s)*time.Second), want, placeWork); move || p.done {
			t.Fatalf("waiting for the turn, %d s: move %v done %v", s, move, p.done)
		}
	}
	// the turn keeps the middle: on the old place already, nothing to do; done a second later
	at := t0.Add(16 * time.Second)
	for k := 0; k < 4; k++ {
		if _, _, move := p.next(at.Add(time.Duration(k)*400*time.Millisecond), target, placeWork); move {
			t.Fatalf("turned onto the place, look %d: moved", k)
		}
	}
	if !p.done {
		t.Fatal("not done after the turn")
	}

	// the turn lands elsewhere (clamped at the screen's edge, another size): put, with the size
	p = newBootPlace(qemuID{PID: 8, Created: 1}, target)
	p.next(t0, land, placeWork)
	if to, sized, move := p.next(t0.Add(16*time.Second), rectAt(392, 187, 270, 512), placeWork); !move || !sized || to != target {
		t.Fatalf("turned elsewhere: move %v to %v sized %v", move, to, sized)
	}
}

// Shapes that never agree (the guest stays turned) end the placing after placeTurnCap; one that agrees but never lands
// after placeSettle; and no window is moved more than placeMoves times.
func TestBootPlaceGivesUp(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	p := newBootPlace(qemuID{PID: 7, Created: 1}, rectAt(287, 0, 480, 886))
	land := rectAt(100, 187, 854, 512)
	p.next(t0, land, placeWork)
	p.next(t0.Add(placeTurnCap-time.Second), land, placeWork)
	if p.done {
		t.Fatal("done before the cap")
	}
	p.next(t0.Add(placeTurnCap), land, placeWork)
	if !p.done {
		t.Fatal("not done at the turn cap")
	}

	target := rectAt(900, 200, 854, 512)
	p = newBootPlace(qemuID{PID: 8, Created: 1}, target)
	moved := 0
	for k := 0; k <= 40; k++ { // the emulator puts it back every time
		if _, _, move := p.next(t0.Add(time.Duration(k)*100*time.Millisecond), rectAt(100, 100, 854, 512), placeWork); move {
			moved++
		}
	}
	if !p.done || moved == 0 || moved > placeMoves {
		t.Fatalf("a window that never lands: done %v after %d moves", p.done, moved)
	}
	if limit := int(placeSettle/placeRetry) + 1; moved > limit {
		t.Errorf("%d moves within the settle time (at most %d)", moved, limit)
	}

	p = newBootPlace(qemuID{PID: 9, Created: 1}, target)
	moved = 0
	for k := 0; k < 200; k++ {
		if _, _, move := p.next(t0.Add(time.Duration(k)*placeRetry), rectAt(100, 100, 600, 900), placeWork); move {
			moved++
		}
	}
	if moved > placeMoves {
		t.Errorf("%d moves, at most %d", moved, placeMoves)
	}
}

// The place is given only where the window can be taken by its title bar: an old place off every display now (one
// unplugged) is not given; a middle that would put the turned title bar off the screen falls back to the top left
// corner.
func TestBootPlaceOnScreen(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	p := newBootPlace(qemuID{PID: 7, Created: 1}, rectAt(3000, 200, 854, 512))
	if _, _, move := p.next(t0, rectAt(100, 100, 854, 512), placeWork); move || !p.done {
		t.Fatalf("an old place off the displays: move %v done %v", move, p.done)
	}
	// a portrait window low on the screen: the landscape window's middle would put its title bar under the screen
	p = newBootPlace(qemuID{PID: 8, Created: 1}, rectAt(287, 1300, 480, 886))
	to, sized, move := p.next(t0, rectAt(100, 100, 854, 512), placeWork)
	if !move || sized || to != rectAt(287, 1300, 854, 512) {
		t.Fatalf("middle off the screen: move %v to %v sized %v", move, to, sized)
	}
	for _, tc := range []struct {
		r    win.Rect
		want bool
	}{
		{rectAt(100, 100, 854, 512), true},
		{rectAt(-830, 100, 854, 512), false}, // 24 px of the band on the screen: too little to take
		{rectAt(-800, 100, 854, 512), true},  // 54 px
		{rectAt(100, 1385, 854, 512), false}, // 7 of 24 px rows above the taskbar
		{rectAt(100, -10, 854, 512), true},   // 14 of 24 px rows on the screen
		{rectAt(100, -20, 854, 512), false},  // 4 rows
		{rectAt(2540, 100, 854, 512), false}, // 20 px at the right
		{rectAt(100, 100, 854, 512), true},
	} {
		if got := titleOnScreen(tc.r, placeWork); got != tc.want {
			t.Errorf("titleOnScreen(%v) = %v, want %v", tc.r, got, tc.want)
		}
	}
	if !titleOnScreen(rectAt(-5000, -5000, 10, 10), nil) {
		t.Error("no work areas known: the place must be given")
	}
}

// followMain: the old window's place is what a replacement is put at; a maximized old window's (its frame is the
// display plus hidden borders) is not, nor is there one after a minimized window (maintain clears lastFrame).
func TestOverlayFollowMainMaximizedAndMinimized(t *testing.T) {
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	old, repl := qemuID{PID: 1, Created: 1}, qemuID{PID: 2, Created: 2}
	r := &overlayRun{workAreas: func() []win.Rect { return placeWork }}
	maxFrame := win.Rect{Left: -8, Top: -8, Right: 2568, Bottom: 1400}
	r.followMain(old, win.Geometry{Exists: true, Visible: true, Maximized: true, Frame: maxFrame}, now, false)
	if r.lastFrame != maxFrame || !r.lastMaximized {
		t.Fatalf("old window: %v %v", r.lastFrame, r.lastMaximized)
	}
	newFrame := rectAt(100, 100, 854, 512)
	if _, _, move := r.followMain(repl, win.Geometry{Exists: true, Visible: true, Frame: newFrame}, now, true); move {
		t.Error("the replacement of a maximized window was moved")
	}
	if r.lastFrame != newFrame || r.frameOwner != repl || r.lastMaximized {
		t.Errorf("not followed: %v %v %v", r.lastFrame, r.frameOwner, r.lastMaximized)
	}

	r = &overlayRun{workAreas: func() []win.Rect { return placeWork }, frameOwner: old} // minimized: lastFrame cleared
	if _, _, move := r.followMain(repl, win.Geometry{Exists: true, Visible: true, Frame: newFrame}, now, true); move || r.lastFrame != newFrame {
		t.Errorf("after a minimized window: move %v, lastFrame %v", move, r.lastFrame)
	}

	// an ordinary old window: the replacement is put there, lastFrame stays the old place until done
	r = &overlayRun{workAreas: func() []win.Rect { return placeWork }}
	oldFrame := rectAt(900, 200, 854, 512)
	r.followMain(old, win.Geometry{Exists: true, Visible: true, Frame: oldFrame}, now, false)
	if to, sized, move := r.followMain(repl, win.Geometry{Exists: true, Visible: true, Frame: newFrame}, now, true); !move || !sized || to != oldFrame {
		t.Fatalf("replacement: move %v to %v sized %v", move, to, sized)
	}
	if r.lastFrame != oldFrame || r.frameOwner != old {
		t.Errorf("lastFrame moved on before the placing is done: %v %v", r.lastFrame, r.frameOwner)
	}
}

// placeRestart is a bridge task whose first qemu is the fixture's stand-in: the old window is put at old (or
// minimized), the task restarts, the stand-in hides and goes, and a second stand-in comes with its window at first. It
// returns the second stand-in; the task ends with the test.
func placeRestart(t *testing.T, old [4]int, minimize bool, first [4]int) (*overlayFixture, *wintest.Emulator) {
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
	f.emu.Move(old[0], old[1], old[2], old[3])
	f.start()
	f.waitFor("first window covered", placeLimit, f.covered)
	if minimize {
		g := win.GeometryOf(f.emu.Main)
		cover := topAt((g.Client.Left+g.Client.Right)/2, (g.Client.Top+g.Client.Bottom)/2)
		f.emu.Minimize()
		f.waitFor("minimized", 10*time.Second, func() bool { return win.GeometryOf(f.emu.Main).Minimized })
		// The overlay has looked at the minimized window once it has hidden the cover (the same look forgets the old
		// place). A fixed 300 ms was not always enough on a busy CI machine: the replacement was put at the old place
		// (ModAVD/ModAVD#403).
		f.waitFor("the cover hidden with the minimized window", 15*time.Second, func() bool { return !win.GeometryOf(cover).Visible })
	}
	if err := job.restart(); err != nil {
		t.Fatal(err)
	}
	f.emu.Hide()
	current.Store(nil)
	time.Sleep(300 * time.Millisecond)
	second := wintest.Start(t)
	second.Move(first[0], first[1], first[2], first[3])
	q, ok := host.FindProcess(second.PID)
	if !ok {
		t.Fatal("replacement process not found")
	}
	me := f.run.watch
	f.m.writeWatchInfo(f.i, watchInfo{QemuPID: q.PID, QemuCreated: q.Created, WatchPID: me.PID, WatchCreated: me.Created})
	current.Store(&q)
	f.q = q
	// the end: the replacement is set up and the task ends, and the overlay has gone before the next test starts one
	// (one per process)
	t.Cleanup(func() {
		f.boot.Store(&[2]bool{true, true})
		f.record(func(r *readyRecord) { r.Done = true })
		job.finish(nil, nil)
		f.wait("the overlay's end", placeLimit)
	})
	return f, second
}

func frameOf(e *wintest.Emulator) win.Rect { return win.GeometryOf(e.Main).Frame }

// placeLimit is how long these tests wait for the overlay to put a window somewhere (or to end): it only has to be
// longer than anything that is not stuck. 3 and 5 s were not enough on a busy CI machine (ModAVD/ModAVD#403); a window
// that is never put there still fails, after this long, with where it is.
const placeLimit = 20 * time.Second

// waitFrame waits until the window of e has the frame want, and fails with where it is (and its state) if it has not
// within placeLimit.
func waitFrame(t *testing.T, e *wintest.Emulator, want win.Rect, what string) {
	t.Helper()
	deadline := time.Now().Add(placeLimit)
	for frameOf(e) != want {
		if time.Now().After(deadline) {
			t.Fatalf("%s: window %#x at %+v, want %v (after %v; foreground %#x)", what, e.Main, win.GeometryOf(e.Main), want,
				placeLimit, foregroundNow())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The replacement window moves itself back to its own place once after it was put (the emulator's own move to
// window.x/y): it is put again and ends at the old place. Once it has stayed there, a move from outside (the user's,
// with the windows given back) is not undone, even while the task still runs.
func TestOverlayRunPlacesTheReplacementAgain(t *testing.T) {
	x, y := wintest.X, wintest.Y
	_, second := placeRestart(t, [4]int{x + 40, y + 30, 640, 400}, false, [4]int{x + 300, y + 300, 640, 400})
	target := rectAt(int32(x+40), int32(y+30), 640, 400)
	waitFrame(t, second, target, "not put at the old place")
	second.Move(x+300, y+300, 640, 400) // the emulator's own move, right after
	waitFrame(t, second, target, "not put back")
	time.Sleep(placeSteady + 700*time.Millisecond) // steady there: the placing is done
	away := rectAt(int32(x+500), int32(y+120), 640, 400)
	second.Move(x+500, y+120, 640, 400)
	time.Sleep(1500 * time.Millisecond)
	if got := frameOf(second); got != away {
		t.Fatalf("moved after the placing was done: %v, want %v", got, away)
	}
}

// The old window was portrait, the replacement starts landscape: its size is left alone (its middle goes on the old
// window's middle) until it turns; then it gets the old place and size.
func TestOverlayRunPlacesTheReplacementAfterItTurns(t *testing.T) {
	x, y := wintest.X, wintest.Y
	_, second := placeRestart(t, [4]int{x + 100, y, 400, 700}, false, [4]int{x, y + 100, 700, 400})
	middle := rectAt(int32(x+100+200-350), int32(y+350-200), 700, 400)
	waitFrame(t, second, middle, "landscape replacement not at its own size and the old middle")
	time.Sleep(time.Second)
	if got := frameOf(second); got != middle {
		t.Fatalf("landscape replacement changed to %v before turning", got)
	}
	second.Move(x+250, y+120, 225, 400) // turned, smaller and elsewhere
	target := rectAt(int32(x+100), int32(y), 400, 700)
	waitFrame(t, second, target, "turned replacement not at the old place and size")
}

// The old window was minimized: the replacement keeps the place the emulator gives it.
func TestOverlayRunLeavesTheReplacementOfAMinimizedWindow(t *testing.T) {
	x, y := wintest.X, wintest.Y
	f, second := placeRestart(t, [4]int{x + 40, y + 30, 640, 400}, true, [4]int{x + 300, y + 300, 640, 400})
	own := rectAt(int32(x+300), int32(y+300), 640, 400)
	f.waitFor("replacement disabled", placeLimit, func() bool { return !win.IsWindowEnabled(second.Main) })
	time.Sleep(time.Second)
	if got := frameOf(second); got != own {
		t.Fatalf("the replacement of a minimized window was moved to %v", got)
	}
}
