package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	mu    sync.Mutex
	in    core.StartSession
	err   error
	paint func(in core.StartSession)
}

func (p *painter) StartDelegate(_ context.Context, _ string, in core.StartSession) (core.Session, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.in = in
	if p.err != nil {
		return core.Session{}, p.err
	}
	if p.paint != nil {
		p.paint(in)
	}
	return core.Session{ID: "d1", Agent: in.Agent}, nil
}

func (p *painter) Events(_ context.Context, _ string, after int64, _ int) ([]core.Event, error) {
	if after > 0 {
		return nil, nil
	}
	return []core.Event{
		{Seq: 1, Kind: core.EventState, Data: json.RawMessage(`{"state":"running"}`)},
		{Seq: 2, Kind: core.EventAssistant, Data: json.RawMessage(`{"text":"what I did"}`)},
		{Seq: 3, Kind: core.EventState, Data: json.RawMessage(`{"state":"idle"}`)},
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

	p.paint = func(core.StartSession) {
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
	if p.in.Agent != core.AgentAntigravity {
		t.Errorf("made by %q", p.in.Agent)
	}
	contains(t, "prompt", p.in.Prompt, "Generate 2 picture(s)", "a tank", "1. desert", "2. forest", "16:9", filepath.ToSlash(rel))
	if b, _ := os.ReadFile(filepath.Join(h.dir, visualsDir, ".gitignore")); string(b) != "*\n" {
		t.Errorf("git does not ignore the pictures: %q", b)
	}

	// Nothing made: an error, whatever the agent says.
	p.paint = nil
	if code, out, errOut := h.run(t, "imagine", "a tank"); code != wire.ExitUnavailable || out != "" || !strings.Contains(errOut, "what I did") {
		t.Errorf("no picture: exit %d %q %q", code, out, errOut)
	}
	p.err = fmt.Errorf("%w: none connected", core.ErrNoAccount)
	if code, _, errOut := h.run(t, "imagine", "a tank"); code != wire.ExitUnavailable || !strings.Contains(errOut, "Antigravity or Codex account") {
		t.Errorf("no account: exit %d %q", code, errOut)
	}
	for _, args := range [][]string{{}, {"-n", "7", "x"}, {"--out", "../elsewhere", "x"}, {"--ref", "/etc/hosts", "x"}} {
		if code, _, _ := h.run(t, append([]string{"imagine"}, args...)...); code != wire.ExitUsage {
			t.Errorf("imagine %v: exit %d", args, code)
		}
	}
}

// googleAccounts are the accounts of the pool, for TestImagineRefused.
type googleAccounts struct {
	mu sync.Mutex
	as []core.Account
}

func (g *googleAccounts) List(ctx context.Context) ([]core.Account, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.as), nil
}

func (g *googleAccounts) ReportUsage(_ context.Context, id string, u core.Usage) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := range g.as {
		if g.as[i].ID == id {
			g.as[i].Usage.PicturesUntil, g.as[i].Usage.PicturesGuess = u.PicturesUntil, u.PicturesGuess
		}
	}
	return nil
}

// studio starts delegates on those accounts the way the session manager does.
type studio struct {
	accounts *googleAccounts
	starts   []core.StartSession
	paint    func(account string) (says string)
	says     string
	hangs    bool   // the turn never ends
	fresh    func() // the start reads the usage anew
	limited  bool   // the turn ends at a usage limit
}

func (s *studio) StartDelegate(_ context.Context, _ string, in core.StartSession) (core.Session, error) {
	s.starts = append(s.starts, in)
	if s.fresh != nil {
		s.fresh()
	}
	as, _ := s.accounts.List(context.Background())
	a := as[0]
	for _, x := range as {
		if x.ID == in.AccountID {
			a = x
		}
	}
	if a.Usage.PicturesUntil.After(time.Now()) && !in.PicturesRetry {
		return core.Session{}, &core.PicturesRefusedError{Account: a}
	}
	if blocked, until := a.Usage.Blocked(time.Now()); blocked {
		return core.Session{}, &core.NoAccountError{Provider: a.Provider, Until: until}
	}
	s.says = s.paint(a.ID)
	return core.Session{ID: "d1", Agent: in.Agent, AccountID: a.ID}, nil
}

func (s *studio) Events(_ context.Context, _ string, after int64, _ int) ([]core.Event, error) {
	if after > 0 {
		return nil, nil
	}
	text, _ := json.Marshal(map[string]string{"text": s.says})
	evs := []core.Event{
		{Seq: 1, Kind: core.EventState, Data: json.RawMessage(`{"state":"running"}`)},
		{Seq: 2, Kind: core.EventAssistant, Data: text},
		{Seq: 3, Kind: core.EventState, Data: json.RawMessage(`{"state":"idle"}`)},
	}
	if s.limited {
		evs[2].Data = json.RawMessage(`{"state":"limited"}`)
	}
	if s.hangs {
		evs = evs[:2]
	}
	return evs, nil
}

func (s *studio) Close(context.Context, string) error { return nil }

