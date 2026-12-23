package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

// ---------------------------------------------------------------- targets

const targetsUsage = `usage: galactus targets [--json] [--no-check]

Lists the servers the user registered as deployment targets, and what of
this project runs on each:

  NAME     the name to pass to deploy, exec, rollback, backup
  KIND     test or production. Production holds real data and real users
  HOST     where it is
  SYSTEM   platform and NixOS version, or why it cannot be reached;
           HOST KEY CHANGED: nothing can be done there until the user
           re-pins it, report it with galactus ask
  RUNNING  this project's deployment there: commit, state, age
  EXEC     yes if "galactus exec" is allowed on it (default: test only)
  BACKUP   time of the last successful backup of this project's data

"cluster" is not one server but the user's production cluster, which runs
services of several projects (see galactus deploy --help).

Targets that answer are probed over SSH for this listing (a few seconds);
--no-check skips that and leaves SYSTEM and BACKUP empty. A target marked
"not ready" was never checked by the user and refuses deployments; only the
user can do that. You cannot add or change targets.
`

func (a *app) cmdTargets(args []string) int {
	fs := a.flags("targets", targetsUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	noCheck := fs.Bool("no-check", false, "do not contact the targets")
	if code, done := fs.noArgs(args); done {
		return code
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	q := url.Values{}
	if *noCheck {
		q.Set("check", "0")
	}
	var ts []wire.TargetView
	if err := c.do(context.Background(), "GET", wire.PathTargets, q, nil, &ts); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(ts)
	}
	if len(ts) == 0 {
		fmt.Fprintln(a.stdout, "no deployment targets are registered; the user adds servers in the control panel")
		return 0
	}
	now := time.Now()
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tHOST\tSYSTEM\tRUNNING\tEXEC\tBACKUP")
	var notes []string
	for _, t := range ts {
		system := "-"
		switch {
		case !t.Ready:
			system = "not ready"
			notes = append(notes, t.Name+": never checked by the user, so deployments to it are refused. Ask the user to check the target in the control panel.")
		case t.HostKeyChanged:
			system = "HOST KEY CHANGED"
			notes = append(notes, t.Name+": "+strings.Join(strings.Fields(t.Error), " "))
		case t.Checked && !t.Reachable:
			system = "unreachable"
			notes = append(notes, t.Name+": cannot be reached: "+oneLine(t.Error))
		case t.Checked:
			system = t.System
			if t.NixOSVersion != "" {
				system = strings.TrimSpace(system + " NixOS " + t.NixOSVersion)
			}
			if t.Error != "" {
				notes = append(notes, t.Name+": "+oneLine(t.Error))
			}
		}
		running := "nothing of this project"
		if d := t.Current; d != nil {
			running = fmt.Sprintf("%s %s %s ago", shortCommit(d.Commit), d.Outcome, ago(now.Sub(d.StartedAt)))
		}
		if d := t.Last; d != nil {
			switch d.Outcome {
			case wire.OutcomeRunning:
				notes = append(notes, fmt.Sprintf("%s: deployment %s of %s is in progress (%s): galactus deploy-logs %s -f", t.Name, d.ID, shortCommit(d.Commit), d.State, d.ID))
			case wire.OutcomeLive, wire.OutcomeRolledBack:
			default:
				notes = append(notes, fmt.Sprintf("%s: the latest deployment (%s, %s, %s ago) did not go live: %s", t.Name, d.ID, shortCommit(d.Commit), ago(now.Sub(d.StartedAt)), oneLine(d.Error)))
			}
		}
		exec := "no"
		if t.AllowExec {
			exec = "yes"
		}
		backup := "-"
		if b := t.Backup; b != nil {
			switch {
			case !b.Configured:
				backup = "not configured"
			case b.LastSuccess.IsZero():
				backup = "none yet"
			default:
				backup = ago(now.Sub(b.LastSuccess)) + " ago"
			}
			if b.LastError != "" {
				notes = append(notes, t.Name+": backup: "+oneLine(b.LastError))
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.Name, t.Kind, t.Host, system, running, exec, backup)
	}
	tw.Flush()
	for _, n := range notes {
		fmt.Fprintln(a.stdout, "note: "+n)
	}
	return 0
}

func shortCommit(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return orDash(c)
}

// ---------------------------------------------------------------- deploy

const deployUsage = `usage: galactus deploy TARGET [--ref REF] [--attr FLAKE_ATTR] [--allow-dirty] [--no-wait]

Deploys this project to TARGET (see galactus targets): the control plane
sends the commit to the server, the server builds the NixOS system from the
project's flake and activates it. The log streams to stdout; galactus exits
0 only when the new system is live and confirmed healthy.

WHAT IS DEPLOYED
A commit, never your working tree: by default the commit you are on (HEAD).
With uncommitted changes galactus stops and lists the files that would not
be deployed; commit them, or pass --allow-dirty to deploy HEAD without them.
--ref deploys another commit or branch of this checkout.

TEST OR PRODUCTION
Use a test target to try things; deploy there as often as you need.
A production target holds real data and real users. Deploy there when the
task says so, with a commit you have already seen working, not to
experiment. Before a production deploy the project's declared data is backed
up automatically; that cannot be skipped. You need no approval for either
kind; everything you do on a target is recorded for the user.

IF IT GOES WRONG
A build or check that fails changes nothing on the server (exit 10). A new
system that breaks the server (it cannot be reached any more, or the health
check fails) is reverted to the previous one automatically, also when the
control plane loses contact (exit 11). On failure the reason and the last
log lines are printed on stderr: fix, commit, deploy again. Exit 13 means
the state of the server could not be verified: stop and tell the user.
Exit 14 means the server now identifies itself with another SSH key
(reinstalled, or the connection is intercepted): nothing was done, only the
user can re-pin the key; report it with galactus ask and do not retry.
To go back after a deploy that went live: galactus rollback TARGET.

HOW A PROJECT DECLARES ITS DEPLOYMENT
1. flake.nix has an output nixosConfigurations.<name> for the server. <name>
   is the target name unless galactus.json or --attr says otherwise.
2. galactus.json at the repository root (optional; read from the deployed
   commit) names the persistent data to back up and how to tell that the
   deployment is healthy. Unknown fields are errors. Minimal example:
     {
       "version": 1,
       "targets": {
         "staging": {
           "flake_attr": "web",
           "state": { "directories": ["/var/lib/app"] },
           "health_check": { "command": "curl -fsS http://127.0.0.1:8080/health" }
         }
       }
     }
   Once the file exists it must list every target you deploy to ("prod": {}
   is enough). More fields (databases with dump/restore commands, services,
   pre_activate/post_activate commands, a health check by "url", retention,
   confirm_timeout_seconds) are described in docs/deployments.md of
   Galactus; a rejected file is answered with the field and what is allowed.
   Always declare a health check: without one, "live" only means the server
   still answers SSH.

THE CLUSTER
If galactus targets lists "cluster", the user has servers that share the
services of several projects. A project needs no server of its own there, and
no nixosConfigurations: it declares services, each a package of its flake that
listens on $HOST:$PORT, and Galactus decides which machine runs them:
     {
       "version": 1,
       "cluster": { "services": {
         "web": {
           "memory_mb": 256,
           "domains": ["app.example.org"],
           "health_path": "/healthz"
         }
       } }
     }
The other fields (package, command, env, persistent, health_timeout_seconds)
are in docs/cluster.md of Galactus. "galactus deploy cluster" deploys all of
the project's services at once; a version that is not healthy is taken back.
It is a production target.

EXIT CODES
  0   live
  10  failed, or canceled by the user; the target still runs what it ran before
  11  activated, found broken, reverted automatically to the previous system
  12  another deployment, rollback or backup is running on the target; wait
      (galactus deployments) and try again
  13  the state of the target is unknown or wrong; tell the user
  14  the target presented another SSH host key than the one the user
      confirmed; nothing was done. Only the user can re-pin it: report it with
      galactus ask --no-wait and do not retry
  1   no such target    2 rejected at once (bad ref, invalid galactus.json,
      uncommitted changes); nothing was started    125 galactus failed
  130 you interrupted; the deployment itself continues

Examples:
  galactus deploy staging
  galactus deploy staging 2>&1 | tail -40
  ID=$(galactus deploy prod --no-wait); galactus deploy-logs "$ID" -f
`

func (a *app) cmdDeploy(args []string) int {
	fs := a.flags("deploy", deployUsage)
	ref := fs.String("ref", "", "deploy this commit or branch `REF` instead of HEAD")
	attr := fs.String("attr", "", "nixosConfigurations attribute `FLAKE_ATTR` (default: from galactus.json, else the target name)")
	allowDirty := fs.Bool("allow-dirty", false, "deploy HEAD although there are uncommitted changes (they are not deployed)")
	noWait := fs.Bool("no-wait", false, "print the deployment ID and return; follow with galactus deploy-logs ID -f")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one target name (see galactus targets)")
	}
	req := wire.DeployRequest{Target: pos[0], Ref: *ref, FlakeAttr: *attr}
	if req.Ref == "" {
		commit, code, ok := a.headCommit(*allowDirty)
		if !ok {
			return code
		}
		req.Ref = commit
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var d wire.DeploymentView
	if err := c.do(context.Background(), "POST", wire.PathDeployments, nil, req, &d); err != nil {
		var we *wire.Error
		if errors.As(err, &we) && we.Code == wire.CodeConflict {
			fmt.Fprintf(a.stderr, "galactus: %v\ngalactus: nothing was started. See what is running with \"galactus deployments --target %s\" and try again when it has ended\n", err, req.Target)
			return wire.ExitConflict
		}
		return a.fail(err)
	}
	kind := ""
	if d.TargetKind != "" {
		kind = " (" + string(d.TargetKind) + ")"
	}
	fmt.Fprintf(a.stderr, "galactus: deployment %s: commit %s to %s%s\n", d.ID, shortCommit(d.Commit), d.TargetName, kind)
	if *noWait {
		fmt.Fprintln(a.stdout, d.ID)
		fmt.Fprintf(a.stderr, "galactus: it continues in the background; follow it with: galactus deploy-logs %s -f\n", d.ID)
		return 0
	}
	return a.followDeployment(c, d.ID)
}

// headCommit returns the commit of the working tree the CLI stands in, and
// refuses a tree with uncommitted changes unless allowed: an agent that
// deploys "its fix" while the fix is not committed would test old code and
// believe it was the new.
func (a *app) headCommit(allowDirty bool) (commit string, code int, ok bool) {
	cwd, err := a.getwd()
	if err != nil {
		return "", a.fail(fmt.Errorf("cannot determine the current directory: %v", err)), false
	}
	root := gitRoot(cwd)
	if root == "" {
		fmt.Fprintf(a.stderr, "galactus deploy: %s is not inside the project's git working tree. Run it from the checkout, or name the commit with --ref\n", cwd)
		return "", wire.ExitUsage, false
	}
	out, err := a.git(root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		fmt.Fprintf(a.stderr, "galactus deploy: cannot read HEAD of %s (%v). Commit first, or name the commit with --ref\n", root, err)
		return "", wire.ExitUsage, false
	}
	commit = strings.TrimSpace(out)
	status, err := a.git(root, "status", "--porcelain")
	if err != nil {
		return "", a.fail(fmt.Errorf("git status failed: %v", err)), false
	}
	dirty := nonEmptyLines(status)
	if len(dirty) == 0 {
		return commit, 0, true
	}
	w := a.stderr
	if allowDirty {
		fmt.Fprintf(w, "galactus: deploying commit %s WITHOUT these uncommitted changes:\n", shortCommit(commit))
	} else {
		fmt.Fprintf(w, "galactus deploy: only commits are deployed, and these changes are not committed. They would NOT be part of the deployment of %s:\n", shortCommit(commit))
	}
	for i, l := range dirty {
		if i == 30 {
			fmt.Fprintf(w, "  ... and %d more (git status)\n", len(dirty)-i)
			break
		}
		fmt.Fprintln(w, "  "+l)
	}
	if allowDirty {
		return commit, 0, true
	}
	fmt.Fprintln(w, "commit them (git add -A && git commit), or pass --allow-dirty to deploy the commit as it is. Nothing was deployed.")
	return "", wire.ExitUsage, false
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, strings.TrimRight(l, "\r"))
		}
	}
	return out
}

