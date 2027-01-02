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

// --------------------------------------------------------------- clusters

const clustersUsage = `usage: galactus clusters [--json]

Lists the clusters this project can be deployed to, and what of it runs in
each. A cluster is a few servers of the user that share the services of
several projects; Galactus decides which machine runs a service.

  NAME      the name to pass to deploy, rollback, backup
  MACHINES  how many answer, of how many
  RUNNING   this project's deployment there: commit, state, age
  BACKUP    time of the last successful backup of this project's data

Below that: each of this project's services with its machine, state and
domains, and the names of the secrets the user has entered for the project
there. You cannot add or change clusters, machines or secrets; the user does
that in the control panel.
`

func (a *app) cmdClusters(args []string) int {
	fs := a.flags("clusters", clustersUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	if code, done := fs.noArgs(args); done {
		return code
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var cs []wire.ClusterView
	if err := c.do(context.Background(), "GET", wire.PathClusters, nil, nil, &cs); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(cs)
	}
	if len(cs) == 0 {
		fmt.Fprintln(a.stdout, "there is no cluster; the user creates one in the control panel")
		return 0
	}
	now := time.Now()
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tMACHINES\tRUNNING\tBACKUP")
	var services, notes []string
	for _, c := range cs {
		up := 0
		for _, m := range c.Machines {
			if m.Reachable {
				up++
			}
			if m.Error != "" {
				notes = append(notes, fmt.Sprintf("%s: %s: %s", c.Name, m.Name, oneLine(m.Error)))
			}
		}
		if len(c.Machines) == 0 {
			notes = append(notes, c.Name+": has no machines yet, so deployments to it are refused. The user adds them in the control panel.")
		}
		running := "nothing of this project"
		if d := c.Current; d != nil && len(c.Services) > 0 {
			running = fmt.Sprintf("%s %s %s ago", shortCommit(d.Commit), d.Outcome, ago(now.Sub(d.StartedAt)))
		}
		if d := c.Last; d != nil {
			switch d.Outcome {
			case wire.OutcomeRunning:
				notes = append(notes, fmt.Sprintf("%s: deployment %s of %s is in progress (%s): galactus deploy-logs %s -f", c.Name, d.ID, shortCommit(d.Commit), d.State, d.ID))
			case wire.OutcomeLive, wire.OutcomeRolledBack:
			default:
				notes = append(notes, fmt.Sprintf("%s: the latest deployment (%s, %s, %s ago) did not go live: %s", c.Name, d.ID, shortCommit(d.Commit), ago(now.Sub(d.StartedAt)), oneLine(d.Error)))
			}
		}
		backup := "-"
		if b := c.Backup; b != nil {
			switch {
			case !b.Configured:
			case b.LastSuccess.IsZero():
				backup = "none yet"
			default:
				backup = ago(now.Sub(b.LastSuccess)) + " ago"
			}
			if b.LastError != "" {
				notes = append(notes, c.Name+": backup: "+oneLine(b.LastError))
			}
		}
		fmt.Fprintf(tw, "%s\t%d of %d\t%s\t%s\n", c.Name, up, len(c.Machines), running, backup)
		if len(c.Secrets) > 0 {
			services = append(services, fmt.Sprintf("%s: secrets of this project: %s", c.Name, strings.Join(c.Secrets, ", ")))
		}
		if len(c.MissingSecrets) > 0 {
			notes = append(notes, fmt.Sprintf("%s: a deployment was refused because the user has not entered %s", c.Name, strings.Join(c.MissingSecrets, ", ")))
		}
		for _, s := range c.Services {
			services = append(services, strings.TrimSpace(fmt.Sprintf("%s: %s on %s, %s %s", c.Name, s.Name, orDash(s.Machine), orDash(string(s.State)), strings.Join(append(nonEmptyLines(s.URL), s.Domains...), " "))))
			if s.IfLost != "" {
				services = append(services, "  if its server dies: "+oneLine(s.IfLost))
			}
			if s.Error != "" {
				notes = append(notes, fmt.Sprintf("%s: %s: %s", c.Name, s.Name, oneLine(s.Error)))
			}
		}
	}
	tw.Flush()
	for _, s := range services {
		fmt.Fprintln(a.stdout, s)
	}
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

const deployUsage = `usage: galactus deploy CLUSTER [--ref REF] [--address NAME] [--allow-dirty]
                       [--no-wait]

Deploys this project's services to CLUSTER (see galactus clusters): the
control plane decides which machine runs each, sends the commit there, the
machine builds the packages from the project's flake and starts them. The log
streams to stdout; galactus exits 0 only when all of them are live and
healthy.

ONLY THE FIRST TIME
Once a project runs in a cluster, every update of its default branch is
deployed there by itself, whether "galactus ship", a merged pull request or a
push brought it. Do not deploy again what you shipped; "galactus deployments"
shows how it went. A tip that failed or was rolled back is not tried again:
ship the fix. So a commit you deploy from your own branch runs only until the
default branch moves.

WHAT IS DEPLOYED
A commit, never your working tree: by default the commit you are on (HEAD).
With uncommitted changes galactus stops and lists the files that would not
be deployed; commit them, or pass --allow-dirty to deploy HEAD without them.
--ref deploys another commit or branch of this checkout. Work that was not
shipped needs a brief and a passed check first, as with galactus ship, and the
user's own checks ("checks" in galactus.json) have to pass on a machine: while
they run, deploy returns after 9 minutes with exit code 3. Run it again.

WHEN
What runs in a cluster has real data and real users, unless its name or the
user says it is there for trying things out. Deploy when the task says so,
with a commit you have already seen working, not to experiment. The data of
persistent services is backed up first; that cannot be skipped. Work that
somebody else than the project's owner had a part in needs the owner's approval
first (exit 3; see galactus ship --help); otherwise you need none. Everything
you do there is recorded for the user.

IF IT GOES WRONG
A build that fails changes nothing (exit 10). If a service does not become
healthy, all of them go back to what ran before (exit 11). On failure the
reason and the last log lines are printed on stderr: fix, commit, deploy
again. Exit 13 means that not every machine could be put back: stop and tell
the user. Exit 14 means a machine now identifies itself with another SSH key
(reinstalled, or the connection is intercepted): nothing was done; report it
with galactus ask and do not retry. To go back after a deploy that went live:
galactus rollback CLUSTER.

WHERE IT IS REACHABLE
Every project gets an address of its own, under the cluster's domain, with
DNS, certificate and login taken care of. Give the user that address when you
report finished work. Only the user can open it to
everyone, with the switch "Public" on the service in the control panel; tell
them so when they want that. The user chose the name in the
control panel, or it is made from the project's name; it stays the same from
then on. So never ask for a domain: the address is printed when the deployment
is live, and "galactus clusters" shows it. --address changes the name, for when
the user asks for another one.

HOW A PROJECT DECLARES ITS SERVICES
In galactus.json at the repository root, read from the deployed commit. If the
project has none, write it: that is part of deploying and no question for the
user. Each service is a package of the project's flake whose program listens
on $HOST:$PORT:
     {
       "version": 1,
       "cluster": { "services": {
         "web": {
           "memory_mb": 256,
           "public": true,
           "health_path": "/healthz"
         }
       } }
     }
"public" marks the one service the address leads to. The same declaration goes
to whichever cluster you name. The other fields:
     package     package of the flake (default: the service's name)
     command     program in the package and its arguments
                 (default: ["bin/<package>"])
     env         environment variables; the file is public, so no secrets
     secrets     names of the API keys and passwords the service needs, like
                 ["STRIPE_KEY"] (see SECRETS)
     persistent  true: $STATE_DIRECTORY is kept, backed up and moved along;
                 everything else but /tmp is read-only
     health_timeout_seconds   default 60
     domains     names of the user's own, only when they gave you one
Another service of the project is at $GALACTUS_<NAME>_ADDR (host:port).
docs/cluster.md of Galactus has the details. Unknown fields are errors, and a
rejected file is answered with the field and what is allowed. Always declare a health_path:
without one, "live" only means that the program runs. A service that is not
declared any more is stopped. Its data belongs to its name: under another name
a persistent service starts empty. So never rename one, leave it out or take
"persistent" away; a deployment that does is refused (exit 2) until the user
removes the service in the control panel. A domain must point at the cluster's
machines, and belongs to one project in a cluster.

SECRETS
What the program needs as an API key or a password it reads from an environment
variable. List the names under "secrets"; the user enters the values in the
control panel (Deploy, the cluster, Secrets), once per cluster, and only the
running service gets them. A deployment that lacks one is refused (exit 2) and
says what to do. So list what the program cannot work without, and never ask
for a value, invent one or write it anywhere. Without a list a service gets all
secrets of the project, with [] none. Values are masked in logs: do not print
them.

EXIT CODES
  0   live
  10  failed, or canceled by the user; the cluster runs what it ran before
  11  started, found broken, taken back automatically
  12  another deployment, rollback, move or backup of this project is running
      there; wait (galactus deployments) and try again
  13  not every machine could be put back; tell the user
  14  a machine presented another SSH host key than the one it was added
      with; nothing was done. Report it with galactus ask --no-wait and do
      not retry
  3   nothing was started: the project's checks still run; deploy again
  1   no such cluster    2 rejected at once (bad ref, invalid galactus.json,
      no room, a missing secret, uncommitted changes, a failed check); nothing
      was started    125 galactus failed
  130 you interrupted; the deployment itself continues

Examples:
  galactus deploy hetzer
  galactus deploy hetzer 2>&1 | tail -40
  ID=$(galactus deploy hetzer --no-wait); galactus deploy-logs "$ID" -f
`

func (a *app) cmdDeploy(args []string) int {
	fs := a.flags("deploy", deployUsage)
	ref := fs.String("ref", "", "deploy this commit or branch `REF` instead of HEAD")
	address := fs.String("address", "", "give the project the address `NAME`.<domain>; only when the user names one")
	despite := fs.String("despite", "", "`WHY` it is deployed although the check of the work objects or cannot take place; the user is asked")
	allowDirty := fs.Bool("allow-dirty", false, "deploy HEAD although there are uncommitted changes (they are not deployed)")
	noWait := fs.Bool("no-wait", false, "print the deployment ID and return; follow with galactus deploy-logs ID -f")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one cluster name (see galactus clusters)")
	}
	req := wire.DeployRequest{Cluster: pos[0], Ref: *ref, Address: *address, Despite: *despite, Unprepared: a.unprepared()}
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
			fmt.Fprintf(a.stderr, "galactus: %v\ngalactus: nothing was started. See what is running with \"galactus deployments --cluster %s\" and try again when it has ended\n", err, req.Cluster)
			return wire.ExitConflict
		}
		return a.fail(err)
	}
	fmt.Fprintf(a.stderr, "galactus: deployment %s: commit %s to %s\n", d.ID, shortCommit(d.Commit), d.ClusterName)
	a.sayChanged(d.ChangedChecks)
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
		fmt.Fprintf(w, "galactus: LIVE: %s runs commit %s%s (deployment %s)\n", d.ClusterName, shortCommit(d.Commit), took, d.ID)
		if d.URL != "" {
			fmt.Fprintf(w, "galactus: address: %s (behind the user's Galactus login, unless they opened it to everyone)\n", d.URL)
		}
		return 0
	case wire.OutcomeRolledBack:
		fmt.Fprintf(w, "galactus: ROLLED BACK: %s runs the previous version again, commit %s%s (deployment %s)\n", d.ClusterName, shortCommit(d.Commit), took, d.ID)
		return 0
	}
	code := wire.ExitDeployFailed
	switch d.Outcome {
	case wire.OutcomeCanceled:
		fmt.Fprintf(w, "galactus: CANCELED by the user%s: %s runs what it ran before. Do not deploy again unless the user asks for it.\n", took, d.ClusterName)
		return code
	case wire.OutcomeReverted:
		code = wire.ExitDeployReverted
		fmt.Fprintf(w, "galactus: REVERTED%s: the new version was started in %s, did not pass, and what ran before runs again.\n", took, d.ClusterName)
	case wire.OutcomeAttention:
		code = wire.ExitDeployAttention
		fmt.Fprintf(w, "galactus: FAILED%s, and the state of %s could not be confirmed. Do not deploy again; tell the user (galactus ask) what happened.\n", took, d.ClusterName)
	default:
		fmt.Fprintf(w, "galactus: FAILED%s: %s still runs what it ran before.\n", took, d.ClusterName)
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

const deploymentsUsage = `usage: galactus deployments [--cluster C] [--limit N] [--json]

Lists this project's deployments and rollbacks, newest first: ID, cluster,
result, commit, when, how long, who started it (you, another session or the
user) and why it failed. RESULT is live, rolled_back, failed (nothing
changed), reverted (started, then taken back automatically), canceled (by the
user, nothing changed), attention (state of the cluster unknown), or the
current step of one that still runs (pending, backing_up, building,
activating). A rollback that did not finish is marked "(rollback)".
`

func (a *app) cmdDeployments(args []string) int {
	fs := a.flags("deployments", deploymentsUsage)
	cluster := fs.String("cluster", "", "only deployments to `CLUSTER`")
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
	if *cluster != "" {
		q.Set("cluster", *cluster)
	}
	var ds []wire.DeploymentView
	if err := c.do(context.Background(), "GET", wire.PathDeployments, q, nil, &ds); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(ds)
	}
	if len(ds) == 0 {
		fmt.Fprintln(a.stdout, "this project has not been deployed yet (clusters: galactus clusters)")
		return 0
	}
	now := time.Now()
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "DEPLOYMENT\tCLUSTER\tRESULT\tCOMMIT\tSTARTED\tTOOK\tBY\tERROR")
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
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s ago\t%s\t%s\t%s\n", d.ID, d.ClusterName, result, shortCommit(d.Commit), ago(now.Sub(d.StartedAt)), took, startedBy(d), orDash(oneLine(d.Error)))
	}
	tw.Flush()
	return 0
}

