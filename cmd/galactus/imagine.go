package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

// visualsDir holds generated pictures in the working tree. It ignores itself
// in git: most pictures are drafts nobody picked.
const visualsDir = ".visuals"

const maxPictures = 6

const imagineUsage = `usage: galactus imagine [--n 3 | --variant TEXT...] [--aspect 16:9]
                        [--ref PATH]... [--out DIR] PROMPT
       galactus imagine --ref PICKED [--views front,side,back,top]
                        [--material "NAME: TEXT"]... [--out DIR] OBJECT
       galactus imagine --resume DIR [--question ID | --retry | --forget]

Generates pictures and prints their paths, one per line. An Antigravity
(Google) agent makes them with its image model (Nano Banana) in this
working tree; that spends the usage of the user's Antigravity account and
takes a minute or so per picture. The quota for pictures is small: make two or
three directions, not six, and never one you do not need.

For work whose look matters and is not settled: a game, a 3D model, a scene,
a page, a logo. Show a few directions, let the user pick, then build after the
picture:

  1. galactus imagine --aspect 16:9 --variant "desert at noon, dusty" \
       --variant "winter forest at dusk" "In-game view of a realistic tank game"
  2. galactus ask --no-wait --recommend "Winter forest" \
       --option "Desert" --image .visuals/ID/1.jpg \
       --option "Winter forest" --image .visuals/ID/2.jpg "Which look?"
  3. The answer names the pick. Open that picture and build after it; compare
     a screenshot of your result with it. If you cannot open pictures or
     another model is better at this, hand it on: galactus delegate --agent
     claude --file .visuals/ID/2.jpg "Build ... after this picture: ..."

3D MODELS AND SCENES need more than the picked picture, or their surfaces come
out much simpler than in it. Do not ask the user about any of this:

  4. Look at the pick, name its main materials, and get the other sides of the
     object and those materials:
       galactus imagine --ref .visuals/ID/2.jpg --views front,side,back,top \
         --material "camouflage: worn three-colour woodland paint, chipped" \
         --material "steel: bare track steel, scratched, rust in the recesses" \
         --material "mud: dried brown mud with small stones" "the tank"
     All views share one picture and up to four materials another, so this
     takes two from the quota. They are cut apart into DIR/views/front.jpg and
     DIR/materials/camouflage.jpg; the materials are made to repeat without
     seams. For a scene, name the views of its main object, or only materials.
     For each main object (not scenery or simple shapes) then try
       galactus make3d --views .visuals/ID --out assets/tank.glb
     A service makes a textured model from the views, far more detailed than
     code; see its --help. Then go on with step 6. If it exits 69 or 126, there is none: step 5.
  5. Build with all of them, or give them all to the builder (delegate --file
     for each). Proportions from the views. The materials are the textures:
     colour, and as grey also bump and roughness; on top mix them by masks
     (mud low down, bare metal on edges, dirt in recesses). Bevel edges, model
     the small parts the picture shows, light it like the picture. Blender
     without a screen does this on a Linux machine (Cycles on the CPU; nixpkgs
     has no finished Blender for a Mac):
       galactus run --os linux -- nix --extra-experimental-features \
         "nix-command flakes" shell nixpkgs#blender -c blender -b -P build.py
     What git ignores, .visuals too, does not reach the machine: first copy the
     textures to where the model is. Bring the render back with galactus fetch.
  6. Render from the picture's camera, then: galactus compare PICKED RENDER
     Fix what differs most and repeat; it says when to stop.

PROMPT says what is shown and the style, light, camera and colours, and what
it is for (- reads it from stdin). --variant says what sets one picture apart
and is repeatable; without it the pictures take different directions of their
own. --ref starts from pictures that exist, to change the one the user picked.

Pictures go to a new directory under .visuals, which git ignores. Copy a
picture that is worth keeping to where the project keeps such files, textures
that a model uses to the model. Generated pictures show a look; they are not
the thing to deliver unless asked for.

WHEN SOME CANNOT BE MADE (quota used up, no capacity at Google), what is there
stays, and you carry on with what does not need them: build after the pick
alone, with materials made by hand or by code. --resume DIR makes only what is
missing. For --views and --material, and with --later for others, Galactus
remembers it and tells this session when to do that, also after your turn has
ended; do not wait or poll. --forget takes that back.

Google gives each account a quota for pictures, apart from the one for text.
When it is used up, no other account is taken without the user: this command
asks them which one to go on with, prints the ID of that question and exits 3.
Once it is answered with an account: galactus imagine --resume DIR --question ID
The answer holds until the refused account makes pictures again: further
pictures go to the account the user picked without --question.
--retry tries an account that was refused before, e.g. after the user bought
credits. Which account made or refused the pictures is on stderr, and how many
pictures were taken from the quota: say so in your final message.

Exit 69 when nothing could be made: no Antigravity account has pictures left or
can work (with the time each one resets), or Google has no capacity. For
directions to pick from, describe them in words then and ask with those. For a
3D model, once the user has picked by words, order the picture of that direction
with --later -n 1 and build meanwhile; when it is there, go on with step 4.
`