// tailBuffer keeps the last lines written to it.
type tailBuffer struct {
	max   int
	lines [][]byte
	part  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.part = append(t.part, p...)
	for {
		i := bytes.IndexByte(t.part, '\n')
		if i < 0 {
			break
		}
		t.lines = append(t.lines, bytes.Clone(t.part[:i]))
		t.part = t.part[i+1:]
		if len(t.lines) > t.max {
			t.lines = t.lines[1:]
		}
	}
	if len(t.part) > 16<<10 {
		t.part = t.part[len(t.part)-16<<10:]
	}
	return len(p), nil
}

// followDeployment streams a deployment's log to stdout until it ends and
// turns its outcome into the exit code.
func (a *app) followDeployment(c *client, id string) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs, stop := a.signals()
	defer stop()
	var sig os.Signal
	sigSeen := make(chan struct{})
	go func() {
		select {
		case sig = <-sigs:
			close(sigSeen)
			cancel()
		case <-ctx.Done():
		}
	}()
	interrupted := func() (int, bool) {
		select {
		case <-sigSeen:
			fmt.Fprintf(a.stderr, "galactus: stopped following. The deployment continues and cannot be canceled; see: galactus deploy-logs %s -f\n", id)
			return signalCode(sig), true
		default:
			return 0, false
		}
	}

	tail := &tailBuffer{max: 15}
	resp, err := c.raw(ctx, "GET", pathFor(wire.PathDeploymentLogs, id), url.Values{"follow": {"1"}}, nil)
	if err != nil {
		if code, ok := interrupted(); ok {
			return code
		}
		return a.fail(err)
	}
	_, copyErr := io.Copy(io.MultiWriter(a.stdout, tail), resp.Body)
	resp.Body.Close()
	if code, ok := interrupted(); ok {
		return code
	}

	// The log ends a moment before the record is final.
	var d wire.DeploymentView
	deadline := time.Now().Add(15 * time.Second)
	for {
		if err := c.do(ctx, "GET", pathFor(wire.PathDeployment, id), nil, nil, &d); err != nil {
			if code, ok := interrupted(); ok {
				return code
			}
			return a.fail(err)
		}
		if d.Outcome != wire.OutcomeRunning || time.Now().After(deadline) {
			break
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			code, _ := interrupted()
			return code
		}
	}
	if d.Outcome == wire.OutcomeRunning {
		why := ""
		if copyErr != nil {
			why = " (" + copyErr.Error() + ")"
		}
		fmt.Fprintf(a.stderr, "galactus: the log ended%s but deployment %s is still %s. It continues; check it with: galactus deploy-logs %s -f\n", why, id, d.State, id)
		return wire.ExitFailure
	}
	return a.reportDeployment(d, tail)
}

