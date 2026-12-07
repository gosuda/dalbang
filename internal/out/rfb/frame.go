package rfb

import (
	"fmt"
	"image"
	"math"
	"sync"
)

// frame is the desktop picture: the reader goroutine paints it and any
// goroutine may snapshot it.
type frame struct {
	mu sync.Mutex
	// +checklocks:mu
	img *image.RGBA
}

// maxPixels caps the desktop: 8K UHD, 7680x4320, fits.
const maxPixels = 1 << 25

func validSize(w, h int) bool {
	return w >= 1 && h >= 1 && w <= math.MaxUint16 && h <= math.MaxUint16 && int64(w)*int64(h) <= maxPixels
}

// reset replaces the picture with an opaque black one. The cap on the size
// keeps a hostile server from making the client allocate without bound.
func (f *frame) reset(w, h int) error {
	if !validSize(w, h) {
		return fmt.Errorf("%w: desktop of %dx%d", ErrProtocol, w, h)
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 0xff
	}

	f.mu.Lock()
	f.img = img
	f.mu.Unlock()

	return nil
}

func (f *frame) bounds() image.Rectangle {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.img.Rect
}

func (f *frame) snapshot() *image.RGBA {
	f.mu.Lock()
	defer f.mu.Unlock()

	img := image.NewRGBA(f.img.Rect)
	copy(img.Pix, f.img.Pix)

	return img
}

// paint runs fn on the picture with the lock held, so a snapshot never sees
// half a rectangle. fn must not wait for the network.
func (f *frame) paint(fn func(img *image.RGBA) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	return fn(f.img)
}

// blitRaw copies Raw pixel data (R, G, B, unused per pixel) into r and makes
// the pixels opaque.
func blitRaw(dst *image.RGBA, r image.Rectangle, src []byte) {
	rowBytes := r.Dx() * 4

	for y := range r.Dy() {
		row := dst.Pix[dst.PixOffset(r.Min.X, r.Min.Y+y):][:rowBytes]
		copy(row, src[y*rowBytes:])

		for i := 3; i < len(row); i += 4 {
			row[i] = 0xff
		}
	}
}

// copyWithin moves the pixels that start at from into r. Rows run in the
// order that never overwrites a source row still to be read.
func copyWithin(img *image.RGBA, r image.Rectangle, from image.Point) {
	rowBytes := r.Dx() * 4
	rows := r.Dy()

	for i := range rows {
		y := i
		if from.Y < r.Min.Y {
			y = rows - 1 - i
		}

		dst := img.Pix[img.PixOffset(r.Min.X, r.Min.Y+y):][:rowBytes]
		src := img.Pix[img.PixOffset(from.X, from.Y+y):][:rowBytes]
		copy(dst, src)
	}
}
