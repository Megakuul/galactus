package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

func pngOf(t *testing.T, w, h int, at func(x, y int) color.RGBA) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.SetRGBA(x, y, at(x, y))
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var (
	red   = color.RGBA{200, 30, 30, 255}
	green = color.RGBA{30, 200, 30, 255}
	blue  = color.RGBA{30, 30, 200, 255}
	grey  = color.RGBA{128, 128, 128, 255}
)

// The pick, then views and materials: the run ends after the views, and only the
// materials are made when it is resumed.
func TestImagineModel(t *testing.T) {
	h := newHarness(t, workstation())
	w := &painter{}
	h.srv.SetDelegates(w)
	if err := os.WriteFile(filepath.Join(h.dir, "pick.jpg"), []byte(jpgData), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.dir, "tank")
	draw := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Four quarters; the materials meet beside the middle.
	quarters := func(mx, my int) []byte {
		return pngOf(t, 400, 400, func(x, y int) color.RGBA {
			switch {
			case y < my && x < mx:
				return red
			case y < my:
				return green
			case x < mx:
				return blue
			}
			return grey
		})
	}
	w.paint, w.fails = func() { draw("1.png", quarters(200, 200)) }, true
	code, out, errOut := h.run(t, "imagine", "--ref", "pick.jpg", "--views", "front,side, back,top", "--out", "tank",
		"--material", "Camo paint: worn", "--material", "mud: dry", "--material", "steel: bare", "the tank")
	if code != 0 || out != "tank/views/front.jpg\ntank/views/side.jpg\ntank/views/back.jpg\ntank/views/top.jpg\n" {
		t.Fatalf("exit %d %q: %s", code, out, errOut)
	}
	contains(t, "prompt", w.starts[0].Prompt, "Generate 2 picture(s)", "1. Aspect ratio 16:9. A model sheet", "top right: side", "2. Aspect ratio 1:1. Texture maps", "bottom right: empty", "/pick.jpg\n")
	contains(t, "what is missing", errOut, "missing: material camo-paint, material mud, material steel. Go on without")

	// Again nothing: nothing is lost, and a view that was removed is cut again.
	w.paint = nil
	os.Remove(filepath.Join(dir, "views/side.jpg"))
	if code, _, _ := h.run(t, "imagine", "--resume", "tank"); code != wire.ExitUnavailable {
		t.Fatalf("still none: exit %d", code)
	}

	if _, err := os.Stat(filepath.Join(dir, "views/side.jpg")); err != nil {
		t.Error(err)
	}

	// Later: only the materials, and a view somebody corrected stays.
	draw("views/top.jpg", []byte("corrected"))
	w.paint, w.fails = func() { draw("2.png", quarters(212, 191)) }, false
	code, out, errOut = h.run(t, "imagine", "--resume", "tank")
	if code != 0 || !strings.HasSuffix(out, "tank/materials/camo-paint.jpg\ntank/materials/mud.jpg\ntank/materials/steel.jpg\n") {
		t.Fatalf("resume: exit %d %q: %s", code, out, errOut)
	}
	contains(t, "prompt", w.starts[len(w.starts)-1].Prompt, "Generate 1 picture(s)", "make only number 2")
	if b, _ := os.ReadFile(filepath.Join(dir, "views/top.jpg")); string(b) != "corrected" {
		t.Error("a corrected view was cut again")
	}
	for name, want := range map[string]color.RGBA{"views/front": red, "views/side": green, "views/back": blue, "materials/camo-paint": red, "materials/mud": green, "materials/steel": blue} {
		m, err := readImage(filepath.Join(dir, name+".jpg"))
		if err != nil {
			t.Fatal(err)
		}
		b := m.Bounds()
		for _, p := range []image.Point{{1, 1}, {b.Max.X - 2, 1}, {1, b.Max.Y - 2}, {b.Max.X - 2, b.Max.Y - 2}} {
			if colorDistance(m.RGBAAt(p.X, p.Y), want) > 40 {
				t.Errorf("%s has %v at %v, want %v", name, m.RGBAAt(p.X, p.Y), p, want)
			}
		}
	}

	// All there: nothing is started.
	n := len(w.starts)
	if code, _, _ := h.run(t, "imagine", "--resume", "tank"); code != 0 || len(w.starts) != n {
		t.Errorf("all there: exit %d", code)
	}

	for _, args := range [][]string{
		{"--views", "front", "x"}, // of what
		{"--ref", "pick.jpg", "--views", "a,b,c,d,e", "x"},
		{"--ref", "pick.jpg", "--views", "front,front", "x"},
		{"--material", "mud: a", "--material", "Mud: b", "x"},
		{"--material", ": a", "x"},
		{"--material", "mud", "-n", "2", "x"},
		{"--resume", "tank", "x"}, {"--resume", "tank", "--views", "front"},
	} {
		if code, _, _ := h.run(t, append([]string{"imagine"}, args...)...); code != wire.ExitUsage {
			t.Errorf("imagine %v: exit %d", args, code)
		}
	}
	if code, _, _ := h.run(t, "imagine", "--resume", "elsewhere"); code != wire.ExitNotFound {
		t.Errorf("resume of nothing: exit %d", code)
	}
}

