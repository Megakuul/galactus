package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func (a *app) printJSON(v any) int {
	enc := json.NewEncoder(a.stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return a.fail(err)
	}
	return 0
}

// connect returns the client, or the exit code when there is none.
func (a *app) connect() (*client, int, bool) {
	c, err := a.client()
	if err != nil {
		return nil, a.fail(err), false
	}
	return c, 0, true
}

// ---------------------------------------------------------------- nodes

const nodesUsage = `usage: galactus nodes [--json]

Lists the user's machines: state, platform, CPU, the cores and memory your
jobs may use right now out of what the user allows (free/max), how fast it
is, GPUs with VRAM and APIs, and features (display; job-displays: a job with
--display gets one of its own; live-screen: its owner lets their own be
watched; kvm, isolation, nix; screenshots or no-screenshots: whether the
owner allows screen capture there). Offline and paused machines cannot run
jobs, nor can one that "refuses jobs" (it only takes isolated jobs and
cannot isolate them) or is "short of disk space"; ask the user if you need
one. One that is short of memory or updating takes jobs again by itself. On
a node with no-private-network, jobs reach the internet but not the local
network or the machine's own services.

SPEED is measured, one core/all threads, and compares across architectures;
1.0 is one core of a Ryzen 7 3800X. The first number decides how long a
single compile, link or test takes, the second a parallel build. Below the
table stands what keeps this project from running on a machine as it is, as
far as its files tell. A fast, free machine is often worth a small change.

--json prints everything, including disks, versions and tools on PATH.
`

func (a *app) cmdNodes(args []string) int {
	fs := a.flags("nodes", nodesUsage)
	asJSON := fs.Bool("json", false, "print full JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) > 0 {
		return fs.usageErr("unexpected argument %q", pos[0])
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var nodes []wire.NodeView
	if err := c.do(context.Background(), "GET", wire.PathNodes, nil, nil, &nodes); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(nodes)
	}
	if len(nodes) == 0 {
		fmt.Fprintln(a.stdout, "no machines enrolled; jobs cannot run until the user adds one")
		return 0
	}
	writeNodesTable(a.stdout, nodes, time.Now())
	if cwd, err := a.getwd(); err == nil {
		writeProjectFit(a.stdout, nodes, projectPlatforms(cwd))
	}
	return 0
}

// ---------------------------------------------------------------- jobs

const jobsUsage = `usage: galactus jobs [--json]

Lists this session's jobs, newest last: ID, state, machine, age, exit code
and command. Detached jobs are marked; their output: galactus logs JOB. A
job that waits says for what after its state ("queued: waiting for ...").
`

func (a *app) cmdJobs(args []string) int {
	fs := a.flags("jobs", jobsUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) > 0 {
		return fs.usageErr("unexpected argument %q", pos[0])
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var jobs []wire.JobInfo
	if err := c.do(context.Background(), "GET", wire.PathJobs, nil, nil, &jobs); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(jobs)
	}
	if len(jobs) == 0 {
		fmt.Fprintln(a.stdout, "no jobs in this session")
		return 0
	}
	writeJobsTable(a.stdout, jobs, time.Now())
	return 0
}

func writeJobsTable(w io.Writer, jobs []wire.JobInfo, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "JOB\tSTATE\tMACHINE\tSTARTED\tCOMMAND")
	for _, j := range jobs {
		st := string(j.State)
		if j.Exit != nil && j.Exit.Error == "" && j.State != core.JobCanceled {
			st += " (exit " + strconv.Itoa(j.Exit.ExitCode) + ")"
		} else if j.Exit != nil && j.Exit.Error != "" {
			st += " (" + j.Exit.Error + ")"
		}
		if j.Detached {
			st += ", detached"
		}
		if j.Detail != "" && !isFinal(j.State) {
			st += ": " + oneLine(j.Detail)
		}
		started := "-"
		if !j.CreatedAt.IsZero() {
			started = ago(now.Sub(j.CreatedAt)) + " ago"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", j.ID, st, orDash(j.NodeName), started, shellJoin(j.Argv))
	}
	tw.Flush()
}

const cancelUsage = `usage: galactus cancel JOB

Stops a job of this session (see galactus jobs).
`

func (a *app) cmdCancel(args []string) int {
	fs := a.flags("cancel", cancelUsage)
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one job ID")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var j wire.JobInfo
	if err := c.do(context.Background(), "POST", pathFor(wire.PathJobCancel, pos[0]), nil, nil, &j); err != nil {
		return a.fail(err)
	}
	fmt.Fprintf(a.stdout, "canceled %s\n", pos[0])
	return 0
}

