package session

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

func textFile(name, content string) core.InFile {
	return core.InFile{Name: name, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil }}
}

// boxed is the real sandbox, which may be missing here.
func boxed(t *testing.T) config.Sandbox {
	t.Helper()
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}} // the fake CLI
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	return sb
}

// A session gets the files of its first message, in the real sandbox when
// there is one.
func TestStartWithFiles(t *testing.T) {
	for _, box := range []bool{false, true} {
		t.Run(fmt.Sprintf("sandbox=%v", box), func(t *testing.T) {
			sb := config.Sandbox{Disabled: true}
			if box {
				sb = boxed(t)
			}
			h := newHarness(t, sb)
			broken := core.InFile{Name: "gone.txt", Open: func() (io.ReadCloser, error) { return nil, os.ErrNotExist }}
			s := h.start(core.StartSession{Prompt: "say:hello", Files: []core.InFile{textFile("a b.txt", "one"), textFile("a b.txt", "two"), broken}})
			up := filepath.Join(h.cfg.SessionsDir(), s.ID, "uploads")
			ev := h.waitEvent(s.ID, 0, core.EventUser, "say:hello")
			want := "Attached files: " + filepath.Join(up, "a_b.txt") + ", " + filepath.Join(up, "a_b-1.txt")
			if d := string(ev.Data); !strings.Contains(d, want) || !strings.Contains(d, "could not be passed on: gone.txt") {
				t.Errorf("first message %s", d)
			}
			if s.Title != "say:hello" {
				t.Errorf("title %q", s.Title)
			}
			h.waitState(s.ID, core.SessionIdle)
			h.send(s.ID, "cat:"+filepath.Join(up, "a_b-1.txt"))
			h.waitEvent(s.ID, 0, core.EventAssistant, "two")
			h.waitState(s.ID, core.SessionIdle)
		})
	}
}

// The chat's agent can read what is attached to a question, also later, and
// it goes with the chat.
func TestChatFiles(t *testing.T) {
	for _, box := range []bool{false, true} {
		t.Run(fmt.Sprintf("sandbox=%v", box), func(t *testing.T) {
			sb := config.Sandbox{Disabled: true}
			if box {
				sb = boxed(t)
			}
			h := newHarness(t, sb)
			dir := h.m.chatFilesDir("p1", "installation")
			path := filepath.Join(dir, "log.txt")
			ask := func(q string, files ...core.InFile) core.ChatMessage {
				t.Helper()
				if err := h.m.AskChat(ctx, "p1", "", q, files, func(core.AsideEvent) {}); err != nil {
					t.Fatal(err)
				}
				return last(h.chat(ctx))
			}
			if m := ask("cat:"+path, textFile("log.txt", "the log")); !strings.Contains(m.Text, "the log") {
				t.Errorf("sandbox %v: %+v", box, m)
			}
			if q := h.chat(ctx).Messages[0]; len(q.Files) != 1 || q.Files[0] != (core.Attachment{Name: "log.txt", Size: 7}) || strings.Contains(q.Text, "Attached") {
				t.Errorf("question %+v", q)
			}
			// A new conversation of the CLI still has the file.
			os.RemoveAll(filepath.Join(h.m.chatDir("p1", "installation"), "config"))
			if m := ask("cat:" + path); !strings.Contains(m.Text, "the log") {
				t.Errorf("sandbox %v, later: %+v", box, m)
			}
			if _, err := h.m.OpenChatFile(ctx, "p1", "log.txt"); err != nil {
				t.Error(err)
			}
			if _, err := h.m.OpenChatFile(core.WithActor(ctx, "bob"), "p1", "log.txt"); err == nil {
				t.Error("another user got the file")
			}
			if err := h.m.ClearChat(ctx, "p1"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("files are left: %v", err)
			}
		})
	}
}

// Files of messages there is no room for are deleted.
func TestChatFilesOfOldMessages(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	kept, err := h.m.keepChatFiles("p1", "u", []core.InFile{textFile("old", "x"), textFile("new", "x")})
	if err != nil {
		t.Fatal(err)
	}
	msgs := make([]core.ChatMessage, maxChatMessages+1)
	msgs[0].Files, msgs[1].Files = kept[:1], kept[1:]
	rec, err := h.m.saveChat(ctx, "p1", "u", chatRecord{Messages: msgs})
	if err != nil || len(rec.Messages) != maxChatMessages {
		t.Fatal(len(rec.Messages), err)
	}
	left, _ := filepath.Glob(filepath.Join(h.m.chatFilesDir("p1", "u"), "*"))
	if len(left) != 1 || filepath.Base(left[0]) != "new" {
		t.Errorf("left %v", left)
	}
}
