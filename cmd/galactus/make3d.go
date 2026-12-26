package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/model3d"
)

const make3dUsage = `usage: galactus make3d --out FILE.glb [--quality standard|high|max]
                       [--faces 150000] [--again] PICTURE
       galactus make3d --out FILE.glb --views DIR ...
       galactus make3d --tools

Has a paid image-to-3D service turn pictures of ONE object into a textured 3D
model: a GLB file with colour, metal, roughness and normal maps. Use it for the
main objects of a game or 3D scene (the tank, the character, the creature),
where fine detail and organic shapes matter and code comes out too plain.
Build the rest in code as before: ground, walls, crates, whatever repeats or has
to move in parts. It spends the credits of the user's own account there (Tripo
Studio), about 45 a model at standard quality, 70 at high, 80 at max: one model
for each main object, not several to choose from. With Tripo's free plan several
views are not taken: give it the front alone when it says so. That plan also may
not let the model be downloaded, and then nothing more is ordered.

  1. The user has picked a picture (galactus imagine, galactus ask).
  2. The service wants the object alone, complete, on a plain background, not a
     whole scene. The views do that, and show the sides the pick hides:
       galactus imagine --ref PICK --views front,side,back,top "the tank"
     A character or creature that will move has to stand with arms and legs clear
     of the body and of each other, or its clothes tear along with the hands:
     "the knight, standing upright, arms held out from the body, legs apart".
     Without views, let the one picture show it so. Check it before you order.
  3. Open the views. If they agree with each other:
       galactus make3d --views .visuals/ID --out assets/tank.glb
     It takes front, left or side, back and right from there. If they do not,
     give one good picture of the object, seen a little from the side and above:
       galactus make3d --out assets/tank.glb .visuals/ID/1.jpg
  4. Look at the preview it prints. Then put the model into the project and set
     its size, its place on the ground and which way it looks: a GLB has no true
     scale, and its front may point anywhere.
  5. Render it from the picture's camera and use galactus compare. Improve what
     is off in the engine or in Blender: light, material values, mud or decals
     on top. The model is ONE piece. When a turret must turn or a
     character must walk: galactus edit3d --help. It cuts parts off (40 credits)
     or adds a skeleton and movements (from 30). What moves in a simpler way,
     build in code. In the first trial, a tank at standard
     quality, colours came out paler than in the pictures and edges softer.

--faces is the most triangles it may have. For the web or a phone 20000 to 50000,
for a desktop game up to 150000, for still pictures up to 2000000. --quality high
adds finer shape and textures, max textures of 8K, which are far too heavy for
the web.

The geometry may be packed with EXT_meshopt_compression, which the command then
says: three.js reads it with its MeshoptDecoder, Blender 5.2 opens it, an older
one may not. To unpack it:
  npx @gltf-transform/cli copy tank.glb tank-plain.glb

It takes some minutes. The same order again costs nothing for six days: after a
cut-off or a restart run the same command, which finds the model under way or
done. --again pays for another try with the same pictures, once at most.
In the rare case that an order was cut off so that nobody knows whether it was
paid for, nothing is ordered until you say --again.

The price is on stderr: name it, and the service, in your final message.

--tools prints what the service says about its tools, as JSON. It costs nothing
and is for finding out why an order is refused.

EXIT CODES
  12   FILE exists already, or an earlier order may have been paid for in vain.
  69   no model can be made: nobody is logged in to the service, the limit
       of the month or the credits are used up, or the service is down. Do not
       wait and do not ask for a login: build it in code as "galactus imagine --help" says (steps 4
       to 6), and tell the user in one sentence what was missing.
  126  the user this session works for may not spend those credits: the same.
`

const (
	make3dPoll = 50 * time.Second
	maxGLB     = 400 << 20
	// GitHub refuses files over 100 MB and warns from 50.
	bigGLB = 50 << 20
)

