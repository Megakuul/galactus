package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

// A side question is answered by a branch of the conversation: the session
// records nothing of it, follow-ups stay in the branch, and closing ends it.
func TestAside(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Agent: core.AgentClaude, Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	before := h.lastSeq(s.ID)

	ask := func(aside, q string) (string, []core.AsideEvent, error) {
		var evs []core.AsideEvent
		err := h.m.Aside(context.Background(), s.ID, aside, q, nil, func(e core.AsideEvent) { evs = append(evs, e) })
		id := ""
		if len(evs) > 0 {
			id = evs[0].Aside
		}
		return id, evs, err
	}
	text := func(evs []core.AsideEvent) string {
		var b strings.Builder
		for _, e := range evs {
			b.WriteString(e.Text)
		}
		return b.String()
	}

	id, evs, err := ask("", "say:pelican")
	if err != nil || id == "" || text(evs) != "pelican" || !evs[len(evs)-1].Done {
		t.Fatalf("first question: id %q err %v events %+v", id, err, evs)
	}
	id2, evs, err := ask(id, "say:again")
	if err != nil || id2 != id || text(evs) != "again" || !evs[len(evs)-1].Done {
		t.Fatalf("follow-up: id %q err %v events %+v", id2, err, evs)
	}
	if s2 := h.waitState(s.ID, core.SessionIdle); s2.AgentRef == id || h.lastSeq(s.ID) != before {
		t.Errorf("the session changed: ref %q (branch %q), events:\n%s", s2.AgentRef, id, h.dump(s.ID))
	}
	// The session's own conversation goes on as if nothing was asked.
	h.send(s.ID, "say:two")
	h.waitEvent(s.ID, before, core.EventAssistant, `"two"`)
	h.waitState(s.ID, core.SessionIdle)

	if err := h.m.CloseAside(context.Background(), s.ID, id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ask(id, "say:late"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("question to a closed branch: %v, want not found", err)
	}
	if err := h.m.CloseAside(context.Background(), s.ID, id); err != nil {
		t.Errorf("closing twice: %v", err)
	}
	if _, _, err := ask("", "  "); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("empty question: %v", err)
	}
}

// inFile is a file with this content.
func testFile(name, content string) core.InFile {
	return core.InFile{Name: name, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil }}
}

// Every agent answers side questions, with files: by a branch where its CLI
// has one, otherwise from the record of the session.
func TestAsideEveryAgent(t *testing.T) {
	for _, c := range []struct {
		agent  core.AgentKind
		record bool
	}{{core.AgentClaude, false}, {core.AgentCodex, false}, {core.AgentAntigravity, true}, {core.AgentGemini, true}} {
		t.Run(string(c.agent), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Agent: c.agent, Prompt: "say:first_words_of_it"})
			h.waitState(s.ID, core.SessionIdle)
			before, ref := h.lastSeq(s.ID), h.waitState(s.ID, core.SessionIdle).AgentRef

			id, text := "", ""
			ask := func(q string, files ...core.InFile) {
				t.Helper()
				text = ""
				err := h.m.Aside(ctx, s.ID, id, q, files, func(e core.AsideEvent) {
					id, text = firstNonEmpty(e.Aside, id), text+e.Text
					if e.Error != "" {
						t.Errorf("%q: %s", q, e.Error)
					}
				})
				if err != nil {
					t.Fatalf("%q: %v", q, err)
				}
			}
			ask("say:pelican", testFile("shot.png", "PNG"))
			if !strings.Contains(text, "pelican") {
				t.Errorf("answer %q", text)
			}
			dir := filepath.Join(h.base(s.ID), "asides", id)
			shot := filepath.Join(dir, "files", "shot.png")
			if b, _ := os.ReadFile(shot); string(b) != "PNG" {
				t.Errorf("the picture is not there: %q", b)
			}
			record, err := os.ReadFile(filepath.Join(dir, "record", recordFile))
			if (err == nil) != c.record || c.record && !strings.Contains(string(record), "AGENT: first words of it") {
				t.Errorf("record %q, %v", record, err)
			}
			ask("cat:" + shot)
			if !strings.HasSuffix(text, ": PNG") {
				t.Errorf("reading the picture in a follow-up: %q", text)
			}
			if c.agent == core.AgentCodex {
				ask("images", testFile("next.jpg", "JPG"), testFile("log.txt", "x"))
				if text != "images: next.jpg" {
					t.Errorf("Codex got %q", text)
				}
			}
			h.shutdown(h.m)
			h.open()
			ask("say:again")
			if text != "again" {
				t.Errorf("after a restart: %q", text)
			}
			if now := h.waitState(s.ID, core.SessionIdle); now.AgentRef != ref || h.count(s.ID, core.EventUser, "pelican") != 0 || h.count(s.ID, core.EventAssistant, "pelican") != 0 {
				t.Errorf("the session heard of it (from %d on):\n%s", before, h.dump(s.ID))
			}
			if err := h.m.CloseAside(ctx, s.ID, id); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("closing left %s", dir)
			}
		})
	}
}

