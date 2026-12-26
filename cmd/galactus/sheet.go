package main

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// The quota counts pictures, not what is on them. So the views of an object
// share one, which also keeps them alike, and up to four materials share
// another. A sheet is cut apart here.

const (
	sheetViews     = "view"
	sheetMaterials = "material"
	sheetPoses     = "pose"
	cellsPerSheet  = 4
	maxMaterials   = 8
)

type cell struct {
	name, text string
	discarded  bool // its picture was thrown out
}

type sheet struct {
	kind  string
	cells []cell
}

func (p picturePlan) sheets() []sheet {
	var out []sheet
	if len(p.Views) > 0 {
		s := sheet{kind: sheetViews}
		for _, v := range p.Views {
			s.cells = append(s.cells, cell{name: v, text: v})
		}
		out = append(out, s)
	}
	for i := 0; i < len(p.Materials); i += cellsPerSheet {
		s := sheet{kind: sheetMaterials}
		for _, m := range p.Materials[i:min(i+cellsPerSheet, len(p.Materials))] {
			s.cells = append(s.cells, cell{name: materialName(m), text: m})
		}
		out = append(out, s)
	}
	// The first pose is the picked picture itself and takes nothing from the quota.
	for i := 1; i < len(p.Poses); i += cellsPerSheet {
		s := sheet{kind: sheetPoses}
		for _, o := range p.Poses[i:min(i+cellsPerSheet, len(p.Poses))] {
			s.cells = append(s.cells, cell{name: o.Name, text: o.Note, discarded: o.Discarded})
		}
		out = append(out, s)
	}
	return out
}

func splitViews(text string) ([]string, error) {
	var out []string
	for v := range strings.SplitSeq(text, ",") {
		if v = slug(v); v == "" {
			continue
		}
		for _, o := range out {
			if o == v {
				return nil, fmt.Errorf("names %s twice", v)
			}
		}
		out = append(out, v)
	}
	if len(out) > cellsPerSheet {
		return nil, fmt.Errorf("takes up to %d views, e.g. front,side,back,top", cellsPerSheet)
	}
	return out, nil
}

// materialName is what comes before the colon, or else the first two words.
func materialName(text string) string {
	name, _, ok := strings.Cut(text, ":")
	if !ok {
		w := strings.Fields(text)
		name = strings.Join(w[:min(2, len(w))], " ")
	}
	return slug(name)
}

func checkMaterials(ms []string) error {
	if len(ms) > maxMaterials {
		return fmt.Errorf("can be given up to %d times: name the surfaces one sees most of", maxMaterials)
	}
	seen := map[string]bool{}
	for _, m := range ms {
		name := materialName(m)
		if name == "" {
			return fmt.Errorf("%q has no name: write it as \"NAME: what it looks like\"", m)
		}
		if seen[name] {
			return fmt.Errorf("names %s twice", name)
		}
		seen[name] = true
	}
	return nil
}

// slug makes a file name of a name.
func slug(s string) string {
	s = strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), "-")
	if r := []rune(s); len(r) > 40 {
		s = strings.Trim(string(r[:40]), "-")
	}
	return s
}

// grid is how the cells are laid out.
func (s sheet) grid() (cols, rows int) {
	switch len(s.cells) {
	case 1:
		return 1, 1
	case 2:
		if s.kind == sheetPoses { // halves would not have the shape of the picture
			return 2, 2
		}
		return 2, 1
	}
	return 2, 2
}

