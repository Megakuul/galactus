package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

var ctx = context.Background()

var kinds = []struct {
	kind    core.AgentKind
	account string
}{{core.AgentClaude, "claude-a"}, {core.AgentCodex, "codex-a"}, {core.AgentGemini, "gemini-a"}, {core.AgentAntigravity, "agy-a"}}

// streamsLate: CLIs whose reply only becomes a message when its step or the
// turn ends, and that emit no reasoning.
func streamsLate(k core.AgentKind) bool {
	return k == core.AgentGemini || k == core.AgentAntigravity
}

// assignsRef: CLIs that choose the conversation ID themselves, so there is
// nothing to attach to before the first turn.
func assignsRef(k core.AgentKind) bool {
	return k == core.AgentCodex || k == core.AgentAntigravity
}

// TestStartSendQueueInterrupt is the basic life of a session, for each CLI:
// a first prompt, a message queued behind a running turn, an interrupt that
// keeps the conversation, and delivery of what was queued.
func TestStartSendQueueInterrupt(t *testing.T) {
	for _, k := range kinds {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Agent: k.kind, Prompt: "think say:one"})
			if s.Agent != k.kind || s.AccountID != k.account || s.Branch != "galactus/"+s.ID || s.Title != "think say:one" || s.State != core.SessionRunning {
				t.Errorf("session: %+v", s)
			}
			h.waitEvent(s.ID, 0, core.EventAssistant, `"one"`)
			s = h.waitState(s.ID, core.SessionIdle)
			if s.AgentRef == "" {
				t.Error("the CLI's conversation ID was not recorded")
			}
			if h.count(s.ID, core.EventUser, "think say:one") != 1 || h.count(s.ID, core.EventRaw, "") == 0 {
				t.Errorf("events:\n%s", h.dump(s.ID))
			}
			if !streamsLate(k.kind) && h.count(s.ID, core.EventThinking, "") != 1 {
				t.Errorf("thinking event missing:\n%s", h.dump(s.ID))
			}
			if !h.socket.isOpen(s.ID) {
				t.Error("the agent socket is not open")
			}

			mark := h.lastSeq(s.ID)
			h.send(s.ID, "sleep")
			h.waitState(s.ID, core.SessionRunning)
			if streamsLate(k.kind) {
				time.Sleep(500 * time.Millisecond) // its text only shows when the turn ends
			} else {
				h.waitEvent(s.ID, mark, core.EventAssistant, "working")
			}
			h.send(s.ID, "say:queued")
			h.waitEvent(s.ID, mark, core.EventState, "message queued")
			time.Sleep(100 * time.Millisecond)
			if h.count(s.ID, core.EventUser, "say:queued") != 0 {
				t.Fatal("a message sent during a turn must wait for the turn to end")
			}

			if err := h.m.Interrupt(ctx, s.ID); err != nil {
				t.Fatal(err)
			}
			interrupted := h.waitEvent(s.ID, mark, core.EventState, "turn interrupted")
			user := h.waitEvent(s.ID, mark, core.EventUser, "say:queued")
			h.waitEvent(s.ID, user.Seq, core.EventAssistant, `"queued"`)
			h.waitState(s.ID, core.SessionIdle)
			if user.Seq < interrupted.Seq {
				t.Error("the queued message was delivered before the turn ended")
			}
			if h.count(s.ID, core.EventError, "did not stop when interrupted") != 0 {
				t.Errorf("the interrupt did not reach the CLI and its process had to be killed:\n%s", h.dump(s.ID))
			}

			// The conversation survived the interrupt: the fake counts the
			// prompts it has seen in this conversation.
			mark = h.lastSeq(s.ID)
			h.send(s.ID, "next")
			h.waitEvent(s.ID, mark, core.EventAssistant, "ack 4: next")
			h.waitState(s.ID, core.SessionIdle)

			inv := h.invocations(k.account)
			if k.kind == core.AgentClaude {
				if len(inv) != 1 {
					t.Errorf("claude must serve all turns from one process, got %d", len(inv))
				}
			} else if len(inv) != 4 || !contains(inv[1], "resume") && !contains(inv[1], "--resume") && !contains(inv[1], "--conversation") {
				t.Errorf("one process per turn, resumed on the conversation: %v", inv)
			}

			var last int64
			for _, e := range h.events(s.ID) {
				if e.Seq <= last || e.SessionID != s.ID || e.Time.IsZero() || !json.Valid(e.Data) {
					t.Fatalf("bad event %+v", e)
				}
				last = e.Seq
			}
			if n := len(h.bus.published(core.TopicSessionEvent)); n != len(h.events(s.ID)) {
				t.Errorf("%d events stored, %d published", len(h.events(s.ID)), n)
			}
			if err := h.m.Interrupt(ctx, s.ID); err != nil {
				t.Errorf("interrupting an idle session: %v", err)
			}
		})
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestAgentEnvironment(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	t.Setenv("ANTHROPIC_API_KEY", "sk-must-not-leak")
	s := h.start(core.StartSession{Prompt: "env"})
	e := h.waitEvent(s.ID, 0, core.EventAssistant, "socket=")
	h.waitState(s.ID, core.SessionIdle)
	want := fmt.Sprintf("socket=%s session=%s galactus=%s", filepath.Join(h.root, "sockets", s.ID+".sock"), s.ID,
		filepath.Join(h.cfg.DataDir, "sessions", s.ID, "ro", "bin", "galactus"))
	if !strings.Contains(string(e.Data), want) {
		t.Errorf("got %s\nwant %s", e.Data, want)
	}
	if len(h.socket.opened) != 1 || h.socket.opened[0].ID != s.ID {
		t.Errorf("agent socket opened for %+v", h.socket.opened)
	}
	if len(h.projects.instructions) != 1 || h.projects.instructions[0] != "claude:"+h.projects.dir(s.ID) {
		t.Errorf("instructions: %v", h.projects.instructions)
	}
	// Nothing of galactusd's environment reaches the agent.
	r := h.m.lookup(s.ID)
	for _, kv := range r.spec([]string{"/bin/true"}, nil, nil).Env {
		if strings.Contains(kv, "ANTHROPIC") || strings.HasPrefix(kv, "HOME=") {
			t.Errorf("leaked %s", kv)
		}
	}
	// The user's project is not written to by the hook installation.
	entries, _ := os.ReadDir(h.projects.dir(s.ID))
	for _, e := range entries {
		if e.Name() != ".git" && e.Name() != "docs" && e.Name() != "main.go" {
			t.Errorf("unexpected file in the working tree: %s", e.Name())
		}
	}
}