func TestImagineRefused(t *testing.T) {
	pool := &googleAccounts{as: []core.Account{
		{ID: "a", Provider: core.AgentAntigravity, Label: "Main"},
		{ID: "b", Provider: core.AgentAntigravity, Label: "Second"},
		{ID: "off", Provider: core.AgentAntigravity, Label: "Switched off", Disabled: true},
		{ID: "c", Provider: core.AgentClaude, Label: "Claude"},
	}}
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) { d.Accounts = pool }, workstation())
	s := &studio{accounts: pool}
	h.srv.SetDelegates(s)
	dir := filepath.Join(h.dir, "looks")
	draw := func(name string) { os.WriteFile(filepath.Join(dir, name), []byte(jpgData), 0o644) }
	imagine := func(more ...string) (int, string, string) {
		return h.run(t, append(append([]string{"imagine", "--out", "looks", "--variant", "desert", "--variant", "forest"}, more...), "a tank")...)
	}

	// No capacity at Google is no refusal: nothing is recorded or asked.
	s.paint = func(string) string {
		return "IMAGE ERROR: HTTP 429 RESOURCE_EXHAUSTED: No capacity available for model gemini-nano-banana-3 on the server"
	}
	if code, _, errOut := imagine(); code != wire.ExitUnavailable || !strings.Contains(errOut, `"Main"`) || !strings.Contains(errOut, "No capacity") {
		t.Fatalf("no capacity: exit %d %s", code, errOut)
	}
	if as, _ := pool.List(context.Background()); !as[0].Usage.PicturesUntil.IsZero() {
		t.Fatal("a lack of capacity was recorded as a used up quota")
	}

	// Words about quotas in the description of a picture are none of Google's.
	s.paint = func(string) string {
		draw("1.jpg")
		draw("2.jpg")
		return "1.jpg: a dashboard that says \"weekly quota used up\"\n2.jpg: image limit reached"
	}
	if code, _, errOut := imagine(); code != 0 {
		t.Fatalf("a description about quotas: exit %d %s", code, errOut)
	}
	if as, _ := pool.List(context.Background()); !as[0].Usage.PicturesUntil.IsZero() {
		t.Fatal("a description was recorded as a used up quota")
	}
	os.RemoveAll(dir)

	// One picture, then the quota is gone: the user is asked, nothing switches.
	s.paint = func(string) string {
		draw("1.jpg")
		return "1.jpg: a desert\nIMAGE ERROR: You have exhausted your quota on this model. Resets in 5d 3h"
	}
	code, out, errOut := imagine()
	if code != wire.ExitNotAnswered || out != "looks/1.jpg\n" || len(s.starts) != 3 {
		t.Fatalf("refused: exit %d %q after %d starts: %s", code, out, len(s.starts), errOut)
	}
	contains(t, "refusal", errOut, `"Main" has no pictures left (resets `, `"Second": may have pictures left`, "website", "exhausted your quota")
	if strings.Contains(errOut, "Switched off") || strings.Contains(errOut, "Claude") {
		t.Errorf("names accounts that cannot make pictures: %s", errOut)
	}
	qs, _ := h.inbox.Open(context.Background(), "p1")
	if len(qs) != 1 || !slices.Equal(qs[0].Options, []string{"Second", wire.PicturesWithout}) {
		t.Fatalf("questions: %+v", qs)
	}

	// Again without an answer: known, not started, not asked twice.
	os.Remove(filepath.Join(dir, "1.jpg"))
	if code, _, errOut := imagine(); code != wire.ExitNotAnswered || !strings.Contains(errOut, qs[0].ID) {
		t.Fatalf("again: exit %d %s", code, errOut)
	}
	if again, _ := h.inbox.Open(context.Background(), "p1"); len(again) != 1 {
		t.Fatalf("asked twice: %+v", again)
	}
	draw("1.jpg")
	n := len(s.starts)
	if code, _, _ := imagine("--question", qs[0].ID); code == 0 || len(s.starts) != n {
		t.Fatalf("another account without the user's answer: exit %d", code)
	}

	// The user picks: only the missing picture is made, on that account.
	if err := h.inbox.Answer(context.Background(), qs[0].ID, "Second"); err != nil {
		t.Fatal(err)
	}
	s.paint = func(string) string { draw("2.jpg"); return "done" }
	code, out, errOut = imagine("--question", qs[0].ID)
	if code != 0 || out != "looks/1.jpg\nlooks/2.jpg\n" || !strings.Contains(errOut, `1 picture(s) made by the Google account "Second"`) {
		t.Fatalf("after the pick: exit %d %q %s", code, out, errOut)
	}
	last := s.starts[len(s.starts)-1]
	if last.AccountID != "b" {
		t.Errorf("made on %q", last.AccountID)
	}
	contains(t, "prompt", last.Prompt, "Generate 1 picture(s)", "make only number 2")

	// The next pictures go to the picked account too, and nobody is asked again.
	os.RemoveAll(dir)
	s.paint = func(string) string { draw("1.jpg"); draw("2.jpg"); return "done" }
	if code, _, errOut := imagine(); code != 0 || s.starts[len(s.starts)-1].AccountID != "b" {
		t.Fatalf("next pictures: exit %d on %q: %s", code, s.starts[len(s.starts)-1].AccountID, errOut)
	}
	if open, _ := h.inbox.Open(context.Background(), "p1"); len(open) != 0 {
		t.Fatalf("asked again after the answer: %+v", open)
	}

	// Cut off after one picture: the account is still named.
	os.RemoveAll(dir)
	s.paint = func(string) string { draw("1.jpg"); return "" }
	code, out, errOut = imagine()
	if code != 0 || out != "looks/1.jpg\n" || !strings.Contains(errOut, `1 picture(s) made by the Google account "Second"`) || !strings.Contains(errOut, "only 1 of 2") {
		t.Fatalf("cut off: exit %d %q %s", code, out, errOut)
	}

	// All refused: every account with its reset, and no question.
	os.RemoveAll(dir)
	s.paint = func(string) string { return "IMAGE ERROR: image quota exceeded" }
	code, _, errOut = imagine("--question", qs[0].ID)
	if code != wire.ExitUnavailable {
		t.Fatalf("all refused: exit %d %s", code, errOut)
	}
	contains(t, "all refused", errOut, `"Second" has no pictures left (Google named no reset time`, `"Main": no pictures left, resets `)
	if open, _ := h.inbox.Open(context.Background(), "p1"); len(open) != 0 {
		t.Errorf("asked with nothing to choose: %+v", open)
	}

	// Without a time from Google the question does not make one up.
	pool.as[1].Usage = core.Usage{}
	pool.as[0].Usage = core.Usage{}
	if code, _, errOut = imagine(); code != wire.ExitNotAnswered {
		t.Fatalf("no time: exit %d %s", code, errOut)
	}
	open, _ := h.inbox.Open(context.Background(), "p1")
	if len(open) != 1 || !strings.Contains(open[0].Text, "did not say when") || strings.Contains(open[0].Text, "until") {
		t.Fatalf("question without a time: %+v", open)
	}

	// "Go on without" holds for the next pictures as well.
	h.inbox.Answer(context.Background(), open[0].ID, wire.PicturesWithout)
	n = len(s.starts)
	if code, _, errOut = imagine(); code != wire.ExitUnavailable || len(s.starts) != n || !strings.Contains(errOut, wire.PicturesWithout) {
		t.Fatalf("after going on without: exit %d %s", code, errOut)
	}
	if again, _ := h.inbox.Open(context.Background(), "p1"); len(again) != 0 {
		t.Fatalf("asked again: %+v", again)
	}

	// Refused, and then the time is up: the others are still offered.
	pool.as[0].Usage, pool.as[1].Usage = core.Usage{}, core.Usage{}
	s.paint = func(string) string { return "IMAGE ERROR: image quota exceeded, resets in 2 days" }
	s.hangs = true
	if code, _, errOut = imagine("--timeout", "1s"); code != wire.ExitNotAnswered || !strings.Contains(errOut, `"Second": may have pictures left`) {
		t.Fatalf("refused and timed out: exit %d %s", code, errOut)
	}
	s.hangs = false
	open, _ = h.inbox.Open(context.Background(), "p1")
	h.inbox.Answer(context.Background(), open[0].ID, wire.PicturesWithout)

	// An unclear answer is asked once more; typed words that are clear count.
	pool.as[0].Usage, pool.as[1].Usage = core.Usage{}, core.Usage{}
	s.paint = func(string) string { return "IMAGE ERROR: image quota exceeded, resets in 3 days" }
	imagine()
	open, _ = h.inbox.Open(context.Background(), "p1")
	h.inbox.Answer(context.Background(), open[0].ID, "hm, what does it cost?")
	n = len(s.starts)
	if code, _, errOut = imagine("--question", open[0].ID); code != wire.ExitNotAnswered || len(s.starts) != n {
		t.Fatalf("unclear answer: exit %d %s", code, errOut)
	}
	open, _ = h.inbox.Open(context.Background(), "p1")
	if len(open) != 1 || !strings.Contains(open[0].Text, "please tap one") {
		t.Fatalf("asked once more: %+v", open)
	}
	h.inbox.Answer(context.Background(), open[0].ID, "Yes, take second")
	s.paint = func(string) string { draw("1.jpg"); draw("2.jpg"); return "done" }
	if code, _, errOut = imagine(); code != 0 || s.starts[len(s.starts)-1].AccountID != "b" {
		t.Fatalf("typed yes: exit %d %s", code, errOut)
	}

	// "Go on without" opens no account.
	q, _ := h.inbox.Ask(context.Background(), core.Question{ProjectID: "p1", SessionID: "s1", Text: "x", Options: []string{"Second", wire.PicturesWithout}})
	h.inbox.Answer(context.Background(), q.ID, wire.PicturesWithout)
	n = len(s.starts)
	if code, _, _ := imagine("--question", q.ID); code == 0 || len(s.starts) != n {
		t.Errorf("went on against the answer: exit %d", code)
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