func (a *app) cmdLogs(args []string) int {
	fs := a.flags("logs", logsUsage)
	follow := fs.Bool("f", false, "follow until the job ends, then exit with its code")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one job ID")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	q := url.Values{}
	if *follow {
		q.Set("follow", "1")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs, stop := a.signals()
	defer stop()
	go func() {
		select {
		case <-sigs:
			cancel()
		case <-ctx.Done():
		}
	}()
	resp, err := c.raw(ctx, "GET", pathFor(wire.PathJobLogs, pos[0]), q, nil)
	if err != nil {
		if ctx.Err() != nil {
			return wire.ExitSIGINT
		}
		return a.fail(err)
	}
	defer resp.Body.Close()
	for {
		typ, p, err := wire.ReadFrame(resp.Body)
		if err != nil {
			if ctx.Err() != nil {
				return wire.ExitSIGINT
			}
			if errors.Is(err, io.EOF) && !*follow {
				return 0
			}
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return a.fail(errors.New("lost the connection to the control plane before the job ended; the job goes on, run the same command again"))
			}
			return a.fail(fmt.Errorf("reading logs: %v", err))
		}
		switch typ {
		case wire.FrameStdout:
			a.stdout.Write(p)
		case wire.FrameStderr:
			a.stderr.Write(p)
		case wire.FrameState:
			var st proto.JobStateUpdate
			if json.Unmarshal(p, &st) == nil && st.Notice {
				fmt.Fprintf(a.stderr, "galactus: %s\n", st.Detail)
			}
		case wire.FrameExit:
			var e proto.JobExit
			_ = json.Unmarshal(p, &e)
			if !*follow {
				return 0
			}
			if e.Error != "" {
				fmt.Fprintf(a.stderr, "galactus: the job could not run: %s\n", e.Error)
				return wire.ExitFailure
			}
			if e.ExitCode < 0 || e.ExitCode > 255 {
				return 255
			}
			return e.ExitCode
		}
	}
}

// ---------------------------------------------------------------- inbox

const askUsage = `usage: galactus ask [--option "LABEL | NOTE"]... [--recommend LABEL]
                    [--details TEXT] [--image PATH]... [--no-wait]
                    [--timeout D] QUESTION

Files QUESTION in the user's inbox (web app, phone notification, Discord).
The user answers when they next look, often hours later.

By default blocks until the answer arrives and prints it on stdout. With
--no-wait prints the question ID and returns at once: continue with other
work and fetch the answer later with "galactus answer ID". With --timeout,
gives up waiting after D and exits 3; the question stays open. If your shell
tool limits how long a command may run, use --no-wait or a --timeout below
that limit.

Ask for: real product decisions with several reasonable answers, missing
credentials or accounts, destructive or irreversible steps (deleting data,
force pushes, migrations on real data, spending money), and machines that
are offline or paused when you need them.
Do not ask: what you can find out yourself (code, docs, running it), what
the project instructions already decide, style trivia, or permission for
ordinary work. Do not ask the same thing twice; check "galactus questions".

Keep it short: the user reads it on a phone and wants to answer with one tap.
  QUESTION   one decision in one or two plain sentences that make sense
             without your conversation, at most 300 characters. No report, no
             list of what you did, no options repeated.
  --option   two to four answers when they are a fixed set, the one you would
             pick first: a label of one to five words (at most 60 characters)
             and, after " | ", what it means or costs in a few words (at most
             120). The user can always answer in their own words instead.
  --recommend  the label you would pick; required with two or more options.
             "none" only when you cannot know better, e.g. which of the
             user's accounts to use.
  --details  background that is not needed to answer, folded away until the
             user opens it, Markdown, at most 2000 characters. Usually none.
Ask several decisions as several questions. At most 20 questions of a session
may be open at once. An answer you have not read when your turn ends starts
your next turn by itself.

--image shows a picture with the question (PNG, JPEG, WebP or GIF, at most
10, 10 MiB each): designs to choose from, a screenshot of what is wrong. With
--option values give one --image for each, in the same order; the user then
picks by looking: screenshots or renders of drafts, or pictures by "galactus imagine".

Examples:
  galactus ask --no-wait --recommend Paddle --option "Paddle | handles VAT for you" --option "Stripe | cheaper, more work" "Which payment provider should the shop use?"
  ID=$(galactus ask --no-wait "Please add a Cloudflare API token with DNS edit rights for example.com as CF_API_TOKEN.")
  galactus ask --timeout 5m --recommend Keep --option Keep --option "Drop | cannot be undone" "Drop the legacy_users table (2.1M rows, unused since March)?"
  galactus ask --no-wait --recommend "Winter forest" --option "Winter forest" --image a.jpg --option "Desert" --image b.jpg "Which look should the tank game have?"
`

