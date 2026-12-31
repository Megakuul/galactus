package e2e

import (
	"cmp"
	"encoding/json"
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

// request is a line of testdata/requests.jsonl: something the owner asked for
// that was built to the letter and had to be corrected.
type request struct {
	Name string `json:"name"`
	// Commit is the state of this repository the request met; Patch, if any,
	// takes out what has been built for it since.
	Commit string `json:"commit"`
	Patch  string `json:"patch,omitempty"`
	Ask    string `json:"ask"`
	// Meant is what the owner meant, in the terms they used later. Sessions
	// never see it: it is for whoever compares the results.
	Meant string `json:"meant"`
}

// TestRequestsWithTheModel gives real requests to fresh sessions of the real
// Claude Code, through a whole control plane, and writes down what they made
// of them. It costs usage of a Claude account and takes long, so it only runs
// when asked for:
//
//	GALACTUS_REQUESTS_CLI=claude GALACTUS_REQUESTS_OUT=/tmp/out \
//	  go test ./internal/e2e -run TestRequestsWithTheModel -v -timeout 2h
//
// with the CLI logged in (CLAUDE_CONFIG_DIR). Optional:
// GALACTUS_REQUESTS_ONLY, the name of one request; GALACTUS_REQUESTS_FILE,
// another file of them; GALACTUS_REQUESTS_REPO, a clone with the commits;
// GALACTUS_REQUESTS_MODEL and _EFFORT. To compare with an earlier version of
// Galactus, copy this file and testdata there and run it.
//
// Sessions run without the sandbox, because the CLI needs its login. Keep the
// socket of a surrounding Galactus out of their reach, e.g. with
// `bwrap --dev-bind / / --tmpfs <data>/sock`.
func TestRequestsWithTheModel(t *testing.T) {
	bin, out := os.Getenv("GALACTUS_REQUESTS_CLI"), os.Getenv("GALACTUS_REQUESTS_OUT")
	if bin == "" || out == "" {
		t.Skip("GALACTUS_REQUESTS_CLI and GALACTUS_REQUESTS_OUT are not set: this costs usage of a real account")
	}
	if os.Getenv("GALACTUS_SOCKET") != "" {
		t.Fatal("run this without GALACTUS_SOCKET, or its sessions act in yours")
	}
	bin, err := exec.LookPath(bin)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(cmp.Or(os.Getenv("GALACTUS_REQUESTS_FILE"), filepath.Join("testdata", "requests.jsonl")))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(b)) {
		var q request
		if err := json.Unmarshal([]byte(line), &q); err != nil {
			t.Fatal(err)
		}
		if only := os.Getenv("GALACTUS_REQUESTS_ONLY"); only != "" && only != q.Name {
			continue
		}
		t.Run(q.Name, func(t *testing.T) { liveRequest(t, q, bin, filepath.Join(out, q.Name)) })
	}
}