// askInWords is how to go on without pictures to choose from.
const askInWords = "describe the directions in words and ask with those. If it is for a 3D model, then order the picture of the picked direction with --later -n 1 and build meanwhile: you are told when it can be made"

// picturePlan is what a directory of pictures is to hold, kept in it so that
// the missing ones can be made later (--resume).
type picturePlan struct {
	Prompt    string   `json:"prompt"`
	N         int      `json:"n"`
	Variants  []string `json:"variants,omitempty"`
	Refs      []string `json:"refs,omitempty"` // from the root of the working tree
	Aspect    string   `json:"aspect,omitempty"`
	Views     []string `json:"views,omitempty"`
	Materials []string `json:"materials,omitempty"`
	Later     bool     `json:"later,omitempty"`
	// Made counts the pictures taken from the quota for this directory.
	Made int `json:"made"`
}

const planFile = "plan.json"

func readPlan(dir string) (picturePlan, error) {
	var p picturePlan
	b, err := os.ReadFile(filepath.Join(dir, planFile))
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("%s: %v", filepath.Join(dir, planFile), err)
	}
	if p.N < 1 || p.N > maxPictures || p.Prompt == "" {
		return p, fmt.Errorf("%s is not a plan for pictures", filepath.Join(dir, planFile))
	}
	return p, nil
}

func (p picturePlan) write(dir string) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, planFile), append(b, '\n'), 0o644)
}

// names says what the pictures with these numbers show.
func (p picturePlan) names(todo []int) []string {
	sheets := p.sheets()
	var out []string
	for _, i := range todo {
		switch {
		case i <= len(sheets):
			for _, c := range sheets[i-1].cells {
				out = append(out, sheets[i-1].kind+" "+c.name)
			}
		case i <= len(p.Variants):
			out = append(out, p.Variants[i-1])
		default:
			out = append(out, fmt.Sprintf("picture %d", i))
		}
	}
	return out
}

