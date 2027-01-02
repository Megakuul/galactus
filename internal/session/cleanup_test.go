package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func (h *harness) base(id string) string { return filepath.Join(h.cfg.SessionsDir(), id) }

// ideaSession starts a session for an idea, as autoidea does, and waits
// until its turn is over.
func (h *harness) ideaSession() core.Session {
	h.t.Helper()
	s := h.start(core.StartSession{Prompt: "say:done"})
	h.inbox.mu.Lock()
	h.inbox.ideas = append(h.inbox.ideas, core.Idea{ID: "idea-" + s.ID, ProjectID: "p1", SessionID: s.ID, Auto: true})
	h.inbox.mu.Unlock()
	h.waitEvent(s.ID, 0, core.EventAssistant, "done")
	return h.waitState(s.ID, core.SessionIdle)
}

// deliver marks the session's work as delivered.
func (h *harness) deliver(id string) {
	h.projects.mu.Lock()
	defer h.projects.mu.Unlock()
	h.projects.handed[id] = true
}

// age makes a session look as if nothing had happened in it for d.
func (h *harness) age(id string, d time.Duration) {
	h.t.Helper()
	at := time.Now().Add(-d)
	if r := h.m.lookup(id); r != nil {
		r.mu.Lock()
		r.s.UpdatedAt = at
		r.mu.Unlock()
	}
	s, err := h.store.GetSession(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	s.UpdatedAt = at
	_ = h.store.PutSession(ctx, s)
}

// nixStore puts what Nix leaves in a session's home: files and directories
// nobody may write.
func (h *harness) nixStore(id string) {
	h.t.Helper()
	pkg := filepath.Join(h.base(id), "home", ".local", "share", "nix", "root", "nix", "store", "abc-pkg")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "bin"), make([]byte, 1<<20), 0o444); err != nil {
		h.t.Fatal(err)
	}
	os.Chmod(pkg, 0o555)
	os.Chmod(filepath.Dir(pkg), 0o555)
}

func (h *harness) sweep() {
	h.t.Helper()
	h.m.sweep(ctx)
}

func (h *harness) wantOpen(id, why string) {
	h.t.Helper()
	s, err := h.m.Get(ctx, id)
	if err != nil || s.State == core.SessionClosed {
		h.t.Fatalf("closed although %s (%v)\n%s", why, err, h.dump(id))
	}
	if _, err := os.Stat(h.base(id)); err != nil {
		h.t.Fatalf("its directory is gone although %s: %v", why, err)
	}
}

