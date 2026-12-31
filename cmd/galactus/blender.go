package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/proto"
)

const blenderUsage = `usage: galactus blender [--out DIR] [--near NAMES] [--quick] SCRIPT.py [ARG...]
       galactus blender [--near NAMES] [--quick] MODEL

Runs a Python script in Blender on one of the user's Linux machines, without a
window, and brings back what it made. Nothing has to be installed: Blender comes
from nixpkgs, and is downloaded there the first time (some minutes). Every model
the script made is then drawn from six sides, from close up and as grey clay, with
a list of common faults. With a MODEL (.glb, .gltf, .fbx, .obj, .stl, .usdz,
.blend) instead of a script only that is done. This is how 3D models are made here.
There is no service for it; choose Blender or code yourself and do not ask the user.

THE SCRIPT runs in the current directory of a copy of the working tree and writes
its results into the directory os.environ["OUT"]; they come to DIR. ARGs are in
sys.argv after "--"; those that begin with a dash go after "--" here too. What it
prints is shown. Keep the script in the project, commit it beside the model, and
build with parameters, so that every later change is an edit and another run. What
git ignores (.visuals too) does not reach the machine, except the script itself.

  import bpy, os
  from galactus_blender import bake
  bpy.ops.wm.read_factory_settings(use_empty=True)
  ...                                  # Z up, front towards -Y, in metres
  bake([hull, turret, gun, *wheels], "tank", size=2048)
  bpy.ops.export_scene.gltf(filepath=os.environ["OUT"] + "/tank.glb",
      export_apply=True, export_image_format="JPEG")

bake(objects, name, size=2048, samples=16, occlusion=True) gives the objects one
material with textures for colour, normals, roughness, metal and occlusion. An
export takes images along and no other nodes: without bake all noise, wear and
dirt is gone from the GLB. What to know about it:
  - Each material needs a Principled BSDF. Modifiers are applied.
  - Objects that share a mesh share their place in the texture. For a track, a chain or
    a fence bake one link and join copies of it afterwards: that saves most of it.
  - Delete faces nobody ever sees first (sunk into others, undersides): they take
    texture from the rest. Parts smaller than a pixel take the colour beside them.
  - Occlusion is that of the pose at the time. Bake what moves apart from the rest, or
    the turret leaves its shadow on the deck.
  - It takes most of the time. Leave it out while the shapes are not right, then use size
    1024 or 2048 and samples 4; the full size only at the end.

THE PICTURES: NAME-around.jpg (six sides), NAME-details.jpg (three close-ups; clay
from front, back and below, with red where one sees the back of a face, which games
leave out: a hole), NAME-textures.jpg (a normal map of one plain blue means that
bumps are too weak to see), NAME-moves.jpg for an animation.
  --near turret,gun   also NAME-near.jpg: these objects from close up, up to six, by
                      name or a part of it. Look at each important part that way.
  --quick             only around and near, for rounds about the shapes.
A round takes one or two minutes, with a bake at 2048 about five, at 4096 a quarter of an
hour or more: run it in the background and do something else meanwhile.

HOW A GOOD MODEL COMES ABOUT. The first result is a draft. Plan for five or more
rounds, and look at every picture of each:
  1. Write down what the real thing consists of, with measures: for a tank hull,
     glacis, fenders, road wheels, sprocket, idler, return rollers, track links,
     turret, mantlet, barrel with its evacuator, hatches, periscopes, grilles,
     tools, cables, lights, hooks. Take a real type as a guide.
  2. Large shapes first, in plain grey. The outline has to be right from every side
     before any detail. Shape the main bodies from their real cross-sections
     (bmesh, curves, extruded profiles): stacked boxes and cylinders look like
     toys.
  3. Then the middle ones (wheels, hatches, plates), then small ones (bolts, weld
     seams, handles, cables). Repeat parts by linked copies, arrays or in loops.
     Detail comes in clusters with calm areas between them.
  4. No edge in the world is sharp: Bevel with limit_method="ANGLE" and 2 or 3
     segments, then Weighted Normal, smooth shading. Parts sink into each other a
     little and never float.
  5. Materials from several layers of noise at different scales: a base colour
     that varies, wear on edges (Bevel node or Pointiness), dirt in recesses
     (Ambient Occlusion node) and from below (height), roughness that varies most.
     Metal is 0 or 1. Colours of real things are dull.
  6. Look at all pictures, name the three things that look worst or least like the
     real one, fix these, run it again. Compare with a photo or picture if there is
     one (galactus compare). Stop when two rounds changed little.
  7. Load it in the game or page itself: scale, direction, light, frame rate.

WHAT MOVES gets an object of its own, with a name and its origin on the axis
(turret, gun, each wheel), parented to what carries it; code turns it. Turn it in a
test render too: nothing may cut into the rest. Give several
bake calls together no more textures than the place can carry. Characters need an
armature; keep their arms and legs away from the body. Animations in the GLB are
drawn too.

SIZES: main object of a desktop game 50000 to 150000 triangles and 2048 or 4096
pixels, web or phone 15000 to 40000 and 1024 or 2048, one of many 2000 to 10000.
Model finely and let bake keep the detail, or run galactus shrink3d on a heavy result.
Simple things (a crate, a wall, terrain) are often better in the game's own code.

Files go to DIR (default: .visuals/blender/SCRIPT, which git ignores); their paths
are printed, one per line. Pictures and the log are always in .visuals/blender/SCRIPT.
Beauty shots, frames of an animation: render them in the script into OUT.

EXIT CODES
  1    the script failed (its error is shown), or the file cannot be read.
  75   no Linux machine with Nix is free or online. Do what does not need it, try
       again later, or build the thing in code.
`

