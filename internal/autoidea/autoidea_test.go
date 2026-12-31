package autoidea

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

var t0 = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func TestSpare(t *testing.T) {
	const reserve = 40
	for _, c := range []struct {
		name string
		u    core.Usage
		ok   bool
		at   time.Time
	}{
		{"nothing used", core.Usage{}, true, time.Time{}},
		{"unknown counts as half used", core.Usage{WindowPercent: -1, WeeklyPercent: -1}, true, time.Time{}},
		{"a limit the plan lacks does not count", core.Usage{WindowPercent: 5, WeeklyPercent: -1, NoWeekly: true, WeeklyResets: t0.Add(time.Hour)}, true, time.Time{}},
		{"reserve reached, reset unknown", core.Usage{WindowPercent: 70}, false, time.Time{}},
		{"early in the window the reserve is whole", core.Usage{WindowPercent: 70, WindowResets: t0.Add(5 * time.Hour)}, false, t0.Add(75 * time.Minute)},
		{"later the same use is fine", core.Usage{WindowPercent: 70, WindowResets: t0.Add(3 * time.Hour)}, true, time.Time{}},
		{"almost empty waits for the reset", core.Usage{WindowPercent: 97, WindowResets: t0.Add(time.Minute)}, false, t0.Add(time.Minute)},
		{"window over", core.Usage{WindowPercent: 100, WindowResets: t0.Add(-time.Minute)}, true, time.Time{}},
		{"the week counts too", core.Usage{WeeklyPercent: 80, WeeklyResets: t0.Add(7 * 24 * time.Hour)}, false, t0.Add(84 * time.Hour)},
		{"the later of both", core.Usage{WindowPercent: 97, WindowResets: t0.Add(time.Hour), WeeklyPercent: 97, WeeklyResets: t0.Add(48 * time.Hour)}, false, t0.Add(48 * time.Hour)},
		{"hard limit", core.Usage{LimitedUntil: t0.Add(time.Hour)}, false, t0.Add(time.Hour)},
	} {
		ok, at := spare(c.u, reserve, t0)
		if ok != c.ok || at.Sub(c.at).Abs() > time.Second {
			t.Errorf("%s: %v %v, want %v %v", c.name, ok, at, c.ok, c.at)
		}
		// The moment it names must be right: with nothing used meanwhile
		// there is allowance to spare then, and not a minute before.
		if !ok && !at.IsZero() {
			if later, _ := spare(c.u, reserve, at.Add(time.Second)); !later {
				t.Errorf("%s: still nothing to spare at %v", c.name, at)
			}
			if early, _ := spare(c.u, reserve, at.Add(-time.Second)); early {
				t.Errorf("%s: something to spare before %v", c.name, at)
			}
		}
	}
	if ok, _ := spare(core.Usage{WindowPercent: 94}, 0, t0); !ok {
		t.Error("without a reserve everything but the last bit may be used")
	}
}

// world is every collaborator at once.
type world struct {
	kv       map[string][]byte
	ideas    []core.Idea // newest first
	claimed  map[string]bool
	inEdit   map[string]bool
	projects []core.Project
	accounts []core.Account
	sessions []core.Session
	starts   []core.StartSession
	actors   []string
	sent     []string
	checks   []string
	files    map[string]bool
	denied   map[string]bool // "user kind id"
	// continuing are the sessions about to continue after a restart.
	continuing map[string]bool
	events     map[string][]core.Event

	nodes []core.Node

	unfinished map[string]core.IdeaStage // of the ideas others wait for; finished if absent
	merges     int

	startErr, assignErr error
	onCheck             func()
}

func (w *world) KVGet(_ context.Context, _, key string) ([]byte, error) {
	if b, ok := w.kv[key]; ok {
		return b, nil
	}
	return nil, core.ErrNotFound
}
func (w *world) KVPut(_ context.Context, _, key string, v []byte) error { w.kv[key] = v; return nil }

func (w *world) Ideas(context.Context, string, bool) ([]core.Idea, error) {
	return append([]core.Idea(nil), w.ideas...), nil
}
func (w *world) ClaimIdea(_ context.Context, id string) (core.Idea, func(), error) {
	for _, i := range w.ideas {
		if i.ID == id {
			if w.claimed[id] || i.SessionID != "" {
				return core.Idea{}, nil, core.ErrConflict
			}
			w.claimed[id] = true
			return i, func() { delete(w.claimed, id) }, nil
		}
	}
	return core.Idea{}, nil, core.ErrNotFound
}
func (w *world) AssignIdeaAuto(_ context.Context, id, session string) error {
	if w.assignErr != nil {
		return w.assignErr
	}
	for k := range w.ideas {
		if w.ideas[k].ID == id {
			w.ideas[k].SessionID, w.ideas[k].Auto = session, true
		}
	}
	return nil
}
func (w *world) Ahead(context.Context) (map[string][]core.IdeaAhead, error) {
	out := map[string][]core.IdeaAhead{}
	for _, i := range w.ideas {
		for _, id := range i.After {
			for _, first := range w.ideas {
				if first.ID == id && w.unfinished[id] != "" && i.SessionID == "" {
					out[i.ID] = append(out[i.ID], core.IdeaAhead{Idea: first, Stage: w.unfinished[id]})
				}
			}
		}
	}
	return out, nil
}
func (w *world) NoteMerged(context.Context) error { w.merges++; return nil }

func (w *world) IdeaInEdit(id string) bool                      { return w.inEdit[id] }
func (w *world) IdeaHasFiles(_ context.Context, id string) bool { return w.files[id] }
func (w *world) AddIdeaFiles(_ context.Context, session, id, text string) string {
	return "[files in " + session + "] " + text
}