// wantGone checks that the session is closed, says so, can still be read,
// and holds no caches; what else it had stays until its time is over.
func (h *harness) wantGone(id string) {
	h.t.Helper()
	s, err := h.m.Get(ctx, id)
	if err != nil || s.State != core.SessionClosed {
		h.t.Fatalf("session %q: %v\n%s", s.State, err, h.dump(id))
	}
	h.wantNoFiles(filepath.Join(h.base(id), "home", ".local", "share", "nix"))
	if _, err := os.Stat(filepath.Join(h.base(id), "uploads")); err != nil {
		h.t.Errorf("the attached files are gone: %v", err)
	}
	if h.projects.wasReleased(id) {
		h.t.Error("the working tree is gone")
	}
	events := h.events(id)
	var last struct {
		Auto   bool   `json:"auto_closed"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(events[len(events)-1].Data, &last)
	if !last.Auto || !strings.HasPrefix(last.Detail, "closed automatically: ") {
		h.t.Errorf("the last event does not say that it was closed automatically: %s", events[len(events)-1].Data)
	}
	if h.count(id, core.EventAssistant, "done") == 0 {
		h.t.Error("the conversation is gone")
	}
}

// wantNoFiles waits until nothing matches the pattern any more.
func (h *harness) wantNoFiles(pattern string) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		left, _ := filepath.Glob(pattern)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("still on disk: %v", left)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *harness) standing(id string) core.CleanupSession {
	h.t.Helper()
	st, err := h.m.CleanupStatus(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, s := range st.Sessions {
		if s.SessionID == id {
			return s
		}
	}
	return core.CleanupSession{}
}

func (h *harness) wantKept(id, reason string) {
	h.t.Helper()
	h.sweep()
	h.wantOpen(id, reason)
	if got := h.standing(id); got.State != core.CleanupKept || !strings.Contains(got.Reason, reason) {
		h.t.Errorf("standing %+v, want it kept for %q", got, reason)
	}
}

const month = 30 * 24 * time.Hour

func TestCleanupIdeaLeftAlone(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.ideaSession()
	h.nixStore(s.ID)
	h.deliver(s.ID)
	h.sweep()
	h.wantOpen(s.ID, "it only just ended")
	if got := h.standing(s.ID); got.State != core.CleanupScheduled || time.Until(got.At) > 10*time.Minute || time.Until(got.At) < 8*time.Minute {
		t.Errorf("standing %+v", got)
	}
	h.age(s.ID, 11*time.Minute)
	h.sweep()
	h.wantGone(s.ID)

	// A week later the rest goes too.
	h.age(s.ID, 6*24*time.Hour)
	h.sweep()
	h.wantGone(s.ID)
	h.age(s.ID, 7*24*time.Hour)
	h.sweep()
	h.wantNoFiles(h.base("*" + s.ID + "*"))
	if !h.projects.wasReleased(s.ID) {
		t.Error("the working tree was not given back")
	}
	h.waitNoProcesses()
}

func TestCleanupIdeaWithoutDelivery(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.ideaSession()
	h.age(s.ID, 2*24*time.Hour)
	h.sweep()
	h.wantOpen(s.ID, "the idea was not implemented, so the user may want to answer")
	h.age(s.ID, 3*24*time.Hour+time.Minute)
	h.sweep()
	h.wantGone(s.ID)
}

func TestCleanupIntervened(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.ideaSession()
	h.deliver(s.ID)
	h.send(s.ID, "say:too")
	h.waitEvent(s.ID, 0, core.EventAssistant, "too")
	h.waitState(s.ID, core.SessionIdle)
	h.age(s.ID, 23*time.Hour)
	h.sweep()
	h.wantOpen(s.ID, "the user took part and a day is not over")

	// The time can be changed.
	set := core.DefaultCleanupSettings
	set.IntervenedMinutes = 22 * 60
	if err := h.m.ConfigureCleanup(ctx, set); err != nil {
		t.Fatal(err)
	}
	h.sweep()
	h.wantGone(s.ID)
	set.OtherMinutes = -1
	if err := h.m.ConfigureCleanup(ctx, set); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a negative time: %v", err)
	}
}

func TestCleanupOff(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.ideaSession()
	h.deliver(s.ID)
	h.age(s.ID, month)
	if err := h.m.ConfigureCleanup(ctx, core.CleanupSettings{IdeaMinutes: 1}); err != nil {
		t.Fatal(err)
	}
	h.sweep()
	h.wantOpen(s.ID, "the cleanup is off")
}

func TestCleanupKeepsWhatIsNotDone(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.ideaSession()
	h.deliver(s.ID)
	h.age(s.ID, month)

	// A question, also one asked without waiting for the answer.
	q := h.inbox.ask(s.ID)
	h.wantKept(s.ID, "question")
	h.inbox.answer(q, false)
	h.sweep()
	h.wantOpen(s.ID, "the answer has only just been given")
	h.inbox.mu.Lock()
	delete(h.inbox.qs, q)
	h.inbox.mu.Unlock()

	// A job, detached ones included.
	job := func(st core.JobState) {
		h.store.mu.Lock()
		h.store.jobs = []core.Job{{ID: "j1", SessionID: s.ID, Argv: []string{"npm", "start"}, State: st, Detach: true}}
		h.store.mu.Unlock()
	}
	job(core.JobRunning)
	h.wantKept(s.ID, `job "npm start"`)
	job(core.JobDone)

	// Work that was not delivered. The session stays usable.
	h.projects.mu.Lock()
	h.projects.unsaved[s.ID] = true
	h.projects.mu.Unlock()
	h.wantKept(s.ID, "2 commits that were not delivered")
	if _, err := os.Stat(h.projects.dir(s.ID)); err != nil {
		t.Fatal("the working tree is gone")
	}
	h.send(s.ID, "say:here")
	h.waitEvent(s.ID, 0, core.EventAssistant, "here")
	h.waitState(s.ID, core.SessionIdle)

	// A turn the user stopped says nothing about its work.
	h.projects.mu.Lock()
	h.projects.unsaved = map[string]bool{}
	h.projects.mu.Unlock()
	h.send(s.ID, "sleep")
	h.waitEvent(s.ID, h.lastSeq(s.ID)-1, core.EventAssistant, "working")
	h.age(s.ID, month)
	h.sweep()
	h.wantOpen(s.ID, "it is at work")
	if err := h.m.Interrupt(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionIdle)
	h.age(s.ID, month)
	h.wantKept(s.ID, "interrupted")
}

// Something that happens between the decision and the closing wins.
func TestCleanupLosesTheRace(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.ideaSession()
	h.deliver(s.ID)
	h.age(s.ID, month)
	old, _ := h.store.GetSession(ctx, s.ID)
	h.send(s.ID, "say:news")
	h.waitEvent(s.ID, 0, core.EventAssistant, "news")
	h.waitState(s.ID, core.SessionIdle)
	if left, err := h.m.closeFinished(ctx, old, assessment{tree: true}); left != "" || err != nil {
		t.Fatal(left, err)
	}
	h.wantOpen(s.ID, "a message had arrived")

	// While it closes nothing can start in it, and if the tree turns out to
	// hold work after all, it can be used as before.
	h.age(s.ID, month)
	h.projects.looks = 0
	h.projects.onLook = func(n int) {
		if n != 2 {
			return // the look before anything is stopped
		}
		soon, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if err := h.m.Send(soon, s.ID, "x"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a message while the session closes: %v", err)
		}
		h.projects.mu.Lock()
		h.projects.unsaved[s.ID] = true
		h.projects.mu.Unlock()
	}
	h.wantKept(s.ID, "not delivered")
	h.send(s.ID, "say:alive")
	h.waitEvent(s.ID, 0, core.EventAssistant, "alive")
}

func TestCleanupHandoff(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.ideaSession()
	h.nixStore(s.ID)
	if _, err := h.m.AddFile(ctx, s.ID, "spec.txt", strings.NewReader("the spec")); err != nil {
		t.Fatal(err)
	}
	ns, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(ns.ID, core.SessionIdle)
	h.sweep()
	h.wantNoFiles(filepath.Join(h.base(s.ID), "home", ".local", "share", "nix"))
	// The successor lost nothing by that.
	h.wantOpen(ns.ID, "it goes on")
	if b, err := os.ReadFile(filepath.Join(h.base(ns.ID), "uploads", "spec.txt")); err != nil || string(b) != "the spec" {
		t.Errorf("the attached file: %q %v", b, err)
	}
	if _, err := os.Stat(h.projects.dir(s.ID)); err != nil || h.projects.wasReleased(s.ID) {
		t.Fatalf("the shared working tree was given back: %v", err)
	}
	// What its predecessor asked keeps it too.
	q := h.inbox.ask(s.ID)
	h.age(ns.ID, month)
	h.wantKept(ns.ID, "question")
	h.inbox.mu.Lock()
	delete(h.inbox.qs, q)
	h.inbox.mu.Unlock()
	h.sweep()
	h.age(s.ID, month)
	h.age(ns.ID, month)
	h.sweep()
	if got, _ := h.m.Get(ctx, ns.ID); got.State != core.SessionClosed || !h.projects.wasReleased(s.ID) {
		t.Errorf("the successor: %q, tree given back: %v", got.State, h.projects.wasReleased(s.ID))
	}
}

func TestCleanupDelegate(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	parent := h.ideaSession()
	h.projects.unsaved[parent.ID] = true // the parent is in the middle of something
	child, err := h.m.StartDelegate(ctx, parent.ID, core.StartSession{Prompt: "say:done", Title: "look"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitEvent(child.ID, 0, core.EventAssistant, "done")
	h.waitState(child.ID, core.SessionIdle)
	h.age(child.ID, time.Hour)
	h.sweep()
	h.wantGone(child.ID)
	h.wantOpen(parent.ID, "only its delegate is done")
	if h.projects.wasReleased(parent.ID) {
		t.Error("the parent's working tree was given back")
	}
}

// galactusd ends at each point of the cleanup, and the next one finishes it.
func TestCleanupRestart(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	a, b, c := h.ideaSession(), h.ideaSession(), h.ideaSession()
	for _, s := range []core.Session{a, b, c} {
		h.deliver(s.ID)
		h.nixStore(s.ID)
	}
	h.shutdown(h.m)

	// b: closed, and its directory half deleted.
	s, _ := h.store.GetSession(ctx, b.ID)
	s.State = core.SessionClosed
	_ = h.store.PutSession(ctx, s)
	if err := os.Rename(h.base(b.ID), h.base(removingPrefix+b.ID)); err != nil {
		t.Fatal(err)
	}
	// Remains of a login, and a project chat, which is no remains.
	for _, d := range []string{"login-x-1", "chat-p1-u1"} {
		os.MkdirAll(h.base(d), 0o700)
	}

	h.open()
	h.age(a.ID, time.Hour)
	h.sweep()
	h.wantGone(a.ID)
	h.wantOpen(c.ID, "it only just ended")
	for d, want := range map[string]bool{removingPrefix + b.ID: false, "login-x-1": false, "chat-p1-u1": true} {
		if _, err := os.Stat(h.base(d)); (err == nil) != want {
			t.Errorf("%s on disk: %v, want %v", d, err == nil, want)
		}
	}

	// A sweep that is stopped leaves everything as it is.
	h.age(c.ID, time.Hour)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	h.m.sweep(stopped)
	h.wantOpen(c.ID, "the sweep was stopped")
	h.sweep()
	h.wantGone(c.ID)
}

// Sessions that were closed before closing deleted anything.
func TestCleanupLeftovers(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	recent := h.ideaSession()
	clean, dirty, gone := h.ideaSession(), h.ideaSession(), h.ideaSession()
	h.shutdown(h.m)
	h.projects.unsaved[dirty.ID] = true
	for _, s := range []core.Session{clean, dirty} {
		h.nixStore(s.ID)
		s, _ := h.store.GetSession(ctx, s.ID)
		s.State = core.SessionClosed
		_ = h.store.PutSession(ctx, s)
	}
	h.nixStore(gone.ID)
	_ = h.store.DeleteSession(ctx, gone.ID)
	for id, d := range map[string]time.Duration{clean.ID: month, dirty.ID: month, recent.ID: time.Hour} {
		h.age(id, d)
	}
	h.nixStore(recent.ID)
	r, _ := h.store.GetSession(ctx, recent.ID)
	r.State = core.SessionClosed
	_ = h.store.PutSession(ctx, r)
	h.open()
	h.sweep()
	h.wantNoFiles(filepath.Join(h.base(recent.ID), "home", ".local", "share", "nix"))
	if _, err := os.Stat(filepath.Join(h.base(recent.ID), "uploads")); err != nil || h.projects.wasReleased(recent.ID) {
		t.Errorf("more than the caches of a session that ended an hour ago is gone: %v", err)
	}
	for _, s := range []core.Session{clean, dirty, gone} {
		if _, err := os.Stat(h.base(s.ID)); !os.IsNotExist(err) {
			t.Errorf("the directory of %s is still there: %v", s.ID, err)
		}
	}
	if !h.projects.wasReleased(clean.ID) {
		t.Error("a tree with nothing in it was kept")
	}
	if h.projects.wasReleased(dirty.ID) {
		t.Error("a tree with undelivered work was thrown away")
	}
	if meta, _ := h.m.loadMeta(ctx, dirty.ID); meta.CheckoutKept == "" {
		t.Error("nothing says why the tree is kept")
	}
	// It may belong to a session that is being created this moment.
	if h.projects.wasReleased(gone.ID) {
		t.Error("a fresh tree without a session was removed")
	}
}

func TestDeleteSession(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.ideaSession()
	if err := h.m.Delete(ctx, s.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("deleting an open session: %v", err)
	}
	if err := h.m.Close(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Delete(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.KVGet(ctx, kvNamespace, "meta/"+s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("its record is still there: %v", err)
	}
	// Its commits may be in the work of another session, so who asked stays.
	for what, get := range map[string]func() ([]core.Asked, error){
		"the branch": func() ([]core.Asked, error) { return h.m.AskedOnBranch(ctx, s.ProjectID, s.Branch) },
		"the tree":   func() ([]core.Asked, error) { return h.m.AskedBy(ctx, s.ProjectID, s.Checkout()) },
	} {
		if asked, err := get(); err != nil || !slices.ContainsFunc(asked, func(a core.Asked) bool { return !a.At.IsZero() }) {
			t.Errorf("%s of a deleted session: %v %v", what, asked, err)
		}
	}
	if asked, err := h.m.AskedOnBranch(ctx, s.ProjectID, "work/nobody"); err != nil || len(asked) != 1 || asked[0].UserID != "" {
		t.Errorf("a branch nobody knows: %v %v", asked, err)
	}
}

// Everybody who wrote an idea counts, also when the session starts with other
// words; and work that waits for the owner is not followed up or closed.
func TestEditedIdeaAndWaitingWork(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.inbox.mu.Lock()
	h.inbox.ideas = append(h.inbox.ideas, core.Idea{ID: "i1", ProjectID: "p1", Text: "a better name", UserID: "owner",
		Earlier: []core.Asked{{UserID: "mate", How: core.AskedMessage, Text: "a bettr name"}}})
	h.inbox.mu.Unlock()
	s := h.start(core.StartSession{Prompt: "say:done", IdeaID: "i1"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "done")
	s = h.waitState(s.ID, core.SessionIdle)
	asked, err := h.m.AskedBy(ctx, s.ProjectID, s.Checkout())
	for _, user := range []string{"owner", "mate"} {
		if err != nil || !slices.ContainsFunc(asked, func(a core.Asked) bool { return a.UserID == user && strings.HasSuffix(a.Text, "name") }) {
			t.Errorf("%s is not among %v %v", user, asked, err)
		}
	}
	h.m.deps.Approvals = func(context.Context) (map[string]bool, error) { return map[string]bool{s.Checkout(): true}, nil }
	v, err := h.m.survey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.m.assess(ctx, v, s, core.CleanupSettings{})
	if err != nil || a.State != core.CleanupKept || !strings.Contains(a.Reason, "approval") {
		t.Errorf("closing it: %+v %v", a, err)
	}
	st, err := h.m.standing(ctx, v, s, core.FollowUpSettings{Enabled: true}, time.Time{})
	if err != nil || st.act != followNothing || st.State != core.FollowUpAsked {
		t.Errorf("following it up: %+v %v", st, err)
	}
}

// Only caches go, and a link the agent made leads nowhere.
func TestCleanCaches(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.ideaSession()
	h.shutdown(h.m)
	home := filepath.Join(h.base(s.ID), "home")
	outside := filepath.Join(h.root, "outside")
	put := func(p string) string {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o444); err != nil {
			t.Fatal(err)
		}
		return p
	}
	caches := []string{put(filepath.Join(home, ".cache", "go-build", "00", "a")), put(filepath.Join(home, "go", "pkg", "mod", "m@v1", "go.mod"))}
	os.Chmod(filepath.Dir(caches[1]), 0o555)
	keep := []string{put(filepath.Join(home, "notes.txt")), put(filepath.Join(home, "go", "bin", "tool")), put(filepath.Join(outside, "share", "nix", "root")), put(filepath.Join(outside, "f"))}
	os.RemoveAll(filepath.Join(home, ".local"))
	for link, to := range map[string]string{".local": outside, ".npm": outside} {
		if err := os.Symlink(to, filepath.Join(home, link)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.m.cleanCaches(ctx, s.ID, false); err != nil {
		t.Fatal(err)
	}
	for _, p := range caches {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", p, err)
		}
	}
	for _, p := range keep {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("deleted: %v", err)
		}
	}
}
