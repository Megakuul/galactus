package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/model3d"
)

const edit3dUsage = `usage: galactus edit3d --out FILE.glb --parts simple|balanced|detailed MODEL.glb
       galactus edit3d --out FILE.glb --rig biped [--move walk]...
                       [--move "NAME SECONDS: TEXT"]... MODEL.glb
       galactus edit3d --out FILE.glb --low-poly 10000 [--rig ...] MODEL.glb
       galactus edit3d --moves biped

Has the paid service of "galactus make3d" (Tripo Studio) work on a GLB: one from
make3d, or any other up to 100 MB, such as one the user made on its website.
MODEL.glb stays as it is. Each step spends credits of the user, so do one only
when the object needs it:

  --parts      40  cuts the model into parts, each a node of its own. Start with
                   simple: a tank came as hull, turret, gun, hatch, and the tracks
                   of each side with their wheels.
  --low-poly   35  few, even triangles (at most 20000), with the detail baked in.
                   First try galactus shrink3d, which costs nothing. This one
                   keeps wheels rounder and rails cleaner from close up.
  --rig        20  a skeleton, for a character or creature: biped, quadruped,
                   hexapod, octopod, avian, serpentine or aquatic. It stands
                   alone, limbs apart from the body and from each other: a hand that
                   touches the hip pulls the clothes along when it moves.
                   At most 300000 triangles.
  --move       10  a ready-made movement, by its name from --moves BODY.
  --move       30  a movement in words, 1 to 10 seconds, for a biped only:
                   "wave 3s: raises the right hand and waves twice"

--parts goes with neither --rig nor --low-poly; shrink3d makes parts lighter.
Several --move go into one file, up to ten at once, each under its name. --moves
lists the ready-made ones and costs nothing: about a hundred for a biped (walk,
run, idle, jump, slash ...), one or none for the other bodies.

What is paid for is not paid for again for six days: the same command costs
nothing, and another movement for the same MODEL.glb costs only
that movement (which lasts as long as its skeleton). So give the model as it was,
not the result of an earlier edit. If a step fails, the steps before it are kept.
--again pays for everything anew, for a result that came out badly; what you
order after it, without --again, builds on the newest result.

Code moves what is stiff: a turret, wheels, a door, a gun that recoils. Turn
their nodes; no skeleton is needed. The parts are called tripo_part_0 and so on:
draw each in a colour of its own to see which is which. Their origin is the
middle of the part, so set the pivot yourself (the middle of the turret's ring,
the hinge of the door), and turn what sits on the turret with it. Where a part
was cut off, both sides are open inside. A turret hides that; where it shows, put
a plain disc there.

The ready-made walk carries the figure forward and does not start over in place:
only the bone Hip moves along. When your code moves the figure, keep the Hip's
position on the ground plane where it is at the start of the movement.

Look at the result before you use it, and do not pay for more tries than one.
Name the price, and the service, in your final message.

EXIT CODES
  12   FILE exists already.
  69   it cannot be done: nobody is logged in to the service, the limit of the
       month or the credits are used up, or the service refuses the model. Do
       not wait and do not ask for a login: do it in Blender or in code, and
       tell the user in one sentence what was missing.
  126  the user this session works for may not spend those credits: the same.
`

// maxRigFaces is where Tripo warns that a skeleton may fail (2026-12-26).
const maxRigFaces = 300_000