func (a *app) cmdImagine(args []string) int {
	fs := a.flags("imagine", imagineUsage)
	var plan picturePlan
	fs.IntVar(&plan.N, "n", 3, "`NUMBER` of pictures, 1 to 6, when there is no --variant")
	fs.Var(repeatFlag{&plan.Variants}, "variant", "`TEXT` that sets one picture apart, repeatable")
	fs.Var(repeatFlag{&plan.Refs}, "ref", "a picture `PATH` in the working tree to start from, repeatable")
	fs.StringVar(&plan.Aspect, "aspect", "", "aspect `RATIO`, e.g. 16:9, 1:1 or 9:16")
	views := fs.String("views", "", "`VIEWS` of the object in --ref, up to 4 with commas, together in one picture: front,side,back,top")
	fs.Var(repeatFlag{&plan.Materials}, "material", "a surface as \"`NAME: TEXT`\", made as a texture; repeatable, up to 8, four share one picture")
	out := fs.String("out", "", "`DIR` in the working tree for the pictures (default: a new one under .visuals)")
	timeout := fs.Duration("timeout", 20*time.Minute, "give up after this long (exit 69)")
	fs.BoolVar(&plan.Later, "later", false, "tell this session when what cannot be made now is likely to work (always so with --views and --material)")
	resume := fs.String("resume", "", "make what is missing in `DIR`, without a prompt")
	forget := fs.Bool("forget", false, "with --resume: what is missing is not needed any more")
	question := fs.String("question", "", "go on with the account the user picked in the question `ID`")
	retry := fs.Bool("retry", false, "try the account although its last pictures were refused")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if *timeout <= 0 {
		return fs.usageErr("--timeout must be positive")
	}
	cwd, err := a.getwd()
	if err != nil {
		return a.fail(fmt.Errorf("cannot determine the current directory: %v", err))
	}
	root := gitRoot(cwd)
	if root == "" {
		return fs.usageErr("not inside a git working tree, which is what the agent that makes the pictures sees")
	}
	var dir string
	if *resume != "" {
		var other []string
		fs.Visit(func(f *flag.Flag) {
			if !slices.Contains([]string{"resume", "forget", "question", "retry", "timeout", "json"}, f.Name) {
				other = append(other, "--"+f.Name)
			}
		})
		if len(pos) > 0 || len(other) > 0 {
			return fs.usageErr("--resume makes what was asked for before: leave out the prompt and %s", strings.Join(append(other, "other flags"), ", "))
		}
		if dir, err = inTree(root, cwd, *resume); err != nil {
			return fs.usageErr("--resume %v", err)
		}
		if plan, err = readPlan(filepath.Join(root, dir)); errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(a.stderr, "galactus imagine: %s was not made by this command: there is no %s\n", dir, planFile)
			return wire.ExitNotFound
		} else if err != nil {
			return a.fail(err)
		}
	} else {
		if *forget {
			return fs.usageErr("--forget needs --resume DIR")
		}
		if plan.Prompt, err = a.textArg(pos); err != nil {
			return a.fail(err)
		}
		if plan.Prompt == "" {
			return fs.usageErr("no prompt given: say what the pictures should show")
		}
		if plan.Views, err = splitViews(*views); err != nil {
			return fs.usageErr("--views %v", err)
		}
		if err := checkMaterials(plan.Materials); err != nil {
			return fs.usageErr("--material %v", err)
		}
		if len(plan.Views)+len(plan.Materials) > 0 {
			if len(plan.Variants) > 0 || plan.Aspect != "" || fs.given("n") {
				return fs.usageErr("--views and --material decide the pictures themselves: leave out --n, --variant and --aspect")
			}
			if len(plan.Views) > 0 && len(plan.Refs) == 0 {
				return fs.usageErr("--views needs --ref with the picked picture: they show the same object from other sides. If there is none yet, order it first with --later -n 1; --material works without")
			}
			plan.N, plan.Later = len(plan.sheets()), true
		}
		if len(plan.Variants) > 0 {
			plan.N = len(plan.Variants)
		}
		if plan.N < 1 || plan.N > maxPictures {
			return fs.usageErr("%d pictures: 1 to %d at a time", plan.N, maxPictures)
		}
		for i, r := range plan.Refs {
			if plan.Refs[i], err = inTree(root, cwd, r); err != nil {
				return fs.usageErr("--ref %v", err)
			}
		}
		dir = filepath.Join(visualsDir, time.Now().UTC().Format("20060102-150405"))
		if *out != "" {
			if dir, err = inTree(root, cwd, *out); err != nil {
				return fs.usageErr("--out %v", err)
			}
		}
	}
	for _, r := range plan.Refs {
		if fi, err := os.Stat(filepath.Join(root, r)); !*forget && (err != nil || !fi.Mode().IsRegular()) {
			fmt.Fprintf(a.stderr, "galactus imagine: there is no picture %s\n", r)
			return wire.ExitNotFound
		}
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	if *forget {
		if _, err := picturesLater(c, dir, nil, time.Time{}); err != nil {
			return a.fail(err)
		}
		return 0
	}
	if *resume == "" && *out == "" {
		if err := ignoredDir(filepath.Join(root, visualsDir)); err != nil {
			return a.fail(err)
		}
		dir = freeDir(root, dir)
	}
	abs := filepath.Join(root, dir)
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return a.fail(err)
	}
	before, err := pictures(abs)
	if err != nil {
		return a.fail(err)
	}
	if len(before) > 0 && *resume == "" && *question == "" && !*retry {
		return fs.usageErr("%s has pictures already; name another --out, or make what is missing there with --resume %s", dir, dir)
	}
	if *resume == "" {
		if old, err := readPlan(abs); err == nil {
			plan.Made = old.Made
		}
		if err := plan.write(abs); err != nil {
			return a.fail(err)
		}
	}

	var res wire.DelegateResult
	todo := missing(before, plan.N)
	switch {
	case len(todo) == 0 && *resume == "":
		return fs.usageErr("%s has all %d pictures already", dir, plan.N)
	case len(todo) > 0:
		fmt.Fprintf(a.stderr, "galactus: %d picture(s) are being made; this takes some minutes\n", len(todo))
		req := wire.DelegateRequest{Agent: string(core.AgentAntigravity), Prompt: imaginePrompt(plan, todo, filepath.ToSlash(dir)), Timeout: timeout.String(),
			Pictures: true, Question: *question, Retry: *retry}
		err = c.do(context.Background(), "POST", wire.PathDelegate, nil, req, &res)
		if err == nil && res.Failed != "" {
			err = &wire.Error{Code: wire.CodeUnavailable, Message: res.Failed}
		}
	}
	made, perr := pictures(abs)
	if perr != nil {
		return a.fail(perr)
	}
	if n := max(res.Made, len(made)-len(before)); n > 0 {
		plan.Made += n
		if err := plan.write(abs); err != nil {
			return a.fail(err)
		}
		if res.Account != "" {
			fmt.Fprintf(a.stderr, "galactus: %d picture(s) made by the Google account %q\n", n, res.Account)
		}
		fmt.Fprintf(a.stderr, "galactus: %d picture(s) taken from the quota in this working tree so far\n", picturesTaken(root, abs))
	}
	left := missing(made, plan.N)
	code = 0
	if res.Refused != nil && len(left) > 0 {
		code = a.picturesRefused(c, res, dir, plan.Later)
	}
	a.remindPictures(c, plan, res, dir, left)
	if len(made) <= len(before) && len(todo) > 0 {
		if code != wire.ExitNotAnswered && !plan.Later && len(made) == 0 {
			_ = os.Remove(filepath.Join(abs, planFile))
			_ = os.Remove(abs) // only when nothing at all was left there
		}
		if code == 0 && !plan.Later { // picturesRefused says it for a used up quota
			defer fmt.Fprintf(a.stderr, "galactus: to go on without pictures, %s\n", askInWords)
		}
		var we *wire.Error
		switch {
		case res.Failed != "" && code == 0:
			fmt.Fprintf(a.stderr, "galactus imagine: %v\n", err)
			return wire.ExitUnavailable
		case code != 0:
			return code
		case errors.As(err, &we) && we.Code == wire.CodeUnavailable:
			fmt.Fprintf(a.stderr, "galactus imagine: %v\ngalactus: pictures need an Antigravity account the user has connected\n", err)
			return wire.ExitUnavailable
		case err != nil:
			return a.fail(err)
		}
		fmt.Fprintf(a.stderr, "galactus imagine: no picture was made%s. The agent said:\n%s\n", onAccount(res.Account), strings.TrimSpace(res.Text))
		return wire.ExitUnavailable
	}
	// What was finished before a limit or the timeout is still good.
	if err != nil {
		fmt.Fprintf(a.stderr, "galactus imagine: %v\n", err)
	}
	if len(left) > 0 {
		fmt.Fprintf(a.stderr, "galactus imagine: only %d of %d pictures were made; the number in a file name says which\n", len(made), plan.N)
	}
	type picture struct {
		Path     string `json:"path"`
		Variant  string `json:"variant,omitempty"`
		View     string `json:"view,omitempty"`
		Material string `json:"material,omitempty"`
	}
	var list []picture
	rel := func(path string) string {
		if r, err := filepath.Rel(cwd, path); err == nil {
			return r
		}
		return path
	}
	sheets := plan.sheets()
	for _, name := range made {
		p := picture{Path: rel(filepath.Join(abs, name))}
		i, err := strconv.Atoi(strings.TrimSuffix(name, filepath.Ext(name)))
		if err == nil && i >= 1 && i <= len(plan.Variants) {
			p.Variant = plan.Variants[i-1]
		}
		if err == nil && i >= 1 && i <= len(sheets) {
			s := sheets[i-1]
			if cerr := s.cut(filepath.Join(abs, name), abs); cerr != nil {
				fmt.Fprintf(a.stderr, "galactus imagine: %s could not be cut apart (%v): it shows %s\n", p.Path, cerr, strings.Join(plan.names([]int{i}), ", "))
				list = append(list, p)
				continue
			}
			for _, cell := range s.cells {
				p := picture{Path: rel(s.path(abs, cell))}
				if s.kind == sheetViews {
					p.View = cell.name
				} else {
					p.Material = cell.name
				}
				list = append(list, p)
			}
			continue
		}
		list = append(list, p)
	}
	if len(sheets) > 0 && len(list) > 0 {
		fmt.Fprintf(a.stderr, "galactus: open each of them before you use it. They were cut out of the pictures in %s; cut again yourself where a border is wrong\n", rel(abs))
	}
	if *asJSON {
		if rc := a.printJSON(map[string]any{"pictures": list, "note": res.Text, "account": res.Account, "dir": rel(abs), "missing": plan.names(left)}); rc != 0 {
			return rc
		}
		return code
	}
	for _, p := range list {
		fmt.Fprintln(a.stdout, p.Path)
	}
	return code
}

