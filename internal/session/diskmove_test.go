package session

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/disk"
	"github.com/megakuul/galactus/internal/diskroom"
	"github.com/megakuul/galactus/internal/project"
)

// roomProjects is what diskroom needs of the project package. That has tests
// of its own for the repository.
type roomProjects struct{ *fakeProjects }

func (p roomProjects) DataDirs(x core.Project) project.Data {
	d := project.Data{Trees: map[string]string{}}
	if x.ID == "p1" {
		entries, _ := os.ReadDir(filepath.Join(p.root, "projects", "p1"))
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), ".") {
				d.Trees[e.Name()] = p.dir(e.Name())
			}
		}
	}
	return d
}
func (p roomProjects) WhileRepoRests(_ context.Context, _ string, do func() error) error { return do() }
func (p roomProjects) WhileLocked(_ context.Context, _ string, do func() error) error    { return do() }
func (p roomProjects) DropCopy(context.Context, string, string) (int64, error)           { return 0, nil }

// The main disk is full while sessions work: everything leaves it, and every
// session goes on as if nothing had happened.
func TestFullDiskWhileSessionsWork(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	big := func(id string) {
		t.Helper()
		p := filepath.Join(h.base(id), "home", "big")
		if err := os.WriteFile(p, make([]byte, 6<<20), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rest := h.start(core.StartSession{Prompt: "say:rest"})
	h.waitState(rest.ID, core.SessionIdle)
	big(rest.ID)
	closed := h.start(core.StartSession{Prompt: "say:closed"})
	h.waitState(closed.ID, core.SessionIdle)
	if err := h.m.Close(ctx, closed.ID); err != nil {
		t.Fatal(err)
	}
	big(closed.ID)
	marker := filepath.Join(h.root, "markers", "go")
	works := h.start(core.StartSession{Prompt: "sh:until_[_-e_" + marker + "_];do_date_>docs/now;sleep_0.02;done;echo_end_>docs/end say:first_turn_over"})
	h.waitState(works.ID, core.SessionRunning)
	big(works.ID)
	h.send(works.ID, "sh:cat_docs/end say:second_turn_over")
	// It waits for an answer, which is no rest: its turn is open.
	h.waitEvent(works.ID, 0, core.EventUser, "first_turn_over")
	h.socket.setAsking(true)
	asked := h.inbox.ask(works.ID)
	h.waitState(works.ID, core.SessionWaiting)
	// Its shared caches are in use, too, which is not a failure to report.
	if err := os.WriteFile(filepath.Join(h.m.projectCache("p1"), "big"), make([]byte, 6<<20), 0o600); err != nil {
		t.Fatal(err)
	}

	extra := h.addDisk()
	dirs := func() []string {
		return []string{h.base(rest.ID), h.base(closed.ID), h.base(works.ID), h.projects.dir(rest.ID), h.projects.dir(works.ID)}
	}
	left := func() (n int) {
		for _, d := range dirs() {
			if h.m.disks.On(d) != extra {
				n++
			}
		}
		return n
	}
	g := disk.New(h.store, h.bus, h.cfg.DataDir, nil)
	g.Free = func(p string) (free, total uint64, err error) {
		if p == h.cfg.DataDir {
			// Full until nothing is left to move.
			return map[bool]uint64{true: 242 << 20, false: 20 << 30}[left() > 0], 37 << 30, nil
		}
		return 55 << 30, 99 << 30, nil
	}
	if err := g.Configure(ctx, core.DiskSettings{WarnGB: 2, StopGB: 1}); err != nil {
		t.Fatal(err)
	}
	room := diskroom.New(diskroom.Deps{Guard: g, Disks: h.m.disks, Projects: roomProjects{h.projects}, Sessions: h.m, KV: h.store, DataDir: h.cfg.DataDir,
		WhileArtifactsRest: func(do func() error) error { return do() }, Same: func(string, string) bool { return false }})
	g.Places, g.Doing = room.Places, room.Doing
	run, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() { defer close(ended); room.Run(run) }()
	defer func() { stop(); <-ended }()

	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: %+v", what, room.Work())
			}
		}
	}
	// What nobody works with goes at once, without waiting for the other.
	until("the sessions at rest", func() bool { return left() == 2 })
	until("the copy of the one at work", func() bool {
		return slices.ContainsFunc(room.Work(), func(w core.DiskWork) bool {
			return w.SessionID == works.ID && w.State == core.DiskWorkWaiting && w.Detail != ""
		})
	})
	if s, _ := h.m.Get(ctx, works.ID); s.State != core.SessionWaiting {
		t.Errorf("the session at work is %s", s.State)
	}
	if st, _ := g.Status(ctx); !strings.Contains(st.Doing, "between two turns") {
		t.Errorf("what is said about the disk: %q", st.Doing)
	}
	if u, err := room.Usage(ctx, false); err != nil || len(u.Disks) != 2 || len(u.Disks[1].Projects) != 1 || u.Disks[1].Projects[0].Sessions[0].Bytes < 6<<20 {
		t.Errorf("%+v, %v", u.Disks, err)
	}
	// Its turn ends: it moves, and then gets the message that waits.
	h.socket.setAsking(false)
	h.inbox.answer(asked, true)
	h.marker("", "go")
	h.waitEvent(works.ID, 0, core.EventAssistant, "second turn over")
	h.waitState(works.ID, core.SessionIdle)
	if n := h.count(works.ID, core.EventAssistant, "output: end"); n != 1 {
		t.Errorf("the second turn saw the work of the first %d times\n%s", n, h.dump(works.ID))
	}
	until("the session at work", func() bool { return left() == 0 })
	for _, d := range dirs() {
		if !h.isLink(d) {
			t.Errorf("%s is no link", d)
		}
	}
	for _, id := range []string{rest.ID, works.ID, closed.ID} {
		if fi, err := os.Stat(filepath.Join(h.base(id), "home", "big")); err != nil || fi.Size() != 6<<20 {
			t.Error(id, err)
		}
	}
	// Those at rest and the closed one go on from the other disk.
	for _, id := range []string{rest.ID, closed.ID} {
		h.send(id, "sh:cat_main.go say:goes_on")
		h.waitEvent(id, 0, core.EventAssistant, "goes on")
	}
	until("the end", func() bool {
		return !slices.ContainsFunc(room.Work(), func(w core.DiskWork) bool { return w.EndedAt.IsZero() })
	})
	for _, w := range room.Work() {
		if w.State != core.DiskWorkDone || w.FreedBytes == 0 {
			t.Errorf("%+v", w)
		}
	}
	for _, dir := range []string{h.cfg.SessionsDir(), filepath.Join(h.root, "projects", "p1")} {
		if l, _ := filepath.Glob(filepath.Join(dir, ".moved-*")); len(l) > 0 {
			t.Errorf("left: %v", l)
		}
	}
}

