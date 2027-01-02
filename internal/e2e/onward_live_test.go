package e2e

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// TestOnwardWithTheModel lets the real Claude Code go on by itself in two
// small projects: a clumsy game, where the first idea of its first round is
// built, the others are refused, and a second round looks at the result; and
// a tool that does all its user wants, which it should leave alone. What
// happened is written down, for somebody to read. It costs usage of a Claude
// account and takes up to an hour, so it only runs when asked for, as
// TestRequestsWithTheModel does and with the same care:
//
//	GALACTUS_ONWARD_CLI=claude GALACTUS_ONWARD_OUT=/tmp/out \
//	  go test ./internal/e2e -run TestOnwardWithTheModel -v -timeout 2h
func TestOnwardWithTheModel(t *testing.T) {
	s, c, report, out := liveOnward(t)

	path := func(p core.Project) string { return "/projects/" + p.ID + "/onward" }
	add := func(name string) core.Project {
		p := onwardProject(s, c, name)
		c.call("PUT", path(p), map[string]bool{"enabled": true}, nil)
		return p
	}
	game, tool := add("burrow"), add("untab")
	c.call("PUT", "/ideas/auto", map[string]any{"enabled": true, "wait_minutes": 0}, nil)

	state := func(p core.Project) (o core.Onward) {
		c.call("GET", path(p), nil, &o)
		return o
	}
	var g, u core.Onward
	refused, last := false, ""
	for begin := time.Now(); time.Since(begin) < 70*time.Minute; time.Sleep(5 * time.Second) {
		report()
		c.call("PUT", "/ideas/auto", map[string]any{"enabled": true}, nil)
		g, u = state(game), state(tool)
		if now := fmt.Sprintf("burrow %s, %d rounds, ideas %s; untab %s, %d rounds, %d ideas", g.State, len(g.Rounds), ideaStates(g), u.State, len(u.Rounds), len(u.Ideas)); now != last {
			last = now
			t.Logf("%s %s", time.Since(begin).Round(time.Second), now)
			fmt.Fprintln(os.Stderr, time.Since(begin).Round(time.Second), now)
		}
		// The first idea is built, the rest refused once the round is over.
		if !refused && len(g.Rounds) == 1 && !g.Rounds[0].Ended.IsZero() {
			refused = true
			keep := g.Ideas[len(g.Ideas)-1].ID
			for _, i := range g.Ideas {
				if i.State != core.OwnPlanned && i.SessionID != "" {
					keep = i.ID
				}
			}
			for _, i := range g.Ideas {
				if i.ID != keep {
					c.call("POST", path(game)+"/ideas/"+i.ID+"/refuse", map[string]string{"why": "I do not want this one"}, nil)
				}
			}
		}
		if len(g.Rounds) >= 2 && !g.Rounds[0].Ended.IsZero() && len(u.Rounds) > 0 && !u.Rounds[0].Ended.IsZero() {
			break
		}
	}
	for _, p := range []core.Project{game, tool} {
		c.call("PUT", path(p), map[string]bool{"enabled": false}, nil)
	}

	keepOnward(s, c, out, map[*core.Project]core.Onward{&game: g, &tool: u})

	if len(g.Rounds) < 2 || g.Rounds[len(g.Rounds)-1].Failed || g.Direction.Text == "" {
		t.Errorf("burrow did not get through a round: %s", mustJSON(g))
	}
	if u.State != core.OnwardFinished || len(u.Ideas) != 0 {
		t.Errorf("untab is not left alone: %s", mustJSON(u))
	}
}

// TestPresetsWithTheModel lets the real Claude Code go on by itself with the two
// presets that have a method of their own: an empty project with a vague wish is
// to become a product that does it, and a small finished app is to get a
// little better and then be left alone. A question is answered with what it
// recommends. Like TestOnwardWithTheModel otherwise; GALACTUS_ONWARD_ONLY=build or
// =polish tries one of them, GALACTUS_ONWARD_WISH another wish, and with one of them
// GALACTUS_ONWARD_FROM starts with the files of a directory, to go on where a trial was cut off:
//
//	GALACTUS_ONWARD_CLI=claude GALACTUS_ONWARD_OUT=/tmp/out \
//	  go test ./internal/e2e -run TestPresetsWithTheModel -v -timeout 4h
func TestPresetsWithTheModel(t *testing.T) {
	s, c, report, out := liveOnward(t)
	path := func(p core.Project) string { return "/projects/" + p.ID + "/onward" }
	only := os.Getenv("GALACTUS_ONWARD_ONLY")
	all := map[core.OwnPreset]core.Project{}
	from := os.Getenv("GALACTUS_ONWARD_FROM")
	if only != "polish" {
		if from != "" {
			all[core.OwnBuild] = projectFrom(s, c, "flat", from)
		} else {
			all[core.OwnBuild] = c.createProject(core.CreateProject{Name: "flat", CreateRemote: true})
		}
	}
	if only != "build" {
		all[core.OwnPolish] = projectFrom(s, c, "larder", cmp.Or(from, filepath.Join("testdata", "onward", "larder")))
	}
	wish := cmp.Or(os.Getenv("GALACTUS_ONWARD_WISH"), "something so my flatmates and I can split costs")
	for preset, p := range all {
		c.call("PUT", path(p), map[string]any{"enabled": true, "preset": preset, "wish": wish}, nil)
	}
	c.call("PUT", "/ideas/auto", map[string]any{"enabled": true, "wait_minutes": 0}, nil)

	at := map[core.OwnPreset]core.Onward{}
	last := ""
	for begin := time.Now(); time.Since(begin) < 210*time.Minute; time.Sleep(5 * time.Second) {
		report()
		c.call("PUT", "/ideas/auto", map[string]any{"enabled": true}, nil)
		now, over := "", true
		for preset, p := range all {
			var o core.Onward
			c.call("GET", path(p), nil, &o)
			at[preset] = o
			works := 0
			for _, n := range o.Needs {
				if n.Has && n.Dropped == "" {
					works++
				}
			}
			now += fmt.Sprintf("%s: %s, %d rounds, %d of %d needs, %s; ", preset, o.State, len(o.Rounds), works, len(o.Needs), ideaStates(o))
			over = over && (o.State == core.OnwardFinished || o.State == core.OnwardStuck)
		}
		if now != last {
			last = now
			fmt.Fprintln(os.Stderr, time.Since(begin).Round(time.Second), now)
			byProject := map[*core.Project]core.Onward{}
			for preset, p := range all {
				byProject[&p] = at[preset]
			}
			keepOnward(s, c, out, byProject) // to read while it runs
		}
		var questions []core.Question
		c.call("GET", "/questions", nil, &questions)
		for _, q := range questions {
			if !q.Answered && q.Recommended != "" {
				fmt.Fprintf(os.Stderr, "asked: %s %v, answered: %s\n", q.Text, q.Options, q.Recommended)
				c.call("POST", "/questions/"+q.ID+"/answer", map[string]string{"answer": q.Recommended}, nil)
			}
		}
		if over {
			break
		}
	}
	for preset, p := range all {
		c.call("PUT", path(p), map[string]bool{"enabled": false}, nil)
		if o := at[preset]; o.State != core.OnwardFinished {
			t.Errorf("%s does not end: %s", preset, mustJSON(o))
		}
	}
}