func (a *app) cmdMake3D(args []string) int {
	fs := a.flags("make3d", make3dUsage)
	out := fs.String("out", "", "`FILE` for the model, ending in .glb")
	views := fs.String("views", "", "`DIR` that galactus imagine --views made, instead of a picture")
	quality := fs.String("quality", "standard", "`QUALITY`: "+strings.Join(model3d.Qualities, ", "))
	faces := fs.Int("faces", model3d.DefaultFaces, "at most this `NUMBER` of triangles")
	again := fs.Bool("again", false, "pay for another model of the same pictures")
	tools := fs.Bool("tools", false, "print what the service says about its tools, and make nothing")
	timeout := fs.Duration("timeout", 20*time.Minute, "stop waiting after this long; the same command goes on")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if *tools {
		c, code, ok := a.connect()
		if !ok {
			return code
		}
		var out json.RawMessage
		if err := c.do(context.Background(), "GET", wire.PathModel3DTools, nil, nil, &out); err != nil {
			return a.fail(err)
		}
		return a.printJSON(out)
	}
	switch {
	case !strings.EqualFold(filepath.Ext(*out), ".glb"):
		return fs.usageErr("--out FILE.glb says where the model goes")
	case (*views == "") == (len(pos) == 0) || len(pos) > 1:
		return fs.usageErr("give one picture of the object, or --views DIR")
	case !slices.Contains(model3d.Qualities, *quality):
		return fs.usageErr("--quality is one of %s", strings.Join(model3d.Qualities, ", "))
	case *faces < model3d.MinFaces || *faces > model3d.MaxFaces:
		return fs.usageErr("--faces must be between %d and %d", model3d.MinFaces, model3d.MaxFaces)
	case *timeout <= 0:
		return fs.usageErr("--timeout must be positive")
	}
	cwd, err := a.getwd()
	if err != nil {
		return a.fail(fmt.Errorf("cannot determine the current directory: %v", err))
	}
	at := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(cwd, p)
	}
	target := at(*out)
	if _, err := os.Lstat(target); err == nil && !*again {
		fmt.Fprintf(a.stderr, "galactus make3d: %s exists already; name another --out, or remove it first\n", *out)
		return wire.ExitConflict
	}
	pics := map[string]string{}
	if len(pos) == 1 {
		pics["front"] = at(pos[0])
	} else if pics = viewFiles(at(*views)); pics["front"] == "" || len(pics) < 2 {
		fmt.Fprintf(a.stderr, "galactus make3d: %s needs views/front and at least one of side (or left), back and right; or give one picture instead\n", *views)
		return wire.ExitNotFound
	}
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	var used []string
	for _, side := range model3d.Sides {
		p := pics[side]
		if p == "" {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			fmt.Fprintf(a.stderr, "galactus make3d: %v\n", err)
			return wire.ExitNotFound
		}
		if ext := wire.PictureExt(data); ext == "" || ext == ".gif" {
			return fs.usageErr("%s is not a JPEG, PNG or WebP picture", p)
		}
		if len(data) > wire.MaxModel3DPicture {
			return fs.usageErr("%s is larger than %s; scale it down", p, wire.FormatBytes(wire.MaxModel3DPicture))
		}
		fw, err := mw.CreateFormFile(side, filepath.Base(p))
		if err != nil {
			return a.fail(err)
		}
		fw.Write(data)
		used = append(used, side)
	}
	mw.WriteField("quality", *quality)
	mw.WriteField("faces", strconv.Itoa(*faces))
	mw.WriteField("again", strconv.FormatBool(*again))
	mw.Close()
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	// Repeating the order is safe: Galactus knows it by its content. It is not
	// repeated with --again, which would pay each time.
	var m wire.Model3D
	order := func() (err error) {
		m, err = orderModel3D(ctx, c, wire.PathModels3D, mw.FormDataContentType(), form.Bytes())
		return err
	}
	if *again {
		err = order()
	} else {
		err = a.through(ctx, order)
	}
	if err != nil {
		var we *wire.Error
		if errors.As(err, &we) && we.Code == wire.CodeConflict {
			fmt.Fprintf(a.stderr, "galactus make3d: %v\nIf the object is worth it, run the command once more with --again, and tell the user what may have been paid for in vain. Else build it in code\n", err)
			return wire.ExitConflict
		}
		if !errors.As(err, &we) {
			fmt.Fprintln(a.stderr, "galactus make3d: it is not known whether the order was taken: run the same command again WITHOUT --again, which finds out and never pays twice")
		}
		if len(used) > 1 && we != nil && we.Code == wire.CodeUnavailable && strings.Contains(err.Error(), model3d.ErrRefused.Error()) {
			fmt.Fprintf(a.stderr, "galactus make3d: %v\nNothing was ordered. If the service means that it takes only one picture from this account (Tripo's free plan), run it once with %s instead of --views, and tell the user. Otherwise put right what it names, or build the object in code and tell the user\n", err, pics["front"])
			return wire.ExitUnavailable
		}
		return a.fail3D(err)
	}
	if m.Reused {
		fmt.Fprintf(a.stderr, "galactus: this was ordered before (%s); it is not paid for again\n", credits(m.Credits))
	} else {
		fmt.Fprintf(a.stderr, "galactus: %s makes the model from %s for %s; this takes some minutes\n", m.Service, strings.Join(used, ", "), credits(m.Credits))
	}
	if m.Note != "" {
		fmt.Fprintf(a.stderr, "galactus: %s. Tell the user\n", m.Note)
	}
	return a.collect3D(ctx, c, "make3d", m, nil, *out, target, cwd, *timeout, *asJSON)
}