func (s sheet) prompt() string {
	cols, rows := s.grid()
	places := []string{"top left", "top right", "bottom left", "bottom right"}
	if rows == 1 {
		places = []string{"left half", "right half"}
	}
	var list []string
	for i, c := range s.cells {
		text := c.text
		if cols > 1 {
			text = places[i] + ": " + text
		}
		list = append(list, text)
	}
	for i := len(s.cells); i < cols*rows; i++ {
		list = append(list, places[i]+": empty, plain light grey")
	}
	cells := strings.Join(list, "; ")
	if s.kind == sheetViews {
		at := "one view that fills the picture"
		if cols > 1 {
			at = fmt.Sprintf("%d equal cells in a %d by %d grid that meet exactly in the middle of the picture, one view in each", cols*rows, cols, rows)
		}
		return "Aspect ratio 16:9. A model sheet of exactly the object in the reference picture, the same in every detail, proportion, colour and wear, and in the same pose in every view: the one described with the object, or else that of the reference: " + at + " (" + cells + "). " +
			"Orthographic, without perspective, straight on; seen from the side its front points to the left, seen from above its front points up or to the left. Every view at the same scale as the others, complete, centred in its cell, with free space all around so that nothing touches or crosses the middle lines. " +
			"Even, soft studio light, the same plain light grey background everywhere, no ground, no cast shadow, no lines, no labels, no text."
	}
	if s.kind == sheetPoses {
		return s.posesPrompt(cols*rows, cells)
	}
	aspect, at := "1:1", "one material that fills the picture"
	if cols > 1 {
		at = fmt.Sprintf("%d equal tiles in a %d by %d grid that meet exactly in the middle of the picture, edge to edge, without gaps, borders or labels, each filled completely by one material", cols*rows, cols, rows)
	}
	if cols == 2 && rows == 1 {
		aspect = "16:9"
	}
	return "Aspect ratio " + aspect + ". Texture maps for the 3D model: " + at + " (" + cells + "). " +
		"Match the colours and the wear of these surfaces in the reference picture, if there is one. Each is a flat surface photographed straight from above in even, diffuse light: no perspective, no shadows, no highlights, no object, no edges or rivets of an object, no text; detail spread evenly over the tile, sharp down to the finest grain."
}

func (s sheet) path(dir string, c cell) string {
	return filepath.Join(dir, s.kind+"s", c.name+".jpg")
}