func (w *world) MayUse(_ context.Context, user, kind, id string) bool {
	return !w.denied[user+" "+kind+" "+id]
}
func (w *world) SessionActor(context.Context, string) string       { return "" }
func (w *world) SessionWriters(context.Context, string) []string   { return nil }
func (w *world) WroteTo(context.Context, string, []string) error   { return nil }
func (w *world) BindSession(context.Context, string, string) error { return nil }
func (w *world) Own(context.Context, string, string, string) error { return nil }

type projects struct{ *world }

func (p projects) List(context.Context) ([]core.Project, error) { return p.projects, nil }

type accounts struct{ *world }

func (a accounts) List(context.Context) ([]core.Account, error) { return a.accounts, nil }

type nodes struct{ *world }

func (n nodes) List(context.Context) ([]core.Node, error) { return n.nodes, nil }

type sessions struct{ *world }

func (s sessions) List(context.Context, string) ([]core.Session, error) { return s.sessions, nil }
func (s sessions) Start(ctx context.Context, in core.StartSession) (core.Session, error) {
	if s.startErr != nil {
		return core.Session{}, s.startErr
	}
	s.starts = append(s.starts, in)
	s.actors = append(s.actors, core.Actor(ctx))
	x := core.Session{ID: "s" + string(rune('0'+len(s.starts))), AccountID: in.AccountID, ProjectID: in.ProjectID, Title: in.Title, Branch: "work/x", State: core.SessionRunning}
	s.sessions = append(s.sessions, x)
	return x, nil
}
func (s sessions) Send(_ context.Context, id, text string) error {
	s.sent = append(s.sent, id+": "+text)
	return nil
}
func (s sessions) Events(_ context.Context, id string, _ int64, _ int) ([]core.Event, error) {
	return s.events[id], nil
}
func (s sessions) Continuing(id string) bool { return s.continuing[id] }
func (s sessions) CheckAccount(_ context.Context, id string) (core.Account, error) {
	s.checks = append(s.checks, id)
	if s.onCheck != nil {
		s.onCheck()
	}
	return core.Account{}, nil
}

func setup(t *testing.T) (*world, *Service, *time.Time) {
	t.Helper()
	w := &world{kv: map[string][]byte{}, claimed: map[string]bool{}, files: map[string]bool{}, denied: map[string]bool{},
		projects: []core.Project{{ID: "p1"}, {ID: "px", DefaultAgent: core.AgentCodex}, {ID: "pg", DefaultAgent: core.AgentAntigravity}},
		accounts: []core.Account{{ID: "a1", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0}}},
	}
	s := New(Deps{Store: w, Ideas: w, Projects: projects{w}, Accounts: accounts{w}, Sessions: sessions{w}, Nodes: nodes{w}, Access: w, Files: w,
		MayDrive: func(_ context.Context, user string) error {
			if user == "undrivable" {
				return errors.New("no sandbox")
			}
			return nil
		}})
	now := t0
	s.now = func() time.Time { return now }
	s.hostMemory = func() (uint64, bool) { return 0, false }
	if err := s.Configure(t.Context(), core.AutoIdeaSettings{Enabled: true, WaitMinutes: 60, MaxParallel: 1, ReservePercent: 30}); err != nil {
		t.Fatal(err)
	}
	return w, s, &now
}

func old(id, project string) core.Idea {
	return core.Idea{ID: id, ProjectID: project, Text: "build " + id, CreatedAt: t0.Add(-2 * time.Hour)}
}

func states(t *testing.T, s *Service) map[string]core.AutoIdea {
	t.Helper()
	st, err := s.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]core.AutoIdea{}
	for _, i := range st.Ideas {
		m[i.IdeaID] = i
	}
	return m
}