// reportDeployment prints how a finished deployment ended and returns the
// exit code for it.
func (a *app) reportDeployment(d wire.DeploymentView, tail *tailBuffer) int {
	w := a.stderr
	took := ""
	if !d.EndedAt.IsZero() && !d.StartedAt.IsZero() {
		took = " after " + d.EndedAt.Sub(d.StartedAt).Round(time.Second).String()
	}
	switch d.Outcome {
	case wire.OutcomeLive:
		fmt.Fprintf(w, "galactus: LIVE: %s runs commit %s%s (deployment %s)\n", d.TargetName, shortCommit(d.Commit), took, d.ID)
		return 0
	case wire.OutcomeRolledBack:
		fmt.Fprintf(w, "galactus: ROLLED BACK: %s runs the previous system again, commit %s%s (deployment %s)\n", d.TargetName, shortCommit(d.Commit), took, d.ID)
		return 0
	}
	code := wire.ExitDeployFailed
	switch d.Outcome {
	case wire.OutcomeCanceled:
		fmt.Fprintf(w, "galactus: CANCELED by the user%s: %s runs what it ran before. Do not deploy again unless the user asks for it.\n", took, d.TargetName)
		return code
	case wire.OutcomeReverted:
		code = wire.ExitDeployReverted
		fmt.Fprintf(w, "galactus: REVERTED%s: the new system was activated on %s, did not pass, and the server went back to the previous system by itself.\n", took, d.TargetName)
	case wire.OutcomeAttention:
		code = wire.ExitDeployAttention
		fmt.Fprintf(w, "galactus: FAILED%s, and the state of %s could not be confirmed. Do not deploy again; tell the user (galactus ask) what happened.\n", took, d.TargetName)
	default:
		fmt.Fprintf(w, "galactus: FAILED%s: %s still runs what it ran before.\n", took, d.TargetName)
	}
	fmt.Fprintf(w, "galactus: reason: %s\n", strings.TrimSpace(d.Error))
	if tail != nil && len(tail.lines) > 0 {
		fmt.Fprintf(w, "galactus: last %d log lines (all of it: galactus deploy-logs %s):\n", len(tail.lines), d.ID)
		for _, l := range tail.lines {
			fmt.Fprintf(w, "  %s\n", l)
		}
	}
	if code != wire.ExitDeployAttention {
		fmt.Fprintln(w, "galactus: fix the cause, commit, and deploy again.")
	}
	return code
}

