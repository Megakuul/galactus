//go:build realcli

package session

// A side question to the real CLI of a real account, while its session works:
//
//	GALACTUS_REAL_KIND=codex GALACTUS_REAL_HOME=$CODEX_HOME GALACTUS_REAL_PICTURE=red-circle.png \
//	  go test -tags realcli -run TestRealAside -v ./internal/session/
//
// For antigravity GALACTUS_REAL_HOME is the home directory with .gemini. The
// login is copied, never renewed. It takes three small turns.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// plainTree hands out a repository without a commit.
type plainTree struct{ *fakeProjects }

func (p plainTree) Checkout(_ context.Context, _, sessionID string) (string, string, error) {
	dir := p.dir(sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		return "", "", err
	}
	cmd := exec.Command("git", "init", "-q", "-b", "galactus/"+sessionID)
	cmd.Dir = dir
	return dir, "galactus/" + sessionID, cmd.Run()
}

// realCLI is a harness with one real CLI and the login of GALACTUS_REAL_HOME.
func realCLI(t *testing.T) (*harness, core.AgentKind) {
	kind, home := core.AgentKind(os.Getenv("GALACTUS_REAL_KIND")), os.Getenv("GALACTUS_REAL_HOME")
	if kind == "" || home == "" {
		t.Skip("needs GALACTUS_REAL_KIND and GALACTUS_REAL_HOME")
	}
	h := newHarness(t, config.Sandbox{Disabled: os.Getenv("GALACTUS_REAL_NO_SANDBOX") != ""})
	h.shutdown(h.m)
	h.projectsDep = plainTree{h.projects}
	id, name, login := "codex-a", "codex", "auth.json"
	if kind == core.AgentAntigravity {
		id, name, login = "agy-a", "agy", ".gemini/antigravity-cli/antigravity-oauth-token"
	}
	b, err := os.ReadFile(filepath.Join(home, login))
	if err != nil {
		t.Fatal(err)
	}
	if kind == core.AgentCodex {
		// A session's copy has no refresh token, an account's needs one.
		var auth map[string]any
		if err := json.Unmarshal(b, &auth); err != nil {
			t.Fatal(err)
		}
		if tokens, ok := auth["tokens"].(map[string]any); ok && tokens["refresh_token"] == "" {
			tokens["refresh_token"] = "none"
		}
		b, _ = json.Marshal(auth)
	}
	to := filepath.Join(h.accounts.accounts[id].ConfigDir, login)
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if h.cfg.Agents[string(kind)], err = exec.LookPath(name); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "NO_PROXY", "no_proxy", "SSL_CERT_FILE"} {
		if v := os.Getenv(name); v != "" { // where this test itself runs in a session
			testAgentEnv = append(testAgentEnv, name+"="+v)
		}
	}
	h.open()
	return h, kind
}

// TestRealStandIn: an Antigravity session (a stand-in for the CLI) stopped
// with nothing done; the real one looks at it, takes it over and does it.
func TestRealStandIn(t *testing.T) {
	h, kind := realCLI(t)
	if kind == core.AgentAntigravity {
		t.Skip("it may not work unattended")
	}
	h.followUps()
	h.projects.standIn = string(kind)
	h.projects.only = []string{"agy-a", "codex-a"}
	s := h.antigravity("say:I_will_do_that_later.\n\nWrite the word pelican into a new file bird.txt in the working directory. Nothing else is needed: no commit, no delivery, no tests.")
	h.lookedAt(s.ID)
	meta, err := h.m.loadMeta(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Follow != nil && meta.Follow.Look != nil {
		t.Logf("found: %+v", *meta.Follow.Look)
	}
	file := filepath.Join(h.projects.dir(s.ID), "bird.txt")
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		if b, err := os.ReadFile(file); err == nil && strings.Contains(string(b), "pelican") {
			break
		}
		if time.Now().After(deadline) {
			all, _ := h.m.List(t.Context(), "p1")
			for _, x := range all {
				t.Log(h.dump(x.ID))
			}
			t.Fatal("nobody finished it")
		}
	}
}

func TestRealAside(t *testing.T) {
	h, kind := realCLI(t)
	picture, err := os.ReadFile(os.Getenv("GALACTUS_REAL_PICTURE")) // of a red circle
	if err != nil {
		t.Fatal(err)
	}

	s := h.start(core.StartSession{Agent: kind, Model: os.Getenv("GALACTUS_REAL_MODEL"), Prompt: "Remember the word pelican. Then run `sleep 40` in the shell, wait until it ends, and answer with the word READY only."})
	deadline := time.Now().Add(time.Minute)
	for sleeping := false; !sleeping; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("it does not sleep\n%s", h.dump(s.ID))
		}
		events, _ := h.m.Events(t.Context(), s.ID, 0, 100)
		for _, e := range events {
			sleeping = sleeping || e.Kind == core.EventToolUse
		}
	}

	began, window := time.Now(), ""
	ask := func(question string, files ...core.InFile) string {
		t.Helper()
		var text strings.Builder
		if err := h.m.Aside(t.Context(), s.ID, window, question, files, func(e core.AsideEvent) {
			window = firstNonEmpty(e.Aside, window)
			text.WriteString(e.Text + e.Error)
		}); err != nil {
			t.Fatal(err)
		}
		t.Logf("after %s: %s", time.Since(began).Round(time.Second), text.String())
		return strings.ToLower(text.String())
	}
	got := ask("Which word was to be remembered in this session? And which shape in which colour does the attached picture show? One line.",
		textFile("shot.png", string(picture)))
	if !strings.Contains(got, "pelican") || !strings.Contains(got, "red") {
		t.Errorf("the first answer: %s", got)
	}
	x, err := h.m.Get(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the session is %s meanwhile", x.State)
	if got := ask("Write the word into a file note.txt in the working directory, then repeat it."); !strings.Contains(got, "pelican") {
		t.Errorf("the follow-up: %s", got)
	}
	dir := h.projects.dir(s.ID)
	if _, err := os.Stat(filepath.Join(dir, "note.txt")); err == nil && h.m.sb.Enabled() {
		t.Error("a side question wrote into the working tree")
	}
	for deadline := time.Now().Add(90 * time.Second); x.State != core.SessionIdle; time.Sleep(time.Second) {
		if x, err = h.m.Get(t.Context(), s.ID); err != nil || time.Now().After(deadline) {
			t.Fatalf("%v, state %s", err, x.State)
		}
	}
	if d := h.dump(s.ID); !strings.Contains(d, "READY") || strings.Contains(d, "note.txt") {
		t.Errorf("the session noticed:\n%s", d)
	}
	if err := h.m.CloseAside(t.Context(), s.ID, window); err != nil {
		t.Error(err)
	}
}