func step(t *testing.T, s *Service) {
	t.Helper()
	if err := s.step(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestNothingStartsOnAFullDisk(t *testing.T) {
	w, s, _ := setup(t)
	full := true
	s.deps.DiskFull = func(context.Context) error {
		if full {
			return core.ErrNoSpace
		}
		return nil
	}
	w.ideas = []core.Idea{old("i1", "p1")}
	step(t, s)
	if got := states(t, s)["i1"]; len(w.starts) != 0 || got.State != core.AutoIdeaCapacity || !strings.Contains(got.Reason, "disk") {
		t.Fatalf("starts %v, %+v", w.starts, got)
	}
	full = false
	step(t, s)
	if len(w.starts) != 1 {
		t.Fatal("it did not start once there was room")
	}
}

func TestOffByDefault(t *testing.T) {
	w, s, _ := setup(t)
	clear(w.kv)
	w.ideas = []core.Idea{old("i1", "p1")}
	step(t, s)
	st, err := s.Status(t.Context())
	if err != nil || st.Settings != core.DefaultAutoIdeaSettings || len(st.Ideas) != 0 || len(w.starts) != 0 {
		t.Fatalf("%+v %v, starts %v", st, err, w.starts)
	}
}

func TestStartsOldestFirstOneAtATime(t *testing.T) {
	w, s, now := setup(t)
	second, first := old("i2", "p1"), old("i1", "p1")
	first.UserID = "u1"
	fresh := core.Idea{ID: "i3", ProjectID: "p1", Text: "x", CreatedAt: t0}
	w.ideas = []core.Idea{fresh, second, first}
	step(t, s)
	if len(w.starts) != 1 || !strings.HasPrefix(w.starts[0].Prompt, "build i1\n") || w.starts[0].Title != "build i1" ||
		w.starts[0].AccountID != "a1" || w.actors[0] != "u1" || !w.ideas[2].Auto || w.ideas[2].SessionID != "s1" {
		t.Fatalf("starts %+v actors %v ideas %+v", w.starts, w.actors, w.ideas)
	}
	step(t, s)
	m := states(t, s)
	if len(w.starts) != 1 || m["i2"].State != core.AutoIdeaQueued || m["i3"].State != core.AutoIdeaResting || !m["i3"].At.Equal(t0.Add(time.Hour)) {
		t.Fatalf("while one works: starts %d, %+v", len(w.starts), m)
	}
	// Waiting for the limit to lift, the first one does not work.
	w.sessions[0].State = core.SessionLimited
	*now = now.Add(time.Minute)
	step(t, s)
	if len(w.starts) != 2 || w.starts[1].Title != "build i2" {
		t.Fatalf("the place was free: %+v", w.starts)
	}
}

func TestWhatKeepsAnIdea(t *testing.T) {
	w, s, _ := setup(t)
	held := old("held", "p1")
	held.Hold = true
	foreign, undrivable := old("foreign", "p1"), old("undrivable", "p1")
	foreign.UserID, undrivable.UserID = "u2", "undrivable"
	w.denied["u2 project p1"] = true
	w.projects = append(w.projects, core.Project{ID: "gone", Archived: true})
	w.projects[2].StandIn = core.StandInOff
	w.ideas = []core.Idea{held, old("unsorted", ""), old("archived", "gone"), old("google", "pg"), old("codex", "px"), foreign, undrivable}
	step(t, s)
	if len(w.starts) != 0 {
		t.Fatalf("started %+v", w.starts)
	}
	m := states(t, s)
	for id, want := range map[string]core.AutoIdeaState{
		"held": core.AutoIdeaHeld, "unsorted": core.AutoIdeaUnsorted, "archived": core.AutoIdeaBlocked, "google": core.AutoIdeaBlocked,
		"codex": core.AutoIdeaCapacity, "foreign": core.AutoIdeaBlocked, "undrivable": core.AutoIdeaBlocked,
	} {
		if m[id].State != want || (id != "held" && m[id].Reason == "") {
			t.Errorf("%s: %+v, want %s", id, m[id], want)
		}
	}
}

func TestNothingStartsWhileItIsEdited(t *testing.T) {
	w, s, _ := setup(t)
	w.ideas = []core.Idea{old("i1", "p1")}
	w.inEdit = map[string]bool{"i1": true}
	step(t, s)
	if m := states(t, s); len(w.starts) != 0 || m["i1"].State != core.AutoIdeaEditing {
		t.Fatalf("started %+v, %+v", w.starts, m)
	}
	w.ideas[0].Text = "build it better"
	w.inEdit = nil
	step(t, s)
	if len(w.starts) != 1 || !strings.HasPrefix(w.starts[0].Prompt, "build it better\n") {
		t.Errorf("after the edit: %+v", w.starts)
	}
}

func TestAccountChoice(t *testing.T) {
	w, s, _ := setup(t)
	w.accounts = []core.Account{
		{ID: "busy", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0, WindowPercent: 60}},
		{ID: "free", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0, WindowPercent: 10}},
		{ID: "off", Provider: core.AgentClaude, Disabled: true},
		{ID: "out", Provider: core.AgentClaude, Info: core.AgentInfo{CheckedAt: t0}},
		{ID: "foreign", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0}},
	}
	w.denied["u1 account foreign"] = true
	i := old("i1", "p1")
	i.UserID = "u1"
	w.ideas = []core.Idea{i}
	step(t, s)
	if len(w.starts) != 1 || w.starts[0].AccountID != "free" {
		t.Fatalf("%+v", w.starts)
	}
	// A pinned project waits for its account and takes no other.
	w.sessions, w.projects[0].AccountID = nil, "busy"
	w.accounts[0].Usage.WindowPercent, w.accounts[0].Usage.WindowResets = 90, t0.Add(5*time.Hour)
	w.ideas = []core.Idea{old("i2", "p1")}
	step(t, s)
	if m := states(t, s); len(w.starts) != 1 || m["i2"].State != core.AutoIdeaCapacity || m["i2"].At.IsZero() {
		t.Fatalf("%+v %+v", w.starts, m)
	}
	// An isolated one takes only its own accounts.
	w.projects[0].AccountID, w.projects[0].Isolated, w.projects[0].Accounts = "", true, []string{"busy"}
	step(t, s)
	if m := states(t, s); len(w.starts) != 1 || m["i2"].State != core.AutoIdeaCapacity {
		t.Fatalf("%+v %+v", w.starts, m)
	}
	w.projects[0].Accounts = []string{"foreign", "free"}
	step(t, s)
	if len(w.starts) != 2 || w.starts[1].AccountID == "busy" {
		t.Fatalf("%+v", w.starts)
	}
}

func TestOldUsageIsReadBeforeAStart(t *testing.T) {
	w, s, now := setup(t)
	w.ideas = []core.Idea{old("i1", "p1")}
	*now = t0.Add(time.Hour)
	w.onCheck = func() { w.accounts[0].Usage = core.Usage{WindowPercent: 95, UpdatedAt: *now} }
	step(t, s)
	if len(w.checks) != 1 || len(w.starts) != 0 {
		t.Fatalf("checks %v, starts %v", w.checks, w.starts)
	}
	// An account that reports nothing is read once, and then used.
	w.accounts[0].Usage = core.Usage{WindowPercent: -1, WeeklyPercent: -1}
	w.onCheck = nil
	*now = now.Add(time.Hour)
	step(t, s)
	if len(w.checks) != 2 || len(w.starts) != 1 {
		t.Fatalf("checks %v, starts %v", w.checks, w.starts)
	}
}