func picturesLater(c *client, dir string, missing []string, until time.Time) (time.Time, error) {
	var res wire.PicturesLaterResult
	err := c.do(context.Background(), "POST", wire.PathPictures, nil, wire.PicturesLater{Dir: filepath.ToSlash(dir), Missing: missing, Until: until}, &res)
	return res.At, err
}

// remindPictures has the session told when the missing pictures are likely to
// work, or takes that back when all are there.
func (a *app) remindPictures(c *client, plan picturePlan, res wire.DelegateResult, dir string, left []int) {
	if !plan.Later {
		return
	}
	until := res.Until
	if res.Refused != nil {
		until = res.Refused.Until
	}
	at, err := picturesLater(c, dir, plan.names(left), until)
	if len(left) == 0 {
		return // an entry that stays is only a reminder too many
	}
	names := strings.Join(plan.names(left), ", ")
	switch {
	case err != nil:
		fmt.Fprintf(a.stderr, "galactus: missing: %s. Carry on without them, and before you finish run: galactus imagine --resume %s\n", names, dir)
	case at.IsZero():
		fmt.Fprintf(a.stderr, "galactus: missing: %s. This was tried often enough; go on without them for good and tell the user which pictures are missing\n", names)
	default:
		fmt.Fprintf(a.stderr, "galactus: missing: %s. Carry on with everything that does not need them, and deliver it: this session is told at %s to make them, also when your turn has ended. Do not wait for that\n", names, at.UTC().Format("2006-01-02 15:04 MST"))
	}
}

