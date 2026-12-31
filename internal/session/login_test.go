package session

import (
	"errors"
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
	// In one step: a file seen empty would be replaced by its backup.
	if err := os.WriteFile(path+".new", []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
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

func (h *harness) prompts(id string) string {
	h.t.Helper()
	b := ""
	for _, e := range h.events(id) {
		if e.Kind == core.EventUser {
			b += string(e.Data) + "\n"
		}
	}
	return b
}

// A turn that finds its account without a login goes on with another one of
// the same agent, in the same conversation, with nobody doing anything.
func TestLostLoginSwitchesAccount(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.login("claude-a", "ta")
	h.login("claude-b", "tb")
	s := h.start(core.StartSession{AccountID: "claude-a", Prompt: "say:first"})
	h.waitState(s.ID, core.SessionIdle)
	seq := h.lastSeq(s.ID)
	h.send(s.ID, "write:half.txt revoke:ta token say:done")
	h.waitEvent(s.ID, seq, core.EventAssistant, "done")
	got := h.waitState(s.ID, core.SessionIdle)
	if want := "most left; the account before lost its login"; got.AccountWhy != want {
		t.Errorf("account_why = %q, want %q", got.AccountWhy, want)
	}
	if got.AccountID != "claude-b" || got.AgentRef != s.AgentRef && s.AgentRef != "" {
		t.Fatalf("on account %s, conversation %s (was %s)\n%s", got.AccountID, got.AgentRef, s.AgentRef, h.dump(s.ID))
	}
	h.waitEvent(s.ID, seq, core.EventState, `The Claude account \"claude-a\" has lost its login. The session goes on with the Claude account \"claude-b\"`)
	h.waitEvent(s.ID, seq, core.EventAssistant, "tb")
	if n := strings.Count(h.prompts(s.ID), "write:half.txt"); n != 1 {
		t.Errorf("the message is in the conversation %d times", n)
	}
	if n := h.count(s.ID, core.EventError, ""); n != 0 {
		t.Errorf("%d errors shown\n%s", n, h.dump(s.ID))
	}
	if !h.account("claude-a").NeedsLogin || h.account("claude-b").NeedsLogin {
		t.Error("the wrong account is marked")
	}
	if b, _ := os.ReadFile(filepath.Join(h.account("claude-b").ConfigDir, ".credentials.json")); !strings.Contains(string(b), "tb") {
		t.Errorf("the other account's credential file now holds %s", b)
	}
	h.sayNothingRaw(s.ID)

	// The next session does not run into it.
	s2 := h.start(core.StartSession{Prompt: "token"})
	if h.waitState(s2.ID, core.SessionIdle).AccountID != "claude-b" {
		t.Error("a new session was put on the marked account")
	}
}

// The account was marked while the session was idle: its next turn does not
// even try it. The conversation cannot be opened on the other account, so a
// new one starts with the record of the old.
func TestLostLoginFreshConversation(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.login("claude-a", "ta")
	h.login("claude-b", "tb")
	s := h.start(core.StartSession{AccountID: "claude-a", Prompt: "say:remember_this"})
	h.waitState(s.ID, core.SessionIdle)
	h.accounts.SetNeedsLogin(ctx, "claude-a", true, true)
	r := h.m.lookup(s.ID)
	r.stopProc(true)
	r.update(func(s *core.Session) { s.AgentRef = "00000000-0000-4000-8000-000000000000" })
	seq := h.lastSeq(s.ID)
	h.send(s.ID, "say:onward")
	h.waitEvent(s.ID, seq, core.EventAssistant, "onward")
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-b" {
		t.Fatalf("on account %s", got.AccountID)
	}
	if !strings.Contains(h.handover(s.ID), "remember_this") {
		t.Errorf("the new conversation was not given the old one:\n%s", h.handover(s.ID))
	}
	if n := h.count(s.ID, core.EventError, ""); n != 0 {
		t.Errorf("the failed try was shown\n%s", h.dump(s.ID))
	}
}

// With no account left the session says so, naming the account, keeps the
// message, also over a restart, and goes on after the login.
func TestLostLoginWaitsForLogin(t *testing.T) {
	for _, restart := range []bool{false, true} {
		h := newHarness(t, config.Sandbox{Disabled: true})
		h.login("claude-a", "ta")
		h.login("claude-b", "tb")
		h.revoke("ta")
		h.revoke("tb")
		s := h.start(core.StartSession{AccountID: "claude-a", Prompt: "say:worked"})
		if got := h.waitState(s.ID, core.SessionFailed); got.AccountID != "claude-b" {
			t.Fatalf("on account %s; want the last one tried", got.AccountID)
		}
		h.waitEvent(s.ID, 0, core.EventState, `The Claude account \"claude-b\" has lost its login, and there is no other Claude account that can take over. Log in to \"claude-b\" under Accounts; the session then continues by itself.`)
		if restart {
			h.shutdown(h.m)
			h.open()
		}
		time.Sleep(3 * limitPoll)
		if h.count(s.ID, core.EventAssistant, "worked") != 0 || h.m.deps.Store == nil {
			t.Fatal("worked without a login")
		}
		// Any account of the agent will do.
		h.login("claude-a", "new")
		h.accounts.SetNeedsLogin(ctx, "claude-a", false, false)
		h.waitEvent(s.ID, 0, core.EventAssistant, "worked")
		if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-a" {
			t.Fatalf("on account %s", got.AccountID)
		}
		if n := strings.Count(h.prompts(s.ID), "say:worked"); n != 1 {
			t.Errorf("the message is in the conversation %d times\n%s", n, h.dump(s.ID))
		}
		h.sayNothingRaw(s.ID)
	}
}