func TestStartResolution(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	// An explicit account decides the provider.
	s := h.start(core.StartSession{AccountID: "codex-a"})
	if s.Agent != core.AgentCodex || s.State != core.SessionIdle || s.Title != "New session" {
		t.Errorf("session: %+v", s)
	}
	if len(h.invocations("codex-a")) != 0 {
		t.Error("no agent process may start before the first message")
	}
	if _, err := h.m.Start(ctx, core.StartSession{ProjectID: "nope"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
	if _, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", Agent: "cursor"}); err == nil {
		t.Error("unknown agent kind must fail")
	}
	if err := h.m.Send(ctx, "nope", "x"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	if err := h.m.Send(ctx, s.ID, "  "); err == nil {
		t.Error("an empty message must be refused")
	}
	// A CLI that is not installed is an explicit error and a failed session.
	h.cfg.Agents["gemini"] = filepath.Join(h.root, "no-such-cli")
	h.shutdown(h.m)
	h.open()
	failed, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", Agent: core.AgentGemini})
	if err == nil || !strings.Contains(err.Error(), "gemini CLI") || failed.State != core.SessionFailed {
		t.Errorf("missing CLI: %v, %+v", err, failed)
	}
	list, _ := h.m.List(ctx, "p1")
	if len(list) != 2 {
		t.Errorf("list: %d sessions", len(list))
	}
}

func TestWaitingOnInboxQuestion(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")

	// Asked with --no-wait: the agent works on.
	h.inbox.ask(s.ID)
	time.Sleep(3 * questionPoll)
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionRunning {
		t.Errorf("state %q while the agent works on after a question", got.State)
	}
	h.socket.setAsking(true)
	q := h.inbox.ask(s.ID)
	h.waitState(s.ID, core.SessionWaiting)
	h.socket.setAsking(false)
	h.inbox.answer(q, true)
	h.waitState(s.ID, core.SessionRunning)

	// A dropped bus message is caught by the periodic check.
	h.socket.setAsking(true)
	q = h.inbox.ask(s.ID)
	h.waitState(s.ID, core.SessionWaiting)
	h.inbox.answer(q, false)
	h.socket.setAsking(false)
	h.waitState(s.ID, core.SessionRunning)

	// A question open when the turn ends must not leave the session waiting.
	h.socket.setAsking(true)
	h.inbox.ask(s.ID)
	h.waitState(s.ID, core.SessionWaiting)
	if err := h.m.Interrupt(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionIdle)
	time.Sleep(3 * questionPoll)
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionIdle {
		t.Errorf("state %q after the turn ended", got.State)
	}
	if got := h.states(s.ID); got != "idle running waiting running waiting running waiting idle" {
		t.Errorf("published states: %s", got)
	}
}

// TestRestartRecovery kills nothing politely: galactusd goes away while a
// turn is running and a message is queued behind it.
func TestRestartRecovery(t *testing.T) {
	for _, k := range kinds {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Agent: k.kind, Prompt: "say:one"})
			h.waitState(s.ID, core.SessionIdle)
			mark := h.lastSeq(s.ID)
			h.send(s.ID, "sleep")
			h.waitState(s.ID, core.SessionRunning)
			if streamsLate(k.kind) {
				time.Sleep(time.Second) // its text only shows when the turn ends
			} else {
				h.waitEvent(s.ID, mark, core.EventAssistant, "working")
			}
			h.send(s.ID, "after the restart")
			h.waitEvent(s.ID, 0, core.EventState, "message queued")
			ref := h.waitState(s.ID, core.SessionRunning).AgentRef

			// A crash: what the Store holds is a running session with a
			// queue. Shutdown stops the processes like the kernel would
			// (they are started with a parent-death signal), then the
			// record is put back to what a crash leaves behind.
			crashed, _ := h.store.GetSession(ctx, s.ID)
			queue, _ := h.store.KVGet(ctx, kvNamespace, "queue/"+s.ID)
			h.shutdown(h.m)
			h.waitNoProcesses()
			if got, _ := h.store.GetSession(ctx, s.ID); got.State != core.SessionIdle {
				t.Errorf("a clean shutdown must leave the session idle, got %q", got.State)
			}
			if h.socket.isOpen(s.ID) {
				t.Error("the agent socket was not closed on shutdown")
			}
			h.store.PutSession(ctx, crashed)
			h.store.KVPut(ctx, kvNamespace, "queue/"+s.ID, queue)
			mark = h.lastSeq(s.ID)

			h.open()
			h.waitEvent(s.ID, mark, core.EventState, "galactusd was restarted")
			// The turn that was cut off continues first; "sleep" again, so
			// it has to be stopped. Then the queued message is delivered, on
			// the same conversation: the turns before it were 2 and 3.
			cont := h.waitEvent(s.ID, mark, core.EventUser, "Galactus was restarted")
			if streamsLate(k.kind) {
				time.Sleep(time.Second)
			} else {
				h.waitEvent(s.ID, cont.Seq, core.EventAssistant, "working")
			}
			if err := h.m.Interrupt(ctx, s.ID); err != nil {
				t.Fatal(err)
			}
			h.waitEvent(s.ID, mark, core.EventAssistant, "ack 4: after the restart")
			got := h.waitState(s.ID, core.SessionIdle)
			if got.AgentRef != ref {
				t.Errorf("conversation changed from %q to %q", ref, got.AgentRef)
			}
			if !h.socket.isOpen(s.ID) {
				t.Error("the agent socket was not reopened")
			}
			// And it keeps working.
			mark = h.lastSeq(s.ID)
			h.send(s.ID, "still there")
			h.waitEvent(s.ID, mark, core.EventAssistant, "ack 5: still there")
			h.waitState(s.ID, core.SessionIdle)
		})
	}
}