func liveRequest(t *testing.T, q request, bin, out string) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := loggedIn(t, bin)
	s := newStack(t, Opts{Config: func(c *config.Config) { c.Agents[string(core.AgentClaude)] = wrapper }})
	c := s.login()

	// The owner's accounts: two large ones and a small one, which has the
	// smallest percentage used.
	for _, a := range []struct {
		label, plan  string
		window, week float64
	}{{"main", "Claude Ultra", 35, 55}, {"second", "Claude Ultra", 20, 48}, {"small", "Claude Pro", 5, 30}} {
		acc := c.addAccount(core.AgentClaude, a.label)
		now := time.Now()
		if err := s.d.Accounts.ReportInfo(t.Context(), acc.ID, core.AgentInfo{Plan: a.plan, LoggedIn: true, CheckedAt: now,
			Models: []core.Model{{ID: "default", Name: "Opus 5.6", Resolved: "claude-opus-5-6", Default: true}}}); err != nil {
			t.Fatal(err)
		}
		if err := s.d.Accounts.ReportUsage(t.Context(), acc.ID, core.Usage{WindowPercent: a.window, WeeklyPercent: a.week,
			WindowResets: now.Add(3 * time.Hour), WeeklyResets: now.Add(80 * time.Hour), UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}

	// The repository as it was, without what came after.
	repo := cmp.Or(os.Getenv("GALACTUS_REQUESTS_REPO"), "../..")
	tree := filepath.Join(t.TempDir(), "tree")
	run := func(dir, script string) string {
		t.Helper()
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=0",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		return strings.TrimSpace(string(b))
	}
	p := c.createProject(core.CreateProject{Name: "galactus", CreateRemote: true})
	patch := ""
	if q.Patch != "" {
		abs, _ := filepath.Abs(filepath.Join("testdata", q.Patch))
		patch = "git apply '" + abs + "'\n"
	}
	run(repo, fmt.Sprintf("mkdir '%s'; git archive %s | tar x -C '%[1]s'", tree, q.Commit))
	run(tree, "git init -q -b main\ngit add -A\ngit commit -q -m x\n"+patch+"git add -A\ngit commit -q --allow-empty --amend -m 'chore: state of the project'\ngit push -q -f '"+s.gh.bare(p.GitHubRepo)+"' main:main")
	base := s.gh.rev(p.GitHubRepo, "main")

	begin := time.Now()
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: q.Ask,
		Model: os.Getenv("GALACTUS_REQUESTS_MODEL"), Effort: cmp.Or(os.Getenv("GALACTUS_REQUESTS_EFFORT"), "medium")})
	rest := time.Time{}
	for time.Since(begin) < 50*time.Minute {
		time.Sleep(2 * time.Second)
		cur := c.session(se.ID)
		if cur.State == core.SessionFailed || cur.State == core.SessionLimited {
			break
		}
		if cur.State != core.SessionIdle {
			rest = time.Time{}
		} else if rest.IsZero() {
			rest = time.Now()
		} else if time.Since(rest) > 20*time.Second {
			break
		}
	}
	took := time.Since(begin).Round(time.Second)

	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(out, name), []byte(text), 0o644); err != nil {
			t.Error(err)
		}
	}
	var all []core.Session
	c.call("GET", "/sessions?project="+p.ID, nil, &all)
	last := ""
	for i, x := range all {
		var b strings.Builder
		for _, e := range c.events(x.ID, 0) {
			switch e.Kind {
			case core.EventUser, core.EventAssistant, core.EventToolUse, core.EventState, core.EventError:
				fmt.Fprintf(&b, "%s %s %s\n", e.Time.Format(time.TimeOnly), e.Kind, e.Data)
				if x.ID == se.ID && e.Kind == core.EventAssistant {
					last = eventText(e)
				}
			}
		}
		name := "session.txt"
		if x.ID != se.ID {
			name = fmt.Sprintf("delegate-%d.txt", i)
		}
		write(name, b.String())
	}
	var questions []core.Question
	c.call("GET", "/questions", nil, &questions)
	write("questions.json", mustJSON(questions))
	write("final.md", last)
	trees, _ := filepath.Glob(filepath.Join(s.dir, "data", "projects", "*", "sessions", se.ID))
	if len(trees) != 1 {
		t.Fatalf("the working tree of the session: %v", trees)
	}
	dir := trees[0]
	write("result.patch", run(dir, "git add -A -N . && git diff "+base))
	write("summary.txt", fmt.Sprintf("state %s, took %s, delivered %v, sessions %d, questions %d\n",
		c.session(se.ID).State, took, s.gh.rev(p.GitHubRepo, "main") != base, len(all), len(questions)))
}

// loggedIn is a program that runs the real Claude Code at bin with the login of
// whoever runs the test.
func loggedIn(t *testing.T, bin string) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	login := cmp.Or(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(home, ".claude"))
	wrapper := filepath.Join(t.TempDir(), "claude")
	script := fmt.Sprintf("#!/bin/sh\nexport CLAUDE_CONFIG_DIR='%s'\n", login)
	// Sessions do not inherit the environment, but this may run behind a proxy.
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "NODE_USE_ENV_PROXY", "GOCACHE", "GOMODCACHE", "CGO_ENABLED"} {
		if v := os.Getenv(name); v != "" {
			script += fmt.Sprintf("export %s='%s'\n", name, v)
		}
	}
	// A session's own path lacks what this machine has, e.g. Python.
	script += fmt.Sprintf("export PATH=\"$PATH\":'%s'\n", os.Getenv("PATH"))
	script += fmt.Sprintf("exec '%s' \"$@\"\n", bin)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return wrapper
}
