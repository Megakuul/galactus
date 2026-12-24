package project

import (
	"bytes"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"sync"
)

const (
	// iconShrinkBytes is the size from which a raster is scaled down, and
	// iconEdge the longer edge it is scaled to.
	iconShrinkBytes = 64 << 10
	iconEdge        = 256
	// iconMaxPixels bounds what is decoded: a small file can claim any size.
	iconMaxPixels = 4096 * 4096
)

// shrinkable are the formats the standard library decodes.
var shrinkable = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true}

// shrinkMu lets one image be decoded at a time, which bounds the memory.
var shrinkMu sync.Mutex

// shrinkIcon returns a large PNG, JPEG or GIF as a PNG of at most iconEdge
// pixels, and anything else, also what cannot be decoded, as it is.
func shrinkIcon(data []byte) []byte {
	if len(data) <= iconShrinkBytes {
		return data
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > iconMaxPixels/cfg.Height {
		return data
	}
	shrinkMu.Lock()
	defer shrinkMu.Unlock()
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data
	}
	var buf bytes.Buffer
	if png.Encode(&buf, scaleDown(img, iconEdge)) != nil || buf.Len() >= len(data) {
		return data
	}
	return buf.Bytes()
}

// scaleDown averages the pixels that fall into each new one. The colours are
// weighted by their opacity, so transparent edges do not turn dark.
func scaleDown(img image.Image, edge int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	long := max(w, h)
	if long <= edge {
		return img
	}
	nw, nh := max(1, w*edge/long), max(1, h*edge/long)
	out := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	for y := range nh {
		y0, y1 := y*h/nh, (y+1)*h/nh
		for x := range nw {
			x0, x1 := x*w/nw, (x+1)*w/nw
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					// Premultiplied, 16 bits each.
					pr, pg, pb, pa := img.At(b.Min.X+sx, b.Min.Y+sy).RGBA()
					r, g, bl, a, n = r+uint64(pr), g+uint64(pg), bl+uint64(pb), a+uint64(pa), n+1
				}
			}
			if a == 0 {
				continue
			}
			out.SetNRGBA(x, y, color.NRGBA{
				R: uint8(r * 255 / a), G: uint8(g * 255 / a), B: uint8(bl * 255 / a), A: uint8(a / n >> 8),
			})
		}
	}
	return out
}

// nearSquare reports whether a raster is closer to a square than a
// screenshot is. Formats that are not decoded here count as square.
func nearSquare(data []byte) bool {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return true
	}
	return 5*max(cfg.Width, cfg.Height) <= 6*min(cfg.Width, cfg.Height)
}
