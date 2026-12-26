package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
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

// waiter remembers what the session is told later.
type waiter struct {
	*studio
	later map[string][]string
	until time.Time
	at    time.Time
	by    core.PicturesBy
}

func (w *waiter) PicturesLater(_ context.Context, _, dir string, missing []string, until time.Time) (time.Time, core.PicturesBy, error) {
	if w.later[dir] = missing; len(missing) == 0 {
		delete(w.later, dir)
		return time.Time{}, "", nil
	}
	w.until = until
	return w.at, w.by, nil
}

// The pick, then views and materials: the quota ends after the views, the
// session is told later, and only the materials are made then.
func TestImagineModel(t *testing.T) {
	pool := &googleAccounts{as: []core.Account{{ID: "a", Provider: core.AgentAntigravity, Label: "Main"}}}
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) { d.Accounts = pool }, workstation())
	w := &waiter{studio: &studio{accounts: pool}, later: map[string][]string{}, at: time.Now().Add(time.Hour)}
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
	w.paint = func(string) string {
		draw("1.png", quarters(200, 200))
		return "1.png: four views\nIMAGE ERROR: You have exhausted your quota on this model. Resets in 5d 3h"
	}
	code, out, errOut := h.run(t, "imagine", "--ref", "pick.jpg", "--views", "front,side, back,top", "--out", "tank",
		"--material", "Camo paint: worn", "--material", "mud: dry", "--material", "steel: bare", "the tank")
	if code != wire.ExitUnavailable || out != "tank/views/front.jpg\ntank/views/side.jpg\ntank/views/back.jpg\ntank/views/top.jpg\n" {
		t.Fatalf("exit %d %q: %s", code, out, errOut)
	}
	contains(t, "prompt", w.starts[0].Prompt, "Generate 2 picture(s)", "1. Aspect ratio 16:9. A model sheet", "top right: side", "2. Aspect ratio 1:1. Texture maps", "bottom right: empty", "/pick.jpg\n")
	contains(t, "what is missing", errOut, "missing: material camo-paint, material mud, material steel. Carry on", "1 picture(s) taken from the quota")
	if strings.Contains(errOut, "escribe the directions") {
		t.Errorf("tells it to ask again: %s", errOut)
	}
	if len(w.later["tank"]) != 3 || time.Until(w.until) < 5*24*time.Hour {
		t.Fatalf("to be told: %v at %v", w.later, w.until)
	}

	// Still refused: nothing is lost, and a view that was removed is cut again.
	os.Remove(filepath.Join(dir, "views/side.jpg"))
	if code, _, _ := h.run(t, "imagine", "--resume", "tank"); code != wire.ExitUnavailable || len(w.later["tank"]) != 3 {
		t.Fatalf("still refused: exit %d, %v", code, w.later)
	}

	if _, err := os.Stat(filepath.Join(dir, "views/side.jpg")); err != nil {
		t.Error(err)
	}

	// Later: only the materials, and a view somebody corrected stays.
	pool.as[0].Usage = core.Usage{}
	draw("views/top.jpg", []byte("corrected"))
	w.paint = func(string) string { draw("2.png", quarters(212, 191)); return "done" }
	code, out, errOut = h.run(t, "imagine", "--resume", "tank")
	if code != 0 || !strings.HasSuffix(out, "tank/materials/camo-paint.jpg\ntank/materials/mud.jpg\ntank/materials/steel.jpg\n") {
		t.Fatalf("resume: exit %d %q: %s", code, out, errOut)
	}
	contains(t, "prompt", w.starts[len(w.starts)-1].Prompt, "Generate 1 picture(s)", "make only number 2")
	contains(t, "count", errOut, "2 picture(s) taken from the quota")
	if len(w.later) != 0 {
		t.Errorf("still to be told: %v", w.later)
	}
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

	w.later["tank"] = []string{"x"}
	if code, _, errOut := h.run(t, "imagine", "--resume", "tank", "--forget"); code != 0 || len(w.later) != 0 {
		t.Errorf("forget: exit %d %s", code, errOut)
	}

	for _, args := range [][]string{
		{"--views", "front", "x"}, // of what
		{"--ref", "pick.jpg", "--views", "a,b,c,d,e", "x"},
		{"--ref", "pick.jpg", "--views", "front,front", "x"},
		{"--material", "mud: a", "--material", "Mud: b", "x"},
		{"--material", ": a", "x"},
		{"--material", "mud", "-n", "2", "x"},
		{"--resume", "tank", "x"}, {"--resume", "tank", "--views", "front"}, {"--forget", "x"},
	} {
		if code, _, _ := h.run(t, append([]string{"imagine"}, args...)...); code != wire.ExitUsage {
			t.Errorf("imagine %v: exit %d", args, code)
		}
	}
	if code, _, _ := h.run(t, "imagine", "--resume", "elsewhere"); code != wire.ExitNotFound {
		t.Errorf("resume of nothing: exit %d", code)
	}
}