func startedBy(d wire.DeploymentView) string {
	switch {
	case d.ByThisSession:
		return "you"
	case d.SessionID != "":
		return "session " + d.SessionID
	case d.Automatic:
		return "default branch"
	}
	return "the user"
}

const deployLogsUsage = `usage: galactus deploy-logs [ID] [-f] [--cluster C]

Prints the log of a deployment or rollback of this project to stdout. ID is
from "galactus deployments"; without it, the latest one (to --cluster C, if
given).

With -f it follows a running deployment to its end and exits like
"galactus deploy": 0 live or rolled back, 10 failed or canceled,
11 reverted, 13 state unknown. Without -f it prints what there is,
then one line with the state on stderr, and exits 0.
`

func (a *app) cmdDeployLogs(args []string) int {
	fs := a.flags("deploy-logs", deployLogsUsage)
	follow := fs.Bool("f", false, "follow until the deployment ends; exit code as for deploy")
	cluster := fs.String("cluster", "", "without ID: the latest deployment to `CLUSTER`")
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
	} else if *cluster != "" {
		q.Set("cluster", *cluster)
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
	fmt.Fprintf(a.stderr, "galactus: deployment %s of %s to %s: %s\n", d.ID, shortCommit(d.Commit), d.ClusterName, state)
	return 0
}

