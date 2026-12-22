package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func (h *harness) handover(id string) string {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.m.cfg.SessionsDir(), id, "ro", handoverFile))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(b)
}

// Changing the model in the middle of a turn: the turn stops, the context
// is written down, and the new session continues with the whole queue.
func TestHandoffMidTurnKeepsQueue(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	old := h.start(core.StartSession{Prompt: "sleep over_the_big_task", Model: "opus", Effort: "high"})
	h.waitEvent(old.ID, 0, core.EventAssistant, "working")
	spec, err := h.m.AddFile(ctx, old.ID, "spec.txt", strings.NewReader("the spec"))
	if err != nil {
		t.Fatal(err)
	}
	h.send(old.ID, "say:first")
	h.send(old.ID, "cat:"+spec)
	h.send(old.ID, "say:third")
	queued, _ := h.m.Queued(ctx, old.ID)
	if len(queued) != 3 {
		t.Fatalf("queued: %+v", queued)
	}

	// The caller going away does not leave the handoff half done.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	ns, err := h.m.Handoff(gone, old.ID, core.HandoffTarget{Model: "fable"})
	if err != nil {
		t.Fatal(err)
	}
	if ns.AccountID != old.AccountID || ns.Model != "fable" || ns.Effort != "" || ns.HandoffFrom != old.ID || ns.Checkout() != old.ID {
		t.Errorf("new session: %+v", ns)
	}

	// The old session: stopped, asked once, and given none of the queue.
	stopped := h.waitEvent(old.ID, 0, core.EventState, "stopped for the handoff")
	h.waitEvent(old.ID, stopped.Seq, core.EventUser, "Handover file: ")
	if h.count(old.ID, core.EventUser, "say:first") != 0 || h.count(old.ID, core.EventUser, "say:third") != 0 {
		t.Errorf("the old session worked on the queue:\n%s", h.dump(old.ID))
	}
	if got, _ := h.m.Get(ctx, old.ID); got.State != core.SessionClosed || got.QueuedMessages != 0 {
		t.Errorf("old session: %+v", got)
	}

	// The handover has the agent's words and Galactus's record.
	text := h.handover(ns.ID)
	for _, want := range []string{"handover by the fake claude", "sleep over_the_big_task", "working"} {
		if !strings.Contains(text, want) {
			t.Errorf("the handover lacks %q:\n%s", want, text)
		}
	}
	start := h.waitEvent(ns.ID, 0, core.EventUser, "You are taking over the work")
	for _, want := range []string{handoverFile, "stopped in the middle of its work", "3 message(s)"} {
		if !strings.Contains(string(start.Data), want) {
			t.Errorf("the first prompt lacks %q: %s", want, start.Data)
		}
	}

	// The queue follows in order, under the same IDs, and is announced so
	// that the console can show it. Attached files can still be read.
	after := start.Seq
	for i, text := range []string{"say:first", "cat:", "say:third"} {
		h.waitEvent(ns.ID, 0, core.EventState, fmt.Sprintf(`"id":%q`, queued[i].ID))
		e := h.waitEvent(ns.ID, after, core.EventUser, text)
		if !strings.Contains(string(e.Data), queued[i].ID) {
			t.Errorf("message %d has another ID: %s", i, e.Data)
		}
		after = e.Seq
	}
	h.waitEvent(ns.ID, 0, core.EventAssistant, ": the spec")
	h.waitEvent(ns.ID, after, core.EventAssistant, `"third"`)
	if got := h.waitState(ns.ID, core.SessionIdle); got.QueuedMessages != 0 {
		t.Errorf("%d still queued", got.QueuedMessages)
	}
	argv := h.invocations("claude-a")
	if last := argv[len(argv)-1]; !hasSeq(last, "--model", "fable") || contains(last, "--resume") {
		t.Errorf("the new session's process: %v", last)
	}
}

// An account at its limit cannot write anything; the queue and Galactus's
// own record still reach the next session.
func TestHandoffLimitedKeepsQueue(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	old := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(old.ID, 0, core.EventAssistant, "working")
	h.send(old.ID, "limit the_important_request")
	h.send(old.ID, "say:later")
	if err := h.m.Interrupt(ctx, old.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(old.ID, core.SessionLimited)

	ns, err := h.m.Handoff(ctx, old.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	text := h.handover(ns.ID)
	if !strings.Contains(text, "did not write a handover") || !strings.Contains(text, "the_important_request") {
		t.Errorf("handover:\n%s", text)
	}
	start := h.waitEvent(ns.ID, 0, core.EventUser, "stopped in the middle of its work")
	h.waitEvent(ns.ID, start.Seq, core.EventUser, "say:later")
	h.waitEvent(ns.ID, 0, core.EventAssistant, `"later"`)
	h.waitState(ns.ID, core.SessionIdle)
	if h.count(old.ID, core.EventUser, "say:later") != 0 {
		t.Error("the old session got a message it could not work on")
	}
}

// A handoff that fails leaves the session working, with its queue.
func TestHandoffFailureResumes(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	old := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(old.ID, 0, core.EventAssistant, "working")
	h.send(old.ID, "say:kept")

	// Refused before anything is disturbed.
	for name, to := range map[string]core.HandoffTarget{"nothing changes": {}, "same account": {AccountID: "claude-a"}} {
		if _, err := h.m.Handoff(ctx, old.ID, to); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if h.count(old.ID, core.EventState, "handoff") != 0 {
		t.Error("a refused handoff disturbed the session")
	}

	bin := h.m.cfg.Agents[string(core.AgentCodex)]
	h.m.cfg.Agents[string(core.AgentCodex)] = filepath.Join(t.TempDir(), "missing")
	_, err := h.m.Handoff(ctx, old.ID, core.HandoffTarget{AccountID: "codex-a"})
	h.m.cfg.Agents[string(core.AgentCodex)] = bin
	if err == nil {
		t.Fatal("the target's CLI is missing")
	}
	again := h.waitEvent(old.ID, 0, core.EventUser, "handoff to another session that then did not happen")
	h.waitEvent(old.ID, again.Seq, core.EventUser, "say:kept")
	h.waitEvent(old.ID, again.Seq, core.EventAssistant, `"kept"`)
	h.waitState(old.ID, core.SessionIdle)
}

// The agent can write the directory the handover is read from; galactusd
// must not follow a link out of it or hang on a pipe.
func TestReadHandoverIsConfined(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("secret"), 0o600)
	dir := t.TempDir()
	file := filepath.Join(dir, handoverFile)
	if err := os.Symlink(secret, file); err != nil {
		t.Fatal(err)
	}
	if got := readHandover(dir); got != "" {
		t.Errorf("followed a link: %q", got)
	}
	os.Remove(file)
	if err := syscall.Mkfifo(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readHandover(dir); got != "" {
		t.Errorf("read a pipe: %q", got)
	}
	os.Remove(file)
	os.WriteFile(file, []byte(" fine\n"), 0o600)
	if got := readHandover(dir); got != "fine" {
		t.Errorf("got %q", got)
	}
}