func (a *app) cmdAsk(args []string) int {
	fs := a.flags("ask", askUsage)
	var options []string
	fs.Var(repeatFlag{&options}, "option", "an answer to offer as `\"LABEL | NOTE\"`, the note optional; repeatable")
	recommend := fs.String("recommend", "", "the `LABEL` of the option you would pick, or none")
	details := fs.String("details", "", "background `TEXT` the user can unfold")
	var images []string
	fs.Var(repeatFlag{&images}, "image", "show the picture `PATH` with the question, repeatable; with --option, one for each")
	noWait := fs.Bool("no-wait", false, "print the question ID and return; get the answer later with galactus answer; if you have stopped by then, it is sent to you")
	timeout := fs.Duration("timeout", 0, "stop waiting after this long (exit 3); the question stays open")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	text := strings.TrimSpace(strings.Join(pos, " "))
	if text == "-" {
		b, err := io.ReadAll(a.stdin)
		if err != nil {
			return a.fail(err)
		}
		text = strings.TrimSpace(string(b))
	}
	if text == "" {
		return fs.usageErr("no question given")
	}
	if len(images) > 0 && len(options) > 0 && len(images) != len(options) {
		return fs.usageErr("%d --option and %d --image: give one picture for each option, in the same order", len(options), len(images))
	}
	if len(images) > wire.MaxQuestionImages {
		return fs.usageErr("at most %d pictures fit one question", wire.MaxQuestionImages)
	}
	req := wire.AskRequest{Text: text, Details: *details}
	for i, o := range options {
		label, note, _ := strings.Cut(o, " | ")
		req.Options = append(req.Options, strings.TrimSpace(label))
		if note = strings.TrimSpace(note); note != "" {
			if req.OptionNotes == nil {
				req.OptionNotes = make([]string, len(options))
			}
			req.OptionNotes[i] = note
		}
	}
	label, _, _ := strings.Cut(*recommend, " | ")
	req.Recommended = strings.TrimSpace(label)
	switch {
	case slices.Contains(req.Options, req.Recommended):
	case req.Recommended == "none":
		req.Recommended = ""
	case req.Recommended != "":
		return fs.usageErr("--recommend %q is none of the options; give the label of one, or none", req.Recommended)
	case len(options) > 1:
		return fs.usageErr("say which option you would pick: --recommend LABEL (or --recommend none if you cannot know better)")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	for _, p := range images {
		id, err := a.uploadPicture(c, p)
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(a.stderr, "galactus ask: %v; nothing was asked\n", err)
			return wire.ExitNotFound
		}
		if err != nil {
			return a.fail(err)
		}
		req.Images = append(req.Images, id)
	}
	var q core.Question
	if err := c.do(context.Background(), "POST", wire.PathQuestions, nil, req, &q); err != nil {
		return a.fail(err)
	}
	if *noWait {
		fmt.Fprintln(a.stdout, q.ID)
		return 0
	}
	fmt.Fprintf(a.stderr, "galactus: asked the user (question %s); waiting for the answer. If you stop waiting, the question stays open: galactus answer %s\n", q.ID, q.ID)
	return a.waitAnswer(c, q.ID, *timeout)
}

// uploadPicture hands a picture to the control plane and returns the ID to
// ask with.
func (a *app) uploadPicture(c *client, path string) (string, error) {
	cwd, err := a.getwd()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	var img wire.QuestionImage
	err = c.upload(context.Background(), wire.PathQuestionImages, url.Values{"name": {filepath.Base(path)}}, f, fi.Size(), &img)
	return img.ID, err
}

func (a *app) waitAnswer(c *client, id string, timeout time.Duration) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs, stop := a.signals()
	defer stop()
	var sig os.Signal
	sigDone := make(chan struct{})
	go func() {
		defer close(sigDone)
		select {
		case sig = <-sigs:
			cancel()
		case <-ctx.Done():
		}
	}()
	q := url.Values{"wait": {"1"}}
	if timeout > 0 {
		q.Set("timeout", timeout.String())
	}
	var res core.Question
	err := c.do(ctx, "GET", pathFor(wire.PathQuestion, id), q, nil, &res)
	cancel()
	<-sigDone
	if sig != nil {
		fmt.Fprintf(a.stderr, "galactus: stopped waiting; question %s stays open: galactus answer %s\n", id, id)
		return signalCode(sig)
	}
	if err != nil {
		return a.fail(err)
	}
	return a.printAnswer(res)
}

