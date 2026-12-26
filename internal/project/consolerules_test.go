package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// The rules written in the console reach every agent in every project,
// whatever becomes of the repository.
func TestConsoleRules(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	now := time.Now()
	e.svc.now = func() time.Time { return now }
	text, repo := "", ""
	e.svc.ConsoleRules = func() (string, string) { return text, repo }
	a, err := e.svc.Create(ctx, core.CreateProject{Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.Create(ctx, core.CreateProject{Name: "two"})
	if err != nil {
		t.Fatal(err)
	}
	get := func(id string, agent core.AgentKind) string {
		t.Helper()
		out, err := e.svc.Instructions(ctx, id, agent)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := get(a.ID, core.AgentClaude); strings.Contains(out, "# User defaults") {
		t.Error("an empty section without rules")
	}
	text = "British spelling."
	for _, out := range []string{get(a.ID, core.AgentClaude), get(b.ID, core.AgentCodex)} {
		if i := strings.Index(out, "# User defaults"); i < 0 || !strings.Contains(out[i:], "British spelling.") || !strings.Contains(out[i:], "Project instructions after this block take precedence") {
			t.Errorf("the rules are missing:\n%s", out[max(i, 0):])
		}
	}
	dir, _, err := e.svc.Checkout(ctx, b.ID, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.WriteInstructions(ctx, b.ID, dir, core.AgentAntigravity); err != nil {
		t.Fatal(err)
	}
	if md, _ := os.ReadFile(filepath.Join(dir, "GEMINI.md")); !strings.Contains(string(md), "British spelling.") {
		t.Error("Antigravity does not get the rules")
	}

	// A repository is tried before it is chosen.
	for _, bad := range []string{"nonsense", "me/missing"} {
		if err := e.svc.CheckGlobalRepo(ctx, bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	e.remote("me/broken", "main", map[string]string{"galactus.json": `{"checks": {"a": {"run": ""}}}`})
	if err := e.svc.CheckGlobalRepo(ctx, "me/broken"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("checks that would stop every delivery: %v", err)
	}
	e.remote("me/defaults", "main", map[string]string{"DEFAULTS.md": "Small commits.\n", "templates/NOTES.md": "mine\n"})
	e.remote("me/other", "trunk", map[string]string{"DEFAULTS.md": "Large commits.\n"})
	if err := e.svc.CheckGlobalRepo(ctx, "me/defaults"); err != nil {
		t.Fatal(err)
	}
	repo = "me/defaults"
	if out := get(a.ID, core.AgentClaude); !strings.Contains(out, "British spelling.") || !strings.Contains(out, "Small commits.") {
		t.Error("the text and the repository do not add up")
	}
	c, err := e.svc.Create(ctx, core.CreateProject{Name: "three"})
	if err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, filepath.Join(e.cfg.ProjectsDir(), c.Slug, "repo.git"), "show", "main:NOTES.md"); got != "mine" {
		t.Errorf("starter files: %q", got)
	}
	// It can no longer be read: the copy stays in use, and that is said.
	if p := e.svc.GlobalProblem(ctx); p != "" {
		t.Errorf("a problem without one: %s", p)
	}
	bare := filepath.Join(e.gitRoot, "me/defaults.git")
	if err := os.Rename(bare, bare+".gone"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	if out := get(a.ID, core.AgentClaude); !strings.Contains(out, "Small commits.") {
		t.Error("the copy is not used")
	}
	if p := e.svc.GlobalProblem(ctx); !strings.Contains(p, "cannot be read now") || !strings.Contains(p, "last copy of 20") || e.svc.GlobalOutdated() == "" {
		t.Errorf("nobody is told: %q", p)
	}
	if err := os.Rename(bare+".gone", bare); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if p := e.svc.GlobalProblem(ctx); p != "" {
		t.Errorf("still said after it is back: %s", p)
	}
	// Another one at once, with another name for its branch.
	repo = "me/other"
	if out := get(a.ID, core.AgentClaude); !strings.Contains(out, "Large commits.") || strings.Contains(out, "Small commits.") {
		t.Error("the repository before is still in use")
	}
	repo = "me/missing"
	if out := get(a.ID, core.AgentClaude); !strings.Contains(out, "British spelling.") || !strings.Contains(out, "me/missing could not be loaded") {
		t.Error("an unreachable repository takes the text along")
	}
	if e.svc.GlobalProblem(ctx) == "" {
		t.Error("nobody is told")
	}
	repo = ""
	if p := e.svc.GlobalProblem(ctx); p != "" || strings.Contains(get(a.ID, core.AgentClaude), "commits.\n\n(") {
		t.Errorf("without a repository: %s", p)
	}
}

// A mistake in the repository leaves the text of the console, and the error
// says that there is more.
func TestRulesWithABrokenRepo(t *testing.T) {
	e := newEnv(t, nil)
	e.svc.ConsoleRules = func() (string, string) { return "British spelling.", "me/defaults" }
	e.remote("me/defaults", "main", map[string]string{"DEFAULTS.md": "Small commits.\n", "galactus.json": `{"include": [],}`})
	text, err := e.svc.UserRules(context.Background(), core.AgentClaude)
	if text != "British spelling." || err == nil || e.svc.GlobalProblem(context.Background()) == "" {
		t.Errorf("%q, %v", text, err)
	}
}

// The server's configuration goes before the console.
func TestConfiguredRepoWins(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.GlobalConfigRepo = "me/defaults" })
	e.svc.ConsoleRules = func() (string, string) { return "", "me/other" }
	if got := e.svc.GlobalRepo(); got != "me/defaults" {
		t.Error(got)
	}
}