func (a *app) cmdEdit3D(args []string) int {
	fs := a.flags("edit3d", edit3dUsage)
	var e model3d.Edit
	var moves []string
	out := fs.String("out", "", "`FILE` for the result, ending in .glb")
	fs.StringVar(&e.Parts, "parts", "", "cut into parts, `HOW` finely: "+strings.Join(model3d.PartSizes, ", "))
	fs.IntVar(&e.LowPoly, "low-poly", 0, "make it anew with this `NUMBER` of triangles")
	fs.StringVar(&e.Rig, "rig", "", "give it the skeleton of a `BODY`: "+strings.Join(model3d.Bodies, ", "))
	fs.Var(repeatFlag{&moves}, "move", "a movement, by its `NAME` or as \"NAME SECONDS: TEXT\", repeatable")
	list := fs.String("moves", "", "list the ready-made movements for a `BODY`, and do nothing")
	again := fs.Bool("again", false, "pay for all of it anew")
	timeout := fs.Duration("timeout", 30*time.Minute, "stop waiting after this long; the same command goes on")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if *list != "" {
		c, code, ok := a.connect()
		if !ok {
			return code
		}
		var all []model3d.Motion
		if err := c.do(context.Background(), "GET", wire.PathModel3DMoves, url.Values{"rig": {*list}}, nil, &all); err != nil {
			return a.fail(err)
		}
		if *asJSON {
			return a.printJSON(all)
		}
		for _, m := range all {
			fmt.Fprintf(a.stdout, "%s\t%s\t%s\n", m.ID, m.Title, m.Kind)
		}
		if len(all) == 0 {
			fmt.Fprintf(a.stderr, "galactus: there are no ready-made movements for the body %s\n", *list)
		}
		return 0
	}
	for _, text := range moves {
		m, err := parseMove(text)
		if err != nil {
			return fs.usageErr("--move %v", err)
		}
		e.Moves = append(e.Moves, m)
	}
	switch {
	case !strings.EqualFold(filepath.Ext(*out), ".glb"):
		return fs.usageErr("--out FILE.glb says where the result goes")
	case len(pos) != 1:
		return fs.usageErr("give one MODEL.glb")
	case *timeout <= 0:
		return fs.usageErr("--timeout must be positive")
	}
	if err := e.Check(); err != nil {
		return fs.usageErr("%v", err)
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
	if _, err := os.Lstat(target); err == nil {
		fmt.Fprintf(a.stderr, "galactus edit3d: %s exists already; name another --out, or remove it first\n", *out)
		return wire.ExitConflict
	}
	f, err := os.Open(at(pos[0]))
	if err != nil {
		fmt.Fprintf(a.stderr, "galactus edit3d: %v\n", err)
		return wire.ExitNotFound
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return a.fail(err)
	}
	if fi.Size() > wire.MaxModel3DFile {
		return fs.usageErr("%s is larger than %s: make it lighter with galactus shrink3d first", pos[0], wire.FormatBytes(wire.MaxModel3DFile))
	}
	info, err := readGLB(f, fi.Size())
	if err != nil {
		return fs.usageErr("%s: %v", pos[0], err)
	}
	if e.Rig != "" && e.LowPoly == 0 && info.Triangles > maxRigFaces {
		return fs.usageErr("%s has %d triangles, and the service gives a skeleton to %d at most: make it lighter with galactus shrink3d first", pos[0], info.Triangles, maxRigFaces)
	}
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	fw, err := mw.CreateFormFile("model", "model.glb")
	if err == nil {
		_, err = io.Copy(fw, io.NewSectionReader(f, 0, fi.Size()))
	}
	if err != nil {
		return a.fail(err)
	}
	how, err := json.Marshal(e)
	if err != nil {
		return a.fail(err)
	}
	mw.WriteField("edit", string(how))
	mw.WriteField("again", strconv.FormatBool(*again))
	mw.Close()
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	var m wire.Model3D
	order := func() (err error) {
		m, err = orderModel3D(ctx, c, wire.PathModel3DEdits, mw.FormDataContentType(), form.Bytes())
		return err
	}
	if *again { // each time would be paid for
		err = order()
	} else {
		err = a.through(ctx, order)
	}
	if err != nil {
		var we *wire.Error
		if !errors.As(err, &we) {
			fmt.Fprintln(a.stderr, "galactus edit3d: it is not known whether the order was taken: run the same command again WITHOUT --again, which finds out and never pays twice")
		}
		code := a.fail(err)
		if code == wire.ExitUnavailable || code == wire.ExitForbidden {
			fmt.Fprintln(a.stderr, "galactus: do not wait for it: do it in Blender or in code, and tell the user in one sentence what was missing")
		}
		return code
	}
	if m.Reused {
		fmt.Fprintf(a.stderr, "galactus: this was ordered before (%s); it is not paid for again\n", credits(m.Credits))
	} else {
		fmt.Fprintf(a.stderr, "galactus: %s works on it for %s; this takes some minutes\n", m.Service, credits(m.Credits))
	}
	return a.collect3D(ctx, c, "edit3d", m, e.Moves, *out, target, cwd, *timeout, *asJSON)
}

// parseMove reads "walk" or "wave 3s: raises the right hand".
func parseMove(text string) (model3d.Move, error) {
	if strings.HasPrefix(text, "preset:") {
		return model3d.Move{Name: text}, nil
	}
	head, words, described := strings.Cut(text, ":")
	if !described {
		return model3d.Move{Name: strings.TrimSpace(text)}, nil
	}
	m := model3d.Move{Text: strings.TrimSpace(words)}
	w := strings.Fields(head)
	if len(w) > 1 {
		if s, ok := strings.CutSuffix(strings.ToLower(w[len(w)-1]), "s"); ok {
			if n, err := strconv.ParseFloat(s, 64); err == nil {
				m.Seconds, w = n, w[:len(w)-1]
			}
		}
	}
	if m.Name = strings.Join(w, "-"); m.Name == "" || m.Text == "" || m.Seconds == 0 {
		return m, fmt.Errorf("%q: write it as \"NAME SECONDS: what happens\", e.g. \"wave 3s: raises the right hand and waves\"", text)
	}
	return m, nil
}