func TestIdleSessionAfterRestart(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	n := len(h.events(s.ID))
	h.shutdown(h.m)
	h.open()
	if len(h.events(s.ID)) != n {
		t.Errorf("an idle session needs no recovery event:\n%s", h.dump(s.ID))
	}
	if evs, err := h.m.Events(ctx, s.ID, int64(n-1), 10); err != nil || len(evs) != 1 {
		t.Errorf("Events after: %d, %v", len(evs), err)
	}
	h.send(s.ID, "again")
	h.waitEvent(s.ID, int64(n), core.EventAssistant, "ack 2: again")
	h.waitState(s.ID, core.SessionIdle)
}

func TestUsageLimit(t *testing.T) {
	for _, k := range kinds {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Agent: k.kind, Prompt: "sleep"})
			h.waitState(s.ID, core.SessionRunning)
			time.Sleep(300 * time.Millisecond)
			h.send(s.ID, "limit")
			h.send(s.ID, "say:later")
			if err := h.m.Interrupt(ctx, s.ID); err != nil {
				t.Fatal(err)
			}
			h.waitState(s.ID, core.SessionLimited)
			e := h.waitEvent(s.ID, 0, core.EventState, "usage limit")
			if !strings.Contains(string(e.Data), "Nothing is switched automatically") || !strings.Contains(string(e.Data), "1 queued message") {
				t.Errorf("limit event: %s", e.Data)
			}
			u := h.accounts.usage(k.account)
			if time.Until(u.LimitedUntil) < 30*time.Minute || time.Until(u.LimitedUntil) > 4*time.Hour {
				t.Errorf("reported usage: %+v", u)
			}
			// The report of the limit itself carries only what is known:
			// -1 keeps the percentages the pool has.
			if last, ok := h.accounts.lastReport(k.account); !ok || last.WindowPercent != -1 || last.WeeklyPercent != -1 || last.LimitedUntil.IsZero() {
				t.Errorf("limit report: %+v %v", last, ok)
			}
			if got, _ := h.m.Get(ctx, s.ID); got.LimitedUntil.IsZero() || !strings.Contains(string(e.Data), `"until":"`) {
				t.Errorf("the session and its state event must say when the limit lifts: %+v %s", got.LimitedUntil, e.Data)
			}
			if k.kind == core.AgentClaude && u.WindowPercent != 100 {
				t.Errorf("claude reports its windows with the limit: %+v", u)
			}
			// Nothing continues on its own.
			time.Sleep(300 * time.Millisecond)
			if h.count(s.ID, core.EventUser, "say:later") != 0 {
				t.Fatal("the queue must stop at a usage limit")
			}
			if got, _ := h.m.Get(ctx, s.ID); got.AccountID != k.account {
				t.Error("the account must not be switched automatically")
			}
			// A message waits with the others; nothing is asked of the account.
			mark, asked := h.lastSeq(s.ID), len(h.invocations(k.account))
			h.send(s.ID, "say:retry")
			h.waitEvent(s.ID, mark, core.EventState, "delivered when the usage limit has lifted")
			time.Sleep(300 * time.Millisecond)
			if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionLimited || got.QueuedMessages != 2 || len(h.invocations(k.account)) != asked {
				t.Fatalf("a message to a limited session must wait: %+v\n%s", got, h.dump(s.ID))
			}
			// The user insists: the cut-off turn, then the queue in order.
			if err := h.m.Resume(ctx, s.ID); err != nil {
				t.Fatal(err)
			}
			cont := h.waitEvent(s.ID, mark, core.EventUser, "Your last turn was cut off")
			later := h.waitEvent(s.ID, cont.Seq, core.EventAssistant, `"later"`)
			h.waitEvent(s.ID, later.Seq, core.EventAssistant, `"retry"`)
			h.waitState(s.ID, core.SessionIdle)
		})
	}
}