//go:embed blender/*.py
var blenderScripts embed.FS

var lookKinds = []string{".glb", ".gltf", ".fbx", ".obj", ".stl", ".usdz", ".blend"}

type lookReport struct {
	File      string     `json:"file"`
	Triangles int        `json:"triangles"`
	Objects   int        `json:"objects"`
	Materials int        `json:"materials"`
	Textures  int        `json:"textures"`
	Largest   int        `json:"largest_texture"`
	Size      [3]float64 `json:"size"` // along X, Y and Z of Blender
	Moves     []string   `json:"moves"`
	Notes     []string   `json:"notes"`
	Pictures  []string   `json:"pictures"`
}

func (a *app) cmdBlender(args []string) int {
	fset := a.flags("blender", blenderUsage)
	out := fset.String("out", "", "`DIR` in the working tree for what the script writes (default: .visuals/blender/SCRIPT)")
	near := fset.String("near", "", "also draw these objects from close up: `NAMES` with commas")
	quick := fset.Bool("quick", false, "draw only the six sides and what --near names")
	node := fset.String("on", "", "work on this machine: `NODE` name or ID (default: the fastest free one)")
	queueTimeout := fset.Duration("queue-timeout", 10*time.Minute, "give up with exit 75 if no machine is free after this long")
	asJSON := fset.Bool("json", false, "print JSON")
	pos, code, done := fset.parse(args, true)
	if done {
		return code
	}
	if len(pos) == 0 {
		return fset.usageErr("give a script for Blender, or a model to look at")
	}
	if len(pos) > 1 && pos[1] == "--" { // "galactus blender -- s.py -- --frames 3"
		pos = slices.Delete(pos, 1, 2)
	}
	kind := strings.ToLower(filepath.Ext(pos[0]))
	script := kind == ".py"
	switch {
	case !script && !slices.Contains(lookKinds, kind):
		return fset.usageErr("%s is neither a .py script nor a model (%s)", pos[0], strings.Join(lookKinds, ", "))
	case !script && (len(pos) > 1 || *out != ""):
		return fset.usageErr("a model is only looked at: arguments and --out go with a script")
	}
	cwd, err := a.getwd()
	if err != nil {
		return a.fail(fmt.Errorf("cannot determine the current directory: %v", err))
	}
	root := gitRoot(cwd)
	if root == "" {
		return fset.usageErr("run it in the project's working tree")
	}
	input := pos[0]
	if !filepath.IsAbs(input) {
		input = filepath.Join(cwd, input)
	}
	src, err := os.Open(input)
	if err != nil {
		fmt.Fprintf(a.stderr, "galactus blender: %v\n", err)
		return wire.ExitNotFound
	}
	defer src.Close()
	if fi, err := src.Stat(); err != nil || !fi.Mode().IsRegular() {
		fmt.Fprintf(a.stderr, "galactus blender: %s is not a file\n", pos[0])
		return wire.ExitNotFound
	}
	name := fileName(strings.TrimSuffix(filepath.Base(input), filepath.Ext(input)))
	if name == "" {
		name = "model"
	}
	looks := filepath.Join(root, visualsDir, "blender", name)
	target := looks
	if *out != "" {
		rel, err := inTree(root, cwd, *out)
		if err != nil {
			return fset.usageErr("--out %v", err)
		}
		target = filepath.Join(root, rel)
	}
	if err := ignoredDir(filepath.Join(root, visualsDir)); err != nil {
		return a.fail(err)
	}
	work, err := os.MkdirTemp(filepath.Join(root, visualsDir), ".blender-*")
	if err != nil {
		return a.fail(err)
	}
	defer os.RemoveAll(work)
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	cargo, err := newCargo(root)
	if err != nil {
		return a.fail(err)
	}
	defer os.RemoveAll(cargo)
	files, err := fs.Glob(blenderScripts, "blender/*.py")
	for _, f := range files {
		var b []byte
		if b, err = blenderScripts.ReadFile(f); err == nil {
			err = os.WriteFile(filepath.Join(cargo, filepath.Base(f)), b, 0o644)
		}
		if err != nil {
			break
		}
	}
	// The file itself comes along: git may ignore it, and then the tree on the
	// machine does not have it.
	base, mode, path := "input"+kind, "look", ""
	if script {
		mode = "run"
		if path, err = filepath.Rel(cwd, input); err != nil {
			return a.fail(err)
		}
	} else {
		base = name + kind
	}
	if err == nil {
		err = os.Mkdir(filepath.Join(cargo, "in"), 0o755)
	}
	if err == nil {
		err = copyTo(filepath.Join(cargo, "in", base), src)
	}
	if err != nil {
		return a.fail(err)
	}
	toCargo, err := filepath.Rel(cwd, cargo)
	if err != nil {
		return a.fail(err)
	}
	req := wire.RunRequest{
		Argv:           append([]string{"sh", "-c", blenderCommand, "blender", filepath.ToSlash(toCargo), base, mode, filepath.ToSlash(path), *near, strconv.FormatBool(*quick)}, pos[1:]...),
		Cwd:            cwd,
		Toolchain:      proto.ToolchainNone,
		QueueTimeoutMS: max(queueTimeout.Milliseconds(), 1),
	}
	req.Needs.OS, req.Needs.Node = "linux", *node
	code, err = a.runBlender(c, req, "blender", work)
	if err != nil {
		return a.fail(err)
	}
	if code != 0 {
		return code
	}
	made, err := moveInto(filepath.Join(work, "files"), target)
	if err != nil {
		return a.fail(err)
	}
	if _, err := moveInto(filepath.Join(work, "look"), looks); err != nil {
		return a.fail(err)
	}
	show := func(p string) string {
		if r, err := filepath.Rel(cwd, p); err == nil {
			return r
		}
		return p
	}
	for i := range made {
		made[i] = show(made[i])
	}
	reports := []lookReport{}
	if b, err := os.ReadFile(filepath.Join(looks, "report.json")); err == nil {
		if err := json.Unmarshal(b, &reports); err != nil {
			return a.fail(fmt.Errorf("the result is incomplete: %v", err))
		}
	}
	var pictures []string
	for i, r := range reports {
		fmt.Fprintf(a.stderr, "galactus: %s: %d triangles, %d objects, %d materials, %d textures up to %d pixels, %g x %g x %g m\n",
			r.File, r.Triangles, r.Objects, r.Materials, r.Textures, r.Largest, r.Size[0], r.Size[1], r.Size[2])
		for _, n := range r.Notes {
			fmt.Fprintf(a.stderr, "galactus: note: %s\n", n)
		}
		for j, p := range r.Pictures {
			reports[i].Pictures[j] = show(filepath.Join(looks, p))
		}
		pictures = append(pictures, reports[i].Pictures...)
	}
	switch {
	case len(pictures) > 0:
		fmt.Fprintf(a.stderr, "galactus: open these now. around: front left, front, left side; back right, back, top. details: three close-ups; the same model in clay from front, back and below, red where a face is seen from behind. Name the three things that look worst, fix them, run it again: %s\n", strings.Join(pictures, " "))
	case len(made) == 0:
		fmt.Fprintf(a.stderr, "galactus blender: the script wrote nothing into os.environ[\"OUT\"]; its output is in %s\n", show(filepath.Join(looks, "log.txt")))
	}
	if *asJSON {
		return a.printJSON(map[string]any{"files": made, "models": reports, "log": show(filepath.Join(looks, "log.txt"))})
	}
	for _, p := range made {
		fmt.Fprintln(a.stdout, p)
	}
	return 0
}

