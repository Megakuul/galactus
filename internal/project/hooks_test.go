package project

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// What the owner sets in the console after galactusd started is used by the
// next operation: nothing about the token or the identity is captured when
// the Service is constructed.
func TestRuntimeTokenAndIdentity(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.GitHubTokenFile, c.GitHubOwner = "", "" })
	ctx := context.Background()
	var mu sync.Mutex
	var token, owner, name, email string
	set := func(f func()) { mu.Lock(); f(); mu.Unlock() }
	e.svc.TokenSource = func() (string, error) { mu.Lock(); defer mu.Unlock(); return token, nil }
	e.svc.Identity = func() (string, string, string) { mu.Lock(); defer mu.Unlock(); return owner, name, email }

	_, err := e.svc.Create(ctx, core.CreateProject{Name: "Rocket", CreateRemote: true})
	if !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "Settings > Integrations") {
		t.Fatalf("create without an owner: %v", err)
	}
	set(func() { owner = "me" })
	if _, err := e.svc.Create(ctx, core.CreateProject{Name: "Rocket", CreateRemote: true}); err == nil || !strings.Contains(err.Error(), "Settings > Integrations") {
		t.Fatalf("create without a token: %v", err)
	}
	if _, err := e.svc.GitHubLogin(ctx, ""); err == nil {
		t.Fatal("GitHubLogin without a token succeeded")
	}

	// The token arrives; the same Service uses it.
	set(func() { token = testToken })
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Rocket", CreateRemote: true})
	if err != nil || p.GitHubRepo != "me/rocket" {
		t.Fatalf("create after the token was set: %+v, %v", p, err)
	}
	if login, err := e.svc.GitHubLogin(ctx, ""); err != nil || login != "me" {
		t.Fatalf("GitHubLogin: %q, %v", login, err)
	}
	e.noTokenOnDisk()

	// A candidate token is checked without being the one in force, and a
	// refused one is reported as the user's mistake, without repeating it.
	const wrong = "ghp_wrongwrongwrongwrong"
	_, err = e.svc.GitHubLogin(ctx, wrong)
	if !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "Bad credentials") || strings.Contains(err.Error(), wrong) {
		t.Fatalf("GitHubLogin with a wrong token: %v", err)
	}
	if login, err := e.svc.GitHubLogin(ctx, testToken); err != nil || login != "me" {
		t.Fatalf("GitHubLogin with a candidate: %q, %v", login, err)
	}

	// The owner changes: the next repository goes there.
	set(func() { owner = "acme" })
	if p, err := e.svc.Create(ctx, core.CreateProject{Name: "Org thing", CreateRemote: true}); err != nil || p.GitHubRepo != "acme/org-thing" {
		t.Fatalf("create under the new owner: %+v, %v", p, err)
	}

	// Unset, the commit identity is the configuration's; a new clone gets
	// the identity of its moment, an existing one keeps its own.
	identity := func(dir string) string {
		return gitT(t, dir, "config", "user.name") + " <" + gitT(t, dir, "config", "user.email") + ">"
	}
	first, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if got := identity(first); got != "galactus <galactus@localhost>" {
		t.Fatalf("identity of a clone before anything was set: %s", got)
	}
	set(func() { name, email = "Ada Lovelace", "ada@example.org" })
	second, _, err := e.svc.Checkout(ctx, p.ID, "s2")
	if err != nil {
		t.Fatal(err)
	}
	if got := identity(second); got != "Ada Lovelace <ada@example.org>" {
		t.Fatalf("identity of a clone made after the change: %s", got)
	}
	if got := identity(first); got != "galactus <galactus@localhost>" {
		t.Fatalf("the existing clone changed its identity: %s", got)
	}

	// The token is taken away again: the next operation has none.
	set(func() { token = "" })
	if _, err := e.svc.Create(ctx, core.CreateProject{Name: "Late", CreateRemote: true}); err == nil {
		t.Fatal("create after the token was removed succeeded")
	}
}