func TestFailedTurnHoldsTheQueue(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "crash"})
	h.waitState(s.ID, core.SessionFailed)
	h.waitEvent(s.ID, 0, core.EventState, "crashing as asked")
	if h.count(s.ID, core.EventRaw, `"stderr"`) == 0 {
		t.Error("stderr of the CLI must be kept")
	}
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "say:recovered")
	h.waitEvent(s.ID, mark, core.EventAssistant, "recovered")
	h.waitState(s.ID, core.SessionIdle)
}

func TestMemoryFollowUp(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "write:feature.go"})
	// The turn changed a file and no memory file: one automatic reminder.
	auto := h.waitEvent(s.ID, 0, core.EventUser, `"auto":true`)
	if !strings.Contains(string(auto.Data), "docs/STATUS.md") {
		t.Errorf("reminder: %s", auto.Data)
	}
	h.waitEvent(s.ID, auto.Seq, core.EventToolUse, "docs/STATUS.md")
	h.waitState(s.ID, core.SessionIdle)
	status, _ := os.ReadFile(filepath.Join(h.projects.dir(s.ID), "docs", "STATUS.md"))
	if !strings.Contains(string(status), "updated by the fake") {
		t.Error("the agent did not update the memory file")
	}
	if n := h.count(s.ID, core.EventUser, `"auto":true`); n != 1 {
		t.Fatalf("%d reminders, want 1", n)
	}

	// No file changed: no reminder.
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "say:nothing")
	h.waitEvent(s.ID, mark, core.EventAssistant, "nothing")
	h.waitState(s.ID, core.SessionIdle)
	// Code and memory changed together: only the brief is missing.
	mark = h.lastSeq(s.ID)
	h.send(s.ID, "write:other.go write:docs/STATUS.md say:both")
	h.waitEvent(s.ID, mark, core.EventAssistant, "both")
	h.waitEvent(s.ID, mark, core.EventUser, "galactus brief")
	h.waitState(s.ID, core.SessionIdle)
	if n := h.count(s.ID, core.EventUser, `"auto":true`); n != 2 {
		t.Fatalf("%d reminders after turns that need none:\n%s", n, h.dump(s.ID))
	}

	// An agent that ignores the reminder is reminded once per user turn,
	// never in a loop.
	h.marker("claude-a", "fake-ignore-memory")
	for i := 2; i <= 3; i++ {
		mark = h.lastSeq(s.ID)
		h.send(s.ID, fmt.Sprintf("write:ignored%d.go", i))
		auto = h.waitEvent(s.ID, mark, core.EventUser, `"auto":true`)
		h.waitEvent(s.ID, auto.Seq, core.EventAssistant, "ack")
		h.waitState(s.ID, core.SessionIdle)
		time.Sleep(200 * time.Millisecond)
		if n := h.count(s.ID, core.EventUser, `"auto":true`); n != i+1 {
			t.Fatalf("%d reminders after user turn %d, want %d:\n%s", n, i, i+1, h.dump(s.ID))
		}
		if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionIdle {
			t.Fatalf("state %q", got.State)
		}
	}
}