// picturesTaken counts what was taken from the quota for all directories
// under .visuals, and for dir.
func picturesTaken(root, dir string) int {
	dirs, _ := filepath.Glob(filepath.Join(root, visualsDir, "*"))
	if !slices.Contains(dirs, dir) {
		dirs = append(dirs, dir)
	}
	n := 0
	for _, d := range dirs {
		if p, err := readPlan(d); err == nil {
			n += p.Made
		}
	}
	return n
}

// missing lists the numbers from 1 to n that made has no picture for. Pictures
// the agent named otherwise count for the first ones.
func missing(made []string, n int) []int {
	have, other := map[int]bool{}, 0
	for _, name := range made {
		if i, err := strconv.Atoi(strings.TrimSuffix(name, filepath.Ext(name))); err == nil && i >= 1 && i <= n {
			have[i] = true
		} else {
			other++
		}
	}
	var out []int
	for i := 1; i <= n; i++ {
		if have[i] {
			continue
		}
		if other > 0 {
			other--
			continue
		}
		out = append(out, i)
	}
	return out
}

func onAccount(name string) string {
	if name == "" {
		return ""
	}
	return fmt.Sprintf(" on the Google account %q", name)
}

// picturesRefused says which account has no pictures left and how the others
// stand, and asks the user whether to go on with one of them. It returns the
// exit code: not answered yet, or unavailable when there is nothing to ask.
func (a *app) picturesRefused(c *client, res wire.DelegateResult, dir string, later bool) int {
	r := res.Refused
	without := ". D" + askInWords[1:]
	if later {
		without = "" // remindPictures says how to go on
	}
	when := func(until time.Time, guess bool) string {
		if guess {
			return "Google named no reset time; worth another try after " + until.UTC().Format("2006-01-02 15:04 MST")
		}
		return "resets " + until.UTC().Format("2006-01-02 15:04 MST")
	}
	fmt.Fprintf(a.stderr, "galactus imagine: the Google account %q has no pictures left (%s)\n", res.Account, when(r.Until, r.Guess))
	if r.Message != "" {
		fmt.Fprintf(a.stderr, "Google said: %s\n", r.Message)
	}
	fmt.Fprintln(a.stderr, "This is Antigravity's quota. The Gemini app and website have limits of their own, so pictures can still work there. Text work on the account goes on.")
	var open []wire.PictureAccount
	for _, x := range r.Accounts {
		if x.Account == res.Account {
			continue
		}
		state := "may have pictures left"
		switch x.State {
		case wire.PicturesOpen:
			open = append(open, x)
		case wire.PicturesRefused:
			state = "no pictures left, " + when(x.Until, x.Guess)
		case wire.PicturesLimited:
			state = "at its usage limit, " + when(x.Until, false)
		case wire.PicturesNeedLogin:
			state = "needs a new login"
		}
		fmt.Fprintf(a.stderr, "  %q: %s\n", x.Account, state)
	}
	if r.Answer != "" {
		if slices.ContainsFunc(open, func(x wire.PictureAccount) bool { return x.Account == r.Picked }) {
			fmt.Fprintf(a.stderr, "galactus: the user picked %q for this already: run: galactus imagine --resume %s --question %s\n", r.Picked, dir, r.QuestionID)
			return wire.ExitNotAnswered
		}
		fmt.Fprintf(a.stderr, "galactus: the user was asked about another account and answered: %s\nThat holds until these pictures are possible again%s\n", r.Answer, without)
		return wire.ExitUnavailable
	}
	if len(open) == 0 {
		fmt.Fprintf(a.stderr, "galactus: no other Google account this project may use has pictures left%s\n", without)
		return wire.ExitUnavailable
	}
	ask := wire.AskRequest{Recommended: wire.PicturesWithout,
		Text:    r.Question,
		Details: "Google counts pictures in Antigravity per account and apart from text and from the Gemini website. Google's staff say that changing accounts automatically to get past a limit is not allowed, so Galactus asks every time."}
	for _, x := range open[:min(len(open), wire.MaxQuestionOptions-1)] {
		ask.Options, ask.OptionNotes = append(ask.Options, x.Account), append(ask.OptionNotes, x.Plan)
	}
	ask.Options, ask.OptionNotes = append(ask.Options, wire.PicturesWithout), append(ask.OptionNotes, "the agent works without these pictures")
	q := core.Question{ID: r.QuestionID}
	if q.ID == "" {
		if err := c.do(context.Background(), "POST", wire.PathQuestions, nil, ask, &q); err != nil {
			fmt.Fprintf(a.stderr, "galactus imagine: the user could not be asked about another account: %v\n", err)
			return wire.ExitUnavailable
		}
	}
	fmt.Fprintf(a.stderr, "galactus: the user is asked which account to go on with (question %s). Do not choose for them. Go on with everything that does not need them; once `galactus answer %s` names an account, run: galactus imagine --resume %s --question %s\n", q.ID, q.ID, dir, q.ID)
	return wire.ExitNotAnswered
}

