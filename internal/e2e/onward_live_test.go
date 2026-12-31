package e2e

import (
	"fmt"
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
	bin, out := os.Getenv("GALACTUS_ONWARD_CLI"), os.Getenv("GALACTUS_ONWARD_OUT")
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
	s := newStack(t, Opts{Config: func(c *config.Config) { c.Agents[string(core.AgentClaude)] = wrapper }})
	c := s.login()
	acc := c.addAccount(core.AgentClaude, "main")
	report := func() {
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

	path := func(p core.Project) string { return "/projects/" + p.ID + "/onward" }
	add := func(name string) core.Project {
		p := c.createProject(core.CreateProject{Name: name, CreateRemote: true})
		files, err := filepath.Glob(filepath.Join("testdata", "onward", name, "*"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no files for %s: %v", name, err)
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			s.gh.commit(p.GitHubRepo, p.DefaultBranch, filepath.Base(f), string(b))
		}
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

	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(out, name), []byte(text), 0o644); err != nil {
			t.Error(err)
		}
	}
	for p, o := range map[*core.Project]core.Onward{&game: g, &tool: u} {
		dir := filepath.Join(out, p.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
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

	if len(g.Rounds) < 2 || g.Rounds[len(g.Rounds)-1].Failed || g.Direction.Text == "" {
		t.Errorf("burrow did not get through a round: %s", mustJSON(g))
	}
	if u.State != core.OnwardFinished || len(u.Ideas) != 0 {
		t.Errorf("untab is not left alone: %s", mustJSON(u))
	}
}

func ideaStates(o core.Onward) string {
	var b strings.Builder
	for _, i := range o.Ideas {
		fmt.Fprintf(&b, "[%s: %s]", i.State, i.Title)
	}
	return b.String()
}