// collect3D waits for a model that is ordered and puts it at target. Command
// is the one that ordered it, moves what the movements in it are to be called.
func (a *app) collect3D(ctx context.Context, c *client, command string, m wire.Model3D, moves []model3d.Move, out, target, cwd string, timeout time.Duration, asJSON bool) int {
	var err error
	reused := m.Reused
	for m.State == model3d.Running || m.State == model3d.Starting {
		err := a.through(ctx, func() error {
			return c.do(ctx, "GET", strings.Replace(wire.PathModel3D, "{id}", m.ID, 1), url.Values{"wait": {make3dPoll.String()}}, nil, &m)
		})
		if ctx.Err() != nil {
			fmt.Fprintf(a.stderr, "galactus "+command+": not finished after %s (%d %%). It goes on: run the same command later, which costs nothing more\n", timeout, m.Percent)
			return wire.ExitUnavailable
		}
		if err != nil {
			return a.fail3D(err)
		}
	}
	if m.State != model3d.Done {
		fmt.Fprintf(a.stderr, "galactus "+command+": %s made no model: %s\n", m.Service, m.Message)
		if m.State == model3d.Failed {
			fmt.Fprintln(a.stderr, failed3D[command])
		}
		return wire.ExitUnavailable
	}
	var info glbInfo
	for try := 1; ; try++ {
		if info, err = a.fetchModel3D(ctx, c, m.ID, target, moves); err == nil || try == 4 || ctx.Err() != nil {
			break
		}
		time.Sleep(make3dPause)
	}
	if err != nil {
		fmt.Fprintf(a.stderr, "galactus "+command+": the model is made but did not arrive: %v\nRun the same command again; it costs nothing more\n", err)
		return wire.ExitUnavailable
	}
	preview := a.previewModel3D(ctx, c, m.ID, cwd, target)
	fmt.Fprintf(a.stderr, "galactus: made by %s for %s: %d triangles, %d materials, %d textures, %s\n", m.Service, credits(m.Credits), info.Triangles, info.Materials, info.Textures, wire.FormatBytes(uint64(info.Size)))
	if len(info.Parts) > 1 {
		fmt.Fprintf(a.stderr, "galactus: %d parts: %s\n", len(info.Parts), strings.Join(info.Parts, ", "))
	}
	if info.Bones > 0 {
		fmt.Fprintf(a.stderr, "galactus: a skeleton of %d bones, %d movements: %s\n", info.Bones, len(info.Moves), strings.Join(info.Moves, ", "))
	}
	if info.Textures == 0 {
		fmt.Fprintln(a.stderr, "galactus: it has no textures; tell the user, or put your own on it")
	}
	if info.Packed {
		fmt.Fprintf(a.stderr, "galactus: its geometry is packed (EXT_meshopt_compression). If Blender or your engine cannot open it: npx @gltf-transform/cli copy %s plain.glb\n", out)
	}
	if info.Size > bigGLB {
		fmt.Fprintln(a.stderr, "galactus: that is heavy for a repository (GitHub refuses files over 100 MB) and far too heavy for the web: make its textures smaller, e.g. with gltf-transform or Blender")
	}
	if preview != "" {
		fmt.Fprintf(a.stderr, "galactus: a picture of it to look at first: %s\n", preview)
	}
	if asJSON {
		return a.printJSON(map[string]any{"path": out, "preview": preview, "service": m.Service, "note": m.Note, "credits": m.Credits, "reused": reused,
			"triangles": info.Triangles, "materials": info.Materials, "textures": info.Textures, "size": info.Size, "meshopt": info.Packed,
			"parts": info.Parts, "bones": info.Bones, "moves": info.Moves})
	}
	fmt.Fprintln(a.stdout, out)
	return 0
}

// failed3D is what to do after the service has given up on a model.
var failed3D = map[string]string{
	"make3d": "It was not charged. Try once more with a clearer picture of the object alone, or build it in code",
	"edit3d": "That step was not charged, and steps before it are kept: the same command WITHOUT --again goes on from what was paid for last, and pays only for what is missing. Try it once more at most, or do it in Blender or in code",
}

