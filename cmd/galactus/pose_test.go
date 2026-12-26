package main

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

// The key poses of a tank: the quota is used up first, then one picture gives
// four of them, one with another design is thrown out, and the frames of the
// animation are put under the others.
func TestImaginePoses(t *testing.T) {
	pool := &googleAccounts{as: []core.Account{{ID: "a", Provider: core.AgentAntigravity, Label: "Main"}}}
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) { d.Accounts = pool }, workstation())
	w := &waiter{studio: &studio{accounts: pool}, later: map[string][]string{}, at: time.Now().Add(time.Hour)}
	h.srv.SetDelegates(w)
	plain := func(c color.RGBA) func(int, int) color.RGBA { return func(int, int) color.RGBA { return c } }
	put := func(name string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(h.dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(h.dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	notes := func() string {
		b, _ := os.ReadFile(filepath.Join(h.dir, "tank/poses.md"))
		return string(b)
	}
	yellow := color.RGBA{220, 220, 30, 255}
	put("pick.png", pngOf(t, 320, 180, plain(yellow)))

	w.paint = func(string) string {
		return "IMAGE ERROR: You have exhausted your quota on this model. Resets in 5h"
	}
	code, _, errOut := h.run(t, "imagine", "--ref", "pick.png", "--out", "tank",
		"--pose", "Standing: engine idle", "--pose", "turret turned 1.5s: turret 60 degrees left", "--pose", "recoil 0.1s: barrel back",
		"--pose", "bump 1.5s: nose up", "--pose", "dust 1s: dust behind the tracks", "the tank")
	if code != wire.ExitUnavailable || len(w.later["tank"]) != 4 {
		t.Fatalf("refused: exit %d, %v: %s", code, w.later, errOut)
	}
	contains(t, "prompt", w.starts[0].Prompt, "Generate 1 picture(s)", "top left: turret 60 degrees left", "bottom right: dust behind", "camera does not move", "/pick.png\n")
	contains(t, "notes without pictures", notes(), "1. **standing**, at the start. engine idle", "`poses/standing.jpg`",
		"3. **recoil**, at 1.6 s, takes 0.1 s from the pose before. barrel back\n   no picture yet")

	pool.as[0].Usage = core.Usage{}
	w.paint = func(string) string {
		put("tank/1.png", pngOf(t, 400, 224, func(x, y int) color.RGBA {
			switch {
			case y < 112 && x < 200:
				return red
			case y < 112:
				return green
			case x < 200:
				return blue
			}
			return grey
		}))
		return "done"
	}
	code, out, errOut := h.run(t, "imagine", "--resume", "tank")
	if code != 0 || out != "tank/poses/standing.jpg\ntank/poses/turret-turned.jpg\ntank/poses/recoil.jpg\ntank/poses/bump.jpg\ntank/poses/dust.jpg\n" {
		t.Fatalf("exit %d %q: %s", code, out, errOut)
	}
	contains(t, "what to check", errOut, "beside pick.png", "--discard", "1 picture(s) taken from the quota")
	if len(w.later) != 0 || strings.Contains(notes(), "no picture") {
		t.Errorf("still missing: %v\n%s", w.later, notes())
	}

	if code, _, errOut := h.run(t, "imagine", "--resume", "tank", "--discard", "recoil"); code != 0 {
		t.Fatalf("discard: exit %d %s", code, errOut)
	}
	contains(t, "notes", notes(), "barrel back\n   no picture (the design had changed")
	n := len(w.starts)
	if _, out, _ := h.run(t, "imagine", "--resume", "tank"); strings.Contains(out, "recoil") || len(w.starts) != n {
		t.Errorf("a discarded pose came back: %q", out)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "tank/poses/recoil.jpg")); err == nil {
		t.Error("the discarded picture is there")
	}

	for name, c := range map[string]color.RGBA{"standing.png": yellow, "turret-turned.png": red, "dust.jpg": grey} {
		put("frames/"+name, pngOf(t, 320, 180, plain(c)))
	}
	if code, _, errOut := h.run(t, "compare", "tank", "frames"); code != wire.ExitNotFound || !strings.Contains(errOut, "has no bump.png") {
		t.Errorf("a frame is missing: exit %d %s", code, errOut)
	}
	put("frames/bump.png", pngOf(t, 320, 180, plain(blue)))
	code, out, errOut = h.run(t, "compare", "--rounds", "1", "tank", "frames")
	if code != 0 || out != ".visuals/compare/tank/1.jpg\n" {
		t.Fatalf("compare: exit %d %q %s", code, out, errOut)
	}
	contains(t, "compare", errOut, "no picture of recoil", "round 1 of 1")
	m, err := readImage(filepath.Join(h.dir, strings.TrimSpace(out)))
	if err != nil {
		t.Fatal(err)
	}
	// Two in a row: the poses, the frames, then the same for the other two.
	b := m.Bounds()
	for i, want := range []color.RGBA{yellow, red, yellow, red, blue, grey, blue, grey} {
		p := image.Pt(b.Dx()/4+b.Dx()/2*(i%2), b.Dy()/8+b.Dy()/4*(i/2))
		if colorDistance(m.RGBAAt(p.X, p.Y), want) > 40 {
			t.Errorf("%v at %v, want %v", m.RGBAAt(p.X, p.Y), p, want)
		}
	}
	if code, _, _ := h.run(t, "compare", "--rounds", "1", "tank/", "frames"); code != wire.ExitConflict {
		t.Errorf("a second round of one: exit %d", code)
	}

	for _, args := range [][]string{
		{"--pose", "a: x", "--pose", "b 1s: y", "x"}, // of what
		{"--ref", "pick.png", "--pose", "a: x", "x"},
		{"--ref", "pick.png", "--pose", "a: x", "--pose", "b: no time", "x"},
		{"--ref", "pick.png", "--pose", "a: x", "--pose", "b 0s: y", "x"},
		{"--ref", "pick.png", "--pose", "a: x", "--pose", "A 1s: y", "x"},
		{"--ref", "pick.png", "--pose", "a: x", "--pose", "b nans: y", "x"},
		{"--ref", "pick.png", "--pose", "a: x", "--pose", "b 1s: y", "-n", "2", "x"},
		{"--discard", "a", "x"}, {"--resume", "tank", "--discard", "standing"}, {"--resume", "tank", "--discard", "gone"},
		{"--resume", "tank", "--discard", ","}, {"--resume", "tank", "--discard", "bump", "--forget"},
	} {
		if code, _, _ := h.run(t, append([]string{"imagine"}, args...)...); code != wire.ExitUsage {
			t.Errorf("imagine %v: exit %d", args, code)
		}
	}
	if code, _, _ := h.run(t, "compare", "frames", "frames"); code != wire.ExitUsage {
		t.Errorf("no poses: exit %d", code)
	}
}

// Two poses still get cells of the shape of the picture, and all counts of
// poses are put on one sheet.
func TestPoseSheets(t *testing.T) {
	p := picturePlan{Poses: make([]pose, 7)}
	s := p.sheets()
	if len(s) != 2 || len(s[0].cells) != 4 || len(s[1].cells) != 2 {
		t.Fatalf("sheets %+v", s)
	}
	contains(t, "prompt", s[1].prompt(), "bottom left: empty", "bottom right: empty")
	for n := 1; n <= maxPoses; n++ {
		var ms []*image.RGBA
		for range n {
			ms = append(ms, canvas(160, 90))
		}
		if b := filmstrip(ms, ms).Bounds(); b.Dx() != compareWidth || b.Dy() < 300 {
			t.Errorf("%d poses: %v", n, b)
		}
	}
}