// Pictures to choose from are not owed unless asked for: the user may have
// picked by words.
func TestImagineLater(t *testing.T) {
	pool := &googleAccounts{as: []core.Account{{ID: "a", Provider: core.AgentAntigravity, Label: "Main"}}}
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) { d.Accounts = pool }, workstation())
	w := &waiter{studio: &studio{accounts: pool}, later: map[string][]string{}, at: time.Now().Add(time.Hour)}
	h.srv.SetDelegates(w)
	w.paint = func(string) string { return "IMAGE ERROR: 503 No capacity available for model x" }
	if code, _, _ := h.run(t, "imagine", "--out", "a", "a tank"); code != wire.ExitUnavailable || len(w.later) != 0 {
		t.Errorf("exit %d, %v", code, w.later)
	}
	if _, _, errOut := h.run(t, "imagine", "--out", "a", "a tank"); !strings.Contains(errOut, "--later -n 1") {
		t.Errorf("says nothing about later: %s", errOut)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "a")); err == nil {
		t.Error("an empty directory was left")
	}
	code, _, errOut := h.run(t, "imagine", "--later", "--out", "b", "-n", "1", "a tank")
	if code != wire.ExitUnavailable || len(w.later["b"]) != 1 || !w.until.IsZero() || !strings.Contains(errOut, "this session is told at") {
		t.Errorf("--later: exit %d, %v: %s", code, w.later, errOut)
	}
	for by, want := range map[core.PicturesBy]string{core.PicturesByAgent: "takes this session over at", core.PicturesByUser: "the user is asked at"} {
		w.by = by
		if _, _, errOut = h.run(t, "imagine", "--resume", "b"); !strings.Contains(errOut, want) || strings.Contains(errOut, "this session is told") {
			t.Errorf("by %s: %s", by, errOut)
		}
	}
	w.at = time.Time{}
	if _, _, errOut = h.run(t, "imagine", "--resume", "b"); !strings.Contains(errOut, "tried often enough") {
		t.Errorf("given up: %s", errOut)
	}
}

// The account is at its limit for everything: the session is told once that
// is over, not after waits that cannot help.
func TestImagineAccountLimited(t *testing.T) {
	until := time.Now().Add(5 * 24 * time.Hour).Truncate(time.Second)
	pool := &googleAccounts{as: []core.Account{{ID: "a", Provider: core.AgentAntigravity, Label: "Main", Usage: core.Usage{LimitedUntil: until}}}}
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) { d.Accounts = pool }, workstation())
	p := &limitedPainter{waiter: &waiter{studio: &studio{accounts: pool}, later: map[string][]string{}, at: until}, until: until}
	h.srv.SetDelegates(p)
	code, _, errOut := h.run(t, "imagine", "--material", "mud: dry", "--out", "m", "a tank")
	if code != wire.ExitUnavailable || len(p.later["m"]) != 1 || !p.waiter.until.Equal(until) || !strings.Contains(errOut, "until "+until.UTC().Format(time.RFC3339)) {
		t.Fatalf("exit %d, told %v at %v, want %v: %s", code, p.later, p.waiter.until, until, errOut)
	}
}

type limitedPainter struct {
	*waiter
	until time.Time
}

func (p *limitedPainter) StartDelegate(context.Context, string, core.StartSession) (core.Session, error) {
	return core.Session{}, &core.NoAccountError{Provider: core.AgentAntigravity, Until: p.until}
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
