package main

import (
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/wsync"
)

const shrink3dUsage = `usage: galactus shrink3d --name "NAME" [--out FILE.glb] [--faces 50000]
                         [--texture 2048] [--webp] [--draco] ORIGINAL

Makes a version of a heavy 3D model that a game can load: fewer triangles, and
the fine detail these lose baked into its textures (normal map, colour,
roughness, metal, glow). For models the user attached (often 100
to 200 MB, a million triangles and more), and for any GLB too heavy for its
place. ORIGINAL is a .glb, .fbx, .usdz, .obj or .stl file, usually below the
session's uploads. It stays as it is. Prefer .glb: textures that lie beside an .obj
or .fbx do not come along. Parts keep their names, places and
movement: wheels that were objects of their own still turn, and bones and
animations stay.

--name is what the USER calls the thing ("Iron Golem"), from their message or
the name of the file. The model goes to assets/models/iron-golem.glb unless --out
says otherwise (put it where this project keeps its models), and
docs/MODELS.md gets a row with that name, so that a later session that hears "the
Iron Golem" finds it. Commit both. NEVER commit the original: GitHub refuses
files over 100 MB, and it would stay in the history for ever.

Blender does the work on one of the user's Linux machines, never here. It takes
from one minute to about ten; the first time Blender is downloaded there.

  1. Choose --faces for how it is seen: a main character or vehicle in a desktop
     game 50000 to 100000, for the web or a phone 15000 to 40000, one of many or
     far away 2000 to 10000. --texture is the most pixels along a side: 2048 for a
     main object, 1024 for the web or something small, 4096 only for what fills
     the screen.
  2. Open both pictures it prints. The original is above, the light one below:
     the whole from four sides, then close-ups. Look at the face, hands, edges,
     writing, thin parts, holes. The percentages (colour, outline) help to find
     what differs; your eyes decide.
  3. If something that matters is gone, run it again with more --faces (outline,
     thin parts) or a larger --texture (blurred). If nothing is, try fewer. Stop
     after three or four tries.
  4. Load it in the game itself. A plain GLB with JPEG textures, the default, is
     read by three.js, Babylon, Godot, Unity (glTFast) and Unreal. --webp makes
     textures about half as large, for browsers and Godot. --draco packs the
     triangles, which only pays above some 100000 of them; three.js needs its
     DRACOLoader for it.
  5. Tell the user the size and triangles before and after, and show the pictures.

The original is deleted a week after the session is closed. Say so: whoever wants
another version later attaches it again.

EXIT CODES
  1    ORIGINAL is not there, or Blender cannot read it.
  12   the file of --out belongs to another model in docs/MODELS.md.
  75   no Linux machine with Nix is free or online. Do what does not need it and
       try again later.
`

//go:embed shrink/shrink.py
var shrinkScript []byte

const (
	modelsFile = "docs/MODELS.md"
	modelsHead = `# 3D models

What the user calls each model, and where it is. ` + "`galactus shrink3d`" + ` keeps this list;
add models that came another way by hand.

| Name | File | Triangles | Size | Made from | Date |
|---|---|---|---|---|---|
`
)

var shrinkKinds = []string{".glb", ".fbx", ".usdz", ".obj", ".stl"}

type shrinkState struct {
	Triangles int `json:"triangles"`
	Parts     int `json:"parts"`
	Textures  int `json:"textures"`
	Largest   int `json:"largest_texture"`
}

type shrinkReport struct {
	Before     shrinkState           `json:"before"`
	After      shrinkState           `json:"after"`
	Difference map[string][2]float64 `json:"difference"` // per view: colour, outline, in percent
	Notes      []string              `json:"notes"`
}