// No disk is short, but one is much fuller: things move once nobody works.
func TestEvenOut(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	rest := h.start(core.StartSession{Prompt: "say:rest"})
	h.waitState(rest.ID, core.SessionIdle)
	if err := os.WriteFile(filepath.Join(h.base(rest.ID), "home", "big"), make([]byte, 20<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(h.root, "markers", "go")
	works := h.start(core.StartSession{Prompt: "sh:until_[_-e_" + marker + "_];do_sleep_0.02;done say:over"})
	h.waitState(works.ID, core.SessionRunning)
	extra := h.addDisk()
	g := disk.New(h.store, h.bus, h.cfg.DataDir, nil)
	g.Free = func(p string) (free, total uint64, err error) {
		if p == h.cfg.DataDir {
			return 20 << 30, 37 << 30, nil
		}
		return 55 << 30, 99 << 30, nil
	}
	if err := g.Configure(ctx, core.DiskSettings{WarnGB: 2, StopGB: 1}); err != nil {
		t.Fatal(err)
	}
	room := diskroom.New(diskroom.Deps{Guard: g, Disks: h.m.disks, Projects: roomProjects{h.projects}, Sessions: h.m, KV: h.store, DataDir: h.cfg.DataDir,
		WhileArtifactsRest: func(do func() error) error { return do() }, Same: func(string, string) bool { return false }})
	g.Places = room.Places
	look := func(most time.Duration) {
		run, stop := context.WithTimeout(ctx, most)
		defer stop()
		ended := make(chan struct{})
		go func() { defer close(ended); room.Run(run) }()
		for h.m.disks.On(h.base(rest.ID)) != extra && run.Err() == nil {
			time.Sleep(20 * time.Millisecond)
		}
		stop()
		<-ended
	}
	look(time.Second)
	if h.isLink(h.base(rest.ID)) {
		t.Fatal("moved while a session works")
	}
	h.marker("", "go")
	h.waitState(works.ID, core.SessionIdle)
	look(20 * time.Second)
	if h.m.disks.On(h.base(rest.ID)) != extra {
		t.Errorf("not moved: %+v", room.Work())
	}
	h.send(rest.ID, "say:goes_on")
	h.waitEvent(rest.ID, 0, core.EventAssistant, "goes on")
}

// Files of a session are deleted on request, unsaved work only with a yes.
func TestDeleteFiles(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:hello"})
	h.waitState(s.ID, core.SessionIdle)
	h.projects.mu.Lock()
	h.projects.unsaved[s.ID] = true
	h.projects.mu.Unlock()
	if err := h.m.DeleteFiles(ctx, s.ID, false); err == nil || !strings.Contains(err.Error(), "2 unpushed commits") {
		t.Fatalf("not refused: %v", err)
	}
	if now, _ := h.m.Get(ctx, s.ID); now.State != core.SessionIdle {
		t.Errorf("it was closed although nothing was deleted: %s", now.State)
	}
	if err := h.m.DeleteFiles(ctx, s.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{h.base(s.ID), h.projects.dir(s.ID)} {
		if _, err := os.Lstat(d); err == nil {
			t.Errorf("%s is still there", d)
		}
	}
	h.send(s.ID, "say:again") // the conversation stays and can go on
	h.waitEvent(s.ID, 0, core.EventAssistant, "again")
}

// A project at work gets new caches; the old ones go with the last process
// that uses them, and no process sees both.
func TestRenewCaches(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	a := h.start(core.StartSession{Prompt: "say:a"})
	h.waitState(a.ID, core.SessionIdle)
	old := h.m.projectCache("p1")
	r := h.m.lookup(a.ID)
	h.m.countProcess("other", filepath.Base(old), 1) // a session in a turn
	h.m.RenewCaches("", "", true)
	if h.m.projectCache("p1") == old {
		t.Fatal("the caches are the same")
	}
	h.send(a.ID, "say:b")
	h.waitEvent(a.ID, 0, core.EventAssistant, "b")
	if r.cacheDir() == old {
		t.Error("the next turn uses the old caches")
	}
	h.m.sweepCaches(ctx, 7)
	if _, err := os.Stat(old); err != nil {
		t.Error("deleted under a process that uses them")
	}
	h.m.countProcess("other", filepath.Base(old), -1)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(old); err != nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the old caches stay")
		}
	}
	name := h.m.currentCache("p1")
	h.shutdown(h.m)
	h.open()
	if h.m.currentCache("p1") != name {
		t.Error("after a restart others are current")
	}
}
