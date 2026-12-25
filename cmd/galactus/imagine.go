package main

import (
	"context"
	"errors"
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
                        [--ref PATH]... [--out DIR]
                        [--question ID | --retry] PROMPT

Generates pictures and prints their paths, one per line. An Antigravity
(Google) agent makes them with its image model (Nano Banana) in this
working tree; that spends the usage of the user's Antigravity account and
takes a minute or so per picture.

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

PROMPT says what is shown and the style, light, camera and colours, and what
it is for (- reads it from stdin). --variant says what sets one picture apart
and is repeatable; without it the pictures take different directions of their
own. --ref starts from pictures that exist, to change the one the user picked.

Pictures go to a new directory under .visuals, which git ignores. Copy a
picture that is worth keeping to where the project keeps such files. Generated
pictures show a look; they are not the thing to deliver unless asked for.

Google gives each account a quota for pictures, apart from the one for text.
When it is used up, no other account is taken without the user: this command
asks them which one to go on with, prints the ID of that question and exits 3.
Once it is answered with an account, run the same command again with
--question ID and --out DIR as printed: it makes only what is missing there.
The answer holds until the refused account makes pictures again: further
pictures go to the account the user picked without --question.
--retry tries an account that was refused before, e.g. after the user bought
credits. Which account made or refused the pictures is on stderr.

Exit 69 when no Antigravity account has pictures left or can work, with the
time each one resets, or when Google has no capacity: then describe the
directions in words and ask with those, or try again later.
`

func (a *app) cmdImagine(args []string) int {
	fs := a.flags("imagine", imagineUsage)
	n := fs.Int("n", 3, "`NUMBER` of pictures, 1 to 6, when there is no --variant")
	var variants, refs []string
	fs.Var(repeatFlag{&variants}, "variant", "`TEXT` that sets one picture apart, repeatable")
	fs.Var(repeatFlag{&refs}, "ref", "a picture `PATH` in the working tree to start from, repeatable")
	aspect := fs.String("aspect", "", "aspect `RATIO`, e.g. 16:9, 1:1 or 9:16")
	out := fs.String("out", "", "`DIR` in the working tree for the pictures (default: a new one under .visuals)")
	timeout := fs.Duration("timeout", 20*time.Minute, "give up after this long (exit 69)")
	question := fs.String("question", "", "go on with the account the user picked in the question `ID`")
	retry := fs.Bool("retry", false, "try the account although its last pictures were refused")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	prompt, err := a.textArg(pos)
	if err != nil {
		return a.fail(err)
	}
	if prompt == "" {
		return fs.usageErr("no prompt given: say what the pictures should show")
	}
	if len(variants) > 0 {
		*n = len(variants)
	}
	if *n < 1 || *n > maxPictures {
		return fs.usageErr("%d pictures: 1 to %d at a time", *n, maxPictures)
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
	for i, r := range refs {
		if refs[i], err = inTree(root, cwd, r); err != nil {
			return fs.usageErr("--ref %v", err)
		}
		if fi, err := os.Stat(filepath.Join(root, refs[i])); err != nil || !fi.Mode().IsRegular() {
			fmt.Fprintf(a.stderr, "galactus imagine: there is no picture %s\n", r)
			return wire.ExitNotFound
		}
	}
	dir := filepath.Join(visualsDir, time.Now().UTC().Format("20060102-150405"))
	if *out != "" {
		if dir, err = inTree(root, cwd, *out); err != nil {
			return fs.usageErr("--out %v", err)
		}
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	if *out == "" {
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
	if len(before) > 0 && *question == "" && !*retry {
		return fs.usageErr("%s has pictures already; name another --out", dir)
	}

	todo := missing(before, *n)
	if len(todo) == 0 {
		return fs.usageErr("%s has all %d pictures already", dir, *n)
	}
	fmt.Fprintf(a.stderr, "galactus: %d picture(s) are being made; this takes some minutes\n", len(todo))
	var res wire.DelegateResult
	req := wire.DelegateRequest{Agent: string(core.AgentAntigravity), Prompt: imaginePrompt(prompt, *n, todo, variants, refs, *aspect, filepath.ToSlash(dir)), Timeout: timeout.String(),
		Pictures: true, Question: *question, Retry: *retry}
	err = c.do(context.Background(), "POST", wire.PathDelegate, nil, req, &res)
	if err == nil && res.Failed != "" {
		err = &wire.Error{Code: wire.CodeUnavailable, Message: res.Failed}
	}
	made, perr := pictures(abs)
	if perr != nil {
		return a.fail(perr)
	}
	if res.Account != "" && len(made) > len(before) {
		fmt.Fprintf(a.stderr, "galactus: %d picture(s) made by the Google account %q\n", len(made)-len(before), res.Account)
	}
	code = 0
	if res.Refused != nil && len(missing(made, *n)) > 0 {
		code = a.picturesRefused(c, res, dir)
	}
	if len(made) <= len(before) {
		if code != wire.ExitNotAnswered {
			_ = os.Remove(abs) // only when nothing at all was left there
		}
		var we *wire.Error
		switch {
		case res.Failed != "" && code == 0:
			fmt.Fprintf(a.stderr, "galactus imagine: %v\n", err)
			return wire.ExitUnavailable
		case code != 0:
			return code
		case errors.As(err, &we) && we.Code == wire.CodeUnavailable:
			fmt.Fprintf(a.stderr, "galactus imagine: %v\ngalactus: pictures need an Antigravity account the user has connected. Without one, describe the directions in words and ask with those\n", err)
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
	if len(made) < *n {
		fmt.Fprintf(a.stderr, "galactus imagine: only %d of %d pictures were made; the number in a file name says which\n", len(made), *n)
	}
	type picture struct {
		Path    string `json:"path"`
		Variant string `json:"variant,omitempty"`
	}
	var list []picture
	for _, name := range made {
		p := picture{Path: filepath.Join(abs, name)}
		if rel, err := filepath.Rel(cwd, p.Path); err == nil {
			p.Path = rel
		}
		if i, err := strconv.Atoi(strings.TrimSuffix(name, filepath.Ext(name))); err == nil && i >= 1 && i <= len(variants) {
			p.Variant = variants[i-1]
		}
		list = append(list, p)
	}
	if *asJSON {
		if rc := a.printJSON(map[string]any{"pictures": list, "note": res.Text, "account": res.Account}); rc != 0 {
			return rc
		}
		return code
	}
	for _, p := range list {
		fmt.Fprintln(a.stdout, p.Path)
	}
	return code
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

// waitOption is the answer that takes no other account.
const waitOption = "Go on without"

// picturesRefused says which account has no pictures left and how the others
// stand, and asks the user whether to go on with one of them. It returns the
// exit code: not answered yet, or unavailable when there is nothing to ask.
func (a *app) picturesRefused(c *client, res wire.DelegateResult, dir string) int {
	r := res.Refused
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
		if slices.ContainsFunc(open, func(x wire.PictureAccount) bool { return x.Account == r.Answer }) {
			fmt.Fprintf(a.stderr, "galactus: the user picked %q for this already: run the same command again with --question %s --out %s and without --retry\n", r.Answer, r.QuestionID, dir)
			return wire.ExitNotAnswered
		}
		fmt.Fprintf(a.stderr, "galactus: the user was asked about another account and answered: %s\nThat holds until these pictures are possible again. Describe the directions in words and ask with those\n", r.Answer)
		return wire.ExitUnavailable
	}
	if len(open) == 0 {
		fmt.Fprintln(a.stderr, "galactus: no other Google account this project may use has pictures left. Describe the directions in words and ask with those")
		return wire.ExitUnavailable
	}
	ask := wire.AskRequest{Recommended: waitOption,
		Text:    r.Question,
		Details: "Google counts pictures in Antigravity per account and apart from text and from the Gemini website. Google's staff say that changing accounts automatically to get past a limit is not allowed, so Galactus asks every time."}
	for _, x := range open[:min(len(open), wire.MaxQuestionOptions-1)] {
		ask.Options, ask.OptionNotes = append(ask.Options, x.Account), append(ask.OptionNotes, x.Plan)
	}
	ask.Options, ask.OptionNotes = append(ask.Options, waitOption), append(ask.OptionNotes, "the agent works without these pictures")
	q := core.Question{ID: r.QuestionID}
	if q.ID == "" {
		if err := c.do(context.Background(), "POST", wire.PathQuestions, nil, ask, &q); err != nil {
			fmt.Fprintf(a.stderr, "galactus imagine: the user could not be asked about another account: %v\n", err)
			return wire.ExitUnavailable
		}
	}
	fmt.Fprintf(a.stderr, "galactus: the user is asked which account to go on with (question %s). Do not choose for them. Go on with other work; once `galactus answer %s` names an account, run the same command again with: --question %s --out %s\n", q.ID, q.ID, q.ID, dir)
	return wire.ExitNotAnswered
}

func imaginePrompt(prompt string, n int, todo []int, variants, refs []string, aspect, dir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Generate %d picture(s) with your image generation tool (generate_image; if you only have an image-generator sub-agent, use that).\n\nWhat they show:\n%s\n", len(todo), prompt)
	if len(variants) > 0 {
		b.WriteString("\nOne picture for each of these variants:\n")
		for i, v := range variants {
			fmt.Fprintf(&b, "%d. %s\n", i+1, v)
		}
	} else if n > 1 {
		b.WriteString("\nThey are alternatives to choose from: give each a clearly different direction (setting, mood, colours, composition), all true to the description.\n")
	}
	if len(todo) < n {
		nums := make([]string, len(todo))
		for i, t := range todo {
			nums[i] = strconv.Itoa(t)
		}
		fmt.Fprintf(&b, "\nThe others are made already: make only number %s and leave the files that are there alone.\n", strings.Join(nums, ", "))
	}
	if aspect != "" {
		fmt.Fprintf(&b, "\nAspect ratio: %s.\n", aspect)
	}
	if len(refs) > 0 {
		b.WriteString("\nStart from these pictures (paths from the root of the working tree) and pass them to the tool as input images:\n- " + strings.Join(refs, "\n- ") + "\n")
	}
	fmt.Fprintf(&b, `
Copy each result into the directory %s (from the root of the working tree) and name it by its number and its real type: 1.jpg, 2.jpg and so on. Copy a picture as soon as it is made.
Look at every picture; make one again, once, if it misses the description or has obvious faults.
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
