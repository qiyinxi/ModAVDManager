//go:build windows

package win

import (
	"fmt"
	"sync/atomic"
	"time"
	"unsafe"

	"modavd/internal/theme"
)

// A bridge restart can remove the Qt window before its replacement opens.
// The original title bar includes the instance icon, its title and the actual
// set of buttons for this AVD, in the theme and DPI of the old window.
type bootHeaderSource struct {
	owner                uintptr
	pid                  uint32
	width, height, strip int
}

type bootHeaderFrame struct {
	source bootHeaderSource
	bgra   []byte
}

type bootHeader struct {
	// source, title, retry and bar are owned by the overlay's window thread.
	source bootHeaderSource
	title  string // the window's title (the instance name), for a bar drawn without a capture
	retry  time.Time
	busy   atomic.Bool
	frame  atomic.Pointer[bootHeaderFrame]
	bar    Canvas
}

func (b *bootHeader) remember(owner uintptr, clientInset int32) {
	g := GeometryOf(owner)
	source := bootHeaderSource{
		owner: owner, pid: WindowProcessID(owner), width: g.Frame.Width(), height: g.Frame.Height(),
		strip: int(g.Client.Top - g.Frame.Top + clientInset),
	}
	if !g.Visible || g.Minimized || source.pid == 0 || source.width < 1 || source.width > 16384 ||
		source.strip < 1 || source.strip >= source.height || source.strip > 512 {
		return
	}
	if source != b.source || b.title == "" {
		if t := windowText(procGetWindowTextW, owner); t != "" {
			b.title = t
		}
	}
	if source != b.source {
		b.source = source
		b.retry = time.Time{}
	}
	if f := b.frame.Load(); f != nil && f.source == source {
		return
	}
	if time.Now().Before(b.retry) || !b.busy.CompareAndSwap(false, true) {
		return
	}
	b.retry = time.Now().Add(time.Second)
	// PrintWindow waits for the emulator. A hung window must never hold up
	// input release or create an unbounded queue of waiting captures.
	go func() {
		defer b.busy.Store(false)
		if WindowProcessID(owner) != source.pid {
			return
		}
		pixels, ok := captureWindowBGRA(owner, false, source.width, source.strip)
		if !ok || WindowProcessID(owner) != source.pid {
			return
		}
		g := GeometryOf(owner)
		if !g.Visible || g.Minimized || g.Frame.Width() != source.width || g.Frame.Height() != source.height {
			return
		}
		// A successful PrintWindow can still return a blank GPU surface.
		for i := 4; i < len(pixels); i += 4 {
			if pixels[i] != pixels[0] || pixels[i+1] != pixels[1] || pixels[i+2] != pixels[2] {
				b.frame.Store(&bootHeaderFrame{source: source, bgra: pixels})
				return
			}
		}
	}()
}

// paintWithHeader paints the boot picture under the title bar: the captured one when it fits the cover, else one drawn in
// palette (nil: none is drawn) with the window's title, so the bar does not vanish when there is no capture to show (the
// window was resized, PrintWindow gave a blank surface). False: nothing to put above the picture, the caller paints it
// over the whole cover.
func (b *bootHeader) paintWithHeader(dc uintptr, c *cover, paint func(*Canvas, bool), palette func() theme.Palette) bool {
	f := b.frame.Load()
	if f == nil || f.source != b.source || f.source.width != c.rect.Width() || f.source.height != c.rect.Height() {
		return b.paintDrawnHeader(dc, c, paint, palette)
	}
	w, strip := f.source.width, f.source.strip
	body := c.rect.Height() - strip
	if !c.canvas.ensure(dc, w, body) {
		return false
	}
	paint(&c.canvas, true)
	// Paint the boot picture below the captured strip, just like the cover
	// beside the live title bar. Both thus retain their original dimensions.
	c.canvas.blit(dc, 0, strip)
	bmi := bitmapInfoHeader{Width: int32(w), Height: -int32(strip), Planes: 1, BitCount: 32, Compression: biRGB}
	bmi.Size = uint32(unsafe.Sizeof(bmi))
	// StretchDIBits answers the number of scan lines it copied: 0 (or GDI_ERROR) is a failure.
	clearLastError()
	if n, _, e := procStretchDIBits.Call(dc, 0, 0, uintptr(w), uintptr(strip), 0, 0, uintptr(w), uintptr(strip),
		uintptr(unsafe.Pointer(&f.bgra[0])), uintptr(unsafe.Pointer(&bmi)), dibRGBColors, srcCopy); int32(n) <= 0 {
		c.canvas.gdi.fail("StretchDIBits", errnoOf(e), fmt.Sprintf("标题栏 %dx%d，%s", w, strip, guiObjects()))
	}
	return true
}

// headerLayout places a drawn title bar of height strip like the emulator's lean title bar (lean-title-bar.cpp: 32 px
// high, a 10 px margin, the 16 px icon and 8 px before the title, Qt's 9 pt = 12 px font), scaled to strip: where the
// title starts and how high its letters are.
func headerLayout(strip int) (textLeft, textPx int) {
	return (strip*34 + 16) / 32, max((strip*12+16)/32, 6)
}

func (b *bootHeader) paintDrawnHeader(dc uintptr, c *cover, paint func(*Canvas, bool), palette func() theme.Palette) bool {
	w, h, strip := c.rect.Width(), c.rect.Height(), b.source.strip
	if palette == nil || strip < 1 || w < 1 || strip >= h {
		return false
	}
	body := h - strip
	if !b.bar.ensure(dc, w, strip) || !c.canvas.ensure(dc, w, body) {
		return false
	}
	paint(&c.canvas, true)
	c.canvas.blit(dc, 0, strip)
	p := palette()
	b.bar.Fill(p.Background)
	left, px := headerLayout(strip)
	b.bar.TextAligned(b.title, Rect{Left: int32(left), Right: int32(max(w-left, left)), Bottom: int32(strip)}, px, p.Text, false, true)
	b.bar.blit(dc, 0, 0)
	return true
}