func imaginePrompt(plan picturePlan, todo []int, dir string) string {
	var b strings.Builder
	sheets := plan.sheets()
	fmt.Fprintf(&b, "Generate %d picture(s) with your image generation tool (generate_image; if you only have an image-generator sub-agent, use that).\n\nWhat they show:\n%s\n", len(todo), plan.Prompt)
	switch {
	case len(sheets) > 0:
		b.WriteString("\nThey are references for building this as a 3D model. Exactly one picture for each of these numbers:\n")
		for i, s := range sheets {
			fmt.Fprintf(&b, "%d. %s\n", i+1, s.prompt())
		}
	case len(plan.Variants) > 0:
		b.WriteString("\nOne picture for each of these variants:\n")
		for i, v := range plan.Variants {
			fmt.Fprintf(&b, "%d. %s\n", i+1, v)
		}
	case plan.N > 1:
		b.WriteString("\nThey are alternatives to choose from: give each a clearly different direction (setting, mood, colours, composition), all true to the description.\n")
	}
	if len(todo) < plan.N {
		nums := make([]string, len(todo))
		for i, t := range todo {
			nums[i] = strconv.Itoa(t)
		}
		fmt.Fprintf(&b, "\nThe others are made already: make only number %s and leave the files that are there alone.\n", strings.Join(nums, ", "))
	}
	if plan.Aspect != "" {
		fmt.Fprintf(&b, "\nAspect ratio: %s.\n", plan.Aspect)
	}
	if len(plan.Refs) > 0 {
		b.WriteString("\nStart from these pictures (paths from the root of the working tree) and pass them to the tool as input images:\n- " + strings.Join(plan.Refs, "\n- ") + "\n")
	}
	fmt.Fprintf(&b, `
Copy each result into the directory %s (from the root of the working tree) and name it by its number and its real type: 1.jpg, 2.jpg and so on. Copy a picture as soon as it is made.
Look at every picture. The quota for pictures is small: make one again, once, only if it is of no use for its purpose, not to improve it.
Change nothing else in the working tree: no code, no documents, no commits. The project's notes on memory files do not apply to this task.
Never draw a picture with code, and never use one from elsewhere. If the tool is missing or fails, stop.
End with one line per picture that says what it shows. If the tool failed, add as the very last line %s followed by its error word for word on that same line, with the time it names. Write that line only for an error of the tool.`, dir, wire.PictureErrorMark)
	return b.String()
}

