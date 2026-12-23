package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/core"
)

// The project chat can read the sessions, not only what they said last:
// every open session and the latest closed ones are written out as text
// files next to its conversation, mounted read-only, before each answer.
// They are files and not part of the prompt because most questions need
// none of them, and one session can be longer than any context window.

const (
	// Of each session the newest part is written, up to this many bytes.
	transcriptOpen   = 1 << 20
	transcriptClosed = 256 << 10
	// maxTranscripts bounds the open sessions that are written.
	maxTranscripts = 40
	// transcriptPage is how many events are read at a time, and
	// transcriptPages how often: some CLIs store many that are not shown.
	transcriptPage  = 500
	transcriptPages = 40
	// undeliveredDiff bounds the diff of one session.
	undeliveredDiff = 512 << 10
	// undeliveredTime bounds how long all sessions' diffs may take together.
	undeliveredTime = 30 * time.Second
	// How much of one entry is shown.
	transcriptText   = 20000
	transcriptThink  = 2000
	transcriptInput  = 4000
	transcriptOutput = 3000
)

// undelivereds (Projects): what a session changed that the default branch
// does not have.
type undelivereds interface {
	Undelivered(ctx context.Context, projectID, sessionID string, limit int) (string, error)
}

// sessionFiles are the files written for one session; empty when missing.
type sessionFiles struct {
	transcript, work string
}

// writeTranscripts replaces dir with the files of the project's sessions and
// returns them by session ID. A session that cannot be read is left out.
func (m *Manager) writeTranscripts(ctx context.Context, projectID, dir string) (map[string]sessionFiles, error) {
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	sessions, err := m.deps.Store.ListSessions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	open, closed := splitSessions(sessions)
	open, closed = recent(open, maxTranscripts), recent(closed, stateClosedSessions)
	out := map[string]sessionFiles{}
	write := func(s core.Session, limit int) error {
		text, err := m.transcript(ctx, s, limit)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			m.log.Warn("session: transcript for the project chat", "session", s.ID, "err", err)
			return nil
		}
		path := filepath.Join(dir, s.ID+".md")
		out[s.ID] = sessionFiles{transcript: path}
		return os.WriteFile(path, []byte(text), 0o600)
	}
	for _, s := range open {
		if err := write(s, transcriptOpen); err != nil {
			return nil, err
		}
	}
	for _, s := range closed {
		if err := write(s, transcriptClosed); err != nil {
			return nil, err
		}
	}
	u, ok := m.deps.Projects.(undelivereds)
	if !ok {
		return out, nil
	}
	limited, cancel := context.WithTimeout(ctx, undeliveredTime)
	defer cancel()
	for _, s := range open {
		work, err := u.Undelivered(limited, projectID, s.Checkout(), undeliveredDiff)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			if !errors.Is(err, core.ErrNotFound) {
				m.log.Warn("session: undelivered work for the project chat", "session", s.ID, "err", err)
			}
			continue
		}
		if work == "" {
			continue
		}
		f := out[s.ID]
		f.work = filepath.Join(dir, s.ID+".diff")
		if err := os.WriteFile(f.work, []byte(work), 0o600); err != nil {
			return nil, err
		}
		out[s.ID] = f
	}
	return out, nil
}

// transcript is the session's conversation as text, oldest first, the
// newest limit bytes of it.
func (m *Manager) transcript(ctx context.Context, s core.Session, limit int) (string, error) {
	var parts []string // newest first
	size, before, more := 0, int64(0), true
read:
	for range transcriptPages {
		evs, err := m.deps.Store.TailEvents(ctx, s.ID, before, transcriptPage)
		if err != nil {
			return "", err
		}
		for i := len(evs) - 1; i >= 0; i-- {
			part := transcriptEntry(evs[i])
			if size+len(part) > limit && size > 0 {
				break read
			}
			if part != "" {
				parts = append(parts, part)
				size += len(part)
			}
		}
		if len(evs) < transcriptPage {
			more = false
			break
		}
		before = evs[0].Seq
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Session %q (%s), %s, branch %s, started %s. Times are UTC.\n", oneLine(s.Title, 300), s.ID, stateWord(s), s.Branch, s.CreatedAt.UTC().Format("2006-01-02 15:04"))
	if s.HandoffFrom != "" {
		fmt.Fprintf(&b, "It continues the session %s.\n", s.HandoffFrom)
	}
	if more {
		b.WriteString("Earlier entries are left out: only the newest part is here.\n")
	}
	for i := len(parts) - 1; i >= 0; i-- {
		b.WriteString("\n" + parts[i])
	}
	return b.String(), nil
}

// transcriptEntry is one event as text, "" for what tells a reader nothing.
func transcriptEntry(e core.Event) string {
	var d struct {
		Text    string          `json:"text"`
		Auto    bool            `json:"auto"`
		Parent  string          `json:"parent_tool_use_id"`
		Name    string          `json:"name"`
		Input   json.RawMessage `json:"input"`
		Output  json.RawMessage `json:"output"`
		IsError bool            `json:"is_error"`
		State   string          `json:"state"`
		Detail  string          `json:"detail"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(e.Data, &d) != nil {
		return ""
	}
	who, text := "", ""
	switch e.Kind {
	case core.EventUser:
		who, text = "USER", clipMiddle(d.Text, transcriptText)
		if d.Auto {
			who = "GALACTUS (automatic message)"
		}
	case core.EventAssistant:
		who, text = "AGENT", clipMiddle(d.Text, transcriptText)
	case core.EventThinking:
		who, text = "AGENT THINKS", clipMiddle(d.Text, transcriptThink)
	case core.EventToolUse:
		who, text = "TOOL "+d.Name, clipMiddle(string(d.Input), transcriptInput)
	case core.EventToolResult:
		who = "RESULT"
		if d.IsError {
			who = "RESULT (error)"
		}
		out := string(d.Output)
		var s string
		if json.Unmarshal(d.Output, &s) == nil {
			out = s
		}
		text = clipMiddle(out, transcriptOutput)
	case core.EventError:
		who, text = "ERROR", clipMiddle(d.Message, transcriptOutput)
	case core.EventState:
		who, text = "STATE", strings.TrimSpace(d.State+" "+clipMiddle(d.Detail, transcriptThink))
	}
	if strings.TrimSpace(text) == "" {
		return ""
	}
	if d.Parent != "" {
		who = "SUB-AGENT " + who
	}
	return fmt.Sprintf("[%s] %s: %s\n", e.Time.UTC().Format("01-02 15:04:05"), who, strings.TrimSpace(text))
}

// clipMiddle keeps the start and the end of a text longer than n bytes: the end of
// an output is where it says how it went.
func clipMiddle(s string, n int) string {
	if len(s) <= n {
		return s
	}
	a, z := n*2/3, len(s)-n/3
	for a > 0 && !utf8.RuneStart(s[a]) {
		a--
	}
	for z < len(s) && !utf8.RuneStart(s[z]) {
		z++
	}
	return fmt.Sprintf("%s\n… (%d bytes left out) …\n%s", s[:a], z-a, s[z:])
}