func TestFailedStartBacksOffAndLetsOthersGo(t *testing.T) {
	w, s, now := setup(t)
	w.ideas = []core.Idea{old("i2", "p1"), old("i1", "p1")}
	w.startErr = errors.New("checkout: no space left")
	step(t, s)
	m := states(t, s)
	if m["i1"].State != core.AutoIdeaBlocked || !strings.Contains(m["i1"].Reason, "no space left") || !m["i1"].At.Equal(t0.Add(retryMin)) || len(w.claimed) != 0 {
		t.Fatalf("%+v, claimed %v", m["i1"], w.claimed)
	}
	w.startErr = nil
	step(t, s)
	if len(w.starts) != 1 || w.starts[0].Title != "build i2" {
		t.Fatalf("%+v", w.starts)
	}
	w.sessions = nil
	*now = now.Add(retryMin)
	step(t, s)
	if len(w.starts) != 2 || w.starts[1].Title != "build i1" {
		t.Fatalf("not tried again: %+v", w.starts)
	}
}

func TestUnstoredAssignmentDoesNotStartTwice(t *testing.T) {
	w, s, _ := setup(t)
	w.ideas = []core.Idea{old("i1", "p1")}
	w.assignErr = errors.New("disk full")
	if err := s.step(t.Context()); err == nil {
		t.Error("the error was swallowed")
	}
	w.sessions = nil
	step(t, s)
	if len(w.starts) != 1 {
		t.Fatalf("%d sessions for one idea", len(w.starts))
	}
}

func TestFilesComeWithTheText(t *testing.T) {
	w, s, _ := setup(t)
	w.ideas = []core.Idea{old("i1", "p1")}
	w.files["i1"] = true
	step(t, s)
	if len(w.starts) != 1 || w.starts[0].Prompt != "" || len(w.sent) != 1 || !strings.HasPrefix(w.sent[0], "s1: [files in s1] build i1") {
		t.Fatalf("%+v %v", w.starts, w.sent)
	}
}

