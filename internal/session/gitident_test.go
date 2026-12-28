package session

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// Commits name whoever asked for the turn, although the agent's process goes
// on from one turn to the next; what Galactus asks itself belongs to them too.
func TestCommitsNameWhoAsked(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	acc := &fakeAccess{sessions: map[string]string{}, may: map[string]bool{
		"ada project p1": true, "ada account claude-a": true, "ada account claude-b": true,
	}}
	h.m.deps.Access = acc
	h.m.deps.Identity = func(user string) core.GitIdentity {
		if user == "" || user == "nobody" {
			return core.GitIdentity{Name: "Inst", Email: "inst@example.org"}
		}
		return core.GitIdentity{Name: `Q "` + user + `" \ x`, Email: user + "@example.org"}
	}
	as := func(user string) context.Context { return core.WithActor(ctx, user) }
	const who = `sh:git_commit_-q_--allow-empty_-m_x_&&_git_log_-1_--format=by:%an:%ae:%ce`

	s, err := h.m.Start(as("ada"), core.StartSession{ProjectID: "p1", AccountID: "claude-b", Prompt: who})
	if err != nil {
		t.Fatal(err)
	}
	last := func() int64 {
		evs := h.events(s.ID)
		return evs[len(evs)-1].Seq
	}
	expect := func(after int64, user string) {
		t.Helper()
		h.waitEvent(s.ID, after, core.EventAssistant, "x:"+user+"@example.org:"+user+"@example.org")
		h.waitState(s.ID, core.SessionIdle)
	}
	expect(0, "ada")
	for _, user := range []string{"bob", "ada"} {
		after := last()
		if err := h.m.Send(as(user), s.ID, who); err != nil {
			t.Fatal(err)
		}
		expect(after, user)
		if got := h.m.Prompter(s.ID); got != user {
			t.Fatalf("the session works for %q, want %q", got, user)
		}
	}
	// Discord names nobody: the session's own user answers for it.
	after := last()
	if err := h.m.SendNow(as("bob"), s.ID, who); err != nil {
		t.Fatal(err)
	}
	expect(after, "bob")
	after = last()
	if err := h.m.Send(ctx, s.ID, who); err != nil {
		t.Fatal(err)
	}
	expect(after, "ada")

	// A handoff carries on what bob asked for, whoever asks for the move.
	after = last()
	if err := h.m.Send(as("bob"), s.ID, who); err != nil {
		t.Fatal(err)
	}
	expect(after, "bob")
	ns, err := h.m.Handoff(as("ada"), s.ID, core.HandoffTarget{AccountID: "claude-a"})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.m.Prompter(ns.ID); got != "bob" {
		t.Errorf("after the handoff the session works for %q, want bob", got)
	}
}

func TestGitConfigText(t *testing.T) {
	requireGit(t)
	id := core.GitIdentity{Name: `A "b" \c # d`, Email: "a@example.org", SigningKey: "ssh-ed25519 AAAA"}
	path := filepath.Join(t.TempDir(), "gitconfig")
	write := func(id core.GitIdentity) func(string) string {
		if err := os.WriteFile(path, []byte(gitConfigText(id, "/ro dir/bin/sign")), 0o600); err != nil {
			t.Fatal(err)
		}
		return func(key string) string {
			out, _ := exec.Command("git", "config", "--file", path, key).Output()
			return strings.TrimSuffix(string(out), "\n")
		}
	}
	get := write(id)
	for key, want := range map[string]string{
		"user.name": id.Name, "user.email": id.Email, "user.signingkey": "key::ssh-ed25519 AAAA",
		"gpg.format": "ssh", "gpg.ssh.program": "/ro dir/bin/sign", "commit.gpgsign": "true",
	} {
		if got := get(key); got != want {
			t.Errorf("%s is %q, want %q", key, got, want)
		}
	}
	id.SigningKey = ""
	if get := write(id); get("commit.gpgsign") != "" || get("user.name") != id.Name {
		t.Error("an identity without a key signs")
	}
}

// The hook runs for commits of the session's checkout and its worktrees, also
// beside a hooks directory of the project, and not in other repositories. A
// project that begins to hide AI traces loses it with the next turn.
func TestCommitHookConfig(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Agent: core.AgentClaude, Prompt: "say:hi"})
	h.waitState(s.ID, core.SessionIdle)
	r := h.m.lookup(s.ID)
	r.dir = filepath.Join(t.TempDir(), "check out")
	script := "#!/bin/sh\necho \"$1\" >>\"$2\"\n"
	h.m.deps.CommitHook = func(context.Context, string) (string, error) { return script, nil }
	place := func() {
		t.Helper()
		if err := r.placeGitConfig(); err != nil {
			t.Fatal(err)
		}
	}
	place()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		cmd.Env = append(cmd.Env, gitConfigEnv(filepath.Join(r.base, "ro"))...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(dir string) string {
		t.Helper()
		git(dir, "commit", "-q", "--allow-empty", "-m", "x")
		return git(dir, "log", "-1", "--format=%B")
	}
	other, tree := filepath.Join(r.dir, "tmp"), filepath.Join(t.TempDir(), "tree")
	for _, dir := range []string{r.dir, other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		git(dir, "init", "-q")
	}
	hooks := filepath.Join(r.dir, "husky")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "commit-msg"), []byte("#!/bin/sh\necho project >>\"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(r.dir, "config", "core.hooksPath", hooks)
	const want = "x\nprepare-commit-msg\ncommit-msg\nproject"
	if got := commit(r.dir); got != want {
		t.Errorf("checkout: %q, want %q", got, want)
	}
	git(r.dir, "worktree", "add", "-q", tree)
	if got := commit(tree); got != want {
		t.Errorf("worktree: %q, want %q", got, want)
	}
	if got := commit(other); got != "x" {
		t.Errorf("another repository: %q", got)
	}
	script = ""
	place()
	if got := commit(r.dir); got != "x\nproject" {
		t.Errorf("without a hook: %q", got)
	}
}