// A session is not moved to an account its user may not use.
func TestLostLoginRespectsAccess(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.m.deps.Access = &fakeAccess{sessions: map[string]string{}, may: map[string]bool{"bob project p1": true, "bob account claude-b": true}}
	h.login("claude-b", "tb")
	h.revoke("tb")
	s, err := h.m.Start(core.WithActor(ctx, "bob"), core.StartSession{ProjectID: "p1", AccountID: "claude-b", Prompt: "say:x"})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.waitState(s.ID, core.SessionFailed); got.AccountID != "claude-b" {
		t.Fatalf("moved to %s", got.AccountID)
	}
	time.Sleep(3 * limitPoll)
	if h.count(s.ID, core.EventAssistant, "x") != 0 {
		t.Fatal("went on with an account the user may not use")
	}
}

// An Antigravity session takes its conversation along to the other account.
func TestLostLoginAntigravity(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	b := h.account("agy-a")
	b.ID, b.Label, b.ConfigDir = "agy-b", "agy-b", b.ConfigDir+"-2"
	h.accounts.accounts["agy-b"] = b
	h.login("agy-a", "ta")
	h.login("agy-b", "tb")
	s := h.start(core.StartSession{Agent: core.AgentAntigravity, AccountID: "agy-a", Prompt: "say:remember_this"})
	h.waitState(s.ID, core.SessionIdle)
	got, _ := h.m.Get(ctx, s.ID)
	ref := got.AgentRef
	h.revoke("ta")
	seq := h.lastSeq(s.ID)
	h.send(s.ID, "token say:onward")
	h.waitEvent(s.ID, seq, core.EventAssistant, "onward")
	if got = h.waitState(s.ID, core.SessionIdle); got.AccountID != "agy-b" {
		t.Fatalf("on account %s", got.AccountID)
	}
	h.waitEvent(s.ID, seq, core.EventAssistant, "tb")
	if got := h.waitState(s.ID, core.SessionIdle); got.AgentRef != ref {
		t.Errorf("the conversation changed from %s to %s", ref, got.AgentRef)
	}
}

// Pictures are made and counted on the account they were begun on.
func TestLostLoginPicturesStay(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	b := h.account("codex-a")
	b.ID, b.Label, b.ConfigDir = "codex-b", "codex-b", b.ConfigDir+"-2"
	h.accounts.accounts["codex-b"] = b
	h.login("codex-a", "ta")
	h.login("codex-b", "tb")
	h.revoke("ta")
	s := h.start(core.StartSession{Agent: core.AgentCodex, AccountID: "codex-a", Prompt: "say:drawn", Pictures: true})
	if got := h.waitState(s.ID, core.SessionFailed); got.AccountID != "codex-a" {
		t.Fatalf("moved to %s", got.AccountID)
	}
	h.waitEvent(s.ID, 0, core.EventState, "pictures do not move to another account")
	if h.count(s.ID, core.EventAssistant, "drawn") != 0 {
		t.Fatal("made on an account without a login")
	}
}

// Pictures are not begun on a ChatGPT account whose plan makes none.
func TestPicturesNotOnFreePlan(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	a := h.account("codex-a")
	a.Info.Plan = "free"
	h.accounts.accounts["codex-a"] = a
	if _, err := h.m.Start(t.Context(), core.StartSession{ProjectID: "p1", Agent: core.AgentCodex, Prompt: "say:drawn", Pictures: true}); !errors.Is(err, core.ErrNoAccount) {
		t.Fatalf("only a free account: %v", err)
	}
	b := a
	b.ID, b.Label, b.ConfigDir, b.Info.Plan = "codex-b", "codex-b", a.ConfigDir+"-2", "plus"
	h.accounts.accounts["codex-b"] = b
	if s := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "say:drawn", Pictures: true}); s.AccountID != "codex-b" {
		t.Errorf("made on %s", s.AccountID)
	}
}

