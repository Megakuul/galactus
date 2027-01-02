package main

import (
	"bytes"
	_ "embed"
	le "encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// trayPhoto is the head of the app mark in a circle, from tools/photos.py.
//
//go:embed tray.png
var trayPhoto []byte

// drawIcon scales the photograph down. Without a connection it is grey and
// pale; while jobs run there is a ball in the corner, with a gap around it.
func drawIcon(size int, state trayState) *image.NRGBA {
	photo, err := png.Decode(bytes.NewReader(trayPhoto))
	if err != nil {
		panic(err) // it is part of the program
	}
	side := float64(photo.Bounds().Dx())
	const n = 6 // samples per pixel and direction
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for py := range size {
		for px := range size {
			var r, g, b, a uint32 // premultiplied, as RGBA() gives them, in 8 bits
			for i := range n * n {
				x := (float64(px) + (float64(i%n)+0.5)/n) / float64(size)
				y := (float64(py) + (float64(i/n)+0.5)/n) / float64(size)
				var c color.Color = photo.At(int(x*side), int(y*side))
				if state == trayBusy {
					switch d := math.Hypot(x-0.82, y-0.18); {
					case d < 0.15:
						c = color.NRGBA{0xff, 0xb0, 0x20, 255}
					case d < 0.21:
						c = color.Transparent
					}
				}
				cr, cg, cb, ca := c.RGBA()
				r, g, b, a = r+cr>>8, g+cg>>8, b+cb>>8, a+ca>>8
			}
			if a == 0 {
				continue
			}
			c := color.NRGBA{uint8(r * 255 / a), uint8(g * 255 / a), uint8(b * 255 / a), uint8(a / (n * n))}
			if state == trayOff {
				y := color.GrayModel.Convert(color.NRGBA{c.R, c.G, c.B, 255}).(color.Gray).Y
				c = color.NRGBA{y, y, y, uint8(int(c.A) * 6 / 10)}
			}
			img.SetNRGBA(px, py, c)
		}
	}
	return img
}

func iconPNG(size int, state trayState) []byte {
	var b bytes.Buffer
	png.Encode(&b, drawIcon(size, state)) // cannot fail into memory
	return b.Bytes()
}

// iconICO is the same as a Windows icon with one 32-bit image.
func iconICO(size int, state trayState) []byte {
	img := drawIcon(size, state)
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