func (a *app) printAnswer(q core.Question) int {
	if !q.Answered {
		fmt.Fprintf(a.stderr, "galactus: question %s is not answered yet; check again later with galactus answer %s\n", q.ID, q.ID)
		return wire.ExitNotAnswered
	}
	fmt.Fprintln(a.stdout, q.Answer)
	return 0
}

const answerUsage = `usage: galactus answer ID [--wait] [--timeout D] [--json]

Prints the user's answer to question ID. Exits 3 if it is not answered yet.
With --wait, blocks until it is (bounded by --timeout).
`

func (a *app) cmdAnswer(args []string) int {
	fs := a.flags("answer", answerUsage)
	wait := fs.Bool("wait", false, "block until the question is answered")
	timeout := fs.Duration("timeout", 0, "with --wait: stop waiting after this long (exit 3)")
	asJSON := fs.Bool("json", false, "print the whole question as JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one question ID")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	if *wait && !*asJSON {
		return a.waitAnswer(c, pos[0], *timeout)
	}
	q := url.Values{}
	if *wait {
		q.Set("wait", "1")
		if *timeout > 0 {
			q.Set("timeout", timeout.String())
		}
	}
	var res core.Question
	if err := c.do(context.Background(), "GET", pathFor(wire.PathQuestion, pos[0]), q, nil, &res); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		if code := a.printJSON(res); code != 0 {
			return code
		}
		if !res.Answered {
			return wire.ExitNotAnswered
		}
		return 0
	}
	return a.printAnswer(res)
}

const questionsUsage = `usage: galactus questions [--json]

Lists this session's questions the user has not answered yet.
`

func (a *app) cmdQuestions(args []string) int {
	fs := a.flags("questions", questionsUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) > 0 {
		return fs.usageErr("unexpected argument %q", pos[0])
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var qs []core.Question
	if err := c.do(context.Background(), "GET", wire.PathQuestions, nil, nil, &qs); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(qs)
	}
	if len(qs) == 0 {
		fmt.Fprintln(a.stdout, "no open questions")
		return 0
	}
	writeQuestions(a.stdout, qs, time.Now())
	return 0
}

func writeQuestions(w io.Writer, qs []core.Question, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "QUESTION\tASKED\tTEXT")
	for _, q := range qs {
		text := oneLine(q.Text)
		if len(q.Options) > 0 {
			text += " [" + strings.Join(q.Options, " | ") + "]"
		}
		fmt.Fprintf(tw, "%s\t%s ago\t%s\n", q.ID, ago(now.Sub(q.AskedAt)), text)
	}
	tw.Flush()
}

// ---------------------------------------------------------------- screenshot

const screenshotUsage = `usage: galactus screenshot --job JOB [-o FILE]
       galactus screenshot [--node NODE] [-o FILE]

Captures the display of a job started with "galactus run --display", or the
screen of a machine, and writes a PNG. Prints the
file path; open it with your image viewing tool to look at it. -o - writes
the PNG to stdout. By default the file goes to the temp directory, not your
working tree, so it is not committed by accident.

The display of a job shows only what that job draws, so nobody has to allow
it. The screen of a machine is its owner's real one, so two rules apply. The owner
must have enabled screen capture on that machine (galactus nodes shows
"screenshots" among its features; it is off unless they allow it). And a
session may only capture a machine it has run a job on in this session
(galactus run --on NODE first). Otherwise galactus exits 126 and says which
rule stopped it; if you need the screen of a machine without capture, ask
the user (galactus ask --no-wait) and say why. Without --node, the only
online machine you may capture is used.
`

func (a *app) cmdScreenshot(args []string) int {
	fs := a.flags("screenshot", screenshotUsage)
	node := fs.String("node", "", "machine `NODE` name or ID")
	job := fs.String("job", "", "`JOB` ID whose display to capture")
	out := fs.String("o", "", "output `FILE`, - for stdout")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) > 0 {
		return fs.usageErr("unexpected argument %q", pos[0])
	}
	if *job != "" && *node != "" {
		return fs.usageErr("give --job or --node, not both")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	png, name, err := c.screenshot(context.Background(), *node, *job)
	if err != nil {
		return a.fail(err)
	}
	if *out == "-" {
		a.stdout.Write(png)
		return 0
	}
	path := *out
	if path == "" {
		path = filepath.Join(os.TempDir(), fmt.Sprintf("galactus-screenshot-%s-%s.png", safeName(name), time.Now().Format("20060102-150405")))
	}
	if err := os.WriteFile(path, png, 0o644); err != nil {
		return a.fail(err)
	}
	fmt.Fprintln(a.stdout, path)
	return 0
}