func TestSettingsAreChecked(t *testing.T) {
	_, s, _ := setup(t)
	for _, bad := range []core.AutoIdeaSettings{{MaxParallel: -1}, {MaxParallel: 9}, {MaxParallel: 1, WaitMinutes: -1}, {MaxParallel: 1, ReservePercent: 95}} {
		if err := s.Configure(t.Context(), bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestContinuingSessionKeepsItsPlace(t *testing.T) {
	w, s, _ := setup(t)
	i1 := old("i1", "p1")
	i1.SessionID, i1.Auto = "s1", true
	w.ideas = []core.Idea{old("i2", "p1"), i1}
	w.sessions = []core.Session{{ID: "s1", ProjectID: "p1", State: core.SessionIdle, CreatedAt: t0.Add(-time.Hour)}}
	w.continuing = map[string]bool{"s1": true}
	step(t, s)
	if m := states(t, s); len(w.starts) != 0 || m["i2"].State != core.AutoIdeaQueued {
		t.Fatalf("a new session took the place: %+v, %+v", w.starts, m)
	}
	// It could not be continued: the place is free.
	w.continuing = nil
	step(t, s)
	if len(w.starts) != 1 {
		t.Fatalf("starts %+v", w.starts)
	}
}

// A session that waits for an answer gives its place away after a while: the
// user may be asleep.
func TestWaitingForAnAnswerFreesThePlace(t *testing.T) {
	x := core.Session{State: core.SessionWaiting, UpdatedAt: t0}
	if !x.Working(t0.Add(core.AnswerSoon-time.Second)) || x.Working(t0.Add(core.AnswerSoon)) {
		t.Error("the place must be kept for AnswerSoon and no longer")
	}
	x.State = core.SessionRunning
	if !x.Working(t0.Add(24 * time.Hour)) {
		t.Error("a running session lost its place")
	}
}

// What the user works on themselves needs its share of the account as well.
func TestOwnSessionsCountOnTheAccount(t *testing.T) {
	w, s, _ := setup(t)
	parallel(t, s, 0)
	w.nodes = []core.Node{machine("n1", 32, 128)}
	w.accounts = []core.Account{{ID: "a1", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0, WindowPercent: 60, WeeklyPercent: 10, WindowResets: t0.Add(4 * time.Hour)}}}
	w.ideas = []core.Idea{old("i1", "p1")}
	for _, id := range []string{"own1", "own2", "own3"} {
		w.sessions = append(w.sessions, core.Session{ID: id, ProjectID: "p2", AccountID: "a1", State: core.SessionRunning, CreatedAt: t0, UpdatedAt: t0})
	}
	step(t, s)
	if len(w.starts) != 0 {
		t.Fatalf("started beside three sessions of the user that need the rest: %+v", w.starts)
	}
	w.sessions = nil
	step(t, s)
	if len(w.starts) != 1 {
		t.Fatalf("starts without them: %+v, %+v", w.starts, states(t, s))
	}
}

func TestStartsByPriority(t *testing.T) {
	w, s, _ := setup(t)
	low, normal, high := old("i1", "p1"), old("i2", "p1"), old("i3", "p1")
	low.Priority, high.Priority = core.PriorityLow, core.PriorityHigh
	w.ideas = []core.Idea{high, normal, low} // as the store lists them
	for n, want := range []string{"build i3", "build i2", "build i1"} {
		step(t, s)
		if len(w.starts) != n+1 || w.starts[n].Title != want {
			t.Fatalf("start %d, want %q: %+v", n+1, want, w.starts)
		}
		w.sessions[n].State = core.SessionIdle
	}
}

func parallel(t *testing.T, s *Service, n int) {
	t.Helper()
	if err := s.Configure(t.Context(), core.AutoIdeaSettings{Enabled: true, MaxParallel: n, ReservePercent: 30}); err != nil {
		t.Fatal(err)
	}
}

// machine grants all of its threads and memory.
func machine(id string, threads int, gib uint64) core.Node {
	n := core.Node{ID: id, Online: true}
	n.Capabilities.CPU.Threads, n.Capabilities.MemoryBytes = threads, gib<<30
	n.Limits.Cores, n.Limits.MemoryBytes = float64(threads), gib<<30
	return n
}

func TestParallelWhileTheAllowanceCoversAll(t *testing.T) {
	w, s, _ := setup(t)
	parallel(t, s, 0)
	for _, p := range []string{"q1", "q2", "q3", "q4", "q5"} {
		w.projects = append(w.projects, core.Project{ID: p})
		w.ideas = append(w.ideas, old("i-"+p, p))
	}
	// 40 % are free, 30 % of them the user's: one more beside none, but not
	// beside one that still needs its share.
	w.accounts[0].Usage.WindowPercent = 60
	step(t, s)
	step(t, s)
	m := states(t, s)
	if len(w.starts) != 1 || m["i-q1"].State != core.AutoIdeaQueued || !strings.Contains(m["i-q1"].Reason, "allowance") {
		t.Fatalf("%d starts, %+v", len(w.starts), m)
	}
	// A second account takes the next two, with 55 and then 40 % to count on;
	// 25 % is too little for a third.
	w.accounts = append(w.accounts, core.Account{ID: "a2", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0, WindowPercent: 45}})
	for range 5 {
		step(t, s)
	}
	if len(w.starts) != 3 || w.starts[1].AccountID != "a2" || w.starts[2].AccountID != "a2" {
		t.Fatalf("%+v", w.starts)
	}
}

func TestExpect(t *testing.T) {
	over := t0.Add(-time.Minute)
	for _, c := range []struct {
		name     string
		in, want core.Usage
	}{
		{"known", core.Usage{WindowPercent: 10, WeeklyPercent: 99}, core.Usage{WindowPercent: 40, WeeklyPercent: 100}},
		{"unknown", core.Usage{WindowPercent: -1, WeeklyPercent: -1, NoWeekly: true}, core.Usage{WindowPercent: 80, WeeklyPercent: -1, NoWeekly: true}},
		{"window over", core.Usage{WindowPercent: 90, WindowResets: over}, core.Usage{WindowPercent: 30, WeeklyPercent: 6}},
	} {
		if c.want.WeeklyPercent == 0 {
			c.want.WeeklyPercent = 6
		}
		if got := expect(core.Account{Usage: c.in}, 2, t0); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
		if got := expect(core.Account{Usage: c.in}, 0, t0); !reflect.DeepEqual(got, c.in) {
			t.Errorf("%s: changed for nobody: %+v", c.name, got)
		}
	}
}

func TestParallelNeedsRoom(t *testing.T) {
	full, paused, battery, off, refuses := machine("n1", 8, 32), machine("n2", 8, 32), machine("n3", 8, 32), machine("n4", 8, 32), machine("n5", 8, 32)
	full.Load.CPUPercent = 90
	paused.Limits.Paused = true
	battery.Load.OnBattery = true
	off.Online = false
	refuses.Capabilities.IsolationLevel, refuses.Capabilities.JobsRefused = "standard", "no podman"
	small := machine("n6", 8, 3)
	host := func(b uint64) func() (uint64, bool) { return func() (uint64, bool) { return b, true } }
	for _, c := range []struct {
		name  string
		nodes []core.Node
		host  func() (uint64, bool)
		want  int
	}{
		{"no machines at all", nil, host(8 << 30), 3},
		{"only one that refuses jobs", []core.Node{refuses}, host(8 << 30), 3},
		{"control plane full", nil, host(1 << 30), 1},
		{"an idle machine", []core.Node{machine("n", 8, 32)}, host(8 << 30), 3},
		{"room for two", []core.Node{machine("n", 5, 32)}, host(8 << 30), 2},
		{"none that can take work", []core.Node{full, paused, battery, off}, host(8 << 30), 1},
		{"too little memory", []core.Node{small}, host(8 << 30), 1},
	} {
		w, s, _ := setup(t)
		parallel(t, s, 0)
		s.hostMemory = c.host
		w.nodes = c.nodes
		w.ideas = []core.Idea{old("i3", "p1"), old("i2", "p1"), old("i1", "p1")}
		for range 4 {
			step(t, s)
		}
		if len(w.starts) != c.want {
			t.Errorf("%s: %d work at once, want %d: %+v", c.name, len(w.starts), c.want, states(t, s))
		}
	}
	// A machine the user may not use is no room for them.
	w, s, _ := setup(t)
	parallel(t, s, 0)
	w.nodes = []core.Node{full, machine("foreign", 32, 64)}
	w.denied["u1 node foreign"] = true
	for _, id := range []string{"i2", "i1"} {
		i := old(id, "p1")
		i.UserID = "u1"
		w.ideas = append(w.ideas, i)
	}
	step(t, s)
	step(t, s)
	if len(w.starts) != 1 {
		t.Errorf("started on somebody else's machine: %+v", w.starts)
	}
}

func TestParallelPrefersOtherProjects(t *testing.T) {
	w, s, _ := setup(t)
	parallel(t, s, 0)
	w.projects = append(w.projects, core.Project{ID: "p2"})
	w.ideas = []core.Idea{old("other", "p2"), old("i5", "p1"), old("i4", "p1"), old("i3", "p1"), old("i2", "p1"), old("i1", "p1")}
	w.accounts = append(w.accounts, core.Account{ID: "a2", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0}})
	for range 7 {
		step(t, s)
	}
	var got []string
	for _, x := range w.starts {
		got = append(got, strings.TrimPrefix(x.Title, "build "))
	}
	if strings.Join(got, " ") != "i1 other i2 i3" {
		t.Fatalf("started %v", got)
	}
	if m := states(t, s); m["i4"].State != core.AutoIdeaQueued || !strings.Contains(m["i4"].Reason, "3 are being worked on") {
		t.Errorf("%+v", m["i4"])
	}
	// Who joins others in a project hears about them, nobody else does.
	for n, want := range []bool{false, false, true, true} {
		if got := strings.Contains(w.starts[n].Prompt, `"build i1" on work/x`); got != want {
			t.Errorf("start %d told about i1: %v", n, got)
		}
	}
}

