package main

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"os"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

const compareUsage = `usage: galactus compare [--rounds 5] PICTURE RESULT
       galactus compare [--rounds 5] POSES FRAMES

Puts the picture the user picked (left) and a render or screenshot of what you
built after it (right) into one picture, and under them a close-up of the
middle of both. Prints its path: open it and look.

Render from the camera of the picture, at its size, or you compare cameras
instead of models. Then write down what differs, the most visible first:
  1. shape: outline, proportions, parts that are missing or too simple
  2. surfaces: colour, pattern and its scale, wear, dirt, relief, gloss
  3. light: direction, softness, contrast, ground and background
Fix the first three or so, render, compare again. A flat or plastic look
mostly means textures without bump and roughness, sharp edges without bevels,
or one light without surroundings.

AN ANIMATION: POSES is the directory "galactus imagine --pose" made, FRAMES one
with your frame for each pose, named like it: FRAMES/recoil.png. Render them at
the times in POSES/poses.md, from the camera of the picked picture. The poses are
put in their order, up to three in a row, with your frames under them. Compare
what moved from one pose to the next, not only each pair:
  1. which part moved, in which direction, around which pivot, and how far
  2. what moves along: the hull with the shot, wheels and tracks with the ground
  3. effects: where dust, smoke and flash start, how large and dense they are
Poses that were thrown out or are not made yet are left out: go by their notes.

Rounds are counted for each PICTURE or POSES, 5 at most. Stop earlier when two rounds in
a row changed little. After the last one deliver the best version, show the
user the comparison (galactus artifact) and name what still differs. Raise
--rounds only when the user wants it closer or missing pictures came later.

Comparisons are kept as .visuals/compare/PICTURE/1.jpg, 2.jpg and so on, which
git ignores. Both files are PNG or JPEG. Exit 12: no round is left.
`

// Comparisons are read by models, which scale larger pictures down.
const compareWidth, compareGap = 1800, 12

func (a *app) cmdCompare(args []string) int {
	fs := a.flags("compare", compareUsage)
	rounds := fs.Int("rounds", 5, "`NUMBER` of rounds at most for this picture")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 2 {
		return fs.usageErr("name two files, the picked picture and your result, or two directories, the poses and your frames")
	}
	if *rounds < 1 || *rounds > 50 {
		return fs.usageErr("--rounds must be between 1 and 50")
	}
	cwd, err := a.getwd()
	if err != nil {
		return a.fail(fmt.Errorf("cannot determine the current directory: %v", err))
	}
	root := gitRoot(cwd)
	if root == "" {
		return fs.usageErr("not inside a git working tree, where comparisons are kept")
	}
	for i, p := range pos {
		if !filepath.IsAbs(p) {
			pos[i] = filepath.Join(cwd, p)
		}
	}
	var sheet func() *image.RGBA
	what := "the picked picture is on the left, yours on the right, close-ups below. List what differs in shape, surfaces and light"
	if fi, err := os.Stat(pos[0]); err == nil && fi.IsDir() {
		poses, frames, without, err := posePairs(pos[0], pos[1])
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(a.stderr, "galactus compare: %v\n", err)
			return wire.ExitNotFound
		} else if err != nil {
			return fs.usageErr("%v", err)
		}
		if len(without) > 0 {
			fmt.Fprintf(a.stderr, "galactus: no picture of %s: check these frames against their notes in %s\n", strings.Join(without, ", "), posesFile)
		}
		sheet = func() *image.RGBA { return filmstrip(poses, frames) }
		what = "the poses are above in their order, your frames below them. List what differs in what moved, how far and what moves along"
	} else {
		var imgs [2]*image.RGBA
		for i, p := range pos {
			if imgs[i], err = readImage(p); errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(a.stderr, "galactus compare: there is no picture %s\n", p)
				return wire.ExitNotFound
			} else if err != nil {
				return fs.usageErr("%s: %v", p, err)
			}
		}
		sheet = func() *image.RGBA { return sideBySide(imgs[0], imgs[1]) }
	}
	// The same picture has the same count, wherever it is named from.
	name := pos[0]
	if rel, err := filepath.Rel(root, name); err == nil && filepath.IsLocal(rel) {
		name = strings.TrimPrefix(rel, visualsDir+string(filepath.Separator))
	}
	if err := ignoredDir(filepath.Join(root, visualsDir)); err != nil {
		return a.fail(err)
	}
	dir := filepath.Join(root, visualsDir, "compare", slug(name))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return a.fail(err)
	}
	round := 1
	for ; ; round++ {
		if _, err := os.Lstat(filepath.Join(dir, fmt.Sprintf("%d.jpg", round))); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return a.fail(err)
		}
	}
	if round > *rounds {
		fmt.Fprintf(a.stderr, "galactus compare: all %d rounds for this picture are used up. Deliver the best version, show the user its comparison and name what still differs\n", *rounds)
		return wire.ExitConflict
	}
	out := filepath.Join(dir, fmt.Sprintf("%d.jpg", round))
	if err := writeJPEG(out, sheet()); err != nil {
		return a.fail(err)
	}
	if rel, err := filepath.Rel(cwd, out); err == nil {
		out = rel
	}
	if *asJSON {
		return a.printJSON(map[string]any{"path": out, "round": round, "rounds": *rounds})
	}
	fmt.Fprintln(a.stdout, out)
	if round < *rounds {
		fmt.Fprintf(a.stderr, "galactus: round %d of %d. Open it: %s, fix the most visible, render and compare again\n", round, *rounds, what)
	} else {
		fmt.Fprintf(a.stderr, "galactus: round %d of %d, the last. Fix only what is plainly wrong, then deliver, show the user the comparison and name what still differs\n", round, *rounds)
	}
	return 0
}

