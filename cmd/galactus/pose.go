package main

import (
	"errors"
	"fmt"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Key poses show the model that builds an object how it moves: pictures of the
// picked object in its important moments, in order, with times and notes.

// pose is one moment of the movement.
type pose struct {
	Name      string  `json:"name"`
	Seconds   float64 `json:"seconds"` // since the pose before
	Note      string  `json:"note"`
	Discarded bool    `json:"discarded,omitempty"` // the design had changed in its picture
}

const (
	maxPoses   = 1 + 2*cellsPerSheet // the picked picture and two from the quota
	maxSeconds = 600
	posesFile  = "poses.md"
)

// parsePoses reads "NAME SECONDS: TEXT"; the first needs no time.
func parsePoses(texts []string) ([]pose, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if len(texts) == 1 {
		return nil, errors.New("is needed at least twice: the first pose is the picture in --ref, the others show what moves")
	}
	if len(texts) > maxPoses {
		return nil, fmt.Errorf("can be given up to %d times: choose the moments that tell the most", maxPoses)
	}
	var out []pose
	for i, t := range texts {
		head, note, _ := strings.Cut(t, ":")
		note = strings.TrimSpace(note)
		p := pose{Note: note}
		timed := false
		if w := strings.Fields(head); len(w) > 1 {
			if s, ok := strings.CutSuffix(strings.ToLower(w[len(w)-1]), "s"); ok {
				if sec, err := strconv.ParseFloat(s, 64); err == nil {
					p.Seconds, timed = sec, true
					head = strings.Join(w[:len(w)-1], " ")
				}
			}
		}
		p.Name = slug(head)
		if p.Name == "" || note == "" {
			return nil, fmt.Errorf("%q: write it as \"NAME SECONDS: what happens\", e.g. \"recoil 0.1s: the barrel is pushed back\"", t)
		}
		if i == 0 {
			p.Seconds = 0
		} else if !timed || !(p.Seconds > 0 && p.Seconds <= maxSeconds) {
			return nil, fmt.Errorf("%q does not say how long it takes from the pose before, e.g. \"%s 0.5s: ...\"", t, p.Name)
		}
		if slices.ContainsFunc(out, func(o pose) bool { return o.Name == p.Name }) {
			return nil, fmt.Errorf("names %s twice", p.Name)
		}
		out = append(out, p)
	}
	return out, nil
}

func posePath(dir, name string) string { return filepath.Join(dir, sheetPoses+"s", name+".jpg") }

func (s sheet) posesPrompt(cells int, list string) string {
	at := "one moment that fills the picture"
	if cells > 1 {
		at = "4 equal cells in a 2 by 2 grid that meet exactly in the middle of the picture, edge to edge, without gaps, borders or labels, one moment in each"
	}
	return "The same aspect ratio as the first reference picture. Key poses for an animation of exactly the object in the first reference picture: " + at + " (" + list + "). " +
		"It is the same single object each time, not a similar one: the same number and shape of all parts, the same proportions, colours, pattern and wear. Only what the moment names has moved, by a clearly visible amount. " +
		"The camera does not move: the same angle, distance and lens, the same place, light and background as in the reference picture, and every cell framed like the whole reference picture. The object is complete in its cell. " +
		"Sharp like a photo with a very short exposure, without motion blur, arrows, lines or text."
}

// startPoses makes the first pose of the picked picture, and the notes.
func (p picturePlan) startPoses(root, dir string) error {
	first := posePath(dir, p.Poses[0].Name)
	if _, err := os.Lstat(first); errors.Is(err, os.ErrNotExist) {
		img, err := readImage(filepath.Join(root, p.Refs[0]))
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(first), 0o755); err != nil {
			return err
		}
		if err := writeJPEG(first, img); err != nil {
			return err
		}
	}
	return p.writePoses(dir)
}

// writePoses writes what the builder reads beside the pictures.
func (p picturePlan) writePoses(dir string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# How it moves: %s\n\nThe moments in their order, all from the same camera. Times are rough.\n\n", strings.Join(strings.Fields(p.Prompt), " "))
	at := 0.0
	for i, o := range p.Poses {
		at += o.Seconds
		when := "at the start"
		if i > 0 {
			when = fmt.Sprintf("at %s s, takes %s s from the pose before", seconds(at), seconds(o.Seconds))
		}
		picture := "`poses/" + o.Name + ".jpg`"
		if o.Discarded {
			picture = "no picture (the design had changed in it): go by this note"
		} else if _, err := os.Stat(posePath(dir, o.Name)); err != nil {
			picture = "no picture yet: go by this note"
		}
		fmt.Fprintf(&b, "%d. **%s**, %s. %s\n   %s\n", i+1, o.Name, when, o.Note, picture)
	}
	return os.WriteFile(filepath.Join(dir, posesFile), []byte(b.String()), 0o644)
}

