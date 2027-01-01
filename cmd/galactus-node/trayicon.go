package main

import (
	"bytes"
	le "encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// drawIcon draws the head of the app mark (internal/web/ui/static/icons/tab.svg:
// Barack Obama with a grin) without its background, small enough to be read at
// 16 pixels. A template image is black with transparency only, which macOS
// recolours to suit the menu bar: a line drawing, never a filled face.
func drawIcon(size int, state trayState, template bool) *image.NRGBA {
	skin, ear, hair := color.NRGBA{0xbd, 0x86, 0x5a, 255}, color.NRGBA{0xa0, 0x6b, 0x45, 255}, color.NRGBA{0x3a, 0x35, 0x36, 255}
	eye, teeth, busy := color.NRGBA{0x2b, 0x18, 0x10, 255}, color.NRGBA{255, 255, 255, 255}, color.NRGBA{0xff, 0xc8, 0x61, 255}
	if state == trayOff {
		skin, ear, hair = color.NRGBA{0xa4, 0xa4, 0xac, 255}, color.NRGBA{0x8a, 0x8a, 0x94, 255}, color.NRGBA{0x5c, 0x5c, 0x66, 255}
		eye = hair
	}
	if template {
		a := uint8(255)
		if state == trayOff {
			a = 110
		}
		skin = color.NRGBA{0, 0, 0, a}
		ear, hair, busy, eye = skin, skin, skin, skin
	}
	// at gives the colour at a point of the unit square, or false outside.
	at := func(x, y float64) (color.NRGBA, bool) {
		x, y = x-0.5, y-0.5
		if state == trayBusy {
			// A ball in the corner, with a gap around it.
			switch d := math.Hypot(x-0.34, y+0.34); {
			case d < 0.13:
				return busy, true
			case d < 0.18:
				return color.NRGBA{}, false
			}
		}
		side := math.Abs(x)
		r := math.Hypot(x/0.34, y/0.47)
		if r >= 1 {
			e := math.Hypot((side-0.36)/0.09, (y+0.01)/0.13)
			return ear, e < 1 && (!template || e > 0.5)
		}
		// The hair comes down at the temples.
		if y < -0.23+1.3*max(0, side-0.2) {
			return hair, true
		}
		if math.Hypot(side-0.13, y+0.05) < 0.045 {
			return eye, true
		}
		smile := math.Sqrt(max(0, 1-side/0.16*side/0.16)) // 1 in the middle, 0 at the corners
		if template {
			return skin, r > 0.86 || side < 0.16 && math.Abs(y-0.13-0.11*smile) < 0.03
		}
		if side < 0.16 && y > 0.14 && y < 0.14+0.13*smile {
			return teeth, true
		}
		return skin, true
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
