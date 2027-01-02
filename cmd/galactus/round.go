package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

const roundUsage = `usage: galactus round --idea TEXT --because WHY [--for ID]... [--now TEXT] [--after ID]... [--low]
       galactus round --direction TEXT
       galactus round [--need TEXT]... [--assumed TEXT]... [--has "ID: TEXT"]...
                      [--lacks "ID: TEXT"]... [--drop "ID: WHY"]...
       galactus round --found TEXT [--finished WHY]

Hands in what a round of "Go on your own" decided. Only the session of such a
round can use it; its first message says what to do and in which order.

  --idea       one change to build: the first line is its title, then what to
               build and how somebody sees that it works. It starts by itself,
               in a session of its own that knows nothing but this text and
               the project. Prints the idea's ID
  --because    why the project is better with it, with what you saw or measured
  --after      the ID of an idea that has to be delivered first; repeatable
  --low        after the other ideas
  --now        how it is today, measured or as you saw it, so that somebody can
               compare afterwards. Needed in "Polish it"
  --for        the ID of an entry of the list that it is for; repeatable. Needed
               in "Build it"
  --direction  how you understand the project: what the user wants, what it
               should become, what is out of scope. The user reads and corrects
               it; it replaces the one before
  --found      what you did to look, what you saw, and the main bottleneck
  --need       one thing a finished version has to do, which the user said;
  --assumed    likewise, what you filled in: the user sees that it is an
               assumption and can correct it. Only in "Build it"; repeatable.
               Prints the IDs
  --has        "n1: what you did and saw": an entry of the list that works in
               the running product, seen just now; repeatable
  --lacks      "n2: what is missing or wrong"; repeatable
  --drop       "n3: why": takes an entry off the list that is not needed
  --finished   nothing more is needed, and why. No idea in the same round

Only a few ideas of Galactus wait or are built in a project at once; one more
is refused, and so is what the user refused or had undone.

Example:
  galactus round --because "3 of 5 rounds ended with nowhere to hide" --idea "Smoke grenades

  Every tank carries two. Key G throws one; for 8 seconds nobody sees through
  it. Works when a bot loses sight of a tank behind it."
`

func (a *app) cmdRound(args []string) int {
	fs := a.flags("round", roundUsage)
	var idea core.OwnIdeaInput
	var req wire.RoundRequest
	fs.StringVar(&idea.Text, "idea", "", "the `TEXT` of an idea")
	fs.StringVar(&idea.Reason, "because", "", "`WHY` the project is better with it")
	fs.Var(repeatFlag{&idea.After}, "after", "`ID` of an idea that comes first, repeatable")
	fs.Var(repeatFlag{&idea.For}, "for", "`ID` of an entry of the list it is for, repeatable")
	fs.StringVar(&idea.Now, "now", "", "`HOW` it is today")
	fs.Var(repeatFlag{&req.Need}, "need", "`TEXT` of what a finished version has to do, repeatable")
	fs.Var(repeatFlag{&req.Assumed}, "assumed", "`TEXT` of such a thing nobody said, repeatable")
	var has, lacks, drop []string
	fs.Var(repeatFlag{&has}, "has", "`ID: TEXT`, what works and what you saw, repeatable")
	fs.Var(repeatFlag{&lacks}, "lacks", "`ID: TEXT`, what is missing, repeatable")
	fs.Var(repeatFlag{&drop}, "drop", "`ID: WHY` it is not needed, repeatable")
	low := fs.Bool("low", false, "after the other ideas")
	fs.StringVar(&req.Direction, "direction", "", "how you understand the project, a short `TEXT`")
	fs.StringVar(&req.Found, "found", "", "`WHAT` you saw, with the main bottleneck")
	fs.StringVar(&req.Finished, "finished", "", "`WHY` nothing more is needed")
	if code, done := fs.noArgs(args); done {
		return code
	}
	lines := func(t string) string {
		if !strings.Contains(t, "\n") { // a shell passes \n on as it is
			t = strings.ReplaceAll(t, `\n`, "\n")
		}
		return t
	}
	for _, l := range []struct {
		flag string
		in   []string
		out  *map[string]string
	}{{"has", has, &req.Has}, {"lacks", lacks, &req.Lacks}, {"drop", drop, &req.Drop}} {
		for _, t := range l.in {
			id, text, ok := strings.Cut(t, ":")
			if id, text = strings.TrimSpace(id), strings.TrimSpace(text); !ok || text == "" || id == "" || strings.Contains(id, " ") {
				return fs.usageErr("--%s %q: write the ID, a colon and what you saw, e.g. \"n1: added three, all listed\"", l.flag, t)
			}
			if *l.out == nil {
				*l.out = map[string]string{}
			}
			(*l.out)[id] = text
		}
	}
	switch {
	case idea.Text != "":
		if idea.Reason == "" {
			return fs.usageErr("--because is missing: every idea needs its reason")
		}
		if req.Finished != "" {
			return fs.usageErr("a project that needs an idea is not finished")
		}
		idea.Text = lines(idea.Text)
		if *low {
			idea.Priority = core.PriorityLow
		}
		req.Idea = &idea
	case idea.Reason != "" || len(idea.After) > 0 || len(idea.For) > 0 || idea.Now != "" || *low:
		return fs.usageErr("--because, --for, --now, --after and --low belong to --idea")
	case req.RoundResult.Empty():
		return fs.usageErr("say what to hand in: --idea, --direction, --need, --has, --lacks, --found or --finished")
	}
	req.Direction = lines(req.Direction)
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var out wire.RoundAnswer
	if err := c.do(context.Background(), http.MethodPost, wire.PathRound, nil, req, &out); err != nil {
		return a.fail(err)
	}
	for _, n := range out.Needs {
		fmt.Fprintf(a.stdout, "%s  %s\n", n.ID, n.Text)
	}
	if out.IdeaID != "" {
		fmt.Fprintln(a.stdout, out.IdeaID)
	} else if len(out.Needs) == 0 {
		fmt.Fprintln(a.stdout, "noted")
	}
	return 0
}
