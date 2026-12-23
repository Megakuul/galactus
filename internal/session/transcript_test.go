package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// The chat can read what the sessions said and did, in the sandbox too, for
// every CLI, and only of its own project.
func TestProjectChatReadsSessions(t *testing.T) {
	for name, sb := range map[string]config.Sandbox{"open": {Disabled: true}, "sandboxed": {}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, sb)
			s := h.start(core.StartSession{Agent: core.AgentClaude, Prompt: "say:first_the_lexer"})
			h.waitState(s.ID, core.SessionIdle)
			h.send(s.ID, "say:then_the_parser")
			h.waitEvent(s.ID, 0, core.EventAssistant, "then the parser")
			h.waitState(s.ID, core.SessionIdle)
			if err := h.store.PutSession(ctx, core.Session{ID: "foreign", ProjectID: "p2", State: core.SessionRunning, Title: "foreign"}); err != nil {
				t.Fatal(err)
			}

			dir := filepath.Join(h.m.chatDir("p1", "installation"), "sessions")
			if _, err := h.ask(ctx, "cat:"+filepath.Join(dir, s.ID+".md")+" cat:"+filepath.Join(dir, s.ID+".diff")+" cat:"+filepath.Join(dir, "foreign.md")); err != nil {
				t.Fatal(err)
			}
			got := last(h.chat(ctx)).Text
			for _, want := range []string{"USER: say:first_the_lexer", "AGENT: first the lexer", "AGENT: then the parser", "diff of " + s.ID, "cannot read " + filepath.Join(dir, "foreign.md")} {
				if !strings.Contains(got, want) {
					t.Errorf("no %q in\n%s", want, got)
				}
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("the transcripts stay after the answer: %v", err)
			}
		})
	}
}

func TestProjectStateNamesFiles(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	for i := range stateOpenSessions + 2 {
		h.store.PutSession(ctx, core.Session{ID: fmt.Sprintf("s%02d", i), ProjectID: "p1", State: core.SessionRunning, Title: fmt.Sprintf("work %02d", i)})
	}
	h.store.PutSession(ctx, core.Session{ID: "old", ProjectID: "p1", State: core.SessionClosed, Title: "old"})
	dir := t.TempDir()
	files, err := h.m.writeTranscripts(ctx, "p1", dir)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := h.projects.Get(ctx, "p1")
	got := h.m.projectState(ctx, p, "0123456789abcdef", files)
	for i := range stateOpenSessions + 2 {
		if want := filepath.Join(dir, fmt.Sprintf("s%02d.md", i)); !strings.Contains(got, want) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
	if !strings.Contains(got, filepath.Join(dir, "old.md")) || strings.Contains(got, "old.diff") {
		t.Errorf("closed session in\n%s", got)
	}
}

// A long session is cut at its start, and long entries in their middle.
func TestTranscriptLimits(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := core.Session{ID: "long", ProjectID: "p1", State: core.SessionRunning, Title: "long"}
	add := func(kind core.EventKind, data map[string]any) {
		b, _ := json.Marshal(data)
		h.store.AppendEvent(ctx, core.Event{SessionID: s.ID, Kind: kind, Data: b})
	}
	for i := range 3 * transcriptPage {
		add(core.EventAssistant, map[string]any{"text": fmt.Sprintf("message %d.", i)})
		add(core.EventUsage, map[string]any{"window_percent": 1})
	}
	all, err := h.m.transcript(ctx, s, 1<<20)
	if err != nil || !strings.Contains(all, "message 0.") || !strings.Contains(all, "message 1499.") || strings.Contains(all, "left out") {
		t.Errorf("whole transcript: %v, %d bytes", err, len(all))
	}
	if strings.Index(all, "message 7.") > strings.Index(all, "message 8.") {
		t.Error("not in order")
	}
	add(core.EventToolResult, map[string]any{"output": strings.Repeat("ü", transcriptOutput) + "FAIL", "is_error": true})
	tail, err := h.m.transcript(ctx, s, 10000)
	if err != nil || len(tail) > 10500 || !strings.Contains(tail, "Earlier entries are left out") || strings.Contains(tail, "message 0.") ||
		!strings.Contains(tail, "RESULT (error)") || !strings.HasSuffix(tail, "FAIL\n") || !utf8.ValidString(tail) {
		t.Errorf("cut transcript: %v, %d bytes", err, len(tail))
	}
}