func (a *app) cmdShrink3D(args []string) int {
	fs := a.flags("shrink3d", shrink3dUsage)
	name := fs.String("name", "", "what the user calls it: `NAME`")
	out := fs.String("out", "", "`FILE` for the light model, ending in .glb (default: assets/models/NAME.glb)")
	faces := fs.Int("faces", 50000, "at most about this `NUMBER` of triangles")
	texture := fs.Int("texture", 2048, "most `PIXELS` along a side of a texture: 256, 512, 1024, 2048 or 4096")
	webp := fs.Bool("webp", false, "WebP textures instead of JPEG")
	draco := fs.Bool("draco", false, "pack the triangles with Draco")
	node := fs.String("on", "", "work on this machine: `NODE` name or ID (default: the fastest free one)")
	queueTimeout := fs.Duration("queue-timeout", 10*time.Minute, "give up with exit 75 if no machine is free after this long")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	*name = strings.Join(strings.Fields(*name), " ")
	switch {
	case len(pos) != 1:
		return fs.usageErr("give the file of the original")
	case fileName(*name) == "":
		return fs.usageErr(`--name "NAME" says what the user calls it`)
	case *out != "" && !strings.EqualFold(filepath.Ext(*out), ".glb"):
		return fs.usageErr("--out has to end in .glb")
	case *faces < 100 || *faces > 2000000:
		return fs.usageErr("--faces must be between 100 and 2000000")
	case !slices.Contains([]int{256, 512, 1024, 2048, 4096}, *texture):
		return fs.usageErr("--texture is 256, 512, 1024, 2048 or 4096")
	case !slices.Contains(shrinkKinds, strings.ToLower(filepath.Ext(pos[0]))):
		return fs.usageErr("%s is not one of %s; unpack an archive first", pos[0], strings.Join(shrinkKinds, ", "))
	}
	cwd, err := a.getwd()
	if err != nil {
		return a.fail(fmt.Errorf("cannot determine the current directory: %v", err))
	}
	root := gitRoot(cwd)
	if root == "" {
		return fs.usageErr("run it in the project's working tree")
	}
	at := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(cwd, p)
	}
	original := at(pos[0])
	src, err := os.Open(original)
	if err != nil {
		fmt.Fprintf(a.stderr, "galactus shrink3d: %v\n", err)
		return wire.ExitNotFound
	}
	defer src.Close()
	was, err := src.Stat()
	if err != nil || !was.Mode().IsRegular() {
		fmt.Fprintf(a.stderr, "galactus shrink3d: %s is not a file\n", pos[0])
		return wire.ExitNotFound
	}
	if strings.EqualFold(filepath.Ext(original), ".glb") {
		if err := checkGLB(src, was.Size()); err != nil {
			fmt.Fprintf(a.stderr, "galactus shrink3d: %s: %v\n", pos[0], err)
			return wire.ExitNotFound
		}
	}
	target := filepath.Join(root, "assets", "models", fileName(*name)+".glb")
	if *out != "" {
		target = at(*out)
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || !filepath.IsLocal(rel) {
		return fs.usageErr("--out has to be in the project, or no later session finds it")
	}
	if fi, err := os.Stat(target); err == nil && os.SameFile(fi, was) {
		return fs.usageErr("--out is the original itself")
	}
	rel = filepath.ToSlash(rel)
	listed, _ := os.ReadFile(filepath.Join(root, modelsFile))
	if other := modelAt(string(listed), rel); other != "" && !strings.EqualFold(other, *name) {
		fmt.Fprintf(a.stderr, "galactus shrink3d: %s is %q already (%s); choose another --out\n", rel, other, modelsFile)
		return wire.ExitConflict
	}
	pictures := filepath.Join(root, visualsDir, "shrink3d")
	if err := ignoredDir(filepath.Join(root, visualsDir)); err != nil {
		return a.fail(err)
	}
	work, err := os.MkdirTemp(filepath.Join(root, visualsDir), ".shrink3d-*")
	if err != nil {
		return a.fail(err)
	}
	defer os.RemoveAll(work)

	opts, _ := json.Marshal(map[string]any{"faces": *faces, "texture": *texture, "webp": *webp, "draco": *draco})
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	cargo, err := newCargo(root)
	if err != nil {
		return a.fail(err)
	}
	defer os.RemoveAll(cargo)
	input := "original" + strings.ToLower(filepath.Ext(original))
	err = os.WriteFile(filepath.Join(cargo, "shrink.py"), shrinkScript, 0o644)
	if err == nil {
		err = copyTo(filepath.Join(cargo, input), src)
	}
	if err != nil {
		return a.fail(err)
	}
	req := wire.RunRequest{
		Argv:           []string{"sh", "-c", shrinkCommand, "shrink3d", filepath.Base(cargo), input, string(opts)},
		Cwd:            root,
		Toolchain:      proto.ToolchainNone,
		QueueTimeoutMS: max(queueTimeout.Milliseconds(), 1),
	}
	req.Needs.OS, req.Needs.Node = "linux", *node
	fmt.Fprintf(a.stderr, "galactus: %s goes to a machine with Blender; this takes some minutes\n", wire.FormatBytes(uint64(was.Size())))
	code, err = a.runBlender(c, req, "shrink3d", work)
	if err != nil {
		return a.fail(err)
	}
	if code != 0 {
		return code
	}
	var report shrinkReport
	b, err := os.ReadFile(filepath.Join(work, "report.json"))
	if err == nil {
		err = json.Unmarshal(b, &report)
	}
	if err != nil {
		return a.fail(fmt.Errorf("the result is incomplete: %v", err))
	}
	light, err := os.Stat(filepath.Join(work, "model.glb"))
	if err != nil {
		return a.fail(fmt.Errorf("the result is incomplete: %v", err))
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return a.fail(err)
	}
	if err := os.Rename(filepath.Join(work, "model.glb"), target); err != nil {
		return a.fail(err)
	}
	if err := os.MkdirAll(pictures, 0o755); err != nil {
		return a.fail(err)
	}
	var shown []string
	for _, p := range []string{"overview", "details"} {
		to := filepath.Join(pictures, fileName(*name)+"-"+p+".jpg")
		if err := os.Rename(filepath.Join(work, p+".jpg"), to); err != nil {
			return a.fail(err)
		}
		if r, err := filepath.Rel(cwd, to); err == nil {
			to = r
		}
		shown = append(shown, to)
	}
	row := fmt.Sprintf("| %s | %s | %d | %s | %s, %d triangles, %s | %s |", cellText(*name), "`"+rel+"`", report.After.Triangles, wire.FormatBytes(uint64(light.Size())),
		cellText(filepath.Base(original)), report.Before.Triangles, wire.FormatBytes(uint64(was.Size())), time.Now().Format(time.DateOnly))
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(modelsFile)), 0o755); err != nil {
		return a.fail(err)
	}
	// Read again: another run may have added its model in these minutes.
	listed, err = os.ReadFile(filepath.Join(root, modelsFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return a.fail(err)
	}
	if err := os.WriteFile(filepath.Join(root, modelsFile), []byte(withModel(string(listed), *name, row)), 0o644); err != nil {
		return a.fail(err)
	}

	fmt.Fprintf(a.stderr, "galactus: before %s, %d triangles, %d textures up to %d pixels\n", wire.FormatBytes(uint64(was.Size())), report.Before.Triangles, report.Before.Textures, report.Before.Largest)
	fmt.Fprintf(a.stderr, "galactus: after  %s, %d triangles, %d textures up to %d pixels\n", wire.FormatBytes(uint64(light.Size())), report.After.Triangles, report.After.Textures, report.After.Largest)
	for _, v := range []string{"front", "back", "left", "top"} {
		if d, ok := report.Difference[v]; ok {
			fmt.Fprintf(a.stderr, "galactus: %-5s differs by %.1f %% in colour and %.1f %% of the outline\n", v, d[0], d[1])
		}
	}
	for _, n := range report.Notes {
		fmt.Fprintf(a.stderr, "galactus: note: %s\n", n)
	}
	if light.Size() > bigGLB {
		fmt.Fprintln(a.stderr, "galactus: that is still too heavy for a repository; use a smaller --texture or fewer --faces")
	}
	fmt.Fprintf(a.stderr, "galactus: open both and compare, original above, light one below: %s\n", strings.Join(shown, " "))
	fmt.Fprintf(a.stderr, "galactus: commit %s and %s, never the original\n", rel, modelsFile)
	if *asJSON {
		return a.printJSON(map[string]any{"path": rel, "name": *name, "pictures": shown, "size_before": was.Size(), "size": light.Size(),
			"before": report.Before, "after": report.After, "difference": report.Difference, "notes": report.Notes})
	}
	fmt.Fprintln(a.stdout, rel)
	return 0
}