const rollbackUsage = `usage: galactus rollback CLUSTER [--no-wait]

Returns this project's services in CLUSTER to the version that ran before
their latest live deployment there. It is checked like a deployment, and what
does not become healthy is taken back. The log streams to stdout; exit codes
as for "galactus deploy", 0 when the rollback is done.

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
		return fs.usageErr("want exactly one cluster name (see galactus clusters)")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var d wire.DeploymentView
	if err := c.do(context.Background(), "POST", pathFor(wire.PathRollback, pos[0]), nil, nil, &d); err != nil {
		return a.fail(err)
	}
	fmt.Fprintf(a.stderr, "galactus: rollback %s on %s started\n", d.ID, d.ClusterName)
	if *noWait {
		fmt.Fprintln(a.stdout, d.ID)
		return 0
	}
	return a.followDeployment(c, d.ID)
}

// ---------------------------------------------------------------- backups

const backupUsage = `usage: galactus backup CLUSTER [--json]

Takes a backup now of the data of this project's persistent services in
CLUSTER, and prints the last snapshot. It blocks until the backup is stored.
Backups also run on a schedule and before every deployment, so you rarely
need this.

There is no restore command. Restoring replaces live data and is the
user's action: if data must be brought back, tell the user which snapshot
(galactus backups CLUSTER) and why.
`

func (a *app) cmdBackup(args []string) int {
	fs := a.flags("backup", backupUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one cluster name (see galactus clusters)")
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
	fmt.Fprintf(a.stdout, "snapshot %s: %s of commit %s in %s\n", snap.ID, wire.FormatBytes(snap.SizeBytes), shortCommit(snap.Commit), pos[0])
	return 0
}

const backupsUsage = `usage: galactus backups CLUSTER [--json]

Shows the backup state of this project in CLUSTER: whether backups are
configured (the control plane has a backup location and a service of the
project is persistent), the last successful backup, the last error, and the
snapshots with time, size and the commit that was deployed when each was
taken.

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
		return fs.usageErr("want exactly one cluster name (see galactus clusters)")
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
		fmt.Fprintln(w, "backups: not configured for this project in this cluster (no backup location on the control plane, or no persistent service)")
	case b.Status.LastSuccess.IsZero():
		fmt.Fprintln(w, "backups: configured, none succeeded yet")
	default:
		fmt.Fprintf(w, "backups: configured, last success %s ago (%s)\n", ago(now.Sub(b.Status.LastSuccess)), b.Status.LastSuccess.UTC().Format(time.RFC3339))
	}
	if b.Status.LastError != "" {
		fmt.Fprintf(w, "last error: %s\n", oneLine(b.Status.LastError))
	}
	if b.Status.Warning != "" {
		fmt.Fprintf(w, "warning: %s\n", oneLine(b.Status.Warning))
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