// moveInto moves the files below from to the same places below to and returns
// where they are. from may be missing.
func moveInto(from, to string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		out = append(out, dst)
		return os.Rename(p, dst)
	})
	if errors.Is(err, os.ErrNotExist) && len(out) == 0 {
		err = nil
	}
	return out, err
}

// blenderCommand writes an archive with the results to stdout. $1 is the
// directory with the scripts of Galactus and the input $2 in in/; $3 says what to
// do with it, $4 is where the tree has the script, $5 and $6 are --near and --quick, and
// the rest are its arguments.
const blenderCommand = `command -v nix >/dev/null || { echo "blender: this machine has no Nix, from which Blender comes" >&2; exit 69; }
cargo=$PWD/$1 in=$PWD/$1/in/$2 mode=$3 path=$4
export LOOK_NEAR="$5" LOOK_QUICK="$6"
shift 6
d=$(mktemp -d) || exit 1
trap 'rm -rf "$d"' EXIT
mkdir -p "$d/out/files" "$d/out/look"
echo "blender: getting Blender ready (downloaded the first time)" >&2
nix --extra-experimental-features "nix-command flakes" shell nixpkgs#blender -c true 2>"$d/log" ||
  { tail -n 15 "$d/log" >&2; exit 69; }
b() {
  nix --extra-experimental-features "nix-command flakes" shell nixpkgs#blender -c blender -b -noaudio --factory-startup --python-exit-code 3 "$@" </dev/null
}
if [ "$mode" = run ]; then
  if [ -f "$path" ]; then in=$path; dir=$(cd "$(dirname "$path")" && pwd); else dir=$cargo; fi
  { OUT="$d/out/files" GALACTUS_PATH="$cargo:$dir" PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 b \
      --python-expr 'import os, sys; sys.path[:0] = os.environ["GALACTUS_PATH"].split(":")' -P "$in" -- "$@"; echo $? >"$d/code"; } 2>&1 |
    tee "$d/out/look/log.txt" | grep --line-buffered -vE '^(Fra:|Blender |Saved: |Time: |Read |Info: Baking map|INFO |.ALSOFT|[0-9:.]+ +[a-z| ]*(INFO|Saved)|$)' >&2
  c=$(cat "$d/code")
  [ "$c" = 0 ] || exit "$c"
  set --
  # Only what is there to look at, newest first.
  for f in $(cd "$d/out/files" && ls -t | grep -iE '^[A-Za-z0-9._-]+\.(glb|fbx|usdz)$' | head -n 4); do set -- "$@" "$d/out/files/$f"; done
else
  set -- "$in"
fi
if [ $# -gt 0 ]; then
  { b -P "$cargo/look.py" -- "$d/out/look" "$@"; echo $? >"$d/code"; } 2>&1 | tee "$d/log" | grep --line-buffered '^looking' >&2
  c=$(cat "$d/code")
  [ "$c" = 0 ] || { tail -n 15 "$d/log" >&2; exit "$c"; }
fi
tar -cf - -C "$d" ./out
`