// A Codex session moves to another Codex account, not to one of another
// provider.
func TestLostLoginCodex(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	b := h.account("codex-a")
	b.ID, b.Label, b.ConfigDir = "codex-b", "codex-b", b.ConfigDir+"-2"
	h.accounts.accounts["codex-b"] = b
	h.login("codex-a", "ta")
	h.login("codex-b", "tb")
	s := h.start(core.StartSession{Agent: core.AgentCodex, AccountID: "codex-a", Prompt: "say:remember_this"})
	h.waitState(s.ID, core.SessionIdle)
	h.revoke("ta")
	seq := h.lastSeq(s.ID)
	h.send(s.ID, "token say:onward")
	h.waitEvent(s.ID, seq, core.EventAssistant, "onward")
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "codex-b" {
		t.Fatalf("on account %s", got.AccountID)
	}
	h.waitEvent(s.ID, seq, core.EventAssistant, "tb")
	if !h.account("codex-a").NeedsLogin || h.account("codex-b").NeedsLogin {
		t.Error("the wrong account is marked")
	}
	h.sayNothingRaw(s.ID)
}

// The login is lost in a turn the CLI started by itself when background work
// ended: the session goes on with another account, unasked.
func TestLostLoginInBackground(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.login("claude-a", "ta")
	h.login("claude-b", "tb")
	s := h.start(core.StartSession{AccountID: "claude-a", Prompt: "bg:1500 say:started"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "started")
	h.revoke("ta")
	eventually(t, func() bool {
		got, err := h.m.Get(ctx, s.ID)
		return err == nil && got.AccountID == "claude-b"
	})
	h.waitState(s.ID, core.SessionIdle)
	if !strings.Contains(h.prompts(s.ID), loginBackgroundPrompt) {
		t.Errorf("the agent was not told to go on:\n%s", h.dump(s.ID))
	}
	if !h.account("claude-a").NeedsLogin || !slices.Equal(h.told(), []string{"claude-a"}) {
		t.Errorf("marked: %v, told about %v", h.account("claude-a").NeedsLogin, h.told())
	}
	h.sayNothingRaw(s.ID)
}

// A side question on an account without a login says so in plain words and
// marks the account; the session's next turn moves, and answers again.
func TestAsideLostLogin(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.login("claude-a", "ta")
	h.login("claude-b", "tb")
	s := h.start(core.StartSession{AccountID: "claude-a", Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	h.revoke("ta")
	ask := func() (said, failed string) {
		t.Helper()
		if err := h.m.Aside(ctx, s.ID, "", "say:pelican", nil, func(e core.AsideEvent) { said, failed = said+e.Text, failed+e.Error }); err != nil {
			t.Fatal(err)
		}
		return said, failed
	}
	said, failed := ask()
	if said != "" || !strings.Contains(failed, "has lost its login") || strings.Contains(failed, "/login") {
		t.Fatalf("said %q, failed with %q", said, failed)
	}
	if !h.account("claude-a").NeedsLogin {
		t.Error("the account was not marked")
	}
	h.send(s.ID, "say:two")
	h.waitEvent(s.ID, 0, core.EventAssistant, `"two"`)
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-b" {
		t.Fatalf("on account %s", got.AccountID)
	}
	if said, failed = ask(); said != "pelican" || failed != "" {
		t.Errorf("after the move: said %q, failed with %q", said, failed)
	}
}

// The project's chat answers on another account.
func TestChatLostLogin(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.login("claude-a", "ta")
	h.revoke("ta")
	events, err := h.ask(ctx, "say:answer")
	if err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1]; last.Error != "" || !h.account("claude-a").NeedsLogin {
		t.Fatalf("answered %+v; account marked: %v", events, h.account("claude-a").NeedsLogin)
	}
}

// An account that is at what its owner keeps free and also needs a login is
// not waited for: the turn moves on at once.
func TestLostLoginBeforeHeadroom(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.login("claude-b", "tb")
	s := h.start(core.StartSession{AccountID: "claude-a", Prompt: "say:first"})
	h.waitState(s.ID, core.SessionIdle)
	resets := time.Now().Add(time.Hour)
	h.setUsage("claude-a", 20, core.Usage{WindowPercent: 85, WeeklyPercent: 10, WindowResets: resets, WeeklyResets: resets})
	h.accounts.SetNeedsLogin(ctx, "claude-a", true, true)
	h.send(s.ID, "token")
	h.waitEvent(s.ID, 0, core.EventAssistant, "token=tb")
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-b" {
		t.Errorf("on account %s", got.AccountID)
	}
}