// With a CLI that runs its own end-of-turn hook, the reminder happens inside
// the turn and the manager sends nothing on top.
func TestMemoryNativeHook(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.marker("claude-a", "fake-run-hooks")
	s := h.start(core.StartSession{Prompt: "write:feature.go"})
	h.waitEvent(s.ID, 0, core.EventUser, "Stop hook feedback")
	h.waitState(s.ID, core.SessionIdle)
	time.Sleep(200 * time.Millisecond)
	if n := h.count(s.ID, core.EventUser, `"auto":true`); n != 0 {
		t.Errorf("the manager sent %d reminders although the CLI's hook handled it:\n%s", n, h.dump(s.ID))
	}
	status, _ := os.ReadFile(filepath.Join(h.projects.dir(s.ID), "docs", "STATUS.md"))
	if !strings.Contains(string(status), "updated by the fake") {
		t.Error("the hook's reminder did not reach the agent")
	}
}

func TestHandoff(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	old := h.start(core.StartSession{Title: "Build the thing", Prompt: "say:started"})
	h.waitState(old.ID, core.SessionIdle)

	if _, err := h.m.Handoff(ctx, old.ID, core.HandoffTarget{AccountID: "claude-a"}); err == nil {
		t.Error("a handoff to the same account must be refused")
	}
	if _, err := h.m.Handoff(ctx, old.ID, core.HandoffTarget{AccountID: "nope"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown account: %v", err)
	}

	ns, err := h.m.Handoff(ctx, old.ID, core.HandoffTarget{AccountID: "codex-a"})
	if err != nil {
		t.Fatal(err)
	}
	// The old agent was asked for one memory turn and did it.
	ask := h.waitEvent(old.ID, 0, core.EventUser, "handed over to another agent session")
	h.waitEvent(old.ID, ask.Seq, core.EventToolUse, "docs/STATUS.md")
	closed := h.waitEvent(old.ID, ask.Seq, core.EventState, "handed off to session "+ns.ID)
	if !strings.Contains(string(closed.Data), `"closed"`) {
		t.Errorf("old session: %s", closed.Data)
	}
	if got, _ := h.m.Get(ctx, old.ID); got.State != core.SessionClosed {
		t.Errorf("old session state %q", got.State)
	}
	if h.socket.isOpen(old.ID) {
		t.Error("the old session's socket is still open")
	}
	status, _ := os.ReadFile(filepath.Join(h.projects.dir(old.ID), "docs", "STATUS.md"))
	if !strings.Contains(string(status), "updated by the fake claude") {
		t.Error("the old agent did not update the memory")
	}

	// The new session: other CLI, same branch and working tree.
	if ns.Agent != core.AgentCodex || ns.AccountID != "codex-a" || ns.HandoffFrom != old.ID || ns.Branch != old.Branch || ns.Title != "Build the thing" {
		t.Errorf("new session: %+v", ns)
	}
	for _, key := range h.projects.checkoutKeys() {
		if key != old.ID {
			t.Errorf("a checkout was made for %q; the handoff must stay in the working tree of %q", key, old.ID)
		}
	}
	first := h.waitEvent(ns.ID, 0, core.EventUser, "You are taking over the work")
	for _, want := range []string{"docs/STATUS.md", "git log", "open questions", `"auto":true`} {
		if !strings.Contains(string(first.Data), want) {
			t.Errorf("first prompt lacks %q", want)
		}
	}
	if strings.Contains(string(first.Data), "Note from Galactus") {
		t.Error("no warning is due when the memory update went well")
	}
	h.waitEvent(ns.ID, first.Seq, core.EventAssistant, "ack 1:")
	h.waitState(ns.ID, core.SessionIdle)
	// The summary turn is asked not to change files, so no reminder follows.
	time.Sleep(200 * time.Millisecond)
	if n := h.count(ns.ID, core.EventUser, ""); n != 1 {
		t.Errorf("new session got %d prompts:\n%s", n, h.dump(ns.ID))
	}
	cwd := h.invocations("codex-a")
	if len(cwd) != 1 || !contains(cwd[0], h.projects.dir(old.ID)) {
		t.Errorf("the new agent must work in the old working tree: %v", cwd)
	}

	// The closed session takes no more messages; the new one does, and a
	// second handoff keeps the original working tree.
	if err := h.m.Send(ctx, old.ID, "hello?"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("send to a closed session: %v", err)
	}
	third, err := h.m.Handoff(ctx, ns.ID, core.HandoffTarget{AccountID: "gemini-a"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitEvent(third.ID, 0, core.EventAssistant, "ack 1:")
	h.waitState(third.ID, core.SessionIdle)
	if third.Branch != old.Branch || third.HandoffFrom != ns.ID {
		t.Errorf("third session: %+v", third)
	}
	for _, key := range h.projects.checkoutKeys() {
		if key != old.ID {
			t.Errorf("second handoff checked out %q", key)
		}
	}
}

func TestHandoffFromLimitedAccount(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	old := h.start(core.StartSession{Prompt: "limit"})
	h.waitState(old.ID, core.SessionLimited)
	before := len(h.invocations("claude-a"))

	ns, err := h.m.Handoff(ctx, old.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitEvent(old.ID, 0, core.EventState, "usage limit, so the memory update is skipped")
	if h.count(old.ID, core.EventUser, "handed over") != 0 || len(h.invocations("claude-a")) != before {
		t.Error("a limited account must not be asked for another turn")
	}
	first := h.waitEvent(ns.ID, 0, core.EventUser, "You are taking over the work")
	if !strings.Contains(string(first.Data), "Note from Galactus") || !strings.Contains(string(first.Data), "usage limit") {
		t.Errorf("the new agent must be told the memory may be stale: %s", first.Data)
	}
	h.waitEvent(ns.ID, 0, core.EventState, "continues session "+old.ID)
	h.waitState(ns.ID, core.SessionIdle)
	if got, _ := h.m.Get(ctx, old.ID); got.State != core.SessionClosed {
		t.Errorf("old session state %q", got.State)
	}
	if ns.AccountID != "claude-b" || ns.Agent != core.AgentClaude {
		t.Errorf("new session: %+v", ns)
	}
}

// readUntil collects terminal output until it contains want.
func readUntil(t *testing.T, term core.Terminal, want string) string {
	t.Helper()
	var got strings.Builder
	found := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := term.Read(buf)
			got.Write(buf[:n])
			if strings.Contains(got.String(), want) {
				close(found)
				return
			}
			if err != nil {
				return
			}
		}
	}()
	select {
	case <-found:
		return got.String()
	case <-time.After(waitFor):
		t.Fatalf("terminal never showed %q", want)
		return ""
	}
}

func TestAttach(t *testing.T) {
	for _, k := range kinds {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Agent: k.kind, Prompt: "say:one"})
			s = h.waitState(s.ID, core.SessionIdle)

			term, err := h.m.Attach(ctx, s.ID, 100, 30)
			if err != nil {
				t.Fatal(err)
			}
			// The interactive CLI is on the same conversation.
			readUntil(t, term, fmt.Sprintf("INTERACTIVE session=%s history=1", s.AgentRef))
			if err := term.Resize(120, 40); err != nil {
				t.Errorf("resize: %v", err)
			}
			if _, err := h.m.Attach(ctx, s.ID, 80, 24); !errors.Is(err, core.ErrConflict) {
				t.Errorf("second attach: %v", err)
			}
			fmt.Fprint(term, "typed in the terminal\r")
			readUntil(t, term, "recorded turn 2")

			// The headless run is paused meanwhile.
			h.send(s.ID, "from the web")
			time.Sleep(300 * time.Millisecond)
			if h.count(s.ID, core.EventUser, "from the web") != 0 {
				t.Fatal("a message must not be delivered while a terminal is attached")
			}

			// Detach by leaving the CLI; the headless run continues on the
			// conversation, including what happened in the terminal.
			fmt.Fprint(term, "exit\r")
			h.waitEvent(s.ID, 0, core.EventState, "terminal detached")
			h.waitEvent(s.ID, 0, core.EventAssistant, "ack 3: from the web")
			h.waitState(s.ID, core.SessionIdle)
			term.Close()
		})
	}
}