func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
	if s == "" {
		return "node"
	}
	return s
}

// ---------------------------------------------------------------- ship, pr

const shipText = `
The only way work leaves the sandbox. What it does is the project's setting
("galactus status" shows it):

  push          (the default) puts this session's branch onto the project's
                default branch, if that is a fast-forward. Prints "pushed
                COMMIT to BRANCH" and the commit's URL. When the default
                branch has moved, nothing is pushed and the exit code is 12:
                run "galactus sync", rebase or merge onto origin/BRANCH, and
                ship again. The default branch is never force-pushed or
                rewritten. What you ship is live for everyone on the project
                at once: ship work that builds and passes the tests it
                needs (galactus tests).
                Wherever the project is deployed, every update of the default
                branch is deployed by itself; ship prints the addresses.
  pull_request  pushes the session branch and opens its pull request, or
                updates it (title and body too) if one is open. Prints the
                PR URL. Needs --title.

Work goes out only after "galactus brief" (what the user really wants) and,
unless the change is small, a passed "galactus check"; the refusal says what is
missing (exit 2). --despite "why" delivers although the check objects twice or
cannot take place; the user is then asked whether that is right.

Work that somebody else than the project's owner asked for or decided (started
the session, wrote to it, answered a question, wrote the idea, used its
terminal) waits for the owner's approval, unless the owner trusts them. ship
then shows them the commits and returns with exit code 3: do what does not
depend on it and end your turn; a message tells you what they decided. After
"approved" run ship again. The approval is for exactly that commit, or a clean
merge of it with the default branch; any other change is asked about anew, and
what was refused is never delivered (exit 126). Nothing gets around this, also
not --despite. When files of the look changed the owner needs to see it: give
--image PICTURE for each view that changed, or --no-image "why".

Checks the user wrote for all projects or this one ("checks" in galactus.json)
then run on a machine, one after the other, on the working tree: commit or
remove everything first. One that fails stops the delivery (exit 2, with the
end of its output). While they run or wait for a machine, ship returns after
--wait with exit code 3: run it again. A project changes them in its own
galactus.json; what is not named stays as it is for all projects:

  {"checks": {"go-test": {"run": "just test"}, "build": false,
              "lint": {"run": "golangci-lint run", "if": "go.mod", "os": "linux"}}}

"if" is a file the project must have, "os" linux, darwin or windows (without
it: Linux, or a Mac when no Linux machine is on). The checks are the user's:
switch one off only when they want that.

Commit first; only committed work on the session branch is shipped. You
cannot push yourself. --title is optional in push mode (the last commit's
subject stands in) and --body is only used for pull requests.
--body-file - reads the body from stdin.

A project may forbid agent attribution (it hides AI traces). Then a commit
with a Co-Authored-By trailer or a "Generated with" line of an agent, or such
a line in a pull request's title or body, is refused with exit code 2 and an
error naming the commit and the line: amend the commit or the text and ship
again.
`

const shipUsage = "usage: galactus ship [--title T] [--body B | --body-file F] [--despite WHY] [--wait 9m]\n                     [--image PICTURE]... [--no-image WHY]\n" + shipText

const prUsage = "usage: galactus pr [--title T] [--body B | --body-file F]\n\n" +
	"The older name of \"galactus ship\"; both do the same.\n" + shipText

func (a *app) cmdShip(args []string) int { return a.ship("ship", shipUsage, args) }

// cmdPR keeps the name agents and older instructions use.
func (a *app) cmdPR(args []string) int { return a.ship("pr", prUsage, args) }

// sayChanged has the agent tell what its work changed about the checks.
func (a *app) sayChanged(checks []string) {
	if len(checks) > 0 {
		fmt.Fprintf(a.stderr, "galactus: this changed the project's checks (%s). Tell the user so, and why\n", strings.Join(checks, "; "))
	}
}

// unprepared are the platforms the project's checks would find no toolchain on.
func (a *app) unprepared() []string {
	cwd, err := a.getwd()
	if err != nil {
		return nil
	}
	root := gitRoot(cwd)
	if root == "" {
		return nil
	}
	return projectPlatforms(root).unprepared()
}

