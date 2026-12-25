package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// TestMemoryWithTheModel has the real Claude Code write the project memory of a
// repository that exists (D159), through a whole control plane, and keeps what
// it wrote. Like TestRequestsWithTheModel it costs usage and only runs when
// asked for, in the same way:
//
//	GALACTUS_REQUESTS_CLI=claude GALACTUS_REQUESTS_OUT=/tmp/out \
//	  GALACTUS_MEMORY_REPO=/path/to/a/checkout \
//	  go test ./internal/e2e -run TestMemoryWithTheModel -v -timeout 1h
func TestMemoryWithTheModel(t *testing.T) {
	bin, out, src := os.Getenv("GALACTUS_REQUESTS_CLI"), os.Getenv("GALACTUS_REQUESTS_OUT"), os.Getenv("GALACTUS_MEMORY_REPO")
	if bin == "" || out == "" || src == "" {
		t.Skip("GALACTUS_REQUESTS_CLI, GALACTUS_REQUESTS_OUT and GALACTUS_MEMORY_REPO are not set: this costs usage of a real account")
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
	if err := s.d.Accounts.ReportInfo(t.Context(), acc.ID, core.AgentInfo{Plan: "Claude Ultra", LoggedIn: true, CheckedAt: time.Now(),
		Models: []core.Model{{ID: "default", Name: "Opus 5.6", Resolved: "claude-opus-5-6", Default: true}}}); err != nil {
		t.Fatal(err)
	}

	// With a decision of its own, which has to stay as it is.
	files := map[string]string{"docs/DECISIONS.md": "# Decisions\n\n| # | Decision | Reason |\n|---|---|---|\n| 1 | One binary without services | Easy to install |\n"}
	err = filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			b, err := os.ReadFile(p)
			files[rel] = string(b)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s.gh.seed("me/imported", "main", files)
	p := c.createProject(core.CreateProject{Name: "Imported", GitHubRepo: "me/imported"})
	before := s.gh.rev("me/imported", "main")

	var begun struct {
		Session core.Session
		Started bool
	}
	c.call("POST", "/projects/"+p.ID+"/memory", nil, &begun)
	if !begun.Started {
		t.Fatal("no session was started")
	}
	begin := time.Now()
	for time.Since(begin) < 40*time.Minute && s.gh.rev("me/imported", "main") == before {
		time.Sleep(2 * time.Second)
		if st := c.session(begun.Session.ID).State; st == core.SessionFailed || st == core.SessionLimited {
			break
		}
	}
	t.Logf("delivered %v after %s", s.gh.rev("me/imported", "main") != before, time.Since(begin).Round(time.Second))
	var log strings.Builder
	for _, e := range c.events(begun.Session.ID, 0) {
		if e.Kind == core.EventAssistant || e.Kind == core.EventError {
			log.WriteString(eventText(e) + "\n\n")
		}
	}
	os.MkdirAll(out, 0o755)
	if err := os.WriteFile(filepath.Join(out, "session.md"), []byte(log.String()), 0o644); err != nil {
		t.Error(err)
	}
	for name, want := range files {
		if got, err := s.gh.show("me/imported", "main", name); err != nil || got != want {
			t.Errorf("%s changed: %v", name, err)
		}
	}
	for _, name := range core.MemoryFiles {
		got, err := s.gh.show("me/imported", "main", name)
		if err != nil || strings.TrimSpace(got) == "" {
			t.Errorf("%s is missing: %v", name, err)
			continue
		}
		if err := os.WriteFile(filepath.Join(out, filepath.Base(name)), []byte(got), 0o644); err != nil {
			t.Error(err)
		}
	}
}