func TestAttachPausesARunningTurn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	term, err := h.m.Attach(ctx, s.ID, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	readUntil(t, term, "INTERACTIVE")
	h.waitEvent(s.ID, 0, core.EventState, "paused for a terminal")
	if len(h.invocations("claude-a")) != 2 {
		t.Errorf("the headless process must be stopped before the interactive one starts: %v", h.invocations("claude-a"))
	}
	// Closing the terminal ends the CLI and resumes the paused turn.
	if err := term.Close(); err != nil {
		t.Fatal(err)
	}
	resumed := h.waitEvent(s.ID, 0, core.EventUser, "A terminal was attached")
	if !strings.Contains(string(resumed.Data), `"auto":true`) {
		t.Errorf("resume prompt: %s", resumed.Data)
	}
	h.waitEvent(s.ID, resumed.Seq, core.EventAssistant, "ack 2:")
	h.waitState(s.ID, core.SessionIdle)
}

// A terminal attached before the first message creates the conversation
// interactively; the headless run must then resume it, not create it again.
func TestAttachBeforeFirstMessage(t *testing.T) {
	for _, k := range kinds {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Agent: k.kind})
			term, err := h.m.Attach(ctx, s.ID, 80, 24)
			if assignsRef(k.kind) {
				// The CLI assigns conversation IDs itself, so there is
				// nothing to attach to yet; that is said, not papered over.
				if !errors.Is(err, agent.ErrNotSupported) {
					t.Fatalf("attach without a thread: %v", err)
				}
				h.send(s.ID, "still usable")
				h.waitEvent(s.ID, 0, core.EventAssistant, "ack 1: still usable")
				h.waitState(s.ID, core.SessionIdle)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			readUntil(t, term, fmt.Sprintf("INTERACTIVE session=%s history=0", s.AgentRef))
			fmt.Fprint(term, "first words\r")
			readUntil(t, term, "recorded turn 1")
			fmt.Fprint(term, "exit\r")
			h.waitEvent(s.ID, 0, core.EventState, "terminal detached")
			h.send(s.ID, "from the web")
			h.waitEvent(s.ID, 0, core.EventAssistant, "ack 2: from the web")
			got := h.waitState(s.ID, core.SessionIdle)
			if got.AgentRef != s.AgentRef {
				t.Errorf("conversation changed from %q to %q", s.AgentRef, got.AgentRef)
			}
			term.Close()
		})
	}
}