// bigGLB is too much for a repository.
const bigGLB = 50 << 20

// checkGLB checks that r is a whole glTF 2.0 binary with a mesh.
func checkGLB(r io.ReaderAt, size int64) error {
	head := make([]byte, 20)
	if _, err := r.ReadAt(head, 0); err != nil || string(head[:4]) != "glTF" {
		return errors.New("it is not a GLB file")
	}
	u32 := func(i int) int64 { return int64(binary.LittleEndian.Uint32(head[i:])) }
	if u32(4) != 2 || u32(8) != size || string(head[16:]) != "JSON" || 20+u32(12) > size {
		return errors.New("the GLB file is damaged or cut off")
	}
	text := make([]byte, u32(12))
	if _, err := r.ReadAt(text, 20); err != nil {
		return err
	}
	var doc struct {
		Meshes []json.RawMessage `json:"meshes"`
	}
	if err := json.Unmarshal(text, &doc); err != nil {
		return fmt.Errorf("the GLB file is damaged: %v", err)
	}
	if len(doc.Meshes) == 0 {
		return errors.New("the GLB file has no mesh")
	}
	return nil
}

// newCargo makes a directory whose content goes to the machine with the tree,
// whole and also to the next machine when that is lost. A job's stdin loses what
// a machine is too slow for. Git ignores it, the tree's own way to the machines
// does not. The caller removes it.
func newCargo(root string) (string, error) {
	old, _ := filepath.Glob(filepath.Join(root, wsync.CargoDir+"*"))
	for _, d := range old {
		// Of a command that was killed, not of another one at work.
		if fi, err := os.Stat(d); err == nil && time.Since(fi.ModTime()) > 3*time.Hour {
			_ = os.RemoveAll(d)
		}
	}
	cargo, err := os.MkdirTemp(root, wsync.CargoDir)
	if err != nil {
		return "", err
	}
	if err := ignoredDir(cargo); err != nil { // before anything else is in it
		return "", errors.Join(err, os.RemoveAll(cargo))
	}
	return cargo, nil
}

