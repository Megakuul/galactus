package main

import (
	"bytes"
	le "encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// drawIcon draws the Galactus mark (internal/web/ui/static/icons/icon.svg:
// a ring, a slit and one body on the ring) without its background, small
// enough to be read at 16 pixels. A template image is black with
// transparency only, which macOS recolours to suit the menu bar.
func drawIcon(size int, state trayState, template bool) *image.NRGBA {
	ring, slit, body := color.NRGBA{0x9b, 0x6c, 0xff, 255}, color.NRGBA{0xff, 0xb3, 0xe0, 255}, color.NRGBA{0xff, 0xd2, 0x7a, 255}
	if state == trayOff {
		grey := color.NRGBA{0x8a, 0x8a, 0x94, 255}
		ring, slit, body = grey, grey, grey
	}
	if template {
		a := uint8(255)
		if state == trayOff {
			a = 110
		}
		ring = color.NRGBA{0, 0, 0, a}
		slit, body = ring, ring
	}
	// at gives the colour at a point of the unit square, or false outside.
	at := func(x, y float64) (color.NRGBA, bool) {
		x, y = x-0.5, y-0.5
		if state == trayBusy {
			// One body on the ring, with a gap around it.
			switch d := math.Hypot(x-0.29, y+0.29); {
			case d < 0.13:
				return body, true
			case d < 0.19:
				return color.NRGBA{}, false
			}
		}
		if r := math.Hypot(x, y); r > 0.35 && r < 0.46 {
			return ring, true
		}
		if h := y / 0.27; math.Abs(h) < 1 && math.Abs(x) < 0.09*(1-h*h) {
			return slit, true
		}
		return color.NRGBA{}, false
	}
	const n = 6 // samples per pixel and direction
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for py := range size {
		for px := range size {
			var r, g, b, a, hits int
			for i := range n * n {
				x := (float64(px) + (float64(i%n)+0.5)/n) / float64(size)
				y := (float64(py) + (float64(i/n)+0.5)/n) / float64(size)
				if c, ok := at(x, y); ok {
					r, g, b, a, hits = r+int(c.R), g+int(c.G), b+int(c.B), a+int(c.A), hits+1
				}
			}
			if hits > 0 {
				img.SetNRGBA(px, py, color.NRGBA{uint8(r / hits), uint8(g / hits), uint8(b / hits), uint8(a / (n * n))})
			}
		}
	}
	return img
}

func iconPNG(size int, state trayState, template bool) []byte {
	var b bytes.Buffer
	png.Encode(&b, drawIcon(size, state, template)) // cannot fail into memory
	return b.Bytes()
}

// iconICO is the same as a Windows icon with one 32-bit image.
func iconICO(size int, state trayState) []byte {
	img := drawIcon(size, state, false)
	mask := (size + 31) / 32 * 4 * size // unused beside an alpha channel, but required
	var b bytes.Buffer
	put := func(v ...any) {
		for _, x := range v {
			le.Write(&b, le.LittleEndian, x)
		}
	}
	put(uint16(0), uint16(1), uint16(1)) // one icon
	put(uint8(size), uint8(size), uint8(0), uint8(0), uint16(1), uint16(32), uint32(40+size*size*4+mask), uint32(22))
	put(uint32(40), int32(size), int32(2*size), uint16(1), uint16(32), uint32(0), uint32(size*size*4+mask), int32(0), int32(0), uint32(0), uint32(0))
	for y := size - 1; y >= 0; y-- {
		for x := range size {
			c := img.NRGBAAt(x, y)
			b.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}
	b.Write(make([]byte, mask))
	return b.Bytes()
}