func seconds(s float64) string { return strconv.FormatFloat(float64(int(s*100+0.5))/100, 'f', -1, 64) }

// discard throws out the pictures of the poses with these names.
func (p *picturePlan) discard(dir, names string) error {
	var at []int
	for n := range strings.SplitSeq(names, ",") {
		if n = slug(n); n == "" {
			continue
		}
		i := slices.IndexFunc(p.Poses, func(o pose) bool { return o.Name == n })
		if i < 0 {
			return fmt.Errorf("%s has no pose %s", dir, n)
		}
		if i == 0 {
			return fmt.Errorf("%s is the picked picture itself", n)
		}
		if _, err := os.Stat(posePath(dir, n)); err != nil && !p.Poses[i].Discarded {
			return fmt.Errorf("there is no picture of %s yet", n)
		}
		at = append(at, i)
	}
	if len(at) == 0 {
		return errors.New("needs the names of poses")
	}
	for _, i := range at {
		p.Poses[i].Discarded = true
	}
	// The plan first: a picture that is only gone would be cut out again.
	if err := p.write(dir); err != nil {
		return err
	}
	for _, i := range at {
		if err := os.Remove(posePath(dir, p.Poses[i].Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return p.writePoses(dir)
}

// posePairs reads the poses in dir that have a picture, and the frame of the
// animation for each. without names the other poses.
func posePairs(dir, frames string) (poses, mine []*image.RGBA, without []string, err error) {
	plan, err := readPlan(dir)
	if errors.Is(err, os.ErrNotExist) || err == nil && len(plan.Poses) == 0 {
		return nil, nil, nil, fmt.Errorf("%s has no poses: it is not a directory of `galactus imagine --pose`", dir)
	} else if err != nil {
		return nil, nil, nil, err
	}
	var missing []string
	for _, o := range plan.Poses {
		p, err := readImage(posePath(dir, o.Name))
		if o.Discarded || errors.Is(err, os.ErrNotExist) {
			without = append(without, o.Name)
			continue
		} else if err != nil {
			return nil, nil, nil, fmt.Errorf("%s: %v", posePath(dir, o.Name), err)
		}
		var f *image.RGBA
		for _, ext := range []string{".png", ".jpg", ".jpeg"} {
			path := filepath.Join(frames, o.Name+ext)
			if f, err = readImage(path); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, nil, nil, fmt.Errorf("%s: %v", path, err)
			}
		}
		if f == nil {
			missing = append(missing, o.Name+".png")
			continue
		}
		poses, mine = append(poses, p), append(mine, f)
	}
	if len(missing) > 0 {
		return nil, nil, nil, fmt.Errorf("%s has no %s: render the frame at the moment of each pose: %w", frames, strings.Join(missing, ", "), os.ErrNotExist)
	}
	return poses, mine, without, nil
}

// filmstrip puts the poses in rows of up to three, each with the frames of the
// animation under it.
func filmstrip(poses, frames []*image.RGBA) *image.RGBA {
	cols := min(3, len(poses))
	if len(poses) == 4 {
		cols = 2
	}
	w := (compareWidth - (cols-1)*compareGap) / cols
	fit := func(m *image.RGBA) *image.RGBA {
		return scale(m, w, max(1, m.Bounds().Dy()*w/m.Bounds().Dx()))
	}
	type placed struct {
		img *image.RGBA
		at  image.Point
	}
	var all []placed
	y := 0
	for i := 0; i < len(poses); i += cols {
		end := min(i+cols, len(poses))
		for r, row := range [][]*image.RGBA{poses[i:end], frames[i:end]} {
			h := 0
			for x, m := range row {
				s := fit(m)
				all = append(all, placed{s, image.Pt(x*(w+compareGap), y)})
				h = max(h, s.Bounds().Dy())
			}
			y += h + compareGap*(1+2*r) // more room below a pair of rows
		}
	}
	out := canvas(compareWidth, y-3*compareGap)
	for _, p := range all {
		draw.Draw(out, p.img.Bounds().Add(p.at), p.img, image.Point{}, draw.Src)
	}
	return out
}