// liveOnward is a stack whose sessions run the real Claude Code. report keeps its
// made-up account fresh, out is where to write what happened.
func liveOnward(t *testing.T) (s *Stack, c *Client, report func(), out string) {
	t.Helper()
	bin := os.Getenv("GALACTUS_ONWARD_CLI")
	out = os.Getenv("GALACTUS_ONWARD_OUT")
	if bin == "" || out == "" {
		t.Skip("GALACTUS_ONWARD_CLI and GALACTUS_ONWARD_OUT are not set: this costs usage of a real account")
	}
	if os.Getenv("GALACTUS_SOCKET") != "" {
		t.Fatal("run this without GALACTUS_SOCKET, or its sessions act in yours")
	}
	bin, err := exec.LookPath(bin)
	if err != nil {
		t.Fatal(err)
	}
	wrapper := loggedIn(t, bin)
	s = newStack(t, Opts{Config: func(c *config.Config) { c.Agents[string(core.AgentClaude)] = wrapper }})
	c = s.login()
	acc := c.addAccount(core.AgentClaude, "main")
	report = func() {
		now := time.Now()
		if err := s.d.Accounts.ReportInfo(t.Context(), acc.ID, core.AgentInfo{Plan: "Claude Ultra", LoggedIn: true, CheckedAt: now,
			Models: []core.Model{{ID: "default", Name: "Opus 5.6", Resolved: "claude-opus-5-6", Default: true}}}); err != nil {
			t.Fatal(err)
		}
		if err := s.d.Accounts.ReportUsage(t.Context(), acc.ID, core.Usage{WindowPercent: 10, WeeklyPercent: 10,
			WindowResets: now.Add(3 * time.Hour), WeeklyResets: now.Add(80 * time.Hour), UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	report()
	return s, c, report, out
}

// onwardProject is a project with the files of testdata/onward.
func onwardProject(s *Stack, c *Client, name string) core.Project {
	s.t.Helper()
	return projectFrom(s, c, name, filepath.Join("testdata", "onward", name))
}

// projectFrom is a project with the files that lie in dir.
func projectFrom(s *Stack, c *Client, name, dir string) core.Project {
	s.t.Helper()
	p := c.createProject(core.CreateProject{Name: name, CreateRemote: true})
	n := 0
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		s.gh.commit(p.GitHubRepo, p.DefaultBranch, rel, string(b))
		n++
		return nil
	})
	if err != nil || n == 0 {
		s.t.Fatalf("no files in %s: %v", dir, err)
	}
	return p
}

// keepOnward writes what happened into out, for somebody to read.
func keepOnward(s *Stack, c *Client, out string, all map[*core.Project]core.Onward) {
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(out, name), []byte(text), 0o644); err != nil {
			s.t.Error(err)
		}
	}
	for p, o := range all {
		dir := filepath.Join(out, p.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			s.t.Fatal(err)
		}
		write(p.Name+"/onward.json", mustJSON(o))
		log, _ := exec.Command("git", "-C", s.gh.bare(p.GitHubRepo), "log", "--stat", "-p", p.DefaultBranch).Output()
		write(p.Name+"/main.log", string(log))
		var all []core.Session
		c.call("GET", "/sessions?project="+p.ID, nil, &all)
		for _, x := range all {
			var b strings.Builder
			for _, e := range c.events(x.ID, 0) {
				switch e.Kind {
				case core.EventUser, core.EventAssistant, core.EventToolUse, core.EventState, core.EventError:
					fmt.Fprintf(&b, "%s %s %s\n", e.Time.Format(time.TimeOnly), e.Kind, e.Data)
				}
			}
			write(p.Name+"/"+string(x.Own)+"-"+x.ID+".txt", b.String())
		}
	}
	var questions []core.Question
	c.call("GET", "/questions", nil, &questions)
	write("questions.json", mustJSON(questions))
}

func ideaStates(o core.Onward) string {
	var b strings.Builder
	for _, i := range o.Ideas {
		fmt.Fprintf(&b, "[%s: %s]", i.State, i.Title)
	}
	return b.String()
}
