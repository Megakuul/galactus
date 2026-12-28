package main

import (
	"context"
	"fmt"
	"net"
	"text/tabwriter"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

const logsUsage = `usage: galactus logs JOB [-f]

Prints the output a job of this session produced so far, stdout to stdout
and stderr to stderr. The control plane keeps job output on disk (up to a
size cap per job), also across its restarts. With -f, follows the job until
it ends and exits with its exit code; without -f the exit code is 0.

Examples:
  galactus logs "$JOB" 2>&1 | tail -50
  galactus logs -f "$JOB"
`

func isFinal(s core.JobState) bool {
	return s == core.JobDone || s == core.JobFailed || s == core.JobCanceled
}

// noArgs parses a command that takes only flags.
func (fs *flagSet) noArgs(args []string) (code int, done bool) {
	pos, code, done := fs.parse(args, true)
	if done {
		return code, true
	}
	if len(pos) > 0 {
		return fs.usageErr("unexpected argument %q", pos[0]), true
	}
	return 0, false
}

// ---------------------------------------------------------------- preview

const noPreviews = `there are no preview links any more, and nothing was created. Point the user to
the deployed application: "galactus clusters" shows its address, and what "galactus ship" puts on
the default branch is deployed there by itself. For what is deployed nowhere, show
a picture or hand over a file with "galactus artifact", and say that it is not deployed. A program
with a window has "galactus screen" and "galactus screenshot --job"`

const screenUsage = `usage: galactus screen [--job JOB] [--json]
       galactus screen --node NODE [--json]
       galactus screen --close ID

Prints a URL where the user watches and operates a program with a window,
live, in the browser or on the phone: desktop programs, games, emulators,
graphics. It asks for the user's login. It shows
work in progress: what is delivered runs at the project's address.

Start the program with "galactus run --display --detach" first. It gets a
display of its own (1920x1080, Wayland and X11), so it needs no monitor and
nobody's desktop is touched; add --gpu for hardware rendering. Without --job,
your only running job with a display is shown. The URL stops working when the
job ends; --close removes it earlier (the ID is the first part of the URL's
host name). To look at the display yourself: "galactus screenshot --job JOB".

--node NODE shows the machine's own screen instead, with whatever its user
has on it. Only people who manage that machine can open the URL, and only
after its owner allowed it on the machine (galactus-node config
--live-screen=view, or =control to operate it too, on Linux only); otherwise
galactus exits 126. Jobs on macOS and Windows have no display of their own: with --display
they use the machine's screen.

Example:
  JOB=$(galactus run --display --detach -- ./build/game)
  galactus screenshot --job "$JOB"
  galactus screen --job "$JOB"
`

func (a *app) cmdScreen(args []string) int {
	fs := a.flags("screen", screenUsage)
	job := fs.String("job", "", "`JOB` ID whose display to show")
	node := fs.String("node", "", "show the real screen of the machine `NODE`")
	closeID := fs.String("close", "", "remove the live screen with this `ID`")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, done := fs.noArgs(args); done {
		return code
	}
	if *job != "" && *node != "" || *closeID != "" && *job+*node != "" {
		return fs.usageErr("give only one of --job, --node and --close")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	method, path, body := "POST", wire.PathScreens, any(wire.ScreenRequest{Node: *node, Job: *job})
	if *closeID != "" {
		method, path, body = "DELETE", pathFor(wire.PathScreen, *closeID), nil
	}
	var res wire.ScreenView
	if err := c.do(context.Background(), method, path, nil, body, &res); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(res)
	}
	if *closeID != "" {
		fmt.Fprintf(a.stdout, "closed live screen %s\n", res.ID)
		return 0
	}
	fmt.Fprintln(a.stdout, res.URL)
	if res.Warning != "" {
		fmt.Fprintf(a.stderr, "galactus: warning: %s\n", res.Warning)
	}
	return 0
}

// cmdPreview answers sessions that remember the command from before D159. No
// help mentions it.
func (a *app) cmdPreview([]string) int {
	fmt.Fprintln(a.stderr, "galactus: "+noPreviews)
	return wire.ExitUnavailable
}

// ---------------------------------------------------------------- sync

const syncUsage = `usage: galactus sync [--json]

Fetches the project's default branch from GitHub into your checkout as
origin/<default branch> and prints that ref. You cannot fetch from GitHub
yourself (the credential stays with the control plane); this is how you see
what was merged since the session started. It changes neither your branch
nor your files. Afterwards:
  git merge origin/main      (or: git rebase origin/main)
Do it before "galactus ship" on a long-running branch and resolve conflicts.
Then test again only what the merged changes can affect: where they touch what
you built on, and files both sides changed. Nothing if they have nothing to do
with your work.
`

func (a *app) cmdSync(args []string) int {
	fs := a.flags("sync", syncUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	if code, done := fs.noArgs(args); done {
		return code
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var res wire.SyncResult
	if err := c.do(context.Background(), "POST", wire.PathSync, nil, nil, &res); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(res)
	}
	if res.Ref == "" {
		fmt.Fprintln(a.stdout, "the project has no default branch to sync with yet")
		if res.Message != "" {
			fmt.Fprintln(a.stdout, res.Message)
		}
		return 0
	}
	switch {
	case !res.Fetched:
		fmt.Fprintf(a.stdout, "%s was not fetched\n", res.Ref)
	case res.NewCommits == 0:
		fmt.Fprintf(a.stdout, "%s is up to date: nothing new since the last sync\n", res.Ref)
	default:
		fmt.Fprintf(a.stdout, "%s has %d new commit(s) since the last sync\n", res.Ref, res.NewCommits)
	}
	if res.Message != "" {
		fmt.Fprintln(a.stdout, res.Message)
	}
	if res.Fetched {
		fmt.Fprintf(a.stdout, "to take them in: git merge %s   (or: git rebase %s)\n", res.Ref, res.Ref)
	}
	return 0
}

// ---------------------------------------------------------------- status

const statusUsage = `usage: galactus status [--json]

Shows this session as it is now: its state, model and how many messages of
the user are queued for the end of your turn; the project and its GitHub
repository; the branch and, where the control plane can tell, the checkout
as git sees it (uncommitted, unpushed, ahead of and behind the default
branch); your open questions and running jobs.
`

func (a *app) cmdStatus(args []string) int {
	fs := a.flags("status", statusUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	if code, done := fs.noArgs(args); done {
		return code
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var st wire.Status
	if err := c.do(context.Background(), "GET", wire.PathStatus, nil, nil, &st); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(st)
	}
	now := time.Now()
	w := a.stdout
	s, p := st.Session, st.Project
	fmt.Fprintf(w, "session    %s", s.ID)
	if s.Title != "" {
		fmt.Fprintf(w, " %q", s.Title)
	}
	fmt.Fprintf(w, " (%s", s.Agent)
	if s.Model != "" {
		fmt.Fprintf(w, ", %s", s.Model)
	}
	fmt.Fprintln(w, ")")
	fmt.Fprintf(w, "state      %s", orDash(string(s.State)))
	if s.State == core.SessionRunning && s.WaitsForRoom {
		fmt.Fprint(w, " (waits until the server has room)")
	}
	if s.State == core.SessionLimited && !s.LimitedUntil.IsZero() {
		fmt.Fprintf(w, " until %s", s.LimitedUntil.Format(time.RFC3339))
	}
	if s.QueuedMessages > 0 {
		fmt.Fprintf(w, "; %d message(s) from the user arrive when this turn ends", s.QueuedMessages)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "project    %s (%s)", p.Name, p.Slug)
	if p.GitHubRepo != "" {
		fmt.Fprintf(w, ", github.com/%s", p.GitHubRepo)
	} else {
		fmt.Fprint(w, ", not linked to GitHub yet")
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "branch     %s", orDash(st.Branch))
	if p.DefaultBranch != "" && p.Delivery == core.DeliveryPullRequest {
		fmt.Fprintf(w, " (pull requests target %s)", p.DefaultBranch)
	}
	fmt.Fprintln(w)
	if p.Delivery == core.DeliveryPullRequest {
		fmt.Fprintf(w, "delivery   pull_request: galactus ship opens or updates the pull request against %s\n", orDash(p.DefaultBranch))
	} else {
		fmt.Fprintf(w, "delivery   push: galactus ship puts your commits on %s (fast-forward only)\n", orDash(p.DefaultBranch))
	}
	if cs := st.Checkout; cs != nil {
		fmt.Fprintf(w, "checkout   %d uncommitted path(s), %d commit(s) not pushed; %d ahead of and %d behind %s as last fetched",
			cs.Uncommitted, cs.Unpushed, cs.Ahead, cs.Behind, orDash(cs.DefaultBranch))
		if cs.Behind > 0 {
			fmt.Fprint(w, " (galactus sync, then merge or rebase)")
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "questions  %d open\n", len(st.OpenQuestions))
	for _, q := range st.OpenQuestions {
		fmt.Fprintf(w, "  %s  %s ago  %s\n", q.ID, ago(now.Sub(q.AskedAt)), oneLine(q.Text))
	}
	active := 0
	for _, j := range st.Jobs {
		if !isFinal(j.State) {
			active++
		}
	}
	fmt.Fprintf(w, "jobs       %d active, %d total\n", active, len(st.Jobs))
	for _, j := range st.Jobs {
		if isFinal(j.State) {
			continue
		}
		d := ""
		if j.Detached {
			d = " (detached)"
		}
		fmt.Fprintf(w, "  %s  %s on %s  %s%s\n", j.ID, j.State, orDash(j.NodeName), shellJoin(j.Argv), d)
	}
	return 0
}

// ---------------------------------------------------------------- doctor

const doctorUsage = `usage: galactus doctor [--json]

Checks, without changing anything, what you can use right now and prints one
line per area: the socket to the control plane, the session, machines for
"galactus run", clusters, artifacts, sync, and the git
working tree you are in. Each line is ok, warn (works, with a caveat),
unavailable (not usable now; the rest still works) or fail (galactus itself
is broken), followed by what to do about it.

Run it first when a galactus command behaves oddly. Exit code: 0 unless a
check is "fail" (then 125).
`

func (a *app) cmdDoctor(args []string) int {
	fs := a.flags("doctor", doctorUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	if code, done := fs.noArgs(args); done {
		return code
	}
	var rep wire.Doctor
	add := func(name, status, detail, hint string) {
		rep.Checks = append(rep.Checks, wire.Check{Name: name, Status: status, Detail: detail, Hint: hint})
	}

	socket := a.getenv(wire.EnvSocket)
	switch {
	case socket == "":
		add("socket", wire.CheckFail, wire.EnvSocket+" is not set", "galactus only works inside a Galactus agent session; nothing else can be checked")
	default:
		conn, err := net.DialTimeout("unix", socket, 5*time.Second)
		if err != nil {
			add("socket", wire.CheckFail, fmt.Sprintf("cannot connect to %s: %v", socket, err), "the control plane is down or restarting, or the session was closed; wait a minute and try again")
			break
		}
		conn.Close()
		c, err := a.client()
		var srv wire.Doctor
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err = c.do(ctx, "GET", wire.PathDoctor, nil, nil, &srv)
			cancel()
		}
		if err != nil {
			add("socket", wire.CheckFail, fmt.Sprintf("%s accepts connections but does not answer: %v", socket, err), "the control plane may be older than this CLI or restarting")
			break
		}
		add("socket", wire.CheckOK, socket, "")
		rep.Checks = append(rep.Checks, srv.Checks...)
	}

	if cwd, err := a.getwd(); err != nil {
		add("tree", wire.CheckWarn, "the current directory cannot be determined: "+err.Error(), "")
	} else if root := gitRoot(cwd); root == "" {
		add("tree", wire.CheckWarn, cwd+" is not inside a git working tree", "cd into the project checkout: run, fetch and deploy take paths relative to it")
	} else if out, err := a.git(root, "status", "--porcelain"); err != nil {
		add("tree", wire.CheckWarn, "working tree "+root+"; git status failed: "+err.Error(), "")
	} else if n := len(nonEmptyLines(out)); n > 0 {
		add("tree", wire.CheckOK, fmt.Sprintf("working tree %s, %d uncommitted path(s)", root, n), "galactus run uses them; galactus ship and deploy only use commits")
	} else {
		add("tree", wire.CheckOK, "working tree "+root+", clean", "")
	}

	if *asJSON {
		if code := a.printJSON(rep); code != 0 {
			return code
		}
	} else {
		tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
		for _, ck := range rep.Checks {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", ck.Name, ck.Status, ck.Detail)
			if ck.Hint != "" {
				fmt.Fprintf(tw, "\t\t-> %s\n", ck.Hint)
			}
		}
		tw.Flush()
	}
	for _, ck := range rep.Checks {
		if ck.Status == wire.CheckFail {
			return wire.ExitFailure
		}
	}
	return 0
}