func TestLogin(t *testing.T) {
	for _, k := range kinds {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			term, err := h.m.Login(ctx, k.account, 80, 24)
			if err != nil {
				t.Fatal(err)
			}
			readUntil(t, term, "paste the code here")
			fmt.Fprint(term, "the-code\r")
			readUntil(t, term, "Login successful")
			term.Close()
			deadline := time.Now().Add(5 * time.Second)
			for len(h.bus.published(core.TopicAccount)) == 0 {
				if time.Now().After(deadline) {
					t.Fatal("the account was not announced after the login")
				}
				time.Sleep(10 * time.Millisecond)
			}
			acc, _ := h.accounts.Get(ctx, k.account)
			file := map[core.AgentKind]string{core.AgentClaude: ".credentials.json", core.AgentCodex: "auth.json", core.AgentGemini: ".gemini/oauth_creds.json",
				core.AgentAntigravity: ".gemini/antigravity-cli/antigravity-oauth-token"}[k.kind]
			b, err := os.ReadFile(filepath.Join(acc.ConfigDir, file))
			if err != nil || !strings.Contains(string(b), "the-code") {
				t.Errorf("credentials must land in the account's config directory: %v", err)
			}
			if entries, _ := os.ReadDir(filepath.Join(h.cfg.DataDir, "sessions")); len(entries) != 0 {
				t.Errorf("the login's scratch directory was not removed: %v", entries)
			}
		})
	}
	h := newHarness(t, config.Sandbox{Disabled: true})
	if _, err := h.m.Login(ctx, "nope", 80, 24); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown account: %v", err)
	}
}