// sideBySide puts a and b next to each other at the same height, and the
// middle of each larger below.
func sideBySide(a, b *image.RGBA) *image.RGBA {
	middle := func(m *image.RGBA) *image.RGBA {
		w, h := m.Bounds().Dx(), m.Bounds().Dy()
		return crop(m, image.Rect(w*3/10, h*3/10, w*7/10, h*7/10))
	}
	row := func(a, b *image.RGBA) *image.RGBA {
		ra := float64(a.Bounds().Dx()) / float64(a.Bounds().Dy())
		rb := float64(b.Bounds().Dx()) / float64(b.Bounds().Dy())
		h := max(1, int(float64(compareWidth-compareGap)/(ra+rb)))
		wa := max(1, int(ra*float64(h)))
		out := canvas(compareWidth, h)
		draw.Draw(out, image.Rect(0, 0, wa, h), scale(a, wa, h), image.Point{}, draw.Src)
		draw.Draw(out, image.Rect(wa+compareGap, 0, compareWidth, h), scale(b, max(1, compareWidth-compareGap-wa), h), image.Point{}, draw.Src)
		return out
	}
	top, below := row(a, b), row(middle(a), middle(b))
	h := top.Bounds().Dy()
	out := canvas(compareWidth, h+compareGap+below.Bounds().Dy())
	draw.Draw(out, top.Bounds(), top, image.Point{}, draw.Src)
	draw.Draw(out, below.Bounds().Add(image.Pt(0, h+compareGap)), below, image.Point{}, draw.Src)
	return out
}

func canvas(w, h int) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(out, out.Bounds(), image.White, image.Point{}, draw.Src)
	return out
}

// scale resizes src: the mean of what falls on a pixel, or between the
// nearest four when it grows.
func scale(src *image.RGBA, w, h int) *image.RGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	fx, fy := float64(sw)/float64(w), float64(sh)/float64(h)
	span := func(i int, f float64, size int) (from, to float64) {
		if f >= 1 {
			return float64(i) * f, min(float64(i+1)*f, float64(size))
		}
		at := min(max((float64(i)+0.5)*f-0.5, 0), float64(size-1))
		return at, at + 1
	}
	for y := range h {
		y0, y1 := span(y, fy, sh)
		for x := range w {
			x0, x1 := span(x, fx, sw)
			var r, g, b, n float64
			for sy := int(y0); sy < sh && float64(sy) < y1; sy++ {
				wy := min(y1, float64(sy+1)) - max(y0, float64(sy))
				for sx := int(x0); sx < sw && float64(sx) < x1; sx++ {
					k := wy * (min(x1, float64(sx+1)) - max(x0, float64(sx)))
					c := src.RGBAAt(sx, sy)
					r, g, b, n = r+k*float64(c.R), g+k*float64(c.G), b+k*float64(c.B), n+k
				}
			}
			if n > 0 {
				out.SetRGBA(x, y, color.RGBA{uint8(r/n + 0.5), uint8(g/n + 0.5), uint8(b/n + 0.5), 255})
			}
		}
	}
	return out
}
