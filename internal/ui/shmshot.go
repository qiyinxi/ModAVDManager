package ui

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"sync"
)

const (
	mxFmtBGRA = 1
	mxFmtRGBA = 3
)

// PNG keeps its compressor and scanline buffers here across thumbnail captures.
type shotEncoderPool struct{ buffers sync.Pool }

func (p *shotEncoderPool) Get() *png.EncoderBuffer {
	if b := p.buffers.Get(); b != nil {
		return b.(*png.EncoderBuffer)
	}
	return nil
}

func (p *shotEncoderPool) Put(b *png.EncoderBuffer) { p.buffers.Put(b) }

var shotEncoder = png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: &shotEncoderPool{}}

type sharedFrame struct {
	pixels                []byte
	width, height, stride int
	number                uint32
	timestamp             uint64
}

func (f sharedFrame) id(angle displayRotation) string {
	if f.timestamp == 0 && f.number == 0 {
		return ""
	}
	return fmt.Sprintf("%x-%x-%x", f.timestamp, f.number, angle)
}

func (f sharedFrame) png(rotation displayRotation) ([]byte, error) {
	if f.width <= 0 || f.height <= 0 || f.stride/4 < f.width || len(f.pixels)/f.stride < f.height {
		return nil, errors.New("shared frame has a bad size")
	}
	w, h := f.width, f.height
	if rotation == rotation90 || rotation == rotation270 {
		w, h = h, w
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	dstOrigin, dstPixelStep, dstRowStep := 0, 4, img.Stride
	switch rotation {
	case rotation0:
	case rotation90:
		dstOrigin, dstPixelStep, dstRowStep = (h-1)*img.Stride, -img.Stride, 4
	case rotation180:
		dstOrigin, dstPixelStep, dstRowStep = (h-1)*img.Stride+(w-1)*4, -4, -img.Stride
	case rotation270:
		dstOrigin, dstPixelStep, dstRowStep = (w-1)*4, img.Stride, -4
	default:
		return nil, errors.New("unknown display rotation")
	}
	for y := 0; y < f.height; y++ {
		src := f.pixels[y*f.stride : y*f.stride+f.width*4]
		pos := dstOrigin + y*dstRowStep
		for x := 0; x < len(src); x += 4 {
			pixel := img.Pix[pos : pos+4]
			pixel[0], pixel[1], pixel[2], pixel[3] = src[x+2], src[x+1], src[x], 0xff
			pos += dstPixelStep
		}
	}
	var b bytes.Buffer
	if err := shotEncoder.Encode(&b, img); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
