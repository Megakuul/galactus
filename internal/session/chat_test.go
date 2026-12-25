package session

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

func (h *harness) ask(ctx context.Context, q string) ([]core.AsideEvent, error) {
	var evs []core.AsideEvent
	err := h.m.AskChat(ctx, "p1", q, nil, func(e core.AsideEvent) { evs = append(evs, e) })
	return evs, err
}

func (h *harness) chat(ctx context.Context) core.Chat {
	h.t.Helper()
	c, err := h.m.Chat(ctx, "p1")
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

func last(c core.Chat) core.ChatMessage {
	if len(c.Messages) == 0 {
		return core.ChatMessage{}
	}
	return c.Messages[len(c.Messages)-1]
}

// chatArgs are the command lines of the chat's CLI processes since its
// conversation was last started anew.
func (h *harness) chatArgs(user string) []string {
	b, _ := os.ReadFile(filepath.Join(h.m.chatDir("p1", user), "config", "fake-invocations.log"))
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// The chat answers without any session, continues its conversation, keeps
// its messages over a restart, and shows up nowhere else.
func TestProjectChat(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	evs, err := h.ask(ctx, "say:fine")
	if err != nil || len(evs) == 0 || !evs[len(evs)-1].Done {
		t.Fatalf("err %v, events %+v", err, evs)
	}
	c := h.chat(ctx)
	if len(c.Messages) != 2 || c.Busy || c.Messages[0].Text != "say:fine" || last(c).Text != "fine" || last(c).Agent != core.AgentClaude || last(c).Commit == "" {
		t.Fatalf("chat %+v", c)
	}
	if _, err := h.ask(ctx, "cat:docs/STATUS.md"); err != nil || !strings.Contains(last(h.chat(ctx)).Text, "the status") {
		t.Errorf("reading the copy: %v %+v", err, last(h.chat(ctx)))
	}
	args := h.chatArgs("installation")
	if len(args) != 2 || !strings.Contains(args[0], `"--session-id"`) || !strings.Contains(args[1], `"--resume"`) || !strings.Contains(args[1], `"plan"`) {
		t.Errorf("invocations %v", args)
	}
	if s, _ := h.m.List(ctx, ""); len(s) != 0 {
		t.Errorf("the chat made sessions: %+v", s)
	}

	h.shutdown(h.m)
	h.open()
	if c := h.chat(ctx); len(c.Messages) != 4 {
		t.Errorf("after a restart: %+v", c)
	}
	// The CLI's conversation is gone: a new one answers. It is told the
	// earlier messages, whose directives the fake plays again.
	os.RemoveAll(filepath.Join(h.m.chatDir("p1", "installation"), "config"))
	if _, err := h.ask(ctx, "say:again"); err != nil || !strings.HasSuffix(last(h.chat(ctx)).Text, "again") || last(h.chat(ctx)).Error != "" {
		t.Errorf("lost conversation: %v %+v", err, last(h.chat(ctx)))
	}

	// Every user has a chat of their own.
	bob := core.WithActor(ctx, "bob")
	if c := h.chat(bob); len(c.Messages) != 0 {
		t.Errorf("another user sees %+v", c)
	}
	if err := h.m.ClearChat(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if c := h.chat(ctx); len(c.Messages) != 0 {
		t.Errorf("after clearing: %+v", c)
	}
	if _, err := os.Stat(h.m.chatDir("p1", "installation")); !os.IsNotExist(err) {
		t.Errorf("files are left: %v", err)
	}

	if _, err := h.ask(ctx, "  "); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("empty question: %v", err)
	}
	if err := h.m.AskChat(ctx, "nope", "say:x", nil, func(core.AsideEvent) {}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
}

// CLIs without a looking mode answer too, and one that is out of accounts is
// stood in for.
func TestProjectChatOtherAgents(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.accounts.mu.Lock()
	for _, id := range []string{"claude-a", "claude-b"} {
		a := h.accounts.accounts[id]
		a.Disabled = true
		h.accounts.accounts[id] = a
	}
	h.accounts.mu.Unlock()
	for i, kind := range []core.AgentKind{core.AgentCodex, core.AgentAntigravity} {
		for _, q := range []string{"one", "two"} {
			if _, err := h.ask(ctx, "say:"+q); err != nil {
				t.Fatal(err)
			}
			if m := last(h.chat(ctx)); !strings.HasSuffix(m.Text, q) || m.Error != "" || m.Agent != kind {
				t.Errorf("%s: %+v", kind, m)
			}
		}
		if i == 0 {
			h.accounts.mu.Lock()
			a := h.accounts.accounts["codex-a"]
			a.Disabled = true
			h.accounts.accounts["codex-a"] = a
			h.accounts.mu.Unlock()
		}
	}
}

// Leaving does not stop an answer; stopping keeps what was said.
func TestProjectChatLeaveAndStop(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	leave, cancel := context.WithCancel(ctx)
	err := h.m.AskChat(leave, "p1", "say:working quiet:20000", nil, func(e core.AsideEvent) {
		if e.Text == "working" {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if c := h.chat(ctx); !c.Busy || len(c.Messages) != 1 {
		t.Fatalf("while answering: %+v", c)
	}
	if _, err := h.ask(ctx, "say:x"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("second question: %v", err)
	}
	var evs []core.AsideEvent
	followed := make(chan struct{})
	go func() {
		defer close(followed)
		_ = h.m.FollowChat(ctx, "p1", func(e core.AsideEvent) { evs = append(evs, e) })
	}()
	time.Sleep(50 * time.Millisecond)
	if err := h.m.StopChat(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	<-followed
	if len(evs) == 0 || evs[len(evs)-1].Error != "Stopped." {
		t.Errorf("follower saw %+v", evs)
	}
	if m := last(h.chat(ctx)); m.Text != "working" || m.Error != "Stopped." {
		t.Errorf("kept %+v", m)
	}
	h.waitNoProcesses()
	if err := h.m.ClearChat(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ask(ctx, "say:next"); err != nil || !strings.HasSuffix(last(h.chat(ctx)).Text, "next") {
		t.Errorf("after stopping: %v %+v", err, last(h.chat(ctx)))
	}
}

// A usage limit is reported to the pool and told; it is no reason to retry.
func TestProjectChatLimit(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	if _, err := h.ask(ctx, "limit"); err != nil {
		t.Fatal(err)
	}
	if m := last(h.chat(ctx)); !strings.Contains(m.Error, "usage limit") {
		t.Errorf("answer %+v", m)
	}
	if u := h.accounts.usage("claude-a"); !u.LimitedUntil.After(time.Now()) {
		t.Errorf("usage %+v", u)
	}
}

// What the chat is told about sessions, questions and ideas.
func TestProjectState(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Agent: core.AgentClaude, Prompt: "say:the_parser_is_done"})
	h.waitState(s.ID, core.SessionIdle)
	h.inbox.ask(s.ID)
	p, _ := h.projects.Get(ctx, "p1")
	got := h.m.projectState(ctx, p, "0123456789abcdef", nil)
	for _, want := range []string{"Open sessions: 1", "last told: say:the_parser_is_done", "last said: the parser is done", "Questions waiting for the user: 1", "a dark mode", "at 0123456789ab;"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

// Of other projects the chat learns only what is at work there.
func TestProjectStateElsewhere(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	now := time.Now()
	for _, s := range []core.Session{
		{ID: "a", ProjectID: "p2", Title: "Build the parser", State: core.SessionRunning},
		{ID: "b", ProjectID: "p2", Title: "At rest", State: core.SessionIdle},
		{ID: "c", ProjectID: "p3", Title: "Hidden", State: core.SessionRunning},
	} {
		s.CreatedAt, s.UpdatedAt = now, now
		if err := h.store.PutSession(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	p, _ := h.projects.Get(ctx, "p1")
	got := h.m.projectState(ctx, p, "0123456789abcdef", nil)
	if !strings.Contains(got, `- Two, "Build the parser": working right now`) || strings.Contains(got, "At rest") || strings.Contains(got, "Hidden") {
		t.Errorf("state:\n%s", got)
	}
}

// In the sandbox the copy cannot be written.
func TestProjectChatReadOnly(t *testing.T) {
	h := newHarness(t, config.Sandbox{})
	if _, err := h.ask(ctx, "write:docs/STATUS.md cat:docs/STATUS.md"); err != nil {
		t.Fatal(err)
	}
	if m := last(h.chat(ctx)); !strings.Contains(m.Text, "the status") {
		t.Errorf("answer %+v", m)
	}
	b, _ := os.ReadFile(filepath.Join(h.projects.dir("look-installation"), "docs", "STATUS.md"))
	if string(b) != "the status\n" {
		t.Errorf("the copy was changed: %q", b)
	}
}
