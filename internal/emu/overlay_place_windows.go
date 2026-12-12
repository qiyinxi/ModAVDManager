//go:build windows

package emu

import (
	"time"

	"modavd/internal/win"
)

// Putting the window of the qemu that replaces another inside the bridge's startup task (ModAVD/ModAVD#327) where the
// window it replaces was: the emulator does not remember its window's place (emulator-user.ini keeps window.x/y at 100),
// so the boot screen gives it. What the emulator does with a new window (measured, 0.44.0):
//
//   - It shows the window at the middle of the screen, then about 0.1 s later moves it to window.x/y (100, 100): a place
//     given at the first sight can be undone by its own move.
//   - A new window always starts landscape (854x512 at 720p); a portrait instance turns some 15 s later, when the guest
//     reports its rotation, keeping the window's middle. A portrait size given to the landscape window makes it "lead":
//     the guest screen is fitted into it, and the turn then comes out smaller (270x512) and somewhere else.
//
// So, for a while after the new window shows: while its shape (landscape or portrait) is not the old one's, its middle is
// put on the old window's middle at its own size (the turn, which keeps the middle, then lands on the old place); once
// the shapes agree, it is given the old place and size. It is put again whenever it is not there (the emulator's own
// moves), until it has been seen there for a while or the while is up; after that it is never moved again. The window
// takes no input meanwhile (the boot screen's keeper disables it), so no drag of the user's is undone.
const (
	placeRetry   = 250 * time.Millisecond // a move is asynchronous: the next one only after this
	placeSteady  = time.Second            // seen at the place this long (and placeHits looks): done
	placeHits    = 3
	placeSettle  = 3 * time.Second  // after the shapes agree: done at the latest after this, wherever the window is
	placeTurnCap = 60 * time.Second // the shapes never agree (the guest stays turned): done after this
	placeMoves   = 12               // the most moves for one window, whatever happens
	// placeTitleBand is the top band of a window that holds its title bar (the emulator draws its own, 32 px at 100 %):
	// at least placeTitleGrip x placeTitleBand of it must be on a display's work area for the place to be given.
	placeTitleBand = 24
	placeTitleGrip = 48
)

// bootPlace is the placing of one replacement window.
type bootPlace struct {
	owner    qemuID
	target   win.Rect // the old window's frame
	seen     time.Time
	agreed   time.Time // since when its shape is the target's (zero: it is not)
	at       win.Rect  // the place it was last seen at
	atSince  time.Time // since when it is at that place (zero: it is not at its place)
	hits     int
	lastMove time.Time
	moves    int
	done     bool
}

func newBootPlace(owner qemuID, target win.Rect) *bootPlace {
	return &bootPlace{owner: owner, target: target}
}

// wide: the rectangle is landscape (a square counts as landscape, as the emulator's does).
func wide(r win.Rect) bool { return r.Width() >= r.Height() }

// titleOnScreen: enough of the top band of r is on one of the work areas to take the window by its title bar. No work
// areas known: true (nothing to judge by).
func titleOnScreen(r win.Rect, work []win.Rect) bool {
	if len(work) == 0 {
		return true
	}
	band := win.Rect{Left: r.Left, Top: r.Top, Right: r.Right, Bottom: r.Top + placeTitleBand}
	for _, w := range work {
		x := min(band.Right, w.Right) - max(band.Left, w.Left)
		y := min(band.Bottom, w.Bottom) - max(band.Top, w.Top)
		if x >= placeTitleGrip && y >= placeTitleBand/2 {
			return true
		}
	}
	return false
}

// goal is where the window at frame is to go: the target when the shapes agree (sized: true), else the window's own
// size with its middle on the target's middle (or its top left corner on the target's, when the middle puts the title
// bar off the screen).
func (p *bootPlace) goal(frame win.Rect, work []win.Rect) (to win.Rect, sized bool) {
	if wide(frame) == wide(p.target) {
		return p.target, true
	}
	w, h := int32(frame.Width()), int32(frame.Height())
	cx, cy := (p.target.Left+p.target.Right)/2, (p.target.Top+p.target.Bottom)/2
	to = win.Rect{Left: cx - w/2, Top: cy - h/2, Right: cx - w/2 + w, Bottom: cy - h/2 + h}
	if !titleOnScreen(to, work) {
		to = win.Rect{Left: p.target.Left, Top: p.target.Top, Right: p.target.Left + w, Bottom: p.target.Top + h}
	}
	return to, false
}

// next is what to do with the window, seen visible at frame now: move it to `to` (with to's size when sized) when move
// is set. Once done it says nothing any more, and the window is the caller's to follow.
func (p *bootPlace) next(now time.Time, frame win.Rect, work []win.Rect) (to win.Rect, sized, move bool) {
	if p.done {
		return win.Rect{}, false, false
	}
	if p.seen.IsZero() {
		p.seen = now
		if !titleOnScreen(p.target, work) { // the old place is off every display now: the emulator's own place stays
			p.done = true
			return win.Rect{}, false, false
		}
	}
	agree := wide(frame) == wide(p.target)
	if !agree {
		p.agreed = time.Time{}
	} else if p.agreed.IsZero() {
		p.agreed = now
	}
	to, sized = p.goal(frame, work)
	if frame == to {
		if p.atSince.IsZero() || p.at != to {
			p.at, p.atSince, p.hits = to, now, 0
		}
		p.hits++
		if agree && p.hits >= placeHits && now.Sub(p.atSince) >= placeSteady {
			p.done = true
		}
	} else {
		p.atSince, p.hits = time.Time{}, 0
	}
	switch {
	case p.done:
	case agree && now.Sub(p.agreed) >= placeSettle, !agree && now.Sub(p.seen) >= placeTurnCap, p.moves >= placeMoves:
		p.done = true
	case frame != to && now.Sub(p.lastMove) >= placeRetry:
		p.lastMove = now
		p.moves++
		return to, sized, true
	}
	return win.Rect{}, false, false
}