// A gun that reaches over the middle of the sheet stays with its tank.
func TestViewsAreCutInTheGap(t *testing.T) {
	dir := t.TempDir()
	in := func(x, y, x0, y0, x1, y1 int) bool { return x >= x0 && x < x1 && y >= y0 && y < y1 }
	data := pngOf(t, 400, 200, func(x, y int) color.RGBA {
		switch {
		case in(x, y, 40, 20, 110, 90), in(x, y, 50, 115, 230, 190): // front; back, over the middle too
			return red
		case in(x, y, 150, 50, 220, 54), in(x, y, 220, 30, 390, 90): // the gun, the hull
			return blue
		case in(x, y, 260, 115, 390, 190):
			return green
		}
		return color.RGBA{225 + uint8((x*7+y*13)%3), 225, 225, 255}
	})
	from := filepath.Join(dir, "1.png")
	if err := os.WriteFile(from, data, 0o644); err != nil {
		t.Fatal(err)
	}
	s := picturePlan{Views: []string{"front", "side", "back", "top"}}.sheets()[0]
	if err := s.cut(from, dir); err != nil {
		t.Fatal(err)
	}
	count := func(name string, c color.RGBA) (n int) {
		m, err := readImage(filepath.Join(dir, "views", name+".jpg"))
		if err != nil {
			t.Fatal(err)
		}
		for y := range m.Bounds().Dy() {
			for x := range m.Bounds().Dx() {
				if colorDistance(m.RGBAAt(x, y), c) < 60 {
					n++
				}
			}
		}
		return n
	}
	for name, want := range map[string]struct {
		c color.RGBA
		n int
	}{"front": {red, 70 * 70}, "side": {blue, 70*4 + 170*60}, "back": {red, 180 * 75}, "top": {green, 130 * 75}} {
		if n := count(name, want.c); n < want.n*9/10 || n > want.n*11/10 {
			t.Errorf("%s has %d pixels of its view, want %d", name, n, want.n)
		}
		for _, o := range []color.RGBA{red, green, blue} {
			if o != want.c && count(name, o) > 20 {
				t.Errorf("%s has a piece of another view", name)
			}
		}
	}
}

// A texture has no jump where it repeats.
func TestTileRepeats(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 300, 200))
	for y := range 200 {
		for x := range 300 {
			src.SetRGBA(x, y, color.RGBA{uint8(x * 255 / 300), uint8(y * 255 / 200), 90, 255})
		}
	}
	m := tile(src, src.Bounds())
	b := m.Bounds()
	if b.Dx() != b.Dy() || b.Dx() < 150 {
		t.Fatalf("size %v", b)
	}
	for i := range b.Dx() {
		if d := colorDistance(m.RGBAAt(0, i), m.RGBAAt(b.Max.X-1, i)); d > 8 {
			t.Fatalf("seam of %d at row %d", d, i)
		}
		if d := colorDistance(m.RGBAAt(i, 0), m.RGBAAt(i, b.Max.Y-1)); d > 8 {
			t.Fatalf("seam of %d at column %d", d, i)
		}
	}
}

func TestCompare(t *testing.T) {
	h := newHarness(t, workstation())
	put := func(name string, w, hh int, c color.RGBA) {
		if err := os.WriteFile(filepath.Join(h.dir, name), pngOf(t, w, hh, func(int, int) color.RGBA { return c }), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("pick.png", 1600, 900, red)
	put("render.png", 400, 400, blue)
	put("pick2.png", 100, 100, red)
	code, out, errOut := h.run(t, "compare", "--rounds", "2", "pick.png", "render.png")
	if code != 0 || out != ".visuals/compare/pick-png/1.jpg\n" || !strings.Contains(errOut, "round 1 of 2") {
		t.Fatalf("exit %d %q %s", code, out, errOut)
	}
	m, err := readImage(filepath.Join(h.dir, strings.TrimSpace(out)))
	if err != nil {
		t.Fatal(err)
	}
	b := m.Bounds()
	for p, want := range map[image.Point]color.RGBA{{5, 5}: red, {b.Max.X - 5, 5}: blue, {5, b.Max.Y - 5}: red, {b.Max.X - 5, b.Max.Y - 5}: blue} {
		if b.Dx() != compareWidth || colorDistance(m.RGBAAt(p.X, p.Y), want) > 20 {
			t.Errorf("%v at %v of %v, want %v", m.RGBAAt(p.X, p.Y), p, b, want)
		}
	}
	if _, _, errOut := h.run(t, "compare", "--rounds", "2", "pick.png", "render.png"); !strings.Contains(errOut, "the last") {
		t.Errorf("second of two: %s", errOut)
	}
	if code, _, _ := h.run(t, "compare", "--rounds", "2", filepath.Join(h.dir, "pick.png"), "render.png"); code != wire.ExitConflict {
		t.Errorf("a third round: exit %d", code)
	}
	if code, _, _ := h.run(t, "compare", "pick2.png", "render.png"); code != 0 {
		t.Errorf("another picture has its own rounds: exit %d", code)
	}
	if code, _, _ := h.run(t, "compare", "pick.png", "gone.png"); code != wire.ExitNotFound {
		t.Errorf("no result: exit %d", code)
	}
}
