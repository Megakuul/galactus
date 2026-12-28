package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

const testsUsage = `usage: galactus tests [--json]
       galactus tests --unreliable NAME --why WHY [--on NODE]
       galactus tests --reliable NAME [--on NODE]

Shows how much this project tests (its profile decides), the last test
commands with machine, result and whether they ran on the content you have
now, suites that take too long, and tests that are known to be unreliable.
Galactus records what runs through "galactus run" and is a test by its name;
"galactus run --tests -- CMD" records any other command.

--unreliable notes a test that fails without a fault in the work, so that no
other session looks into it again: when its name turns up in the output of a
failed run, the session is told at once. Name it as the output does. First make
sure: it passes on the same content, alone or on another machine. Notes end
after 90 days. --reliable takes one back once the test is repaired or removed.

Examples:
  galactus tests --unreliable "checkout.spec.ts" --on laptop --why "browser start takes over 30 s there"
  galactus tests --reliable "checkout.spec.ts"

FLAGS
  --json             print JSON
  --on NODE          the machine NODE the note is about (default: all)
  --reliable NAME    the test NAME is reliable again
  --unreliable NAME  the test NAME fails without a fault in the work
  --why WHY          WHY it does
`

const shownRuns = 12

func (a *app) cmdTests(args []string) int {
	fs := a.flags("tests", testsUsage)
	unreliable := fs.String("unreliable", "", "the test `NAME` fails without a fault in the work")
	reliable := fs.String("reliable", "", "the test `NAME` is reliable again")
	on := fs.String("on", "", "the machine `NODE` the note is about (default: all)")
	why := fs.String("why", "", "`WHY` it does")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, done := fs.noArgs(args); done {
		return code
	}
	note := *unreliable != "" || *reliable != ""
	switch {
	case *unreliable != "" && *reliable != "":
		return fs.usageErr("--unreliable and --reliable exclude each other")
	case *unreliable != "" && strings.TrimSpace(*why) == "":
		return fs.usageErr("--why is missing: why the test fails without a fault in the work")
	case !note && (*on != "" || *why != ""):
		return fs.usageErr("--on and --why belong to --unreliable or --reliable")
	case note && *asJSON:
		return fs.usageErr("--json is for the overview")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	if note {
		req := wire.TestNote{Name: *unreliable, Node: *on, Why: *why}
		if *reliable != "" {
			req.Name, req.Reliable = *reliable, true
		}
		if err := c.do(context.Background(), http.MethodPost, wire.PathTests, nil, req, nil); err != nil {
			return a.fail(err)
		}
		fmt.Fprintln(a.stdout, "noted for all sessions of this project")
		return 0
	}
	var o core.TestOverview
	if err := c.do(context.Background(), http.MethodGet, wire.PathTests, nil, nil, &o); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(o)
	}
	tree := ""
	if cwd, err := a.getwd(); err == nil {
		tree = treeName(cwd)
	}
	printTests(a.stdout, o, tree)
	return 0
}

func printTests(w io.Writer, o core.TestOverview, tree string) {
	fmt.Fprintln(w, core.TestDepth(o.Full))
	fmt.Fprintf(w, "One test command may take %s here.\n", inSeconds(o.LimitSeconds))
	if len(o.Runs) > 0 {
		fmt.Fprintln(w, "\nLAST RUNS")
	}
	shown := 0
	for _, r := range slices.Backward(o.Runs) {
		if shown++; shown > shownRuns {
			break
		}
		where := "other content"
		if tree != "" && r.Tree == tree {
			where = "THIS content"
		}
		fmt.Fprintf(w, "  %s  %s  %s on %s, %s: %s\n", r.At.UTC().Format("2006-01-02 15:04 UTC"), r.Job, r.Outcome(), r.Node, where, r.Command)
	}
	if len(o.Heavy) > 0 {
		fmt.Fprintln(w, "\nTOO LONG (add nothing, run only the part you need)")
	}
	for _, h := range o.Heavy {
		who := ""
		if h.Session != "" {
			who = "; session " + h.Session + " was asked to shorten it"
		}
		fmt.Fprintf(w, "  %s at its fastest: %s%s\n", inSeconds(h.Seconds), h.Command, who)
	}
	if len(o.Unreliable) > 0 {
		fmt.Fprintln(w, "\nUNRELIABLE")
	}
	for _, u := range o.Unreliable {
		fmt.Fprintf(w, "  %s on %s, noted %s: %s\n", u.Name, u.Where(), u.At.UTC().Format("2006-01-02"), u.Why)
	}
}

func inSeconds(s float64) time.Duration {
	return time.Duration(s * float64(time.Second)).Round(time.Second)
}

// treeName is git's name for the content of the working tree dir is in, "" if
// git cannot tell: committed or not, without what git ignores. The index and the
// files stay as they are. The objects it writes let a later check compare a
// commit with what the tests ran on.
func treeName(dir string) string {
	root := gitRoot(dir)
	if root == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tmp, err := os.MkdirTemp("", "galactus-tree-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	// From the real index, so that git does not read unchanged files again.
	if real, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--path-format=absolute", "--git-path", "index").Output(); err == nil {
		path := strings.TrimSpace(string(real))
		fi, serr := os.Stat(path)
		if b, err := os.ReadFile(path); err == nil && serr == nil && os.WriteFile(index, b, 0o600) == nil {
			// Git reads a file again that is as new as the index.
			_ = os.Chtimes(index, fi.ModTime(), fi.ModTime())
		}
	}
	if _, err := git("add", "-A", "."); err != nil {
		return ""
	}
	tree, err := git("write-tree")
	if err != nil {
		return ""
	}
	return tree
}