// make3dPause is how long to wait before asking again.
var make3dPause = 3 * time.Second

// through repeats do while Galactus itself does not answer, as during a
// restart: what the service makes goes on meanwhile.
func (a *app) through(ctx context.Context, do func() error) error {
	for said := false; ; said = true {
		err := do()
		var we *wire.Error
		if err == nil || ctx.Err() != nil || errors.As(err, &we) && we.Code != wire.CodeInternal {
			return err
		}
		if !said {
			fmt.Fprintf(a.stderr, "galactus: %v. Asking again until it is back; nothing is paid twice\n", err)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(make3dPause):
		}
	}
}

func credits(n int) string { return fmt.Sprintf("%d credits", n) }

func (a *app) fail3D(err error) int {
	code := a.fail(err)
	if code == wire.ExitUnavailable || code == wire.ExitForbidden {
		fmt.Fprintln(a.stderr, "galactus: do not wait for it: build the object in code (galactus imagine --help, steps 4 to 6) and tell the user in one sentence what was missing")
	}
	return code
}

// viewFiles finds the sides in a directory of galactus imagine. Its side view
// has the front to the left, so it shows the left side of the object.
func viewFiles(dir string) map[string]string {
	if fi, err := os.Stat(filepath.Join(dir, sheetViews+"s")); err == nil && fi.IsDir() {
		dir = filepath.Join(dir, sheetViews+"s")
	}
	out := map[string]string{}
	for _, name := range []string{"side", "front", "left", "back", "right"} { // left wins over side
		for _, ext := range []string{".jpg", ".png", ".webp"} {
			p := filepath.Join(dir, name+ext)
			if _, err := os.Stat(p); err == nil {
				side := name
				if name == "side" {
					side = "left"
				}
				out[side] = p
				break
			}
		}
	}
	return out
}

func orderModel3D(ctx context.Context, c *client, path, contentType string, form []byte) (m wire.Model3D, err error) {
	req, err := http.NewRequestWithContext(ctx, "POST", "http://galactus"+path, bytes.NewReader(form))
	if err != nil {
		return m, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.http.Do(req)
	if err != nil {
		return m, c.unreachable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return m, decodeError(resp)
	}
	return m, json.NewDecoder(resp.Body).Decode(&m)
}

func (a *app) fetchModel3D(ctx context.Context, c *client, id, target string, moves []model3d.Move) (info glbInfo, err error) {
	resp, err := c.raw(ctx, "GET", strings.Replace(wire.PathModel3DFile, "{id}", id, 1), nil, nil)
	if err != nil {
		return info, err
	}
	defer resp.Body.Close()
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return info, err
	}
	f, err := os.CreateTemp(filepath.Dir(target), ".make3d-*")
	if err != nil {
		return info, err
	}
	defer os.Remove(f.Name()) // gone already when it was renamed
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxGLB+1))
	if err != nil {
		return info, err
	}
	if n > maxGLB {
		return info, fmt.Errorf("it is larger than %s", wire.FormatBytes(maxGLB))
	}
	if info, err = readGLB(f, n); err != nil {
		return info, err
	}
	if slices.ContainsFunc(moves, func(m model3d.Move) bool { return m.Text != "" }) && len(info.Moves) == len(moves) {
		if err := nameMoves(f, n, moves); err != nil {
			return info, err
		}
		if fi, err := f.Stat(); err != nil {
			return info, err
		} else if info, err = readGLB(f, fi.Size()); err != nil {
			return info, err
		}
	}
	if err := f.Chmod(0o644); err != nil {
		return info, err
	}
	if err := f.Close(); err != nil {
		return info, err
	}
	return info, os.Rename(f.Name(), target)
}

// previewModel3D fetches the service's own picture of the model. It is only a
// help, so nothing depends on it.
func (a *app) previewModel3D(ctx context.Context, c *client, id, cwd, target string) string {
	resp, err := c.raw(ctx, "GET", strings.Replace(wire.PathModel3DFile, "{id}", id, 1), url.Values{"preview": {"1"}}, nil)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	ext := wire.PictureExt(data)
	root := gitRoot(cwd)
	if err != nil || ext == "" || root == "" || ignoredDir(filepath.Join(root, visualsDir)) != nil {
		return ""
	}
	dir := filepath.Join(root, visualsDir, "make3d")
	p := filepath.Join(dir, slug(strings.TrimSuffix(filepath.Base(target), filepath.Ext(target)))+ext)
	if os.MkdirAll(dir, 0o755) != nil || os.WriteFile(p, data, 0o644) != nil {
		return ""
	}
	if rel, err := filepath.Rel(cwd, p); err == nil {
		return rel
	}
	return p
}