func TestFixedNumberIsTheMost(t *testing.T) {
	w, s, _ := setup(t)
	parallel(t, s, 2)
	w.ideas = []core.Idea{old("i3", "p1"), old("i2", "p1"), old("i1", "p1")}
	for range 4 {
		step(t, s)
	}
	if len(w.starts) != 2 {
		t.Fatalf("%+v", w.starts)
	}
}

func TestOldDefaultBecomesAutomatic(t *testing.T) {
	w, s, _ := setup(t)
	for stored, want := range map[string]int{
		`{"enabled":true,"max_parallel":1}`:             0,
		`{"enabled":true,"max_parallel":3}`:             3,
		`{"version":2,"enabled":true,"max_parallel":1}`: 1,
	} {
		w.kv[kvSettings] = []byte(stored)
		if set, err := s.settings(t.Context()); err != nil || set.MaxParallel != want || !set.Enabled {
			t.Errorf("%s: %+v %v", stored, set, err)
		}
	}
}

// What the account's owner keeps free is not spent, not even right before
// the reset, when the reserve is gone.
func TestKeptHeadroom(t *testing.T) {
	w, s, _ := setup(t)
	w.ideas = []core.Idea{old("i1", "p1")}
	w.accounts[0].Headroom = 40
	w.accounts[0].Usage = core.Usage{WindowPercent: 60, WindowResets: t0.Add(time.Minute), WeeklyPercent: 0, UpdatedAt: t0}
	step(t, s)
	if len(w.starts) != 0 {
		t.Fatalf("started on what is kept free: %+v", w.starts)
	}
	w.accounts[0].Usage.WindowPercent = 50
	step(t, s)
	if len(w.starts) != 1 {
		t.Fatalf("%d starts with 10 %% to spend", len(w.starts))
	}
}