func (a *app) ship(name, usage string, args []string) int {
	fs := a.flags(name, usage)
	title := fs.String("title", "", "what is shipped, as a `TITLE` (required for a pull request)")
	body := fs.String("body", "", "pull request description `BODY` (Markdown)")
	bodyFile := fs.String("body-file", "", "read the description from `FILE`, - for stdin")
	despite := fs.String("despite", "", "`WHY` it is delivered although the check objects or cannot take place; the user is asked")
	wait := fs.Duration("wait", 9*time.Minute, "return after `DURATION` at the latest when the project's checks still run; they go on")
	var images []string
	fs.Var(repeatFlag{&images}, "image", "`PICTURE` of the result for the owner of the project, who may have to approve it; repeatable")
	noImage := fs.String("no-image", "", "`WHY` there is no picture although files of the look changed")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) > 0 {
		return fs.usageErr("unexpected argument %q (quote the title)", pos[0])
	}
	if len(images) > wire.MaxQuestionImages {
		return fs.usageErr("at most %d pictures fit one request", wire.MaxQuestionImages)
	}
	if *body != "" && *bodyFile != "" {
		return fs.usageErr("use --body or --body-file, not both")
	}
	if *bodyFile != "" {
		var b []byte
		var err error
		if *bodyFile == "-" {
			b, err = io.ReadAll(a.stdin)
		} else {
			b, err = os.ReadFile(*bodyFile)
		}
		if err != nil {
			return a.fail(err)
		}
		*body = string(b)
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	req := wire.PRRequest{Title: *title, Body: *body, Despite: *despite, WaitMS: wait.Milliseconds()}
	req.Unprepared, req.NoImage = a.unprepared(), *noImage
	for _, p := range images {
		id, err := a.uploadPicture(c, p)
		if err != nil {
			return a.fail(err)
		}
		req.Images = append(req.Images, id)
	}
	var res wire.ShipResult
	if err := c.do(context.Background(), "POST", wire.PathShip, nil, req, &res); err != nil {
		return a.fail(err)
	}
	for _, c := range res.Checks {
		fmt.Fprintf(a.stderr, "galactus: check passed: %s\n", c)
	}
	a.sayChanged(res.ChangedChecks)
	if *asJSON {
		return a.printJSON(res)
	}
	if res.Mode != core.DeliveryPush {
		fmt.Fprintln(a.stdout, res.URL)
		a.sayDeploys("once it is merged, it is deployed", res.Deploys)
		return 0
	}
	short := res.Commit
	if len(short) > 10 {
		short = short[:10]
	}
	if res.Unchanged {
		fmt.Fprintf(a.stdout, "%s already contains %s; nothing to push\n", res.Branch, short)
		a.sayDeploys(res.Branch+" is deployed", res.Deploys)
		return 0
	}
	fmt.Fprintf(a.stdout, "pushed %s to %s\n", short, res.Branch)
	if res.URL != "" {
		fmt.Fprintln(a.stdout, res.URL)
	}
	a.sayDeploys("it is now deployed", res.Deploys)
	return 0
}

// sayDeploys tells where shipped work goes live without anybody deploying it.
// It goes to stderr: scripts read the pull request's address from stdout.
func (a *app) sayDeploys(what string, places []core.UpdatedPlace) {
	for _, p := range places {
		on, at := "", ""
		if p.Cluster != "" {
			on = " to " + p.Cluster
		}
		if p.URL != "" {
			at = ": " + p.URL
		}
		fmt.Fprintf(a.stderr, "galactus: %s%s by itself%s\n", what, on, at)
	}
	switch {
	case len(places) == 0:
	case places[0].Cluster == "":
		fmt.Fprintln(a.stderr, "galactus: this takes minutes. Give the user this address, and say that the new version appears there when it is live")
	default:
		fmt.Fprintln(a.stderr, "galactus: this takes minutes; do not run \"galactus deploy\" for it. \"galactus deployments\" shows the commit and whether it is live or failed: look before you report, and give the user this address")
	}
}

// ---------------------------------------------------------------- text

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(int(d.Seconds()), 0))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// shellJoin renders argv so it can be pasted back into a shell.
func shellJoin(argv []string) string {
	out := make([]string, len(argv))
	for i, s := range argv {
		if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`!*?[]{}()<>|&;#~") {
			out[i] = s
		} else {
			out[i] = "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
	}
	return strings.Join(out, " ")
}