// Commits of a project with visible AI traces end with one line that names
// Galactus and none that names an agent, however they are made; those of a
// project that hides them name nobody.
func TestCommitHook(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	const address = "bot'$(x)@example.org"
	const galactus = "Co-Authored-By: Galactus <" + address + ">"
	email := ""
	e.svc.CoAuthorEmail = func() string { return email }
	visible, err := e.svc.Create(ctx, core.CreateProject{Name: "Visible", AITraces: core.AITracesVisible})
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := e.svc.Create(ctx, core.CreateProject{Name: "Hidden"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, visible.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "hook.sh")
	place := func() {
		t.Helper()
		text, err := e.svc.CommitHook(ctx, visible.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, event := range []string{"prepare-commit-msg", "commit-msg"} {
		gitT(t, dir, "config", "hook.test-"+event+".event", event)
		gitT(t, dir, "config", "hook.test-"+event+".command", script+" "+event)
	}
	last := func() string { return strings.TrimSpace(gitT(t, dir, "log", "-1", "--format=%B")) }
	commit := func(msg string, args ...string) string {
		t.Helper()
		gitT(t, dir, append([]string{"commit", "-q", "--allow-empty", "-m", msg}, args...)...)
		return last()
	}

	place()
	if got, want := commit("feat: a\n\nCo-Authored-By: Claude <noreply@anthropic.com>"), "feat: a\n\n"+AssistedByTrailer; got != want {
		t.Errorf("without an address: %q, want %q", got, want)
	}
	email = address
	place()
	gitT(t, dir, "commit", "-q", "--allow-empty", "--amend", "--no-edit")
	if got, want := last(), "feat: a\n\n"+galactus; got != want {
		t.Errorf("amended after the address was set: %q, want %q", got, want)
	}
	const ada = "Co-Authored-By: Ada <ada@example.org>"
	for msg, want := range map[string]string{
		"x":                  "x\n\n" + galactus,
		"#12 fix":            "#12 fix\n\n" + galactus,
		"x\n\na\n\n---\n\nb": "x\n\na\n\n---\n\nb\n\n" + galactus,
		"x\n\n" + ada + "\nCo-Authored-By: Claude Opus 4.8 (1M context) <noreply@anthropic.com>": "x\n\n" + ada + "\n" + galactus,
		"x\n\nCo-authored-by: Codex <noreply@openai.com>\n" + ada:                                "x\n\n" + ada + "\n" + galactus,
		"x\n\nco-authored-by: Gemini <noreply@google.com>":                                       "x\n\n" + galactus,
		"x\n\nCo-Authored-By: Antigravity <noreply@google.com>\n":                                "x\n\n" + galactus,
		"x\n\nCo-Authored-By: New Name <noreply@anthropic.com>":                                  "x\n\n" + galactus,
		"x\n\nCo-Authored-By: Galactus <old@example.org>\n" + AssistedByTrailer:                  "x\n\n" + galactus,
		"x\n\nCo-Authored-By: Claude Dupont <claude@dupont.example>":                             "x\n\nCo-Authored-By: Claude Dupont <claude@dupont.example>\n" + galactus,
		"größer 🚀\n\nCo-Authored-By: Jörg <j@example.org>":                                       "größer 🚀\n\nCo-Authored-By: Jörg <j@example.org>\n" + galactus,
	} {
		for _, args := range [][]string{nil, {"--no-verify"}} {
			if got := commit(msg, args...); got != want {
				t.Errorf("%q %v: %q, want %q", msg, args, got, want)
			}
		}
	}

	// A merge gets the line, a message that stays empty makes no commit, and
	// one written in an editor is treated when it is written.
	gitT(t, dir, "checkout", "-q", "-b", "side", "HEAD~1")
	commit("side")
	gitT(t, dir, "checkout", "-q", "-")
	gitT(t, dir, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	if got, want := last(), "merge side\n\n"+galactus; got != want {
		t.Errorf("merge: %q, want %q", got, want)
	}
	before := gitT(t, dir, "rev-parse", "HEAD")
	cmd := exec.Command("git", "-C", dir, "-c", "core.editor=true", "commit", "-q", "--allow-empty", "-s")
	if out, err := cmd.CombinedOutput(); err == nil || gitT(t, dir, "rev-parse", "HEAD") != before {
		t.Errorf("a commit without a message was made: %s", out)
	}
	editor := filepath.Join(t.TempDir(), "editor.sh")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\nprintf 'typed\\n\\nCo-Authored-By: Claude <noreply@anthropic.com>\\n' >\"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "-c", "core.editor="+editor, "commit", "-q", "--allow-empty")
	if got, want := last(), "typed\n\n"+galactus; got != want {
		t.Errorf("written in an editor: %q, want %q", got, want)
	}

	if text, err := e.svc.CommitHook(ctx, hidden.ID); err != nil || text != "" {
		t.Errorf("hidden traces: %q, %v", text, err)
	}
}

// The token of a repository is that of its owner, for git and for the API,
// and a new repository can be created under any owner.
func TestTokenPerOwner(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	var mu sync.Mutex
	asked := map[string]bool{}
	e.svc.TokenSource = func() (string, error) { return "ghp_main_is_wrong_here", nil }
	e.svc.TokenFor = func(owner string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		asked[owner] = true
		if owner == "acme" {
			return testToken, nil
		}
		return "ghp_other", nil
	}
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Org thing", CreateRemote: true, GitHubOwner: "acme"})
	if err != nil || p.GitHubRepo != "acme/org-thing" {
		t.Fatalf("create: %+v, %v", p, err)
	}
	if len(asked) != 1 || !asked["acme"] {
		t.Errorf("tokens asked for: %v", asked)
	}
	if _, err := e.svc.Create(ctx, core.CreateProject{Name: "Mine", CreateRemote: true}); err == nil {
		t.Error("a repository of the default owner was created with the token of another")
	}
	if _, err := e.svc.Create(ctx, core.CreateProject{Name: "Odd", CreateRemote: true, GitHubOwner: "a/b"}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("an owner that is none: %v", err)
	}
	_, tok, err := e.svc.gitEnv(ctx, "acme/x")
	if err != nil || tok != testToken {
		t.Errorf("git's token for acme: %q, %v", tok, err)
	}
}

// A project's first commit and a clone carry the user they are made for.
func TestUserIdentity(t *testing.T) {
	e := newEnv(t, nil)
	e.svc.UserIdentity = func(id string) (string, string) {
		if id == "ada" {
			return "Ada", "ada@example.org"
		}
		return "", ""
	}
	for user, want := range map[string]string{"ada": "Ada <ada@example.org>", "bob": "galactus <galactus@localhost>", "": "galactus <galactus@localhost>"} {
		ctx := core.WithActor(context.Background(), user)
		p, err := e.svc.Create(ctx, core.CreateProject{Name: "P" + user})
		if err != nil {
			t.Fatal(err)
		}
		dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if got := gitT(t, dir, "log", "-1", "--format=%an <%ae>"); got != want {
			t.Errorf("first commit for %q: %s, want %s", user, got, want)
		}
		if got := gitT(t, dir, "config", "user.name") + " <" + gitT(t, dir, "config", "user.email") + ">"; got != want {
			t.Errorf("clone for %q: %s, want %s", user, got, want)
		}
	}
}