// textArg is the text a command was given: its arguments, or stdin for "-".
func (a *app) textArg(pos []string) (string, error) {
	text := strings.TrimSpace(strings.Join(pos, " "))
	if text != "-" {
		return text, nil
	}
	b, err := io.ReadAll(a.stdin)
	return strings.TrimSpace(string(b)), err
}

// inTree returns path, which is relative to cwd, relative to root.
func inTree(root, cwd, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return "", fmt.Errorf("%s must be inside the git working tree: the agent that makes the pictures sees nothing else", path)
	}
	return rel, nil
}

func ignoredDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ignore := filepath.Join(dir, ".gitignore")
	if _, err := os.Lstat(ignore); err == nil {
		return nil
	}
	return os.WriteFile(ignore, []byte("*\n"), 0o644)
}

// freeDir is dir, or dir with a number when two calls share a second.
func freeDir(root, dir string) string {
	for i := 1; ; i++ {
		d := dir
		if i > 1 {
			d = fmt.Sprintf("%s-%d", dir, i)
		}
		if err := os.Mkdir(filepath.Join(root, d), 0o755); !errors.Is(err, os.ErrExist) {
			return d
		}
	}
}

// pictures lists the pictures in dir, going by their content, in the order of
// their numbers. A wrong extension is put right.
func pictures(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		ext, err := pictureExt(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		if ext == "" {
			continue
		}
		name := e.Name()
		if old := strings.ToLower(filepath.Ext(name)); old != ext && !(old == ".jpeg" && ext == ".jpg") {
			right := strings.TrimSuffix(name, filepath.Ext(name)) + ext
			if _, err := os.Lstat(filepath.Join(dir, right)); errors.Is(err, os.ErrNotExist) && os.Rename(filepath.Join(dir, name), filepath.Join(dir, right)) == nil {
				name = right
			}
		}
		out = append(out, name)
	}
	sort.SliceStable(out, func(i, j int) bool {
		x, errX := strconv.Atoi(strings.TrimSuffix(out[i], filepath.Ext(out[i])))
		y, errY := strconv.Atoi(strings.TrimSuffix(out[j], filepath.Ext(out[j])))
		if errX != nil || errY != nil {
			return errX == nil && errY != nil
		}
		return x < y
	})
	return out, nil
}

func pictureExt(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	return wire.PictureExt(head[:n]), nil
}
