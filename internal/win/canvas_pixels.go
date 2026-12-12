package win

import (
	"image"
	"time"
)

// The pixel work of a cover's Canvas (cover_windows.go), kept apart from the GDI calls so it can be tested anywhere. The
// canvas is a top-down 32-bit DIB: every pixel is 4 bytes, blue, green, red and an alpha the screen ignores (written 255).

// copyRGBAToBGRA writes img over the whole of dst, a w×h top-down BGRA frame. An img of another size is scaled to the frame
// (nearest pixel), so every pixel of the frame is written whatever img is. dst shorter than w*h*4, an empty img or one whose
// pixels are shorter than its bounds say: nothing, and false.
func copyRGBAToBGRA(dst []byte, w, h int, img *image.RGBA) bool {
	if img == nil || w <= 0 || h <= 0 || len(dst) < w*h*4 {
		return false
	}
	b := img.Bounds()
	iw, ih := b.Dx(), b.Dy()
	if iw <= 0 || ih <= 0 || len(img.Pix) < img.PixOffset(b.Max.X-1, b.Max.Y-1)+4 {
		return false
	}
	for y := 0; y < h; y++ {
		src := img.Pix[img.PixOffset(b.Min.X, b.Min.Y+y*ih/h):]
		row := dst[y*w*4 : (y+1)*w*4]
		if iw == w {
			for k := 0; k < len(row); k += 4 {
				row[k], row[k+1], row[k+2], row[k+3] = src[k+2], src[k+1], src[k], 255
			}
			continue
		}
		for x := 0; x < w; x++ {
			s := src[x*iw/w*4:]
			row[x*4], row[x*4+1], row[x*4+2], row[x*4+3] = s[2], s[1], s[0], 255
		}
	}
	return true
}

// fillBGRA paints the rectangle [x0, x1) × [y0, y1), clipped to the frame, of dst (a w×h top-down BGRA frame) in the colour
// rgb (0xRRGGBB).
func fillBGRA(dst []byte, w, h int, x0, y0, x1, y1 int, rgb uint32) {
	if w <= 0 || h <= 0 || len(dst) < w*h*4 {
		return
	}
	x0, y0, x1, y1 = max(x0, 0), max(y0, 0), min(x1, w), min(y1, h)
	if x0 >= x1 || y0 >= y1 {
		return
	}
	px := [4]byte{byte(rgb), byte(rgb >> 8), byte(rgb >> 16), 255}
	for y := y0; y < y1; y++ {
		row := dst[(y*w+x0)*4 : (y*w+x1)*4]
		copy(row, px[:])
		for n := 4; n < len(row); n *= 2 { // doubling copies: the row fills in log steps
			copy(row[n:], row[:n])
		}
	}
}

// failureLimiter keeps a failure that repeats from filling the log: of each kind, the first is reported, then at most one
// every interval, each with how many of that kind there have been so far.
type failureLimiter struct {
	every time.Duration
	kinds map[string]*failureTally
}

type failureTally struct {
	total    int
	reported time.Time // when one of this kind was last reported
}

// note counts one failure of kind at now: total is how many of that kind there have been (this one included), report
// whether this one is to be written down.
func (l *failureLimiter) note(kind string, now time.Time) (total int, report bool) {
	if l.kinds == nil {
		l.kinds = map[string]*failureTally{}
	}
	t := l.kinds[kind]
	if t == nil {
		t = &failureTally{}
		l.kinds[kind] = t
	}
	t.total++
	if t.total > 1 && now.Sub(t.reported) < l.every {
		return t.total, false
	}
	t.reported = now
	return t.total, true
}