func copyTo(path string, src io.ReadSeeker) error {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, src)
	return errors.Join(err, f.Close())
}

// shrinkCommand writes an archive with the results to stdout. $1 is the
// directory with the script and the original $2; $3 are the options. The script
// says how far it is on descriptor 9.
const shrinkCommand = `command -v nix >/dev/null || { echo "shrink3d: this machine has no Nix, from which Blender comes" >&2; exit 69; }
d=$(mktemp -d) || exit 1
trap 'rm -rf "$d"' EXIT
mkdir "$d/out"
nix --extra-experimental-features "nix-command flakes" shell nixpkgs#blender -c true 2>"$d/log" ||
  { tail -n 15 "$d/log" >&2; exit 69; }
echo "shrink3d: Blender is there" >&2
nix --extra-experimental-features "nix-command flakes" shell nixpkgs#blender -c \
  env SHRINK3D_PROGRESS=9 blender -b -noaudio --factory-startup --python-exit-code 3 -P "$1/shrink.py" -- "$1/$2" "$d/out" "$3" 9>&2 >"$d/log" 2>&1 </dev/null ||
  { c=$?; tail -n 15 "$d/log" >&2; exit $c; }
rm -rf "$d/out/textures"
tar -cf - -C "$d" ./out
`

// runBlender runs the job of a command and unpacks its result into work.
func (a *app) runBlender(c *client, req wire.RunRequest, cmd, work string) (code int, err error) {
	outr, outw := io.Pipe()
	unpacked := make(chan error, 1)
	go func() {
		_, err := extract(outr, "out", work)
		io.Copy(io.Discard, outr)
		unpacked <- err
	}()
	r := &runner{a: a, stdout: outw, stderr: a.stderr, errlog: a.stderr}
	sigs, stop := a.signals()
	defer stop()
	r.sigs = sigs
	code = r.run(c, req)
	outw.Close()
	uerr := <-unpacked
	switch {
	case r.end != endExit:
		return code, nil
	case code == 3:
		fmt.Fprintf(a.stderr, "galactus %s: Blender on %s could not do it, see above\n", cmd, r.node)
		return wire.ExitNotFound, nil
	case code != 0:
		fmt.Fprintf(a.stderr, "galactus %s: it did not work on %s (exit code %d), see above; --on names another machine\n", cmd, r.node, code)
		return wire.ExitFailure, nil
	}
	return 0, uerr
}

