package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/agent/fakecli"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}

func (h *harness) credential(accountID string) string {
	h.t.Helper()
	a := h.account(accountID)
	return filepath.Join(a.ConfigDir, mustAdapter(h.t, a.Provider).(agent.PrivateConfig).CredentialFile())
}

// expiring gives an account a login whose access token expires in d.
func (h *harness) expiring(accountID, token string, d time.Duration) {
	h.t.Helper()
	_, content := fakecli.Expiring(string(h.account(accountID).Provider), token, time.Now().Add(d))
	if err := os.WriteFile(h.credential(accountID), []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) waitToken(accountID, token string) {
	h.t.Helper()
	_, want := fakecli.Credential(string(h.account(accountID).Provider), token)
	eventually(h.t, func() bool {
		b, _ := os.ReadFile(h.credential(accountID))
		return string(b) == want
	})
}

func (h *harness) markerPath(name string) string { return filepath.Join(h.root, "markers", name) }

// renewals is how many logins were renewed; no refresh token may ever have
// been presented twice.
func (h *harness) renewals() int {
	h.t.Helper()
	if twice, _ := filepath.Glob(h.markerPath(fakecli.TwicePrefix + "*")); len(twice) > 0 {
		h.t.Errorf("a refresh token was used twice: %v", twice)
	}
	used, _ := filepath.Glob(h.markerPath(fakecli.UsedPrefix + "*"))
	return len(used)
}

var renewing = []struct {
	kind    core.AgentKind
	account string
}{{core.AgentClaude, "claude-a"}, {core.AgentCodex, "codex-a"}}

// What happened on 2026-12-24, with nothing of Galactus in between: two
// processes on one config directory renew at once and the login is gone.
func TestStandInLosesLoginWhenTwoRenew(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.expiring("claude-a", "t", time.Minute)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(h.cfg.Agents["claude"], "-p", "/usage", "--no-session-persistence")
			cmd.Env = append(append(os.Environ(), testAgentEnv...), "CLAUDE_CONFIG_DIR="+h.account("claude-a").ConfigDir)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v: %s", err, out)
			}
		}()
	}
	wg.Wait()
	if _, err := os.Stat(h.markerPath(fakecli.TwicePrefix + "t")); err != nil {
		t.Error("the stand-in did not refuse the second use of a refresh token")
	}
}

// Sessions, side by side with account checks, on a login that is about to
// expire: it is renewed once, everyone goes on with the new one.
func TestLoginRenewedOnce(t *testing.T) {
	for _, k := range renewing {
		for _, left := range []time.Duration{time.Minute, -time.Minute} {
			t.Run(fmt.Sprint(k.kind, left), func(t *testing.T) {
				h := newHarness(t, config.Sandbox{Disabled: true})
				h.expiring(k.account, "t", left)
				before := readFile(t, h.credential(k.account))
				var wg sync.WaitGroup
				for range 3 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						if err := h.m.checkUsage(ctx, h.account(k.account)); err != nil {
							t.Error(err)
						}
					}()
				}
				var ids []string
				for range 3 {
					ids = append(ids, h.start(core.StartSession{Agent: k.kind, AccountID: k.account, Prompt: "token"}).ID)
				}
				wg.Wait()
				for _, id := range ids {
					h.waitEvent(id, 0, core.EventAssistant, "token=t+")
					if s := h.waitState(id, core.SessionIdle); s.AccountID != k.account {
						t.Errorf("the session moved to %s", s.AccountID)
					}
				}
				if n := h.renewals(); n != 1 {
					t.Errorf("%d renewals, want 1", n)
				}
				h.waitToken(k.account, "t+")
				if got := readFile(t, h.credential(k.account)+previousSuffix); got != before {
					t.Errorf("the backup is %s", got)
				}
				if h.account(k.account).NeedsLogin {
					t.Error("the account was marked")
				}
			})
		}
	}
}

// A long turn: the login is renewed while it runs, and its process is given
// the new token.
func TestLoginRenewedDuringTurn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.expiring("claude-a", "t", time.Hour)
	s := h.start(core.StartSession{AccountID: "claude-a", Prompt: "token sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "token=t")
	if h.renewals() != 0 {
		t.Fatal("renewed long before the expiry")
	}
	h.expiring("claude-a", "t", 10*time.Minute)
	h.waitToken("claude-a", "t+")
	own := filepath.Join(h.m.lookup(s.ID).config(), ".credentials.json")
	eventually(t, func() bool { return strings.Contains(readFile(t, own), `"t+"`) })
	if h.renewals() != 1 {
		t.Error("renewed more than once")
	}
	if err := h.m.Interrupt(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
}

// The provider stops taking an access token before its time. The login is
// renewed and the turn goes on where it was; nobody hears of it.
func TestRefusedTokenIsRenewed(t *testing.T) {
	for _, k := range renewing {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			h.login(k.account, "t")
			os.WriteFile(h.markerPath(fakecli.ExpiredPrefix+"t"), nil, 0o644)
			a := h.start(core.StartSession{Agent: k.kind, AccountID: k.account, Prompt: "token"})
			b := h.start(core.StartSession{Agent: k.kind, AccountID: k.account, Prompt: "token"})
			for _, id := range []string{a.ID, b.ID} {
				h.waitEvent(id, 0, core.EventAssistant, "token=t+")
				if s := h.waitState(id, core.SessionIdle); s.AccountID != k.account {
					t.Errorf("moved to %s", s.AccountID)
				}
				if h.count(id, core.EventError, "") != 0 || h.count(id, core.EventUser, "") != 1 {
					t.Errorf("the user saw it:\n%s", h.dump(id))
				}
			}
			if n := h.renewals(); n != 1 || h.account(k.account).NeedsLogin || len(h.told()) != 0 {
				t.Errorf("%d renewals, marked %v, told %v", n, h.account(k.account).NeedsLogin, h.told())
			}
		})
	}
}

