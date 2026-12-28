package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

const briefUsage = `usage: galactus brief
       galactus brief --goal G --expects E... --annoys A... --example X...
                      [--assume S]... [--deviation D]...
       galactus brief --small WHAT
       galactus brief --same

Writes down what the user really wants, before you change anything for it.
People say what they want in a few words and expect the rest to be obvious.
Without flags it prints what the user has (model accounts with plan and
usage, machines, clusters): make the examples from that.

  --goal       what they want to achieve: the purpose, not the wording
  --expects    what they take for granted without saying it; repeatable
  --annoys     what would annoy them; repeatable
  --example    "situation => result a reasonable person expects", with real
               names and numbers; one to three, among them an awkward one
               (very unequal, missing or unknown values, nothing free)
  --assume     a gap you filled with common sense; repeatable
  --deviation  where the result will fall short of the request: off by
               default, only for one provider, a step left to the user

People name the place where something struck them. Look where else in the
product the same purpose applies, and do it there too, or say why not.

Play the examples through on your plan. Where the result would be called
stupid, change the plan, not the example. The goal is shown to the user, and
the examples are what "galactus check" tries on the result.

--small is for a tiny change nobody has to interpret (a typo, a colour, a
one-line fix), up to 40 changed lines; then no check is needed. A rule by
which something is decided is never small, however short. --same says that
the user's latest message belongs to the brief you filed.

Example:
  galactus brief --goal "Exports open in Excel without repairs" \
    --expects "umlauts and dates survive" --annoys "a second button to learn" \
    --example "invoice of 3 March with 'Müller' => one row, a real date, 'Müller'" \
    --example "a customer without orders => a file with only the header, no error"
`

