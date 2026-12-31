package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
)

const (
	pngData = "\x89PNG\r\n\x1a\n-a-picture"
	jpgData = "\xff\xd8\xff\xe0-a-picture"
)

// painter is a delegate that writes files instead of asking a model.
type painter struct {
	mu     sync.Mutex
	starts []core.StartSession
	err    error
	paint  func()
	fails  bool // the turn ends at a usage limit
}

func (p *painter) StartDelegate(_ context.Context, _ string, in core.StartSession) (core.Session, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.starts = append(p.starts, in)
	if p.err != nil {
		return core.Session{}, p.err
	}
	if p.paint != nil {
		p.paint()
	}
	return core.Session{ID: "d1", Agent: in.Agent}, nil
}

func (p *painter) last() core.StartSession { return p.starts[len(p.starts)-1] }

func (p *painter) Events(_ context.Context, _ string, after int64, _ int) ([]core.Event, error) {
	if after > 0 {
		return nil, nil
	}
	end := `{"state":"idle"}`
	if p.fails {
		end = `{"state":"limited"}`
	}
	return []core.Event{
		{Seq: 1, Kind: core.EventState, Data: json.RawMessage(`{"state":"running"}`)},
		{Seq: 2, Kind: core.EventAssistant, Data: json.RawMessage(`{"text":"what I did"}`)},
		{Seq: 3, Kind: core.EventState, Data: json.RawMessage(end)},
	}, nil
}

func (p *painter) Close(context.Context, string) error { return nil }

func TestImagine(t *testing.T) {
	h := newHarness(t, workstation())
	p := &painter{}
	h.srv.SetDelegates(p)
	visuals := func() string {
		dirs, _ := filepath.Glob(filepath.Join(h.dir, visualsDir, "2*"))
		if len(dirs) == 0 {
			t.Fatal("no directory for the pictures")
		}
		return dirs[len(dirs)-1]
	}

	p.paint = func() {
		os.WriteFile(filepath.Join(visuals(), "2.png"), []byte(jpgData), 0o644) // a wrong extension
		os.WriteFile(filepath.Join(visuals(), "1.png"), []byte(pngData), 0o644)
		os.WriteFile(filepath.Join(visuals(), "notes.txt"), []byte("no picture"), 0o644)
	}
	code, out, errOut := h.run(t, "imagine", "--aspect", "16:9", "--variant", "desert", "--variant", "forest", "a", "tank")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	rel, _ := filepath.Rel(h.dir, visuals())
	if want := rel + "/1.png\n" + rel + "/2.jpg\n"; out != want {
		t.Errorf("paths %q, want %q", out, want)
	}
	if !p.last().Pictures || p.last().Agent != core.AgentCodex {
		t.Errorf("made by %q", p.last().Agent)
	}
	contains(t, "prompt", p.last().Prompt, "Generate 2 picture(s)", "a tank", "1. desert", "2. forest", "16:9", filepath.ToSlash(rel))
	if b, _ := os.ReadFile(filepath.Join(h.dir, visualsDir, ".gitignore")); string(b) != "*\n" {
		t.Errorf("git does not ignore the pictures: %q", b)
	}

	// Nobody is asked, whatever goes wrong: the agent goes on without.
	unavailable := func(what, says string, args ...string) {
		t.Helper()
		code, out, errOut := h.run(t, append([]string{"imagine"}, args...)...)
		if code != wire.ExitUnavailable || out != "" || !strings.Contains(errOut, says) || !strings.Contains(errOut, withoutPictures) {
			t.Errorf("%s: exit %d %q %q", what, code, out, errOut)
		}
	}
	p.paint = nil
	unavailable("nothing made", "what I did", "--out", "none", "a tank")
	if _, err := os.Stat(filepath.Join(h.dir, "none")); err == nil {
		t.Error("an empty directory was left")
	}
	p.fails = true
	unavailable("at its limit", "usage limit", "a tank")
	// What was there before the limit is good.
	p.paint = func() { os.WriteFile(filepath.Join(h.dir, "cut", "2.png"), []byte(pngData), 0o644) }
	if code, out, errOut := h.run(t, "imagine", "--out", "cut", "--variant", "desert", "--variant", "forest", "a tank"); code != 0 || out != "cut/2.png\n" || !strings.Contains(errOut, "missing: desert") {
		t.Errorf("cut off: exit %d %q %q", code, out, errOut)
	}
	p.err = fmt.Errorf("%w: none connected", core.ErrNoAccount)
	unavailable("no account", "no Codex account", "a tank")
	if open, _ := h.inbox.Open(context.Background(), ""); len(open) != 0 {
		t.Errorf("the user was asked: %+v", open)
	}
	for _, args := range [][]string{{}, {"-n", "7", "x"}, {"--out", "../elsewhere", "x"}, {"--ref", "/etc/hosts", "x"}} {
		if code, _, _ := h.run(t, append([]string{"imagine"}, args...)...); code != wire.ExitUsage {
			t.Errorf("imagine %v: exit %d", args, code)
		}
	}
}

func TestAskWithPictures(t *testing.T) {
	store := attach.New(t.TempDir())
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) { d.Attachments = store }, workstation())
	for name, data := range map[string]string{"a.png": pngData, "b.png": jpgData, "c.png": "<svg/>"} {
		if err := os.WriteFile(filepath.Join(h.dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errOut := h.run(t, "ask", "--no-wait", "--recommend", "B", "--option", "A", "--image", "a.png", "--option", "B", "--image", "b.png", "Which look?")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	q, err := h.inbox.Get(t.Context(), strings.TrimSpace(out))
	if err != nil || len(q.Images) != 2 || q.Images[0].Name != "a.png" || q.Images[1].Name != "b.jpg" {
		t.Fatalf("question %+v, %v", q, err)
	}
	f, err := store.QuestionImage(q.ID, "b.jpg")
	if err != nil {
		t.Fatal(err)
	}
	src, _ := f.Open()
	defer src.Close()
	if b, _ := io.ReadAll(src); !bytes.Equal(b, []byte(jpgData)) {
		t.Errorf("stored %q", b)
	}

	for want, args := range map[string][]string{
		"one picture for each option": {"--option", "A", "--option", "B", "--image", "a.png"},
		"not a PNG":                   {"--image", "c.png"},
		"nothing was asked":           {"--image", "gone.png"},
	} {
		code, _, errOut := h.run(t, append(append([]string{"ask", "--no-wait"}, args...), "Which?")...)
		if code == 0 || !strings.Contains(errOut, want) {
			t.Errorf("ask %v: exit %d %q", args, code, errOut)
		}
	}
	if open, _ := h.inbox.Open(t.Context(), ""); len(open) != 1 {
		t.Errorf("%d questions were filed", len(open))
	}
}