// fileName is a name as a file: in Latin letters without marks where it can
// be, because game engines, web servers and macOS disagree about the others.
func fileName(name string) string {
	s := latin.Replace(strings.ToLower(name))
	return slug(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, s))
}

var latin = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "a\u0308", "ae", "o\u0308", "oe", "u\u0308", "ue", "ß", "ss", "æ", "ae", "œ", "oe", "ø", "o", "å", "a",
	"à", "a", "á", "a", "â", "a", "ã", "a", "ç", "c", "è", "e", "é", "e", "ê", "e", "ë", "e", "ì", "i", "í", "i", "î", "i", "ï", "i", "ñ", "n",
	"ò", "o", "ó", "o", "ô", "o", "õ", "o", "ù", "u", "ú", "u", "û", "u", "ý", "y", "ÿ", "y", "ł", "l", "š", "s", "ž", "z", "č", "c", "ć", "c")

func cellText(s string) string { return strings.ReplaceAll(s, "|", "/") }

// modelRow splits a row of the list into name and file.
func modelRow(line string) (name, file string, ok bool) {
	cells := strings.Split(line, "|")
	if len(cells) < 4 || strings.TrimSpace(cells[0]) != "" {
		return "", "", false
	}
	return strings.TrimSpace(cells[1]), strings.Trim(strings.TrimSpace(cells[2]), "`"), true
}

// modelAt is the name of the model the list has at file.
func modelAt(list, file string) string {
	for line := range strings.Lines(list) {
		if name, f, ok := modelRow(line); ok && f == file {
			return name
		}
	}
	return ""
}

// withModel puts a row into the list, in place of the one with the same name.
func withModel(list, name, row string) string {
	if strings.TrimSpace(list) == "" {
		return modelsHead + row + "\n"
	}
	lines := strings.Split(strings.TrimRight(list, "\n"), "\n")
	last := -1
	for i, line := range lines {
		n, _, ok := modelRow(line)
		if !ok {
			continue
		}
		if strings.EqualFold(n, cellText(name)) {
			lines[i] = row
			return strings.Join(lines, "\n") + "\n"
		}
		last = i
	}
	if last < 0 { // a file of the user's own without a table
		return strings.Join(lines, "\n") + "\n\n" + strings.SplitAfterN(modelsHead, "\n\n", 3)[2] + row + "\n"
	}
	return strings.Join(slices.Insert(lines, last+1, row), "\n") + "\n"
}