func TestCloseSession(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.send(s.ID, "say:never")
	if err := h.m.Close(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitNoProcesses()
	got, _ := h.m.Get(ctx, s.ID)
	if got.State != core.SessionClosed || h.socket.isOpen(s.ID) {
		t.Errorf("state %q, socket open %v", got.State, h.socket.isOpen(s.ID))
	}
	if err := h.m.Send(ctx, s.ID, "x"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("send after close: %v", err)
	}
	if _, err := h.m.Attach(ctx, s.ID, 80, 24); !errors.Is(err, core.ErrConflict) {
		t.Errorf("attach after close: %v", err)
	}
	if err := h.m.Close(ctx, s.ID); err != nil {
		t.Errorf("closing twice: %v", err)
	}
	if h.count(s.ID, core.EventUser, "say:never") != 0 {
		t.Error("a queued message ran after the session was closed")
	}
	if got.QueuedMessages != 0 {
		t.Errorf("a closed session has %d queued messages", got.QueuedMessages)
	}
	if h.projects.wasReleased(s.ID) {
		t.Error("closing deleted the working tree at once")
	}
}

func TestIdleProcessIsStopped(t *testing.T) {
	old := idleTimeout
	idleTimeout = 300 * time.Millisecond
	defer func() { idleTimeout = old }()
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	h.waitNoProcesses()
	// The next message resumes the conversation in a new process.
	h.send(s.ID, "again")
	h.waitEvent(s.ID, 0, core.EventAssistant, "ack 2: again")
	h.waitState(s.ID, core.SessionIdle)
	inv := h.invocations("claude-a")
	if len(inv) != 2 || !contains(inv[0], "--session-id") || !contains(inv[1], "--resume") {
		t.Errorf("invocations: %v", inv)
	}
}

func TestQueueIsBounded(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	var err error
	for i := 0; i < maxQueue+1 && err == nil; i++ {
		err = h.m.Send(ctx, s.ID, "say:x")
	}
	if err == nil || !strings.Contains(err.Error(), "messages waiting") {
		t.Errorf("the queue must be bounded: %v", err)
	}
	if err := h.m.Close(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
}

func TestParallelSessions(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	const n = 6
	var wg sync.WaitGroup
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			k := kinds[i%len(kinds)]
			s, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", Agent: k.kind, Prompt: fmt.Sprintf("say:first-%d", i)})
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = s.ID
			for j := 0; j < 3; j++ {
				if err := h.m.Send(ctx, s.ID, fmt.Sprintf("say:msg-%d-%d", i, j)); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	for i, id := range ids {
		if id == "" {
			continue
		}
		var last int64
		for j := 0; j < 3; j++ {
			e := h.waitEvent(id, last, core.EventAssistant, fmt.Sprintf("msg-%d-%d", i, j))
			last = e.Seq
		}
		h.waitState(id, core.SessionIdle)
		// No event of another session leaked in.
		for _, e := range h.events(id) {
			if e.Kind == core.EventAssistant && !strings.Contains(string(e.Data), fmt.Sprintf("-%d", i)) {
				t.Errorf("session %d got %s", i, e.Data)
			}
		}
	}
}

// TestRealSandbox runs a session through bubblewrap.
func TestRealSandbox(t *testing.T) {
	requireGit(t)
	sb := config.Sandbox{
		// The fake CLI is this test binary; a real CLI comes from the nix
		// store, which is always visible.
		ExtraROPaths: []string{filepath.Dir(os.Args[0])},
	}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	h := newHarness(t, sb)
	s := h.start(core.StartSession{Prompt: "env write:feature.go"})
	e := h.waitEvent(s.ID, 0, core.EventAssistant, "socket=")
	if !strings.Contains(string(e.Data), "galactus="+filepath.Join(h.cfg.DataDir, "sessions", s.ID, "ro", "bin", "galactus")) {
		t.Errorf("galactus is not on PATH inside the sandbox: %s", e.Data)
	}
	// The memory check runs git inside the sandbox too.
	h.waitEvent(s.ID, 0, core.EventUser, `"auto":true`)
	h.waitState(s.ID, core.SessionIdle)
	if _, err := os.Stat(filepath.Join(h.projects.dir(s.ID), "feature.go")); err != nil {
		t.Error("the agent's write did not reach the working tree")
	}
	// Interrupt and attach work through the sandbox as well.
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "sleep")
	h.waitEvent(s.ID, mark, core.EventAssistant, "working")
	term, err := h.m.Attach(ctx, s.ID, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	readUntil(t, term, "INTERACTIVE session="+s.AgentRef)
	term.Close()
	h.waitEvent(s.ID, mark, core.EventUser, "A terminal was attached")
	h.waitState(s.ID, core.SessionIdle)
	h.shutdown(h.m)
	h.waitNoProcesses()
}

func TestGitCommonDir(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	h := &fakeProjects{t: t, root: root}
	repo, _, err := h.Checkout(ctx, "p1", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got := gitCommonDir(repo); got != "" {
		t.Errorf("a plain repository needs nothing extra, got %q", got)
	}
	wt := filepath.Join(root, "wt")
	cmd := []string{"-C", repo, "worktree", "add", "-q", "-b", "side", wt}
	if out, err := execGit(cmd...); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got := gitCommonDir(wt); got != filepath.Join(repo, ".git") {
		t.Errorf("got %q, want %q", got, filepath.Join(repo, ".git"))
	}
	if got := gitCommonDir(root); got != "" {
		t.Errorf("no repository: got %q", got)
	}
	_ = agent.MemoryFiles
}
