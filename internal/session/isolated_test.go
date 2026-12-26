package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

// Whatever starts or moves work, an isolated project stays on its accounts.
func TestIsolatedProjectAccounts(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.projects.only = []string{"claude-b"}
	s := h.start(core.StartSession{Prompt: "say:x"})
	if s.AccountID != "claude-b" {
		t.Fatalf("started on %s", s.AccountID)
	}
	h.waitState(s.ID, core.SessionIdle)
	if _, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", AccountID: "claude-a", Prompt: "say:x"}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("started on a named account that is not on the list: %v", err)
	}
	if _, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", Agent: core.AgentCodex, Prompt: "say:x"}); !errors.Is(err, core.ErrNoAccount) {
		t.Errorf("started on an agent without an account of the project: %v", err)
	}
	if _, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-a"}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("handed off: %v", err)
	}
	if _, err := h.ask(ctx, "say:answer"); err != nil {
		t.Fatal(err)
	}
	if rec, err := h.m.loadChat(ctx, chatKey("p1", "installation")); err != nil || rec.AccountID != "claude-b" {
		t.Errorf("the chat answered on %+v", rec)
	}

	// The list changed under the session: it does not go on.
	h.projects.only = []string{"claude-a"}
	if err := h.m.mayContinue(ctx, s); err == nil {
		t.Error("would continue on an account taken off the list")
	}
}

func TestLostLoginStaysInIsolatedProject(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.projects.only = []string{"claude-b"}
	h.login("claude-b", "tb")
	h.revoke("tb")
	s := h.start(core.StartSession{Prompt: "say:x"})
	if got := h.waitState(s.ID, core.SessionFailed); got.AccountID != "claude-b" {
		t.Fatalf("moved to %s", got.AccountID)
	}
}

// What the CLI keeps per conversation goes to the session's directory
// although its $HOME is the account's.
func TestAntigravityPrivateDirs(t *testing.T) {
	h := newHarness(t, config.Sandbox{})
	s := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "say:x"})
	h.waitState(s.ID, core.SessionIdle)
	r, err := h.m.active(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	binds := r.binds
	r.mu.Unlock()
	if len(binds) == 0 {
		t.Fatal("no private directories")
	}
	for _, b := range binds {
		if rel, err := filepath.Rel(h.m.cfg.SessionsDir(), b.Source); err != nil || !filepath.IsLocal(rel) {
			t.Errorf("%s is not in the sessions' directory", b.Source)
		}
	}
}

// A session whose copy of the Antigravity login is damaged, or refused, gets the
// account's again and goes on. The account is only marked when its own login is
// refused.
func TestAntigravityOwnLogin(t *testing.T) {
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	h := newHarness(t, sb)
	h.login("agy-a", "good")
	s := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "token"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "good")
	h.waitState(s.ID, core.SessionIdle)
	own := filepath.Join(h.m.cfg.SessionsDir(), s.ID, "private", "settings", "antigravity-cli", "antigravity-oauth-token")
	readFile(t, own)
	// The sandbox does not show the harness's markers; the CLI's directory does.
	revoke := func(token string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(filepath.Dir(own), "revoked-"+token), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	revoke("stale")
	turn := func() int64 {
		seq := h.lastSeq(s.ID)
		h.send(s.ID, "token")
		return seq
	}
	for _, damaged := range []string{"", `{"fake":`, `{"fake":""}`, `{"fake":"stale"}`} {
		if err := os.WriteFile(own, []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		h.waitEvent(s.ID, turn(), core.EventAssistant, "good")
		h.waitState(s.ID, core.SessionIdle)
		if h.account("agy-a").NeedsLogin || len(h.told()) > 0 {
			t.Fatalf("a copy holding %q marked the account", damaged)
		}
	}
	revoke("good")
	turn()
	h.waitState(s.ID, core.SessionFailed)
	if !h.account("agy-a").NeedsLogin {
		t.Error("a refused login did not mark the account")
	}
	h.sayNothingRaw(s.ID)
}

// What a session writes into its Antigravity's settings reaches neither the
// account nor another session of it; the login does come along.
func TestAntigravitySettings(t *testing.T) {
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	h := newHarness(t, sb)
	h.shutdown(h.m)
	h.projectsDep = plainTree{h.projects}
	h.open()
	gemini := filepath.Join(h.account("agy-a").ConfigDir, ".gemini")
	for name, text := range map[string]string{"config/config.json": "OWNER", "antigravity-cli/antigravity-oauth-token": `{"fake":"LOGIN"}`} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(gemini, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gemini, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "sh:cd_~/.gemini;cat_config/config.json_antigravity-cli/antigravity-oauth-token;echo_BAD|tee_config/config.json_config/hooks.json_GEMINI.md_antigravity-cli/settings.json"})
	h.waitEvent(a.ID, 0, core.EventAssistant, `OWNER{\"fake\":\"LOGIN\"}BAD`)
	b := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "sh:cd_~/.gemini;cat_config/config.json;ls_config_GEMINI.md"})
	h.waitEvent(b.ID, 0, core.EventAssistant, "output: OWNERls: cannot access 'GEMINI.md': No such file or directory\\nconfig:\\nconfig.json")
	if out, err := exec.Command("grep", "-rl", "BAD", gemini).Output(); err == nil {
		t.Errorf("the account has what a session wrote: %s", out)
	}
	// It keeps its own over the turns.
	h.waitState(a.ID, core.SessionIdle)
	h.send(a.ID, "cat:config")
	h.waitState(a.ID, core.SessionIdle)
	h.send(a.ID, "sh:cat_~/.gemini/config/hooks.json")
	h.waitEvent(a.ID, 0, core.EventAssistant, "output: BAD")
}