// cut writes each cell of the sheet to a file of its own under dir. Files
// that are there stay: somebody may have corrected them.
func (s sheet) cut(from, dir string) error {
	var todo []int
	for i, c := range s.cells {
		if c.discarded {
			continue
		}
		if _, err := os.Lstat(s.path(dir, c)); errors.Is(err, os.ErrNotExist) {
			todo = append(todo, i)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	src, err := readImage(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, s.kind+"s"), 0o755); err != nil {
		return err
	}
	b := src.Bounds()
	cols, rows := s.grid()
	xs, ys := []int{b.Min.X, b.Max.X}, []int{b.Min.Y, b.Max.Y}
	if cols == 2 {
		xs = []int{b.Min.X, s.border(src, true), b.Max.X}
	}
	if rows == 2 {
		ys = []int{b.Min.Y, s.border(src, false), b.Max.Y}
	}
	for _, i := range todo {
		x, y := i%cols, i/cols
		if cols == 2 && s.kind == sheetViews {
			// Each row on its own: a long gun reaches over the middle in one of them.
			row := src.SubImage(image.Rect(b.Min.X, ys[y], b.Max.X, ys[y+1])).(*image.RGBA)
			xs[1] = s.border(row, true)
		}
		r := image.Rect(xs[x], ys[y], xs[x+1], ys[y+1])
		var out image.Image
		switch {
		case s.kind == sheetMaterials:
			out = tile(src, r)
		case s.kind == sheetPoses && cols > 1:
			out = crop(src, r.Inset(r.Dx()/100)) // the border itself
		default:
			out = crop(src, r)
		}
		if err := writeJPEG(s.path(dir, s.cells[i]), out); err != nil {
			return err
		}
	}
	return nil
}

// border finds where two cells meet, near the middle: between views in
// the gap (emptiest), between materials and poses the one where the picture changes
// most.
func (s sheet) border(src *image.RGBA, vertical bool) int {
	b := src.Bounds()
	size, across := b.Dx(), b.Dy()
	if !vertical {
		size, across = across, size
	}
	at := func(i, j int) color.RGBA {
		if vertical {
			return src.RGBAAt(b.Min.X+i, b.Min.Y+j)
		}
		return src.RGBAAt(b.Min.X+j, b.Min.Y+i)
	}
	// change is how much line i differs from the one before; busy how much
	// it changes along itself.
	change := func(i int) (n int) {
		for j := range across {
			n += colorDistance(at(i, j), at(i-1, j))
		}
		return n
	}
	busy := func(i int) (n int) {
		for j := 1; j < across; j++ {
			n += colorDistance(at(i, j), at(i, j-1))
		}
		return n
	}
	mid, reach := size/2, size*6/100
	best, score := mid, 0
	if s.kind == sheetViews {
		best = emptiest(size, busy)
	} else {
		total, n := 0, 0
		for i := max(1, mid-reach); i <= min(size-1, mid+reach); i++ {
			c := change(i)
			total, n = total+c, n+1
			if c > score {
				best, score = i, c
			}
		}
		if n == 0 || score < 2*total/n { // no line stands out
			best = mid
		}
	}
	if vertical {
		return b.Min.X + best
	}
	return b.Min.Y + best
}

// emptiest is the middle of the gap between two views that is nearest to the
// middle of the picture. Views are seldom centred in their cells: a side view
// is longer than its half. busy says how much is on a line.
func emptiest(size int, busy func(int) int) int {
	mid, from, to := size/2, size*15/100, size*85/100
	lines, least := make([]int, size), 0
	for i := from; i < to; i++ {
		if lines[i] = busy(i); i == from || lines[i] < least {
			least = lines[i]
		}
	}
	// The background has some noise; an aerial or a gun barrel is far more.
	empty := func(i int) bool { return i >= from && i < to && lines[i] <= least+least/2+size/8 }
	for d := range size {
		for _, i := range []int{mid - d, mid + d} {
			if !empty(i) {
				continue
			}
			a, b := i, i
			for empty(a - 1) {
				a--
			}
			for empty(b + 1) {
				b++
			}
			if b-a < max(3, size/200) {
				continue // a slit within a view
			}
			if a < mid && mid < b {
				return mid
			}
			return (a + b) / 2
		}
	}
	return mid
}

func colorDistance(a, b color.RGBA) int {
	d := func(x, y uint8) int { return max(int(x)-int(y), int(y)-int(x)) }
	return d(a.R, b.R) + d(a.G, b.G) + d(a.B, b.B)
}

// tile makes a square texture of r that repeats without a seam: the far edge
// is blended into the near one.
func tile(src *image.RGBA, r image.Rectangle) *image.RGBA {
	r = r.Inset(max(2, min(r.Dx(), r.Dy())*3/100)) // the border itself, and what a model draws there
	side := min(r.Dx(), r.Dy())
	r = image.Rect(0, 0, side, side).Add(r.Min).Add(image.Pt((r.Dx()-side)/2, (r.Dy()-side)/2))
	band := side / 8
	if band < 1 {
		return crop(src, r)
	}
	img := blend(crop(src, r), band, true)
	return blend(img, band, false)
}

func blend(src *image.RGBA, band int, horizontal bool) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	size := w - band
	out := image.NewRGBA(image.Rect(0, 0, size, h))
	if !horizontal {
		size = h - band
		out = image.NewRGBA(image.Rect(0, 0, w, size))
	}
	for y := range out.Bounds().Dy() {
		for x := range out.Bounds().Dx() {
			c := src.RGBAAt(x, y)
			i, far := x, image.Pt(x+size, y)
			if !horizontal {
				i, far = y, image.Pt(x, y+size)
			}
			if i < band {
				o := src.RGBAAt(far.X, far.Y)
				t := float64(i) / float64(band)
				t = t * t * (3 - 2*t)
				mix := func(a, b uint8) uint8 { return uint8(float64(a)*(1-t) + float64(b)*t + 0.5) }
				c = color.RGBA{mix(o.R, c.R), mix(o.G, c.G), mix(o.B, c.B), 255}
			}
			out.SetRGBA(x, y, c)
		}
	}
	return out
}

// crop copies r out of src, with its corner at 0, 0.
func crop(src *image.RGBA, r image.Rectangle) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(out, out.Bounds(), src, r.Min, draw.Src)
	return out
}

// maxPixels bounds what is decoded: 100 megapixels are 400 MB.
const maxPixels = 100_000_000

func readImage(path string) (*image.RGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return nil, fmt.Errorf("only PNG and JPEG can be read: %v", err)
	}
	if cfg.Width < 16 || cfg.Height < 16 || cfg.Width*cfg.Height > maxPixels {
		return nil, fmt.Errorf("a picture of %d x %d", cfg.Width, cfg.Height)
	}
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), image.White, image.Point{}, draw.Src) // under transparency
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Over)
	return out, nil
}

func writeJPEG(path string, img image.Image) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := errors.Join(jpeg.Encode(f, img, &jpeg.Options{Quality: 95}), f.Chmod(0o644), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