func TestIdeaWithFilesIsDeliveredAfterAShutdown(t *testing.T) {
	w, s, _ := setup(t)
	w.events = map[string][]core.Event{"has": {{Kind: core.EventUser}}}
	for _, id := range []string{"lost", "failed", "has", "aged", "plain", "manual"} {
		i := old(id, "p1")
		i.SessionID, i.Auto = id, id != "manual"
		w.ideas = append(w.ideas, i)
		w.files[id] = id != "plain"
		x := core.Session{ID: id, ProjectID: "p1", State: core.SessionIdle, CreatedAt: t0.Add(-time.Minute)}
		if id == "failed" {
			x.State = core.SessionFailed
		}
		if id == "aged" {
			x.CreatedAt = t0.Add(-2 * deliverMaxAge)
		}
		w.sessions = append(w.sessions, x)
	}
	if err := s.deliver(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(w.sent) != 2 || !strings.HasPrefix(w.sent[0], "lost: [files in lost] build lost\n") || !strings.HasPrefix(w.sent[1], "failed: ") {
		t.Fatalf("sent %q", w.sent)
	}
}

// Ideas go by what is really left too, not by percentage.
func TestIdeasPreferTheLargePlans(t *testing.T) {
	w, s, _ := setup(t)
	pro := core.Account{ID: "pro", Provider: core.AgentClaude, Info: core.AgentInfo{Plan: "pro"}, Usage: core.Usage{UpdatedAt: t0, WindowPercent: 10, WeeklyPercent: 10}}
	ultra := func(id string, used float64) core.Account {
		return core.Account{ID: id, Provider: core.AgentClaude, Info: core.AgentInfo{Plan: "ultra"}, Usage: core.Usage{UpdatedAt: t0, WindowPercent: -1, NoWindow: true, WeeklyPercent: used}}
	}
	w.accounts = []core.Account{pro, ultra("u1", 20), ultra("u2", 25)}
	w.ideas = []core.Idea{old("i1", "p1")}
	step(t, s)
	if len(w.starts) != 1 || w.starts[0].AccountID != "u1" || w.starts[0].AccountWhy != "most left" {
		t.Fatalf("%+v", w.starts)
	}
	// A session of the user's own at work on u1 sends the next idea to u2.
	w.sessions = []core.Session{{ID: "mine", ProjectID: "p1", AccountID: "u1", State: core.SessionRunning}}
	w.ideas = []core.Idea{old("i2", "p1")}
	step(t, s)
	if len(w.starts) != 2 || w.starts[1].AccountID != "u2" {
		t.Fatalf("%+v", w.starts)
	}
	// Without allowance to spare on the Ultras the Pro takes it.
	w.sessions = nil
	w.accounts = []core.Account{pro, ultra("u1", 90), ultra("u2", 95)}
	w.ideas = []core.Idea{old("i3", "p1")}
	step(t, s)
	if len(w.starts) != 3 || w.starts[2].AccountID != "pro" {
		t.Fatalf("%+v", w.starts)
	}
}

func TestIdeasUseWhatWouldBeLost(t *testing.T) {
	acc := func(id, plan string, week float64, weekIn time.Duration, window float64, windowIn time.Duration) core.Account {
		u := core.Usage{UpdatedAt: t0, WeeklyPercent: week, WeeklyResets: t0.Add(weekIn), WindowPercent: window, WindowResets: t0.Add(windowIn)}
		if windowIn == 0 {
			u.WindowPercent, u.WindowResets, u.NoWindow = -1, time.Time{}, true
		}
		return core.Account{ID: id, Provider: core.AgentClaude, Info: core.AgentInfo{Plan: plan}, Usage: u}
	}
	const day = 24 * time.Hour
	for name, c := range map[string]struct {
		accounts []core.Account
		want     string
	}{
		"the week that ends first":         {[]core.Account{acc("a", "ultra", 27, 5*day, 0, 0), acc("b", "ultra", 44, day, 0, 0)}, "b"},
		"equal weeks: the most left":       {[]core.Account{acc("a", "ultra", 27, 5*day, 0, 0), acc("b", "ultra", 44, 5*day, 0, 0)}, "a"},
		"too little for an idea":           {[]core.Account{acc("a", "ultra", 27, 5*day, 0, 0), acc("b", "ultra", 90, 2*time.Hour, 0, 0)}, "a"},
		"a small plan is not worth it":     {[]core.Account{acc("a", "ultra", 27, 5*day, 0, 0), acc("b", "pro", 27, 3*time.Hour, 0, time.Hour)}, "a"},
		"the window that ends first":       {[]core.Account{acc("a", "pro", 30, 4*day, 10, 270*time.Minute), acc("b", "pro", 30, 4*day, 50, 20*time.Minute)}, "b"},
		"the week counts before a window":  {[]core.Account{acc("a", "pro", 30, day, 10, 4*time.Hour), acc("b", "pro", 30, 6*day, 50, 20*time.Minute)}, "a"},
		"nearly used up window, week soon": {[]core.Account{acc("a", "pro", 30, 5*day, 0, 4*time.Hour), acc("b", "pro", 30, day, 90, 4*time.Hour)}, "a"},
	} {
		w, s, _ := setup(t)
		w.accounts = c.accounts
		w.ideas = []core.Idea{old("i1", "p1")}
		step(t, s)
		if len(w.starts) != 1 || w.starts[0].AccountID != c.want {
			t.Errorf("%s: %+v", name, w.starts)
		}
	}
}

// Google supports no work that starts by itself: a Claude or Codex account
// does it in a project whose agent is Antigravity, unless the project says no.
func TestAnotherAgentStandsIn(t *testing.T) {
	w, s, _ := setup(t)
	project := &w.projects[2]
	w.accounts = []core.Account{
		{ID: "g1", Provider: core.AgentAntigravity, Usage: core.Usage{UpdatedAt: t0}},
		{ID: "a1", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0, WindowPercent: 40}},
		{ID: "x1", Provider: core.AgentCodex, Usage: core.Usage{UpdatedAt: t0, WindowPercent: 10}},
	}
	project.AccountID = "g1"
	w.ideas = []core.Idea{old("i1", "pg")}
	if got := states(t, s)["i1"]; got.State != core.AutoIdeaNext || !strings.HasPrefix(got.StandIn, "with Claude or Codex, because the provider of Antigravity") {
		t.Fatalf("%+v", got)
	}

	blocked := func(want string) {
		t.Helper()
		step(t, s)
		if got := states(t, s)["i1"]; len(w.starts) != 0 || got.State != core.AutoIdeaBlocked || !strings.Contains(got.Reason, want) || got.StandIn != "" {
			t.Errorf("starts %+v, %+v, want %q", w.starts, got, want)
		}
	}
	project.StandIn = core.StandInOff
	blocked("“Work that starts by itself”")
	project.StandIn, project.Isolated, project.Accounts = core.StandInAuto, true, []string{"g1"}
	blocked("under Isolation")
	project.StandIn, project.Accounts = "claude", []string{"g1", "x1"}
	blocked("a Claude account could do it")

	project.Accounts = []string{"g1", "a1", "x1"}
	step(t, s)
	if len(w.starts) != 1 || w.starts[0].AccountID != "a1" || w.starts[0].Agent != core.AgentClaude || !strings.Contains(w.starts[0].AccountWhy, "it stands in, because the provider of Antigravity") {
		t.Fatalf("%+v", w.starts)
	}
	project.StandIn, w.sessions = "", nil
	w.ideas = []core.Idea{old("i2", "pg")}
	step(t, s)
	if len(w.starts) != 2 || w.starts[1].AccountID != "x1" || w.starts[1].Agent != core.AgentCodex {
		t.Fatalf("the one with the most left: %+v", w.starts)
	}
}

// The same work is a larger share of a smaller plan, and a used-up model of
// the ideas' sessions keeps them off the account.
func TestIdeasByPlanAndModel(t *testing.T) {
	for plan, want := range map[string][2]float64{"pro": {75, 15}, "max": {15, 3}, "ultra": {7.5, 1.5}, "": {15, 3}} {
		if w, k := perSession(core.Account{Provider: core.AgentClaude, Info: core.AgentInfo{Plan: plan}}); w != want[0] || k != want[1] {
			t.Errorf("%q: %v and %v, want %v", plan, w, k, want)
		}
	}
	started := func(plan string) int {
		w, s, _ := setup(t)
		parallel(t, s, 0)
		w.projects = append(w.projects, core.Project{ID: "p2"})
		w.accounts = []core.Account{{ID: "a", Provider: core.AgentClaude, Info: core.AgentInfo{Plan: plan}, Usage: core.Usage{UpdatedAt: t0, WindowPercent: 5, WeeklyPercent: 5}}}
		w.ideas = []core.Idea{old("i4", "p2"), old("i3", "p1"), old("i2", "p1"), old("i1", "p1")}
		for range 4 {
			step(t, s)
		}
		return len(w.starts)
	}
	if pro, large := started("pro"), started("max"); pro != 1 || large <= pro {
		t.Errorf("%d started on Pro and %d on Max", pro, large)
	}

	w, s, _ := setup(t)
	s.deps.Models = map[string]string{"claude": "claude-opus-5-6"}
	w.accounts = []core.Account{
		{ID: "a", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0, Models: []core.ModelLimit{{Name: "Opus", Models: []string{"opus"}, WindowPercent: -1, NoWindow: true, WeeklyPercent: 100, WeeklyResets: t0.Add(50 * time.Hour)}}}},
		{ID: "b", Provider: core.AgentClaude, Usage: core.Usage{UpdatedAt: t0, WeeklyPercent: 30, WindowPercent: 30}},
	}
	w.ideas = []core.Idea{old("i1", "p1")}
	step(t, s)
	if len(w.starts) != 1 || w.starts[0].AccountID != "b" {
		t.Errorf("%+v", w.starts)
	}
}

