package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

Exit 69 when there is no Antigravity account to do it, or it is at its limit:
then describe the directions in words and ask with those.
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
	if len(before) > 0 {
		return fs.usageErr("%s has pictures already; name another --out", dir)
	}

	fmt.Fprintf(a.stderr, "galactus: %d picture(s) are being made; this takes some minutes\n", *n)
	var res wire.DelegateResult
	req := wire.DelegateRequest{Agent: string(core.AgentAntigravity), Prompt: imaginePrompt(prompt, *n, variants, refs, *aspect, filepath.ToSlash(dir)), Timeout: timeout.String()}
	err = c.do(context.Background(), "POST", wire.PathDelegate, nil, req, &res)
	made, perr := pictures(abs)
	if perr != nil {
		return a.fail(perr)
	}
	if len(made) == 0 {
		_ = os.Remove(abs) // only when nothing at all was left there
		var we *wire.Error
		switch {
		case errors.As(err, &we) && we.Code == wire.CodeUnavailable:
			fmt.Fprintf(a.stderr, "galactus imagine: %v\ngalactus: pictures need an Antigravity account the user has connected. Without one, describe the directions in words and ask with those\n", err)
			return wire.ExitUnavailable
		case err != nil:
			return a.fail(err)
		}
		fmt.Fprintf(a.stderr, "galactus imagine: no picture was made. The agent said:\n%s\n", strings.TrimSpace(res.Text))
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
		return a.printJSON(map[string]any{"pictures": list, "note": res.Text})
	}
	for _, p := range list {
		fmt.Fprintln(a.stdout, p.Path)
	}
	return 0
}

func imaginePrompt(prompt string, n int, variants, refs []string, aspect, dir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Generate %d picture(s) with your image generation tool (generate_image; if you only have an image-generator sub-agent, use that).\n\nWhat they show:\n%s\n", n, prompt)
	if len(variants) > 0 {
		b.WriteString("\nOne picture for each of these variants:\n")
		for i, v := range variants {
			fmt.Fprintf(&b, "%d. %s\n", i+1, v)
		}
	} else if n > 1 {
		b.WriteString("\nThey are alternatives to choose from: give each a clearly different direction (setting, mood, colours, composition), all true to the description.\n")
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
Never draw a picture with code, and never use one from elsewhere. If the tool is missing or fails, stop and give its error word for word.
End with one line per picture that says what it shows.`, dir)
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
