package project

import (
	"context"
	"errors"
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

// With the line switched on, commits of a new checkout name Galactus once,
// also after an amend, and the check for AI traces accepts what they carry;
// a project that hides AI traces never gets the line.
func TestAssistedBy(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	on := false
	e.svc.AssistedBy = func() bool { return on }
	message := func(traces, session string) string {
		p, err := e.svc.Create(ctx, core.CreateProject{Name: "P " + session, AITraces: traces})
		if err != nil {
			t.Fatal(err)
		}
		dir, _, err := e.svc.Checkout(ctx, p.ID, session)
		if err != nil {
			t.Fatal(err)
		}
		gitT(t, dir, "commit", "-q", "--allow-empty", "-m", "feat: add b")
		gitT(t, dir, "commit", "-q", "--allow-empty", "--amend", "--no-edit")
		return strings.TrimSpace(gitT(t, dir, "log", "-1", "--format=%B"))
	}
	if got := message(core.AITracesVisible, "off"); got != "feat: add b" {
		t.Errorf("switched off: %q", got)
	}
	on = true
	got := message(core.AITracesVisible, "on")
	if got != "feat: add b\n\n"+AssistedByTrailer {
		t.Errorf("switched on: %q", got)
	}
	if line := attributionIn(got); line != "" {
		t.Errorf("the line counts as an AI trace: %q", line)
	}
	if got := message(core.AITracesHidden, "hidden"); got != "feat: add b" {
		t.Errorf("hidden traces: %q", got)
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