// ---------------------------------------------------------------- history

const deploymentsUsage = `usage: galactus deployments [--target T] [--limit N] [--json]

Lists this project's deployments and rollbacks, newest first: ID, target,
result, commit, when, how long, who started it (you, another session or the
user) and why it failed. RESULT is live, rolled_back, failed (target
unchanged), reverted (activated, then reverted automatically), canceled (by
the user, target unchanged), attention (target state unknown), or the
current step of one that still runs (pending, backing_up, building,
activating). A rollback that did not finish is marked "(rollback)".
`

func (a *app) cmdDeployments(args []string) int {
	fs := a.flags("deployments", deploymentsUsage)
	target := fs.String("target", "", "only deployments to `TARGET`")
	limit := fs.Int("limit", 20, "show at most `N`")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, done := fs.noArgs(args); done {
		return code
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	q := url.Values{"limit": {strconv.Itoa(*limit)}}
	if *target != "" {
		q.Set("target", *target)
	}
	var ds []wire.DeploymentView
	if err := c.do(context.Background(), "GET", wire.PathDeployments, q, nil, &ds); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(ds)
	}
	if len(ds) == 0 {
		fmt.Fprintln(a.stdout, "this project has not been deployed yet (targets: galactus targets)")
		return 0
	}
	now := time.Now()
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "DEPLOYMENT\tTARGET\tRESULT\tCOMMIT\tSTARTED\tTOOK\tBY\tERROR")
	for _, d := range ds {
		result := d.Outcome
		if result == wire.OutcomeRunning {
			result = string(d.State)
		}
		if d.Rollback && d.Outcome != wire.OutcomeRolledBack {
			result += " (rollback)"
		}
		took := "-"
		if !d.EndedAt.IsZero() {
			took = d.EndedAt.Sub(d.StartedAt).Round(time.Second).String()
		}
		by := "the user"
		switch {
		case d.ByThisSession:
			by = "you"
		case d.SessionID != "":
			by = "session " + d.SessionID
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s ago\t%s\t%s\t%s\n", d.ID, d.TargetName, result, shortCommit(d.Commit), ago(now.Sub(d.StartedAt)), took, by, orDash(oneLine(d.Error)))
	}
	tw.Flush()
	return 0
}