// nameMoves gives the movements in words the names they were ordered with. The
// service calls them by all their words. They come in the order of moves.
func nameMoves(f *os.File, size int64, moves []model3d.Move) error {
	data := make([]byte, size)
	if _, err := f.ReadAt(data, 0); err != nil {
		return err
	}
	end := 20 + int64(binary.LittleEndian.Uint32(data[12:]))
	var doc map[string]json.RawMessage
	var anims []map[string]json.RawMessage
	err := json.Unmarshal(data[20:end], &doc)
	if err == nil {
		err = json.Unmarshal(doc["animations"], &anims)
	}
	if err != nil || len(anims) != len(moves) {
		return fmt.Errorf("the movements in the GLB file cannot be named: %v", err)
	}
	for i, m := range moves {
		if m.Text != "" {
			anims[i]["name"], _ = json.Marshal(m.Name)
		}
	}
	if doc["animations"], err = json.Marshal(anims); err != nil {
		return err
	}
	text, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	for len(text)%4 != 0 {
		text = append(text, ' ')
	}
	out := slices.Concat(data[:20], text, data[end:])
	binary.LittleEndian.PutUint32(out[8:], uint32(len(out)))
	binary.LittleEndian.PutUint32(out[12:], uint32(len(text)))
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err = f.WriteAt(out, 0)
	return err
}

type glbInfo struct {
	Triangles, Materials, Textures int
	Size                           int64
	Packed                         bool // needs a reader of meshopt compression
	// Parts are the nodes with a mesh, Moves the animations.
	Parts, Moves []string
	Bones        int
}

// readGLB checks that r is a whole glTF 2.0 binary with a mesh and says what
// is in it.
func readGLB(r io.ReaderAt, size int64) (glbInfo, error) {
	info := glbInfo{Size: size}
	head := make([]byte, 20)
	if _, err := r.ReadAt(head, 0); err != nil || string(head[:4]) != "glTF" {
		return info, errors.New("it is not a GLB file")
	}
	u32 := func(i int) int64 { return int64(binary.LittleEndian.Uint32(head[i:])) }
	if u32(4) != 2 || u32(8) != size || string(head[16:]) != "JSON" || 20+u32(12) > size {
		return info, errors.New("the GLB file is damaged or cut off")
	}
	text := make([]byte, u32(12))
	if _, err := r.ReadAt(text, 20); err != nil {
		return info, err
	}
	var doc struct {
		Nodes []struct {
			Name string `json:"name"`
			Mesh *int   `json:"mesh"`
		} `json:"nodes"`
		Skins []struct {
			Joints []int `json:"joints"`
		} `json:"skins"`
		Animations []struct {
			Name string `json:"name"`
		} `json:"animations"`
		Meshes []struct {
			Primitives []struct {
				Attributes map[string]int `json:"attributes"`
				Indices    *int           `json:"indices"`
				Mode       *int           `json:"mode"`
			} `json:"primitives"`
		} `json:"meshes"`
		Accessors []struct {
			Count int `json:"count"`
		} `json:"accessors"`
		Materials []json.RawMessage `json:"materials"`
		Images    []json.RawMessage `json:"images"`
		Needs     []string          `json:"extensionsRequired"`
	}
	if err := json.Unmarshal(text, &doc); err != nil {
		return info, fmt.Errorf("the GLB file is damaged: %v", err)
	}
	info.Packed = slices.Contains(doc.Needs, "EXT_meshopt_compression")
	info.Materials, info.Textures = len(doc.Materials), len(doc.Images)
	for _, n := range doc.Nodes {
		if n.Mesh != nil {
			info.Parts = append(info.Parts, n.Name)
		}
	}
	for _, s := range doc.Skins {
		info.Bones = max(info.Bones, len(s.Joints))
	}
	for _, m := range doc.Animations {
		info.Moves = append(info.Moves, m.Name)
	}
	for _, m := range doc.Meshes {
		for _, p := range m.Primitives {
			i, ok := p.Attributes["POSITION"]
			if p.Indices != nil {
				i, ok = *p.Indices, true
			}
			if ok && i >= 0 && i < len(doc.Accessors) && (p.Mode == nil || *p.Mode == 4) {
				info.Triangles += doc.Accessors[i].Count / 3
			}
		}
	}
	if info.Triangles == 0 {
		return info, errors.New("the GLB file has no mesh")
	}
	return info, nil
}
