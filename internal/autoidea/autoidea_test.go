package autoidea

import (
	"context"
	"errors"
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
	projects []core.Project
	accounts []core.Account
	sessions []core.Session
	starts   []core.StartSession
	actors   []string
	sent     []string
	checks   []string
	files    map[string]bool
	denied   map[string]bool // "user kind id"
	cut      map[string]bool // sessions a restart cut off
	resumed  []string

	startErr, assignErr, continueErr error
	onCheck                          func()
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
func (w *world) IdeaHasFiles(_ context.Context, id string) bool { return w.files[id] }
func (w *world) AddIdeaFiles(_ context.Context, session, id, text string) string {
	return "[files in " + session + "] " + text
}

func (w *world) MayUse(_ context.Context, user, kind, id string) bool {
	return !w.denied[user+" "+kind+" "+id]
}
func (w *world) SessionActor(context.Context, string) string       { return "" }
func (w *world) BindSession(context.Context, string, string) error { return nil }
func (w *world) Own(context.Context, string, string, string) error { return nil }

type projects struct{ *world }

func (p projects) List(context.Context) ([]core.Project, error) { return p.projects, nil }

type accounts struct{ *world }

func (a accounts) List(context.Context) ([]core.Account, error) { return a.accounts, nil }

type sessions struct{ *world }

func (s sessions) List(context.Context, string) ([]core.Session, error) { return s.sessions, nil }
func (s sessions) Start(ctx context.Context, in core.StartSession) (core.Session, error) {
	if s.startErr != nil {
		return core.Session{}, s.startErr
	}
	s.starts = append(s.starts, in)
	s.actors = append(s.actors, core.Actor(ctx))
	x := core.Session{ID: "s" + string(rune('0'+len(s.starts))), AccountID: in.AccountID, State: core.SessionRunning}
	s.sessions = append(s.sessions, x)
	return x, nil
}
func (s sessions) Send(_ context.Context, id, text string) error {
	s.sent = append(s.sent, id+": "+text)
	return nil
}
func (s sessions) CutOff(_ context.Context, id string) (bool, error) { return s.cut[id], nil }
func (s sessions) Continue(_ context.Context, id string) error {
	s.resumed = append(s.resumed, id)
	if s.continueErr != nil {
		return s.continueErr
	}
	delete(s.cut, id)
	for k := range s.sessions {
		if s.sessions[k].ID == id {
			s.sessions[k].State = core.SessionRunning
		}
	}
	return nil
}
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
	s := New(Deps{Store: w, Ideas: w, Projects: projects{w}, Accounts: accounts{w}, Sessions: sessions{w}, Access: w, Files: w,
		MayDrive: func(_ context.Context, user string) error {
			if user == "undrivable" {
				return errors.New("no sandbox")
			}
			return nil
		}})
	now := t0
	s.now = func() time.Time { return now }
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
	for _, bad := range []core.AutoIdeaSettings{{MaxParallel: 0}, {MaxParallel: 9}, {MaxParallel: 1, WaitMinutes: -1}, {MaxParallel: 1, ReservePercent: 95}} {
		if err := s.Configure(t.Context(), bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

// cutWorld is what a restart leaves behind: i1's session was cut off, i2
// waits for a place.
func cutWorld(t *testing.T) (*world, *Service, *time.Time) {
	w, s, now := setup(t)
	i1 := old("i1", "p1")
	i1.SessionID, i1.Auto = "s1", true
	w.ideas = []core.Idea{old("i2", "p1"), i1}
	w.sessions = []core.Session{{ID: "s1", ProjectID: "p1", AccountID: "a1", Agent: core.AgentClaude, State: core.SessionIdle, CreatedAt: t0.Add(-time.Hour)}}
	w.cut = map[string]bool{"s1": true}
	return w, s, now
}

func TestCutOffSessionsContinueBeforeNewOnesStart(t *testing.T) {
	w, s, _ := cutWorld(t)
	// Allowance that is short keeps new ideas back, not half-done work.
	w.accounts[0].Usage.WindowPercent = 90
	if m := states(t, s); m["i2"].State != core.AutoIdeaCapacity {
		t.Fatalf("%+v", m)
	}
	w.accounts[0].Usage.WindowPercent = 0
	if m := states(t, s); m["i2"].State != core.AutoIdeaQueued {
		t.Fatalf("the cut off session lost its place: %+v", m)
	}
	w.accounts[0].Usage.WindowPercent = 90
	if err := s.resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.accounts[0].Usage.WindowPercent = 0
	step(t, s)
	if len(w.resumed) != 1 || w.resumed[0] != "s1" || len(w.starts) != 0 {
		t.Fatalf("resumed %v, starts %+v", w.resumed, w.starts)
	}
	// The same from a tick alone.
	w, s, _ = cutWorld(t)
	step(t, s)
	if len(w.resumed) != 1 || len(w.starts) != 0 {
		t.Fatalf("resumed %v, starts %+v", w.resumed, w.starts)
	}
}

func TestCutOffSessionThatCannotContinueGivesItsPlace(t *testing.T) {
	w, s, now := cutWorld(t)
	w.continueErr = errors.New("no such CLI")
	step(t, s)
	step(t, s)
	if len(w.resumed) != 1 || len(w.starts) != 1 {
		t.Fatalf("resumed %v, starts %+v", w.resumed, w.starts)
	}
	w.continueErr = nil
	*now = now.Add(retryMin + time.Second)
	step(t, s)
	if len(w.resumed) != 2 || w.cut["s1"] {
		t.Fatalf("not tried again: %v", w.resumed)
	}
}

func TestCutOffSessionsThatStayStopped(t *testing.T) {
	for name, change := range map[string]func(*world, *Service){
		"switched off": func(w *world, s *Service) {
			_ = s.Configure(context.Background(), core.AutoIdeaSettings{MaxParallel: 1})
		},
		"started by the user": func(w *world, _ *Service) { w.ideas[1].Auto = false },
		"project archived":    func(w *world, _ *Service) { w.projects[0].Archived = true },
		"account disabled":    func(w *world, _ *Service) { w.accounts[0].Disabled = true },
		"author lost access":  func(w *world, _ *Service) { w.denied[" project p1"] = true },
		"closed":              func(w *world, _ *Service) { w.sessions[0].State = core.SessionClosed },
	} {
		w, s, _ := cutWorld(t)
		change(w, s)
		step(t, s)
		if len(w.resumed) != 0 {
			t.Errorf("%s: continued", name)
		}
	}
}