// A refused renewal wipes the copy it ran on, never the account's file.
func TestRefusedRenewalLeavesFile(t *testing.T) {
	for _, k := range renewing {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			h.expiring(k.account, "t", time.Minute)
			h.revoke("t")
			before := readFile(t, h.credential(k.account))
			_ = h.m.checkUsage(ctx, h.account(k.account))
			if got := readFile(t, h.credential(k.account)); got != before {
				t.Errorf("the account's file is now %s", got)
			}
			if !h.account(k.account).NeedsLogin || len(h.told()) != 1 {
				t.Errorf("marked %v, told %v", h.account(k.account).NeedsLogin, h.told())
			}
		})
	}
}

// The backup comes back when the file holds no login, and is tried when the
// provider refuses the one it holds.
func TestPreviousLoginRestored(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	cred := h.credential("claude-a")
	_, good := fakecli.Credential("claude", "good")
	os.WriteFile(cred+previousSuffix, []byte(good), 0o600)
	os.WriteFile(cred, []byte(`{"claudeAiOauth":{"accessToken":"","refreshToken":"","expiresAt":0}}`), 0o600)
	s := h.start(core.StartSession{AccountID: "claude-a", Prompt: "token"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "token=good")
	h.waitState(s.ID, core.SessionIdle)
	if got := readFile(t, cred); got != good {
		t.Fatalf("the file holds %s", got)
	}

	h.login("claude-a", "bad")
	h.revoke("bad")
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "token")
	h.waitEvent(s.ID, mark, core.EventAssistant, "token=good+")
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-a" || h.account("claude-a").NeedsLogin {
		t.Errorf("on %s, marked %v", got.AccountID, h.account("claude-a").NeedsLogin)
	}
	h.waitToken("claude-a", "good+")

	// A file the owner removed stays removed.
	os.Remove(cred)
	h.m.lookup(s.ID).syncCredentials()
	if _, err := os.Stat(cred); err == nil {
		t.Error("a removed login came back")
	}
}

func TestCommitCredential(t *testing.T) {
	pc := agent.Claude{}
	dir := t.TempDir()
	path := filepath.Join(dir, pc.CredentialFile())
	_, one := fakecli.Credential("claude", "one")
	_, two := fakecli.Credential("claude", "two")
	if err := commitCredential(pc, dir, []byte(one), false); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "garbage", `{}`, `{"claudeAiOauth":{"accessToken":"","refreshToken":""}}`} {
		if err := commitCredential(pc, dir, []byte(bad), false); err == nil || readFile(t, path) != one {
			t.Errorf("%q replaced the login (%v)", bad, err)
		}
	}
	if err := commitCredential(pc, dir, []byte(two), false); err != nil || readFile(t, path) != two || readFile(t, path+previousSuffix) != one {
		t.Errorf("after a new login: %v, file %s", err, readFile(t, path))
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
}

// Nobody answers the renewal: that is no lost login. The session moves on to
// an account that works, or waits and tries again by itself.
func TestRenewalWithoutAnswer(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.expiring("claude-a", "ta", -time.Minute)
	h.login("claude-b", "tb")
	h.expiring("codex-a", "tc", -time.Minute)
	os.WriteFile(h.markerPath(fakecli.Offline), nil, 0o644)
	s := h.start(core.StartSession{AccountID: "claude-a", Prompt: "token"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "token=tb")
	h.waitEvent(s.ID, 0, core.EventState, `could not be renewed just now. The session goes on with the Claude account \"claude-b\"`)

	c := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "token"})
	h.waitEvent(c.ID, 0, core.EventState, `The login of the Codex account \"codex-a\" has expired and could not be renewed just now: the provider did not answer. The session tries again by itself.`)
	if h.account("claude-a").NeedsLogin || h.account("codex-a").NeedsLogin || len(h.told()) != 0 {
		t.Error("an account was marked")
	}
	os.Remove(h.markerPath(fakecli.Offline))
	h.waitEvent(c.ID, 0, core.EventAssistant, "token=tc+")
	h.waitState(c.ID, core.SessionIdle)
	h.renewals()
}

