package win

import (
	"image"
	"image/color"
	"testing"
	"time"
)

func bgraAt(px []byte, w, x, y int) [4]byte {
	k := (y*w + x) * 4
	return [4]byte{px[k], px[k+1], px[k+2], px[k+3]}
}

func TestCopyRGBAToBGRASameSize(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.SetRGBA(0, 0, color.RGBA{R: 0x25, G: 0x19, B: 0x15, A: 255})
	img.SetRGBA(2, 1, color.RGBA{R: 1, G: 2, B: 3, A: 0}) // the alpha of the picture is not kept: the frame is opaque
	dst := make([]byte, 3*2*4)
	for k := range dst {
		dst[k] = 0xEE // what an earlier frame left
	}
	copyRGBAToBGRA(dst, 3, 2, img)
	if got := bgraAt(dst, 3, 0, 0); got != [4]byte{0x15, 0x19, 0x25, 255} {
		t.Errorf("(0,0) = %v", got)
	}
	if got := bgraAt(dst, 3, 2, 1); got != [4]byte{3, 2, 1, 255} {
		t.Errorf("(2,1) = %v", got)
	}
	if got := bgraAt(dst, 3, 1, 1); got != [4]byte{0, 0, 0, 255} {
		t.Errorf("(1,1) = %v, want the picture's black (every pixel is written)", got)
	}
}

// A sub-image (its Pix starts elsewhere and its Stride is wider than a row) is read row by row.
func TestCopyRGBAToBGRASubImage(t *testing.T) {
	big := image.NewRGBA(image.Rect(0, 0, 5, 4))
	big.SetRGBA(2, 1, color.RGBA{R: 9, G: 8, B: 7, A: 255})
	big.SetRGBA(3, 2, color.RGBA{R: 6, G: 5, B: 4, A: 255})
	sub := big.SubImage(image.Rect(2, 1, 4, 3)).(*image.RGBA)
	dst := make([]byte, 2*2*4)
	copyRGBAToBGRA(dst, 2, 2, sub)
	if got := bgraAt(dst, 2, 0, 0); got != [4]byte{7, 8, 9, 255} {
		t.Errorf("(0,0) = %v", got)
	}
	if got := bgraAt(dst, 2, 1, 1); got != [4]byte{4, 5, 6, 255} {
		t.Errorf("(1,1) = %v", got)
	}
}

// A picture of another size is scaled to the frame, and still covers all of it.
func TestCopyRGBAToBGRAScales(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 1))
	img.SetRGBA(0, 0, color.RGBA{R: 10, A: 255})
	img.SetRGBA(1, 0, color.RGBA{B: 20, A: 255})
	dst := make([]byte, 4*2*4)
	copyRGBAToBGRA(dst, 4, 2, img)
	for y := 0; y < 2; y++ {
		for x := 0; x < 4; x++ {
			want := [4]byte{0, 0, 10, 255}
			if x >= 2 {
				want = [4]byte{20, 0, 0, 255}
			}
			if got := bgraAt(dst, 4, x, y); got != want {
				t.Errorf("(%d,%d) = %v, want %v", x, y, got, want)
			}
		}
	}
}

func TestCopyRGBAToBGRAShortFrame(t *testing.T) {
	dst := make([]byte, 4)
	short := image.NewRGBA(image.Rect(0, 0, 2, 2))
	short.Pix = short.Pix[:8] // the bounds say 2x2, the pixels hold one row
	for name, ok := range map[string]bool{
		"frame too short":  copyRGBAToBGRA(dst, 2, 2, image.NewRGBA(image.Rect(0, 0, 2, 2))), // must not write past dst
		"nil image":        copyRGBAToBGRA(dst, 1, 1, nil),
		"empty image":      copyRGBAToBGRA(dst, 1, 1, image.NewRGBA(image.Rectangle{})),
		"pixels too short": copyRGBAToBGRA(dst, 1, 1, short),
	} {
		if ok {
			t.Errorf("%s: copied, want false", name)
		}
	}
	if dst[0] != 0 || dst[1] != 0 || dst[2] != 0 || dst[3] != 0 {
		t.Errorf("dst = %v, want untouched", dst)
	}
	if !copyRGBAToBGRA(dst, 1, 1, image.NewRGBA(image.Rect(0, 0, 1, 1))) {
		t.Error("1x1 into 1x1: false, want true")
	}
}

func TestFillBGRAClips(t *testing.T) {
	const w, h = 5, 3
	dst := make([]byte, w*h*4)
	fillBGRA(dst, w, h, 3, -2, 9, 2, 0x20212D)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			want := [4]byte{}
			if x >= 3 && y < 2 {
				want = [4]byte{0x2D, 0x21, 0x20, 255}
			}
			if got := bgraAt(dst, w, x, y); got != want {
				t.Errorf("(%d,%d) = %v, want %v", x, y, got, want)
			}
		}
	}
	fillBGRA(dst, w, h, 4, 0, 2, 3, 0xFFFFFF) // empty: nothing
	fillBGRA(dst, w, h, 0, 0, w, h, 0x010203)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if got := bgraAt(dst, w, x, y); got != [4]byte{3, 2, 1, 255} {
				t.Fatalf("(%d,%d) = %v after a fill of the whole frame", x, y, got)
			}
		}
	}
}

func TestFailureLimiter(t *testing.T) {
	l := failureLimiter{every: time.Minute}
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	steps := []struct {
		kind   string
		at     time.Duration
		total  int
		report bool
	}{
		{"BitBlt", 0, 1, true},                  // the first is reported at once
		{"BitBlt", time.Second, 2, false},       // then not again within the minute
		{"DrawTextW", 2 * time.Second, 1, true}, // another kind has its own count and minute
		{"BitBlt", 59 * time.Second, 3, false},
		{"BitBlt", 60 * time.Second, 4, true}, // a minute after the last report: reported, with all of them
		{"BitBlt", 90 * time.Second, 5, false},
		{"DrawTextW", 30 * time.Second, 2, false},
		{"BitBlt", 121 * time.Second, 6, true},
	}
	for i, s := range steps {
		total, report := l.note(s.kind, t0.Add(s.at))
		if total != s.total || report != s.report {
			t.Errorf("step %d (%s at %v): total %d report %v, want %d %v", i, s.kind, s.at, total, report, s.total, s.report)
		}
	}
}