// A conversation that cannot be branched is no reason to give no answer.
func TestAsideFromRecordWhenBranchFails(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	h.marker("", "fake-no-fork")
	id, text, err := h.aside(s.ID, "", "say:pelican")
	if err != nil || !strings.Contains(text, "pelican") {
		t.Fatalf("%q %v", text, err)
	}
	if _, text, err = h.aside(s.ID, id, "say:again"); err != nil || text != "again" {
		t.Errorf("follow-up: %q %v", text, err)
	}
	// Before the first message there is a session, but no conversation.
	empty := h.start(core.StartSession{})
	if _, text, err := h.aside(empty.ID, "", "say:early"); err != nil || !strings.Contains(text, "early") {
		t.Errorf("without a conversation: %q %v", text, err)
	}
}

// Whoever answers cannot change the working tree and has no way to act for
// the session, whatever its CLI allows.
func TestAsideOnlyLooks(t *testing.T) {
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	h := newHarness(t, sb)
	base, tree := filepath.Join(h.root, "base"), filepath.Join(h.root, "tree")
	for _, d := range []string{filepath.Join(base, "ro"), filepath.Join(base, "home"), filepath.Join(base, "config"), tree} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r := &run{m: h.m, id: "s1", dir: tree, base: base, socket: filepath.Join(base, "agent.sock"), stopped: make(chan struct{})}
	cmd := agent.Command{Argv: []string{"/bin/sh", "-c", "touch new 2>/dev/null && echo WROTE; touch $HOME/x && echo home; echo socket=$GALACTUS_SOCKET."}}
	p, err := r.startProcess(r.lookSpec(cmd, agent.Session{Bin: "/bin/sh", InstallDir: filepath.Join(base, "ro")}, filepath.Join(base, "config"), filepath.Join(base, "home")))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(p.Stdout())
	msg, _ := io.ReadAll(p.Stderr())
	if string(out) != "home\nsocket=.\n" {
		t.Errorf("%q, %s", out, msg)
	}
}

func TestImagesIn(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.png", "b.JPG", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := func(n string) string { return filepath.Join(dir, n) }
	got := imagesIn("Look at "+p("a.png")+" and "+p("gone.png")+"\n\nAttached files: "+strings.Join([]string{p("b.JPG"), p("c.txt"), p("a.png")}, ", "), dir)
	if !slices.Equal(got, []string{p("a.png"), p("b.JPG")}) {
		t.Errorf("%q", got)
	}
}

// A run for pictures passes on the pictures its prompt lists, from the
// working tree only.
func TestPicturesInTree(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	for _, p := range []string{filepath.Join(dir, ".visuals", "1", "2.jpg"), filepath.Join(dir, "pick.png"), filepath.Join(outside, "x.png")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := picturesInTree("Start from:\n- "+dir+"/.visuals/1/2.jpg\n- "+dir+"/pick.png\n- "+dir+"/../"+filepath.Base(outside)+"/x.png\n- "+dir+"/gone.png\nnot "+dir+"/pick.png\n", dir)
	if want := []string{filepath.Join(dir, ".visuals", "1", "2.jpg"), filepath.Join(dir, "pick.png")}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}