// A login that is not finished changes nothing; a finished one clears the
// mark, and the session that waited for it goes on.
func TestLoginTerminal(t *testing.T) {
	for _, id := range []string{"codex-a", "agy-a"} {
		t.Run(id, func(t *testing.T) { testLoginTerminal(t, id) })
	}
}

func testLoginTerminal(t *testing.T, id string) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.login(id, "old")
	h.revoke("old")
	cred := h.credential(id)
	before := readFile(t, cred)
	s := h.start(core.StartSession{Agent: h.account(id).Provider, Prompt: "token"})
	h.waitState(s.ID, core.SessionFailed)

	for _, code := range []string{"", "new"} {
		n := len(h.bus.published(core.TopicAccount))
		term, err := h.m.Login(ctx, id, 80, 24)
		if err != nil {
			t.Fatal(err)
		}
		readUntil(t, term, "paste the code here")
		if got := readFile(t, cred); got != before {
			t.Fatalf("an open login terminal changed the login: %s", got)
		}
		fmt.Fprint(term, code+"\r")
		eventually(t, func() bool { return len(h.bus.published(core.TopicAccount)) > n })
		term.Close()
		if code == "" && (readFile(t, cred) != before || !h.account(id).NeedsLogin) {
			t.Fatal("a cancelled login changed the account")
		}
	}
	if h.account(id).NeedsLogin {
		t.Error("the login did not clear the mark")
	}
	h.waitEvent(s.ID, 0, core.EventAssistant, "token=new")
	h.waitState(s.ID, core.SessionIdle)
}

// Whatever agy does to its login during a check, only a complete new one
// becomes the account's, and the one before is kept.
func TestAntigravityLoginFile(t *testing.T) {
	const good, renewed = `{"token":{"access_token":"a","refresh_token":"r"}}`, `{"token":{"access_token":"b","refresh_token":"r"}}`
	const file = "antigravity-oauth-token"
	for _, k := range []struct{ name, does, want, previous string }{
		{"sees it", "grep -q '\"a\"' " + file, good, ""},
		{"renews", "printf '%s' '" + renewed + "' > " + file, renewed, good},
		{"empties", ": > " + file, good, ""},
		{"deletes", "rm " + file, good, ""},
		{"cuts off", "printf '%s' '{\"token\":{\"access' > " + file, good, ""},
		{"wipes", "printf '%s' '{\"token\":{\"access_token\":\"\"}}' > " + file, good, ""},
		{"drops the lasting half", "printf '%s' '{\"token\":{\"access_token\":\"b\"}}' > " + file, good, ""},
	} {
		t.Run(k.name, func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			shellChecks(t, k.does)
			h.login("agy-a", "") // makes the directory
			cred := h.credential("agy-a")
			if err := os.WriteFile(cred, []byte(good), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := h.m.checkUsage(ctx, h.account("agy-a")); err != nil {
				t.Fatal(err)
			}
			previous, _ := os.ReadFile(cred + previousSuffix)
			if got := readFile(t, cred); got != k.want || string(previous) != k.previous {
				t.Errorf("the account has %s, before it %s", got, previous)
			}
			if h.account("agy-a").NeedsLogin || len(h.told()) > 0 {
				t.Error("an account with a good login was marked")
			}
			s := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "say:works"})
			h.waitEvent(s.ID, 0, core.EventAssistant, "works")
			h.waitState(s.ID, core.SessionIdle)
		})
	}
}

// A broken credential file of an Antigravity account is put right from its
// backup before the next turn.
func TestAntigravityPreviousLogin(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.login("agy-a", "good")
	cred := h.credential("agy-a")
	if err := os.Rename(cred, cred+previousSuffix); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cred, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "token"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "good")
	h.waitState(s.ID, core.SessionIdle)
	h.waitToken("agy-a", "good")
	if h.account("agy-a").NeedsLogin {
		t.Error("the account was marked")
	}
}

// galactusd died after the CLI had renewed the login and before it was
// stored: the refresh token is spent, so the copy is all there is.
func TestRenewalRecovered(t *testing.T) {
	for _, same := range []bool{true, false} {
		h := newHarness(t, config.Sandbox{Disabled: true})
		h.login("claude-a", "t")
		stage := filepath.Join(h.cfg.SessionsDir(), stagePrefix+"claude-a")
		os.MkdirAll(filepath.Join(stage, "config"), 0o700)
		os.WriteFile(filepath.Join(stage, "from"), []byte(digest([]byte(readFile(t, h.credential("claude-a"))))), 0o600)
		_, renewed := fakecli.Credential("claude", "t+")
		os.WriteFile(filepath.Join(stage, "config", ".credentials.json"), []byte(renewed), 0o600)
		want := "t+"
		if !same { // the owner logged in meanwhile
			h.login("claude-a", "newer")
			want = "newer"
		}
		h.shutdown(h.m)
		h.open()
		if err := h.m.checkUsage(ctx, h.account("claude-a")); err != nil {
			t.Fatal(err)
		}
		h.waitToken("claude-a", want)
		if _, err := os.Stat(stage); err == nil {
			t.Error("the copy was left behind")
		}
	}
}