func (a *app) cmdBrief(args []string) int {
	fs := a.flags("brief", briefUsage)
	var req wire.BriefRequest
	fs.StringVar(&req.Goal, "goal", "", "what the user wants to achieve, the `PURPOSE`")
	fs.Var(repeatFlag{&req.Expects}, "expects", "`WHAT` they take for granted, repeatable")
	fs.Var(repeatFlag{&req.Annoys}, "annoys", "`WHAT` would annoy them, repeatable")
	fs.Var(repeatFlag{&req.Examples}, "example", "a `CASE` and the result to expect, repeatable")
	fs.Var(repeatFlag{&req.Assumptions}, "assume", "a `GAP` you filled, repeatable")
	fs.Var(repeatFlag{&req.Deviations}, "deviation", "`WHERE` the result falls short, repeatable")
	small := fs.String("small", "", "`WHAT` the tiny change is, instead of all others")
	fs.BoolVar(&req.Same, "same", false, "the latest message belongs to the brief you filed")
	asJSON := fs.Bool("json", false, "print JSON (only without other flags)")
	if code, done := fs.noArgs(args); done {
		return code
	}
	full := req.Goal != "" || len(req.Expects)+len(req.Annoys)+len(req.Examples)+len(req.Assumptions)+len(req.Deviations) > 0
	ways := 0
	for _, used := range []bool{full, *small != "", req.Same} {
		if used {
			ways++
		}
	}
	if ways > 1 {
		return fs.usageErr("use --small or --same alone, without the other flags")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	if ways == 0 {
		var s wire.Situation
		if err := c.do(context.Background(), http.MethodGet, wire.PathBrief, nil, nil, &s); err != nil {
			return a.fail(err)
		}
		if *asJSON {
			return a.printJSON(s)
		}
		printSituation(a.stdout, s)
		return 0
	}
	if *small != "" {
		req.Goal, req.Small = *small, true
	}
	if err := c.do(context.Background(), http.MethodPost, wire.PathBrief, nil, req, nil); err != nil {
		return a.fail(err)
	}
	switch {
	case req.Same:
		fmt.Fprintln(a.stdout, "noted: the message belongs to the brief you filed")
	case req.Small:
		fmt.Fprintln(a.stdout, "noted as a small change; no check needed up to 40 lines")
	default:
		fmt.Fprintln(a.stdout, `noted. Now:
1. Read the related requirements and earlier requests (docs/). If the wording of a requirement misses this purpose, correct it and keep the user's own words beside it.
2. Play every example through on your plan. Change the plan where a reasonable person would call the result stupid.
3. Build it, commit, and run "galactus check" before you ship.`)
	}
	return 0
}

func printSituation(w io.Writer, s wire.Situation) {
	switch b := s.Brief; {
	case b == nil:
		fmt.Fprintln(w, "brief      none yet")
	case s.Current:
		fmt.Fprintln(w, "brief      "+oneLine(b.Goal))
	default:
		fmt.Fprintln(w, "brief      "+oneLine(b.Goal)+" (the user has written since: file a new one, or --same)")
	}
	for _, a := range s.Accounts {
		fmt.Fprintln(w, "account    "+accountText(a))
	}
	if len(s.Accounts) == 0 {
		fmt.Fprintln(w, "account    none known")
	}
	for _, m := range s.Machines {
		fmt.Fprintf(w, "machine    %s, %s, %s, %g cores and %s for jobs\n", m.Name, m.State, m.Platform, m.Cores, wire.FormatBytes(m.Memory))
	}
	for _, name := range slices.Sorted(maps.Keys(s.Clusters)) {
		fmt.Fprintf(w, "cluster    %s, %d machine(s)\n", name, s.Clusters[name])
	}
}

func accountText(a wire.AccountView) string {
	used := func(name string, p *float64) string {
		switch {
		case p == nil:
			return name + ": no such limit"
		case *p < 0:
			return name + ": unknown"
		}
		return fmt.Sprintf("%s: %g%% used", name, *p)
	}
	window := used("5 hours", a.WindowUsed)
	if !a.WindowResets.IsZero() {
		window += ", resets " + a.WindowResets.UTC().Format("15:04 UTC")
	}
	parts := []string{string(a.Agent) + " " + orDash(a.Plan), window, used("week", a.WeeklyUsed), fmt.Sprintf("%d session(s)", a.Sessions)}
	for _, m := range a.Models {
		text := m.Name
		if m.WindowUsed != nil && *m.WindowUsed >= 0 {
			text += fmt.Sprintf(" 5 hours: %g%%", *m.WindowUsed)
		}
		if m.WeeklyUsed != nil && *m.WeeklyUsed >= 0 {
			text += fmt.Sprintf(" week: %g%%", *m.WeeklyUsed)
		}
		if !m.Until.IsZero() {
			text += " used up until " + m.Until.UTC().Format("2006-01-02 15:04 UTC")
		}
		parts = append(parts, text)
	}
	if a.KeptFree > 0 {
		parts = append(parts, fmt.Sprintf("%d%% kept free for its owner", a.KeptFree))
	}
	if a.Unusable != "" {
		parts = append(parts, a.Unusable)
	}
	return strings.Join(parts, ", ")
}

const checkUsage = `usage: galactus check [--wait 9m]

Has your committed work checked by a fresh agent that did not build it. It
gets the user's own words, the examples of your brief and the commit; nothing
you say about it. It tries the examples and looks for where the wording was
met and the purpose was not. It also gets the results of the tests that ran
through "galactus run" and does not repeat what passed on this content: let
them end, and commit, before you check.

It takes some minutes and works in THIS tree: change nothing meanwhile. If
your shell ends the command, or --wait is over (exit 3), the check goes on:
run it again to wait for the result. Give your shell a timeout of 10 minutes.

Exit 0: passed, ship it. Exit 1: there is something to fix, or the check did
not take place; fix it, commit, check again. Small changes need no check
(galactus brief --small).
`

func (a *app) cmdCheck(args []string) int {
	fs := a.flags("check", checkUsage)
	wait := fs.Duration("wait", 9*time.Minute, "return after `DURATION` at the latest; the check goes on")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, done := fs.noArgs(args); done {
		return code
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	fmt.Fprintln(a.stderr, "galactus: an agent that did not build it checks the work; this takes some minutes")
	var res wire.CheckResult
	if err := c.do(context.Background(), http.MethodPost, wire.PathCheck, url.Values{"wait": {wait.String()}}, nil, &res); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		if code := a.printJSON(res); code != 0 {
			return code
		}
	} else {
		fmt.Fprintln(a.stdout, strings.TrimSpace(res.Advice))
	}
	return checkExit(res.Running, res.Verdict)
}

func checkExit(running bool, v core.WorkVerdict) int {
	switch {
	case running:
		return wire.ExitNotAnswered
	case v.Passed:
		return 0
	}
	return wire.ExitNotFound
}
