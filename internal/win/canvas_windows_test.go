//go:build windows

package win

import (
	"image"
	"image/color"
	"image/draw"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A picture that cannot go on the frame says so (the caller paints the background instead) and is reported with the sizes.
func TestCanvasImageFalseReported(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var got []GDIFailure
	rep := &gdiReporter{limit: failureLimiter{every: time.Minute}, report: func(f GDIFailure) { got = append(got, f) }}
	cv := memCanvas(t, rep, 4, 4)
	defer cv.release()
	if !cv.Image(image.NewRGBA(image.Rect(0, 0, 4, 4))) {
		t.Fatal("a 4x4 picture did not go on a 4x4 frame")
	}
	if cv.Image(image.NewRGBA(image.Rectangle{})) {
		t.Fatal("an empty picture went on")
	}
	if len(got) != 1 || got[0].Op != "Image" || !strings.HasPrefix(got[0].Detail, "源 0x0") || !strings.Contains(got[0].Detail, "画布 4x4，第 2 帧") {
		t.Fatalf("reported %+v, want one Image failure with the sizes and the frame", got)
	}
	var none Canvas
	if none.Image(image.NewRGBA(image.Rect(0, 0, 1, 1))) {
		t.Error("a canvas with no frame took a picture")
	}
}

// A canvas only in memory (no window): a DIB section in a DC compatible with the screen.
func memCanvas(t *testing.T, rep *gdiReporter, w, h int) *Canvas {
	t.Helper()
	cv := &Canvas{gdi: rep}
	if !cv.ensure(0, w, h) {
		t.Fatalf("no %dx%d canvas", w, h)
	}
	t.Cleanup(cv.release)
	return cv
}

func uniform(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

// Text drawn with GDI on one frame is gone when the next frame's picture is put on the canvas: the picture rewrites every
// pixel, after GDI has finished the text (ModAVD/ModAVD#472: text of frame after frame piled up on a black canvas).
func TestCanvasPictureCoversTheLastFramesText(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const w, h = 160, 48
	var got []GDIFailure
	rep := &gdiReporter{limit: failureLimiter{every: time.Minute}, report: func(f GDIFailure) { got = append(got, f) }}
	cv := memCanvas(t, rep, w, h)
	bg := color.RGBA{R: 0x25, G: 0x19, B: 0x15, A: 255}
	bgPx := [4]byte{bg.B, bg.G, bg.R, 255}

	cv.Image(uniform(w, h, bg))
	cv.Text("100% 正在开机", Rect{Right: w, Bottom: h}, 20, 0xFFFFFF, true)
	px := cv.pixels()
	text := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if bgraAt(px, w, x, y) != bgPx {
				text++
			}
		}
	}
	if text == 0 {
		t.Fatal("the text did not reach the canvas")
	}
	cv.Image(uniform(w, h, bg))
	px = cv.pixels()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if p := bgraAt(px, w, x, y); p != bgPx {
				t.Fatalf("(%d,%d) = %v after the next picture, want the background %v", x, y, p, bgPx)
			}
		}
	}
	cv.FillRect(Rect{Left: 10, Top: 5, Right: 20, Bottom: 7}, 0x102030)
	if p := bgraAt(cv.pixels(), w, 15, 6); p != [4]byte{0x30, 0x20, 0x10, 255} {
		t.Errorf("filled pixel %v", p)
	}
	if len(got) != 0 {
		t.Errorf("failures reported: %+v", got)
	}
}

// A frame that cannot be made is reported (once a minute, with the count), and a canvas that failed is made anew.
func TestCanvasReportsFailuresAndRebuilds(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var got []GDIFailure
	rep := &gdiReporter{limit: failureLimiter{every: time.Minute}, report: func(f GDIFailure) { got = append(got, f) }}
	cv := &Canvas{gdi: rep}
	defer cv.release()
	const huge = 1 << 20 // 4 TB of pixels: no DIB section
	for range 3 {
		if cv.ensure(0, huge, huge) {
			t.Fatal("a 4 TB canvas was made")
		}
	}
	if len(got) != 1 || got[0].Op != "CreateDIBSection" || got[0].Count != 1 || !strings.HasPrefix(got[0].Detail, "画布 1048576x1048576，第 0 帧，GDI 对象 ") {
		t.Fatalf("reported %+v, want one CreateDIBSection failure", got)
	}
	if total, _ := rep.limit.note("CreateDIBSection", time.Now()); total != 4 {
		t.Errorf("counted %d failures, want 3 before this one", total-1)
	}

	if !cv.ensure(0, 8, 8) {
		t.Fatal("no 8x8 canvas")
	}
	first := cv.bmp
	if !cv.ensure(0, 8, 8) || cv.bmp != first {
		t.Fatal("a healthy canvas was made anew")
	}
	cv.fail("BitBlt", 0)
	if !cv.ensure(0, 8, 8) || cv.stale || cv.dc == 0 || cv.bits == nil {
		t.Fatal("the canvas was not made anew after a failure")
	}
	cv.Fill(0xABCDEF)
	if p := bgraAt(cv.pixels(), 8, 7, 7); p != [4]byte{0xEF, 0xCD, 0xAB, 255} {
		t.Errorf("pixel of the new canvas %v", p)
	}
}
