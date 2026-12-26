package filetext

import (
	"bufio"
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"sync"

	_ "golang.org/x/image/bmp"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const (
	// maxViews is how many pictures of one file are looked at. A large one is
	// cut into several, so that small print stays readable.
	maxViews = 16
	// viewSide is the longer side of what is looked at, in pixels: models
	// make anything larger smaller themselves.
	viewSide = 1568
	// maxTile is how much of a picture's side one view shows at most before
	// it is cut, and maxTiles into how many.
	maxTile  = 2400
	maxTiles = 6
	// maxPixels bounds what is unpacked in memory; a JPEG takes less, unless
	// it is progressive.
	maxPixels     = 40_000_000
	maxPixelsJPEG = 110_000_000
)

// Picture is a JPEG to look at.
type Picture struct {
	Name string
	JPEG []byte
}

// decoding: one large picture in memory at a time.
var decoding sync.Mutex

func isPicture(head []byte) bool {
	_, _, err := image.DecodeConfig(bytes.NewReader(head))
	if err == nil {
		return true
	}
	for _, magic := range []string{"\x89PNG\r\n\x1a\n", "\xff\xd8\xff", "GIF87a", "GIF89a", "BM", "II*\x00", "MM\x00*"} {
		if bytes.HasPrefix(head, []byte(magic)) {
			// Its size stands further back.
			return magic != "BM"
		}
	}
	return len(head) > 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP"
}

func (w *walk) picture(shown, name string, f *os.File) {
	fi, err := f.Stat()
	if err != nil {
		return
	}
	w.look(firstOf(shown, name), f, fi.Size())
}

func (w *walk) look(name string, src io.ReaderAt, size int64) {
	r := func() io.Reader { return io.NewSectionReader(src, 0, size) }
	cfg, format, err := image.DecodeConfig(r())
	if err != nil {
		w.unread(name, "a broken picture")
		return
	}
	if cfg.Width < 40 && cfg.Height < 40 {
		return // an icon holds no sentence
	}
	if w.views >= maxViews || w.ctx.Err() != nil {
		w.more++
		return
	}
	most := maxPixels
	if format == "jpeg" && !progressive(r()) {
		most = maxPixelsJPEG
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > most/cfg.Height {
		w.unread(name, "the picture is too large")
		return
	}
	decoding.Lock()
	defer decoding.Unlock()
	var frames []image.Image
	if format == "gif" {
		frames = gifFrames(r, cfg)
	}
	if len(frames) == 0 {
		img, _, err := image.Decode(r())
		if err != nil {
			w.unread(name, "a broken picture")
			return
		}
		frames = []image.Image{img}
	}
	for _, img := range frames {
		for _, part := range tiles(img.Bounds()) {
			if w.views >= maxViews {
				w.more++
				return
			}
			w.views++
			w.Pictures = append(w.Pictures, Picture{Name: name, JPEG: view(img, part)})
		}
	}
}

// progressive reports whether a JPEG is built up in several passes, for which
// all of it is kept in memory several times over. In doubt it is.
func progressive(src io.Reader) bool {
	r := bufio.NewReader(src)
	if _, err := r.Discard(2); err != nil {
		return true
	}
	for {
		b, err := r.ReadByte()
		if err != nil {
			return true
		}
		if b != 0xff {
			continue
		}
		for b == 0xff {
			if b, err = r.ReadByte(); err != nil {
				return true
			}
		}
		switch {
		case b == 0xc0 || b == 0xc1:
			return false
		case b == 0xc2 || b == 0xd9 || b == 0xda:
			return true
		case b == 0 || b == 1 || b >= 0xd0 && b <= 0xd7:
			continue
		}
		var n [2]byte
		if _, err := io.ReadFull(r, n[:]); err != nil {
			return true
		}
		if _, err := r.Discard(max(0, int(n[0])<<8|int(n[1])-2)); err != nil {
			return true
		}
	}
}

// gifFrames returns up to four moments of an animation, as they are shown.
func gifFrames(r func() io.Reader, cfg image.Config) []image.Image {
	if n := gifCount(r()); n < 2 || cfg.Width*cfg.Height > 100_000_000/n {
		return nil // the first one
	}
	g, err := gif.DecodeAll(r())
	if err != nil || len(g.Image) < 2 {
		return nil
	}
	canvas := image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	var out []image.Image
	n := min(4, len(g.Image))
	for i, f := range g.Image {
		draw.Draw(canvas, f.Bounds(), f, f.Bounds().Min, draw.Over)
		if i == (len(out)+1)*len(g.Image)/n-1 {
			c := image.NewRGBA(canvas.Bounds())
			copy(c.Pix, canvas.Pix)
			out = append(out, c)
		}
	}
	return out
}

// gifCount counts the pictures of an animation without unpacking them: a few
// kilobytes can hold thousands.
func gifCount(src io.Reader) (n int) {
	r := bufio.NewReader(src)
	head := make([]byte, 13)
	if _, err := io.ReadFull(r, head); err != nil {
		return 0
	}
	colours := func(flags byte) bool { // skips a table of them
		if flags&0x80 == 0 {
			return true
		}
		_, err := r.Discard(3 << (flags&7 + 1))
		return err == nil
	}
	blocks := func() bool {
		for {
			size, err := r.ReadByte()
			if err != nil || size == 0 {
				return err == nil
			}
			if _, err := r.Discard(int(size)); err != nil {
				return false
			}
		}
	}
	if !colours(head[10]) {
		return 0
	}
	for {
		kind, err := r.ReadByte()
		if err != nil {
			return n
		}
		switch kind {
		case 0x21: // an extension
			if _, err := r.Discard(1); err != nil || !blocks() {
				return n
			}
		case 0x2c:
			n++
			at := make([]byte, 9)
			if _, err := io.ReadFull(r, at); err != nil || !colours(at[8]) {
				return n
			}
			if _, err := r.Discard(1); err != nil || !blocks() {
				return n
			}
		default:
			return n
		}
	}
}

// tiles cuts a large picture into overlapping parts, as many as needed for
// small print to stay readable.
func tiles(b image.Rectangle) []image.Rectangle {
	nx, ny := (b.Dx()+maxTile-1)/maxTile, (b.Dy()+maxTile-1)/maxTile
	for nx*ny > maxTiles {
		if ny == 1 || nx > 1 && b.Dx()/nx < b.Dy()/ny { // one fewer where the parts are shorter
			nx--
		} else {
			ny--
		}
	}
	var out []image.Rectangle
	const lap = 60
	for y := range ny {
		for x := range nx {
			out = append(out, image.Rect(
				b.Min.X+x*b.Dx()/nx-lap, b.Min.Y+y*b.Dy()/ny-lap,
				b.Min.X+(x+1)*b.Dx()/nx+lap, b.Min.Y+(y+1)*b.Dy()/ny+lap).Intersect(b))
		}
	}
	return out
}

func view(img image.Image, part image.Rectangle) []byte {
	w, h := part.Dx(), part.Dy()
	if long := max(w, h); long > viewSide {
		w, h = max(1, w*viewSide/long), max(1, h*viewSide/long)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	// Grey, so that both black and white writing shows on nothing.
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.Gray{Y: 128}), image.Point{}, draw.Src)
	xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, part, draw.Over, nil)
	var b bytes.Buffer
	_ = jpeg.Encode(&b, dst, &jpeg.Options{Quality: 88})
	return b.Bytes()
}