// What an idea waits for goes first, however urgent the idea is, and then as
// early as the idea itself would.
func TestIdeasThatWaitForOthers(t *testing.T) {
	w, s, _ := setup(t)
	first, second, other := old("first", "p1"), old("second", "p1"), old("other", "p1")
	first.Priority, second.Priority = core.PriorityLow, core.PriorityHigh
	second.After = []string{"first"}
	w.ideas = []core.Idea{first, second, other}
	w.unfinished = map[string]core.IdeaStage{"first": core.IdeaNotStarted}
	if got := states(t, s); got["second"].State != core.AutoIdeaAfter || got["second"].Reason != "“build first” comes first and has not been started" || got["first"].State != core.AutoIdeaNext {
		t.Fatalf("%+v", got)
	}
	step(t, s)
	if len(w.starts) != 1 || w.starts[0].IdeaID != "first" {
		t.Fatalf("started %+v", w.starts)
	}
	for _, stage := range []core.IdeaStage{core.IdeaWorking, core.IdeaStopped, core.IdeaPullRequest} {
		w.unfinished["first"] = stage
		if got := states(t, s)["second"]; got.State != core.AutoIdeaAfter {
			t.Errorf("%s: %+v", stage, got)
		}
	}
	w.sessions[0].State = core.SessionClosed
	delete(w.unfinished, "first")
	step(t, s)
	if len(w.starts) != 2 || w.starts[1].IdeaID != "second" {
		t.Fatalf("started %+v", w.starts)
	}
}

// fakeOwn is "Go on your own" with rounds due in the projects of due.
type fakeOwn struct {
	on    map[string]string
	due   []core.OwnDue
	begun []string
}

func (o *fakeOwn) Look(context.Context) (map[string]string, []core.OwnDue, error) {
	return o.on, o.due, nil
}
func (o *fakeOwn) Begin(_ context.Context, project string, _ core.Picked) (core.Session, error) {
	o.begun = append(o.begun, project)
	o.due = nil
	return core.Session{ID: "round-" + project}, nil
}
func (o *fakeOwn) Direction(context.Context, string) string { return "A tank game" }

// What Galactus thinks of itself comes after everything the user wants, waits
// for the round it comes from, and stands still while it is switched off.
func TestOwnWork(t *testing.T) {
	w, s, _ := setup(t)
	own := &fakeOwn{on: map[string]string{"p1": "u"}, due: []core.OwnDue{{ProjectID: "p1", UserID: "u"}}}
	s.deps.Own = own
	state := func(id string) (core.AutoIdeaState, string) {
		t.Helper()
		st, err := s.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range append(st.Ideas, st.Rounds...) {
			if i.IdeaID == id {
				return i.State, i.Reason
			}
		}
		t.Fatalf("%q is not in %+v", id, st)
		return "", ""
	}
	want := func(id string, st core.AutoIdeaState, reason string) {
		t.Helper()
		if got, why := state(id); got != st || !strings.Contains(why, reason) {
			t.Errorf("%q: %s (%s), want %s (%s)", id, got, why, st, reason)
		}
	}
	ago := t0.Add(-24 * time.Hour)
	mine := core.Idea{ID: "own", ProjectID: "p1", UserID: "u", Text: "Smoke grenades", Reason: "nowhere to hide", Source: core.IdeaSourceOwn, CreatedAt: ago}
	users := core.Idea{ID: "users", ProjectID: "p1", UserID: "u", Text: "New tanks", Priority: core.PriorityLow, CreatedAt: t0.Add(-time.Minute)}
	w.ideas = []core.Idea{users, mine}

	want("users", core.AutoIdeaResting, "") // it starts before long
	want("own", core.AutoIdeaQueued, "your own ideas go first")
	want("", core.AutoIdeaQueued, "your own ideas go first") // the round

	w.ideas = []core.Idea{mine}
	want("own", core.AutoIdeaNext, "")
	w.sessions = []core.Session{{ID: "r", ProjectID: "p1", Own: core.OwnRound, State: core.SessionRunning, CreatedAt: ago}}
	want("own", core.AutoIdeaQueued, "still deciding")
	w.sessions = nil
	own.on = nil
	want("own", core.AutoIdeaBlocked, "switched off")

	own.on = map[string]string{"p1": "u"}
	if err := s.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(w.starts) != 1 || w.starts[0].Own != core.OwnIdea || !strings.Contains(w.starts[0].Prompt, "nowhere to hide") || !strings.Contains(w.starts[0].Prompt, "> A tank game") {
		t.Fatalf("started: %+v", w.starts)
	}
	w.sessions = nil
	if err := s.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(own.begun) != 1 {
		t.Errorf("rounds begun: %v", own.begun)
	}
}
