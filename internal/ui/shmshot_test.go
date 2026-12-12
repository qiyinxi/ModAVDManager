package ui

import (
	"bytes"
	"image/color"
	"image/png"
	"testing"
)

func TestSharedFramePNG(t *testing.T) {
	f := sharedFrame{
		pixels: []byte{
			40, 20, 1, 0, 40, 20, 2, 0, 40, 20, 3, 0, 99, 99, 99, 99,
			40, 20, 4, 7, 40, 20, 5, 7, 40, 20, 6, 7, 99, 99, 99, 99,
		},
		width: 3, height: 2, stride: 16,
	}
	for _, tc := range []struct {
		name          string
		rotation      displayRotation
		width, height int
		red           []byte
	}{
		{"natural", rotation0, 3, 2, []byte{1, 2, 3, 4, 5, 6}},
		{"counterclockwise", rotation90, 2, 3, []byte{3, 6, 2, 5, 1, 4}},
		{"upside down", rotation180, 3, 2, []byte{6, 5, 4, 3, 2, 1}},
		{"clockwise", rotation270, 2, 3, []byte{4, 1, 5, 2, 6, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := f.png(tc.rotation)
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if img.Bounds().Dx() != tc.width || img.Bounds().Dy() != tc.height {
				t.Fatalf("bounds %v", img.Bounds())
			}
			for i, r := range tc.red {
				x, y := i%tc.width, i/tc.width
				want := color.RGBA{R: r, G: 20, B: 40, A: 255}
				if got := color.RGBAModel.Convert(img.At(x, y)); got != want {
					t.Errorf("(%d,%d) = %v, want %v", x, y, got, want)
				}
			}
		})
	}
	for _, bad := range []sharedFrame{
		{pixels: f.pixels, width: 0, height: 2, stride: 16},
		{pixels: f.pixels, width: 3, height: 2, stride: 11},
		{pixels: f.pixels[:31], width: 3, height: 2, stride: 16},
	} {
		if _, err := bad.png(rotation0); err == nil {
			t.Errorf("accepted dimensions %dx%d with stride %d and %d bytes", bad.width, bad.height, bad.stride, len(bad.pixels))
		}
	}
}
