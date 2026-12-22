package screencast

import "image"

// channel offsets of red and blue for an ffmpeg pixel format name.
func rgbOffsets(pixFmt string) (r, b int) {
	if pixFmt == "rgba" || pixFmt == "rgb0" {
		return 0, 2
	}
	return 2, 0
}

// toRGBA copies a frame into an opaque image.
func toRGBA(f rawFrame) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, f.width, f.height))
	ro, bo := rgbOffsets(f.pixFmt)
	for y := 0; y < f.height; y++ {
		src := f.data[y*f.stride : y*f.stride+f.width*4]
		dst := img.Pix[y*img.Stride : y*img.Stride+f.width*4]
		for x := 0; x < len(src); x += 4 {
			dst[x], dst[x+1], dst[x+2], dst[x+3] = src[x+ro], src[x+1], src[x+bo], 0xff
		}
	}
	return img
}

// toYCbCr converts a frame to 4:2:0 YCbCr of w x h for the JPEG encoder,
// which takes that format without converting again. It scales by picking
// the nearest pixel: this is the fallback stream, and anything better
// would cost more than the encoding itself. dst is reused between calls.
func toYCbCr(f rawFrame, w, h int, dst *image.YCbCr) {
	cw, ch := (w+1)/2, (h+1)/2
	if dst.Rect.Dx() != w || dst.Rect.Dy() != h {
		*dst = image.YCbCr{
			Y: make([]byte, w*h), Cb: make([]byte, cw*ch), Cr: make([]byte, cw*ch),
			YStride: w, CStride: cw, SubsampleRatio: image.YCbCrSubsampleRatio420,
			Rect: image.Rect(0, 0, w, h),
		}
	}
	ro, bo := rgbOffsets(f.pixFmt)
	// Source column of every destination column, as a byte offset.
	xs := make([]int, w)
	for x := range xs {
		xs[x] = (x * f.width / w) * 4
	}
	for y := 0; y < h; y++ {
		src := f.data[(y*f.height/h)*f.stride:]
		yrow := dst.Y[y*w : (y+1)*w]
		chroma := y%2 == 0
		crow := (y / 2) * cw
		for x, sx := range xs {
			r, g, b := int32(src[sx+ro]), int32(src[sx+1]), int32(src[sx+bo])
			// JFIF (full range BT.601), as image/color does it.
			yrow[x] = uint8((19595*r + 38470*g + 7471*b + 1<<15) >> 16)
			if chroma && x%2 == 0 {
				dst.Cb[crow+x/2] = clip8((-11056*r - 21712*g + 32768*b + 257<<15) >> 16)
				dst.Cr[crow+x/2] = clip8((32768*r - 27440*g - 5328*b + 257<<15) >> 16)
			}
		}
	}
}

func clip8(v int32) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// flipRows turns a picture that was delivered bottom row first the right
// way up, in place.
func flipRows(data []byte, stride, height int) {
	tmp := make([]byte, stride)
	for y := 0; y < height/2; y++ {
		a := data[y*stride : (y+1)*stride]
		b := data[(height-1-y)*stride : (height-y)*stride]
		copy(tmp, a)
		copy(a, b)
		copy(b, tmp)
	}
}