const deployLogsUsage = `usage: galactus deploy-logs [ID] [-f] [--target T]

Prints the log of a deployment or rollback of this project to stdout. ID is
from "galactus deployments"; without it, the latest one (of --target T, if
given). This works for every target, also where "galactus exec" is not
allowed.

With -f it follows a running deployment to its end and exits like
"galactus deploy": 0 live or rolled back, 10 failed or canceled,
11 reverted, 13 target state unknown. Without -f it prints what there is,
then one line with the state on stderr, and exits 0.
`

func (a *app) cmdDeployLogs(args []string) int {
	fs := a.flags("deploy-logs", deployLogsUsage)
	follow := fs.Bool("f", false, "follow until the deployment ends; exit code as for deploy")
	target := fs.String("target", "", "without ID: the latest deployment to `TARGET`")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) > 1 {
		return fs.usageErr("want at most one deployment ID")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	id := "latest"
	q := url.Values{}
	if len(pos) == 1 {
		id = pos[0]
	} else if *target != "" {
		q.Set("target", *target)
	}
	var d wire.DeploymentView
	if err := c.do(context.Background(), "GET", pathFor(wire.PathDeployment, id), q, nil, &d); err != nil {
		return a.fail(err)
	}
	if *follow {
		return a.followDeployment(c, d.ID)
	}
	resp, err := c.raw(context.Background(), "GET", pathFor(wire.PathDeploymentLogs, d.ID), nil, nil)
	if err != nil {
		return a.fail(err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(a.stdout, resp.Body); err != nil {
		return a.fail(fmt.Errorf("reading the log: %v", err))
	}
	state := d.Outcome
	if state == wire.OutcomeRunning {
		state = "still running (" + string(d.State) + "); follow it with -f"
	}
	fmt.Fprintf(a.stderr, "galactus: deployment %s of %s to %s: %s\n", d.ID, shortCommit(d.Commit), d.TargetName, state)
	return 0
}

const rollbackUsage = `usage: galactus rollback TARGET [--no-wait]

Returns TARGET to the system that ran before this project's latest live
deployment there. Nothing is built; the switch is guarded like a deployment
(a rollback that breaks the server is itself reverted). The log streams to
stdout; exit codes as for "galactus deploy", 0 when the rollback is done.

A rollback does not touch data. If the newer version migrated a database,
the old code now runs against the new schema: say so to the user, who alone
can restore a backup. Two rollbacks in a row are refused (exit 12): after a
rollback, deploy a commit.
`

func (a *app) cmdRollback(args []string) int {
	fs := a.flags("rollback", rollbackUsage)
	noWait := fs.Bool("no-wait", false, "print the deployment ID and return")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one target name (see galactus targets)")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var d wire.DeploymentView
	if err := c.do(context.Background(), "POST", pathFor(wire.PathRollback, pos[0]), nil, nil, &d); err != nil {
		return a.fail(err)
	}
	fmt.Fprintf(a.stderr, "galactus: rollback %s on %s started\n", d.ID, d.TargetName)
	if *noWait {
		fmt.Fprintln(a.stdout, d.ID)
		return 0
	}
	return a.followDeployment(c, d.ID)
}

// ---------------------------------------------------------------- exec

const execUsage = `usage: galactus exec TARGET -- CMD [ARGS...]

Runs CMD on a deployment target through the control plane, as the login
user of that target, to look at a deployment: service state, logs, files.
stdout, stderr and piped stdin are streamed, and galactus exits with CMD's
exit code. CMD is executed directly; for pipes or && use sh -c '...'. You
never get SSH access or keys; every command is recorded for the user.

Targets decide whether agents may do this: by default test targets allow it
and production targets do not. Where it is not allowed, galactus exits 126;
the logs of your deployments are still available with "galactus
deploy-logs", and "galactus targets" shows what runs. Do not change a
server by hand with exec: changes belong in the flake, or the next deploy
undoes them.

Examples:
  galactus exec staging -- systemctl status app --no-pager
  galactus exec staging -- journalctl -u app -n 100 --no-pager
  galactus exec staging -- sh -c 'curl -fsS localhost:8080/health | head -c 300'
`

// parseExec returns the target and the command. ok is false when code
// should be returned.
func (a *app) parseExec(args []string) (target string, argv []string, code int, ok bool) {
	fs := a.flags("exec", execUsage)
	pos, code, done := fs.parse(args, false)
	if done {
		return "", nil, code, false
	}
	// Parsing stops at TARGET, so the "--" before the command is still there.
	if len(pos) > 1 && pos[1] == "--" {
		pos = append(pos[:1], pos[2:]...)
	}
	if len(pos) < 2 {
		return "", nil, fs.usageErr("want a target and a command: galactus exec TARGET -- CMD [ARGS...]"), false
	}
	return pos[0], pos[1:], 0, true
}

// execOn runs argv on target through r, whose writers, stdin and signals
// the caller set.
func execOn(c *client, r *runner, target string, argv []string) int {
	conn, br, err := c.startRun(pathFor(wire.PathExec, target), wire.ExecRequest{Argv: argv})
	if err != nil {
		return r.fail(err)
	}
	defer conn.Close()
	r.conn, r.quiet, r.node = conn, true, target
	if r.stdin != nil {
		go r.forwardStdin()
	} else {
		go r.send(wire.FrameStdinEOF, nil)
	}
	return r.loop(br)
}

func (a *app) cmdExec(args []string) int {
	target, argv, code, ok := a.parseExec(args)
	if !ok {
		return code
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	r := &runner{a: a, stdout: a.stdout, stderr: a.stderr, errlog: a.stderr}
	if a.forwardStdin {
		r.stdin = a.stdin
	}
	sigs, stop := a.signals()
	defer stop()
	r.sigs = sigs
	return execOn(c, r, target, argv)
}

// ---------------------------------------------------------------- backups

const backupUsage = `usage: galactus backup TARGET [--json]

Takes a backup now of the data this project declares in galactus.json
(directories and database dumps) on TARGET, and prints the snapshot. It
blocks until the backup is stored. Backups also run on a schedule and
before every production deploy, so you rarely need this; take one before a
risky migration on a test target that has data worth keeping.

There is no restore command. Restoring replaces live data and is the
user's action: if data must be brought back, tell the user which snapshot
(galactus backups TARGET) and why.
`

func (a *app) cmdBackup(args []string) int {
	fs := a.flags("backup", backupUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one target name (see galactus targets)")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var snap core.BackupSnapshot
	if err := c.do(context.Background(), "POST", pathFor(wire.PathBackups, pos[0]), nil, nil, &snap); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(snap)
	}
	fmt.Fprintf(a.stdout, "snapshot %s: %s of commit %s on %s\n", snap.ID, wire.FormatBytes(snap.SizeBytes), shortCommit(snap.Commit), pos[0])
	return 0
}

const backupsUsage = `usage: galactus backups TARGET [--json]

Shows the backup state of this project on TARGET: whether backups are
configured (the control plane has a backup location and the deployed commit
declares data in galactus.json), the last successful backup, the last
error, and the snapshots with time, size and the commit that was deployed
when each was taken.

There is no restore command: restoring replaces live data and is the user's
action. To have data restored, tell the user the snapshot ID and the reason.
`

func (a *app) cmdBackups(args []string) int {
	fs := a.flags("backups", backupsUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one target name (see galactus targets)")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var b wire.Backups
	if err := c.do(context.Background(), "GET", pathFor(wire.PathBackups, pos[0]), nil, nil, &b); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(b)
	}
	now := time.Now()
	w := a.stdout
	switch {
	case !b.Status.Configured:
		fmt.Fprintln(w, "backups: not configured for this project on this target (no backup location on the control plane, or the deployed commit declares no state in galactus.json)")
	case b.Status.LastSuccess.IsZero():
		fmt.Fprintln(w, "backups: configured, none succeeded yet")
	default:
		fmt.Fprintf(w, "backups: configured, last success %s ago (%s)\n", ago(now.Sub(b.Status.LastSuccess)), b.Status.LastSuccess.UTC().Format(time.RFC3339))
	}
	if b.Status.LastError != "" {
		fmt.Fprintf(w, "last error: %s\n", oneLine(b.Status.LastError))
	}
	if len(b.Snapshots) == 0 {
		fmt.Fprintln(w, "no snapshots")
		return 0
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SNAPSHOT\tTAKEN\tSIZE\tCOMMIT")
	for _, s := range b.Snapshots {
		fmt.Fprintf(tw, "%s\t%s ago\t%s\t%s\n", s.ID, ago(now.Sub(s.Time)), wire.FormatBytes(s.SizeBytes), shortCommit(s.Commit))
	}
	tw.Flush()
	return 0
}
