package session

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agent/fakecli"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// login gives an account the stand-in CLI's login with the token.
func (h *harness) login(accountID, token string) {
	h.t.Helper()
	a, err := h.accounts.Get(ctx, accountID)
	if err != nil {
		h.t.Fatal(err)
	}
	file, content := fakecli.Credential(string(a.Provider), token)
	switch a.Provider {
	case core.AgentGemini:
		file = filepath.Join(".gemini", file)
	case core.AgentAntigravity:
		file = filepath.Join(".gemini", "antigravity-cli", file)
	}
	path := filepath.Join(a.ConfigDir, file)
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) revoke(token string) {
	h.t.Helper()
	if err := fakecli.Revoke(filepath.Join(h.root, "markers"), token); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) account(id string) core.Account {
	h.t.Helper()
	a, err := h.accounts.Get(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

func (h *harness) told() []string {
	h.accounts.mu.Lock()
	defer h.accounts.mu.Unlock()
	return slices.Clone(h.accounts.told)
}

// sayNothingRaw fails if the CLI's own words about the login reached the
// conversation. The raw lines of the CLI, kept for debugging, have them.
func (h *harness) sayNothingRaw(id string) {
	h.t.Helper()
	for _, e := range h.events(id) {
		if e.Kind == core.EventRaw {
			continue
		}
		for _, bad := range []string{"/login", "could not be refreshed", "UNAUTHENTICATED"} {
			if strings.Contains(string(e.Data), bad) {
				h.t.Errorf("the CLI's words reached the user: %s %s", e.Kind, e.Data)
			}
		}
	}
}

// A check that finds no login marks the account, and tells only if there was
// one before. A check that finds one does not clear the mark: the CLI only
// looks at the file.
func TestCheckMarksLostLogin(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	stub := &stubCLI{info: core.AgentInfo{LoggedIn: true, CheckedAt: time.Now()}}
	stubChecks(t, stub)
	check := func(id string) core.Account {
		t.Helper()
		a, err := h.m.CheckAccount(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	if check("claude-a").NeedsLogin {
		t.Fatal("a signed-in account was marked")
	}
	// The usage request says no, the CLI itself still sees a login: a token
	// that may not read the usage is no lost login.
	stub.usageErr = errNoLogin
	if check("claude-a").NeedsLogin {
		t.Fatal("marked for a usage request alone")
	}
	stub.info = core.AgentInfo{CheckedAt: time.Now()}
	if !check("claude-a").NeedsLogin || !check("claude-b").NeedsLogin {
		t.Fatal("accounts without a login were not marked")
	}
	if got := h.told(); !slices.Equal(got, []string{"claude-a"}) {
		t.Fatalf("told about %v; want only the account that had a login", got)
	}
	stub.info.LoggedIn, stub.usageErr = true, nil
	if !check("claude-a").NeedsLogin {
		t.Fatal("a mere check cleared the mark")
	}
}

// A turn on an account whose login is gone marks the account, tells once and
// says so in Galactus's words, with every CLI.
func TestTurnMarksLostLogin(t *testing.T) {
	for _, k := range []struct {
		agent   core.AgentKind
		account string
		name    string
	}{{core.AgentCodex, "codex-a", "Codex"}, {core.AgentAntigravity, "agy-a", "Antigravity"}} {
		t.Run(string(k.agent), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			h.login(k.account, "tok")
			h.revoke("tok")
			s := h.start(core.StartSession{Agent: k.agent, Prompt: "say:hello"})
			h.waitState(s.ID, core.SessionFailed)
			if !h.account(k.account).NeedsLogin {
				t.Fatalf("the account was not marked\n%s", h.dump(s.ID))
			}
			if got := h.told(); !slices.Equal(got, []string{k.account}) {
				t.Fatalf("told about %v", got)
			}
			h.waitEvent(s.ID, 0, core.EventState, "The "+k.name+` account \"`+k.account+`\" has lost its login`)
			h.sayNothingRaw(s.ID)
		})
	}
}
