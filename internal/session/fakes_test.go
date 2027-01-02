package session

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/accounts"
	"github.com/megakuul/galactus/internal/agent/fakecli"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func TestMain(m *testing.M) {
	if os.Getenv(fakecli.Env) != "" {
		fakecli.Main()
	}
	// Short enough for tests, long enough not to fire by accident.
	credSync = 100 * time.Millisecond
	renewFloor = 300 * time.Millisecond
	interruptGrace = 3 * time.Second
	exitGrace = 5 * time.Second
	questionPoll = 100 * time.Millisecond
	limitPoll = 100 * time.Millisecond
	backgroundSettle = 200 * time.Millisecond
	followPoll = 0
	serverPoll = 0  // what the machine of the tests has left is no matter
	cleanupPoll = 0 // the tests of the cleanup sweep themselves
	// The fake CLIs do not answer the account checks; the tests of the
	// checks replace the CLIs' answers and call them directly.
	os.Setenv("GALACTUS_ACCOUNT_CHECKS", "manual")
	os.Exit(m.Run())
}

// ------------------------------------------------------------------- store

// memStore implements the part of core.Store the session manager uses. The
// embedded nil interface makes any other call panic, which is the point.
type memStore struct {
	core.Store
	mu       sync.Mutex
	sessions map[string]core.Session
	events   map[string][]core.Event
	kv       map[string][]byte
	jobs     []core.Job
	// questions lists what the inbox holds.
	questions   func() []core.Question
	putQuestion func(core.Question)
}

func newStore() *memStore {
	return &memStore{sessions: map[string]core.Session{}, events: map[string][]core.Event{}, kv: map[string][]byte{}}
}

func (s *memStore) PutSession(_ context.Context, v core.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[v.ID] = v
	return nil
}

func (s *memStore) GetSession(_ context.Context, id string) (core.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.sessions[id]
	if !ok {
		return v, core.ErrNotFound
	}
	return v, nil
}

func (s *memStore) ListSessions(_ context.Context, projectID string) ([]core.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Session
	for _, v := range s.sessions {
		if projectID == "" || v.ProjectID == projectID {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *memStore) AppendEvent(_ context.Context, e core.Event) (core.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.Seq = int64(len(s.events[e.SessionID]) + 1)
	s.events[e.SessionID] = append(s.events[e.SessionID], e)
	return e, nil
}

func (s *memStore) TailEvents(ctx context.Context, id string, before int64, limit int) ([]core.Event, error) {
	all, err := s.ListEvents(ctx, id, 0, 0)
	for before > 0 && len(all) > 0 && all[len(all)-1].Seq >= before {
		all = all[:len(all)-1]
	}
	return all[max(0, len(all)-limit):], err
}

func (s *memStore) ListEvents(_ context.Context, sessionID string, after int64, limit int) ([]core.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Event
	for _, e := range s.events[sessionID] {
		if e.Seq > after && (limit <= 0 || len(out) < limit) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *memStore) ListJobs(_ context.Context, sessionID string, _ int) ([]core.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Job
	for _, j := range s.jobs {
		if sessionID == "" || j.SessionID == sessionID {
			out = append(out, j)
		}
	}
	return out, nil
}

func (s *memStore) CountJobs(_ context.Context, since time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, j := range s.jobs {
		if !j.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

func (s *memStore) PutQuestion(_ context.Context, q core.Question) error {
	s.putQuestion(q)
	return nil
}

func (s *memStore) ListQuestions(context.Context, string, bool) ([]core.Question, error) {
	return s.questions(), nil
}

func (s *memStore) EventsOfKinds(ctx context.Context, sessionID string, kinds ...core.EventKind) ([]core.Event, error) {
	all, err := s.ListEvents(ctx, sessionID, 0, 0)
	return slices.DeleteFunc(all, func(e core.Event) bool { return !slices.Contains(kinds, e.Kind) }), err
}

func (s *memStore) DeleteSession(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, id)
	delete(s.events, id)
	return nil
}

func (s *memStore) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.kv[ns+"\x00"+key]
	if !ok {
		return nil, core.ErrNotFound
	}
	return v, nil
}

func (s *memStore) KVPut(_ context.Context, ns, key string, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kv[ns+"\x00"+key] = append([]byte(nil), value...)
	return nil
}

func (s *memStore) KVDelete(_ context.Context, ns, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.kv, ns+"\x00"+key)
	return nil
}

func (s *memStore) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string][]byte{}
	for k, v := range s.kv {
		if key, ok := strings.CutPrefix(k, ns+"\x00"); ok {
			out[key] = v
		}
	}
	return out, nil
}

// --------------------------------------------------------------------- bus

type memBus struct {
	mu   sync.Mutex
	subs map[int]busSub
	next int
	log  []core.Message
}

type busSub struct {
	ch     chan core.Message
	topics map[string]bool
}

func newBus() *memBus { return &memBus{subs: map[int]busSub{}} }

func (b *memBus) Publish(topic string, payload any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.log = append(b.log, core.Message{Topic: topic, Payload: payload})
	for _, s := range b.subs {
		if len(s.topics) > 0 && !s.topics[topic] {
			continue
		}
		select {
		case s.ch <- core.Message{Topic: topic, Payload: payload}:
		default:
		}
	}
}

func (b *memBus) Subscribe(topics ...string) (<-chan core.Message, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := b.next
	b.next++
	s := busSub{ch: make(chan core.Message, 1024), topics: map[string]bool{}}
	for _, t := range topics {
		s.topics[t] = true
	}
	b.subs[id] = s
	return s.ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.subs, id)
	}
}

func (b *memBus) published(topic string) []any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []any
	for _, m := range b.log {
		if m.Topic == topic {
			out = append(out, m.Payload)
		}
	}
	return out
}

// ---------------------------------------------------------------- projects

type fakeProjects struct {
	core.Projects
	t    *testing.T
	root string
	mu   sync.Mutex
	// checkouts and instructions record the calls.
	checkouts    []string
	instructions []string
	// text, if set, is what Instructions returns (the optional interface).
	text string
	// unsaved makes ReleaseCheckout refuse the named checkout, like a tree
	// with commits that are not on GitHub.
	unsaved  map[string]bool
	standIn  string // core.Project.StandIn
	released []string
	forced   []string
	// handed are the sessions that delivered something.
	handed map[string]bool
	// onLook runs before Unfinished answers, with the number of the call.
	onLook func(n int)
	looks  int
	// agent is the project's DefaultAgent, Claude if empty.
	agent core.AgentKind
	// tied is the projects' AccountID.
	tied string
	// only makes the projects isolated, with these accounts.
	only   []string
	memory core.Memory
}

func (p *fakeProjects) Memory(context.Context, string) (core.Memory, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.memory, nil
}

func (p *fakeProjects) ReleaseCheckout(_ context.Context, projectID, sessionID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unsaved[sessionID] {
		return fmt.Errorf("%w: the checkout of session %s still has 2 unpushed commits", core.ErrConflict, sessionID)
	}
	p.released = append(p.released, sessionID)
	return os.RemoveAll(p.dir(sessionID))
}

func (p *fakeProjects) ReleaseCheckoutForce(_ context.Context, projectID, sessionID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.forced = append(p.forced, sessionID)
	return os.RemoveAll(p.dir(sessionID))
}

func (p *fakeProjects) List(context.Context) ([]core.Project, error) {
	return []core.Project{{ID: "p1", Slug: "p1"}, {ID: "p2", Slug: "p2", Name: "Two"}, {ID: "p3", Slug: "p3", Name: "Secret", Isolated: true}}, nil
}

func (p *fakeProjects) Unfinished(_ context.Context, _, key string) (string, error) {
	p.mu.Lock()
	p.looks++
	n, hook := p.looks, p.onLook
	p.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unsaved[key] {
		return "2 commits that were not delivered", nil
	}
	return "", nil
}

func (p *fakeProjects) Unsaved(_ context.Context, _, key string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unsaved[key] {
		return "2 unpushed commits", nil
	}
	return "", nil
}
func (p *fakeProjects) ReleaseFinished(ctx context.Context, projectID, key string) error {
	return p.ReleaseCheckout(ctx, projectID, key)
}

func (p *fakeProjects) Handed(_ context.Context, _ string, ids ...string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.ContainsFunc(ids, func(id string) bool { return p.handed[id] }), nil
}

func (p *fakeProjects) Checkouts(context.Context, string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	entries, _ := os.ReadDir(p.dir(""))
	for _, e := range entries {
		if fi, err := e.Info(); err == nil {
			out[e.Name()] = fi.ModTime()
		}
	}
	return out, nil
}

func (p *fakeProjects) SweepCheckouts(context.Context, string) error { return nil }

// withInstructions adds the optional Instructions method of the real
// project service.
type withInstructions struct{ *fakeProjects }

// withRules adds the user's rules for all projects too.
type withRules struct {
	withInstructions
	rules *string
	err   *error // about the repository, with what the console has in rules
}

func (p withRules) UserRules(context.Context, core.AgentKind) (string, error) {
	if p.err != nil {
		return *p.rules, *p.err
	}
	return *p.rules, nil
}

// withWork adds the optional WorkSize method: what the session has changed,
// in all and since a commit.
type withWork struct {
	*fakeProjects
	size  *core.WorkSize
	since map[string]int
}

func (p withWork) WorkSize(_ context.Context, _, _, since string) (core.WorkSize, error) {
	u := *p.size
	u.Since = u.Lines
	if n, ok := p.since[since]; ok {
		u.Since = n
	}
	return u, nil
}

func (p withInstructions) Instructions(_ context.Context, projectID string, kind core.AgentKind) (string, error) {
	return p.text, nil
}

func (p *fakeProjects) wasReleased(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return contains(p.released, id) || contains(p.forced, id)
}

func (p *fakeProjects) Get(_ context.Context, id string) (core.Project, error) {
	if id != "p1" && id != "p2" {
		return core.Project{}, core.ErrNotFound
	}
	return core.Project{ID: id, Slug: id, Name: "Project One", DefaultAgent: cmp.Or(p.agent, core.AgentClaude), DefaultBranch: "main", AccountID: p.tied, Isolated: p.only != nil, Accounts: p.only, StandIn: p.standIn}, nil
}

func (p *fakeProjects) dir(key string) string { return filepath.Join(p.root, "projects", "p1", key) }

func (p *fakeProjects) Checkout(_ context.Context, projectID, sessionID string) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checkouts = append(p.checkouts, sessionID)
	dir := p.dir(sessionID)
	if _, err := os.Stat(dir); err != nil {
		if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
			return "", "", err
		}
		os.WriteFile(filepath.Join(dir, "docs", "STATUS.md"), []byte("# Status\n\ninitial\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
		if _, err := exec.LookPath("git"); err == nil {
			for _, args := range [][]string{{"init", "-q", "-b", "galactus/" + sessionID}, {"add", "-A"}, {"commit", "-q", "-m", "initial"}} {
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
					"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_COUNT=0")
				if out, err := cmd.CombinedOutput(); err != nil {
					return "", "", fmt.Errorf("git %v: %v: %s", args, err, out)
				}
			}
		}
	}
	return dir, "galactus/" + sessionID, nil
}

// LookCopy hands out a plain directory with the memory files.
func (p *fakeProjects) LookCopy(ctx context.Context, projectID, key string) (string, string, error) {
	dir := p.dir("look-" + key)
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		return "", "", err
	}
	return dir, "0123456789abcdef", os.WriteFile(filepath.Join(dir, "docs", "STATUS.md"), []byte("the status\n"), 0o644)
}

func (p *fakeProjects) Undelivered(_ context.Context, _, sessionID string, _ int) (string, error) {
	return "diff of " + sessionID, nil
}

func (p *fakeProjects) PullRequests(context.Context, string, int) ([]core.PullRequestOpened, error) {
	return nil, nil
}

func (p *fakeProjects) WriteInstructions(_ context.Context, projectID, dir string, kind core.AgentKind) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.instructions = append(p.instructions, string(kind)+":"+dir)
	return nil
}

func (p *fakeProjects) checkoutKeys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.checkouts...)
}

// ---------------------------------------------------------------- accounts

type fakeAccounts struct {
	core.Accounts
	mu       sync.Mutex
	accounts map[string]core.Account
	reports  map[string][]core.Usage
	told     []string // accounts announced as having lost their login
	// none makes Pick fail the way the pool does when every account is used up.
	none *core.NoAccountError
	// pinned keeps the usage a test has set, whatever the CLIs report.
	pinned bool
}

func (a *fakeAccounts) Get(_ context.Context, id string) (core.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	acc, ok := a.accounts[id]
	if !ok {
		return acc, core.ErrNotFound
	}
	return acc, nil
}

func (a *fakeAccounts) List(context.Context) ([]core.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Collect(maps.Values(a.accounts)), nil
}

func (a *fakeAccounts) Pick(ctx context.Context, provider core.AgentKind, prefer string) (core.Picked, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.none != nil {
		return core.Picked{}, fmt.Errorf("pool: %w", a.none)
	}
	allow := core.AccountFilter(ctx)
	if acc, ok := a.accounts[prefer]; ok && (allow == nil || allow(prefer)) && acc.Provider == provider && !acc.Disabled && !acc.NeedsLogin {
		return core.Picked{Account: acc}, nil
	}
	var ids []string
	for id, acc := range a.accounts {
		if allow != nil && !allow(id) {
			continue
		}
		// Like the pool: one that is used up is not handed out.
		if blocked, _ := acc.ForWork(ctx, time.Now()).Spendable(time.Now()).Blocked(time.Now()); blocked {
			continue
		}
		if acc.Provider == provider && !acc.Disabled && !acc.NeedsLogin {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return core.Picked{}, core.ErrNoAccount
	}
	sort.Strings(ids)
	return core.Picked{Account: a.accounts[ids[0]], Why: "most left"}, nil
}

func (a *fakeAccounts) SetHeadroom(_ context.Context, id string, percent int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	acc, ok := a.accounts[id]
	if !ok {
		return core.ErrNotFound
	}
	acc.Headroom = percent
	a.accounts[id] = acc
	return nil
}

func (a *fakeAccounts) SetSize(context.Context, string, float64) error { return nil }

func (a *fakeAccounts) SetNeedsLogin(_ context.Context, id string, needs, tell bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	acc, ok := a.accounts[id]
	if !ok {
		return core.ErrNotFound
	}
	if needs && !acc.NeedsLogin && tell {
		a.told = append(a.told, id)
	}
	acc.NeedsLogin = needs
	a.accounts[id] = acc
	return nil
}

func (a *fakeAccounts) SetKeepWindow(_ context.Context, id string, on bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	acc, ok := a.accounts[id]
	if !ok {
		return core.ErrNotFound
	}
	acc.KeepWindow = on
	a.accounts[id] = acc
	return nil
}

func (a *fakeAccounts) ReportInfo(_ context.Context, id string, info core.AgentInfo) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	acc, ok := a.accounts[id]
	if !ok {
		return core.ErrNotFound
	}
	acc.Info = info
	a.accounts[id] = acc
	return nil
}

func (a *fakeAccounts) signIn(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	acc := a.accounts[id]
	acc.Info.LoggedIn = true
	a.accounts[id] = acc
}

func (a *fakeAccounts) ReportUsage(_ context.Context, id string, u core.Usage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	acc, ok := a.accounts[id]
	if !ok {
		return core.ErrNotFound
	}
	if a.pinned {
		return nil
	}
	merged := accounts.Merge(acc, u, time.Now())
	acc.Usage.Models = merged.Models
	// Merges like the real pool: -1 and zero times keep the stored value.
	if u.WindowPercent >= 0 {
		acc.Usage.WindowPercent = u.WindowPercent
	}
	if u.WeeklyPercent >= 0 {
		acc.Usage.WeeklyPercent = u.WeeklyPercent
	}
	if !u.WindowResets.IsZero() {
		acc.Usage.WindowResets = u.WindowResets
	}
	if !u.WeeklyResets.IsZero() {
		acc.Usage.WeeklyResets = u.WeeklyResets
	}
	if !u.WorkedSince.IsZero() {
		acc.Usage.LimitedUntil = merged.LimitedUntil
	}
	if !u.LimitedUntil.IsZero() {
		acc.Usage.LimitedUntil, acc.Usage.LimitedAt = u.LimitedUntil, time.Now()
	}
	if !u.UpdatedAt.IsZero() {
		acc.Usage.UpdatedAt = u.UpdatedAt
	}
	if !u.WindowNext.IsZero() {
		acc.Usage.WindowNext = u.WindowNext
	}
	if !u.WindowStarted.IsZero() {
		acc.Usage.WindowStarted, acc.Usage.WindowProblem = u.WindowStarted, ""
	}
	if u.WindowProblem != "" {
		acc.Usage.WindowProblem = u.WindowProblem
	}
	a.accounts[id] = acc
	a.reports[id] = append(a.reports[id], u)
	return nil
}

// usage is the account's usage as merged from all reports.
func (a *fakeAccounts) usage(id string) core.Usage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.accounts[id].Usage
}

func (a *fakeAccounts) lastReport(id string) (core.Usage, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.reports[id]
	if len(r) == 0 {
		return core.Usage{}, false
	}
	return r[len(r)-1], true
}

// ------------------------------------------------------------------- inbox

type fakeInbox struct {
	core.Inbox
	bus *memBus
	mu  sync.Mutex
	qs  map[string]core.Question

	added  []core.Idea
	addErr error
	// ideas are listed besides the one that is always there.
	ideas []core.Idea
}

func (i *fakeInbox) AddIdea(_ context.Context, idea core.Idea) (core.Idea, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.addErr != nil {
		return core.Idea{}, i.addErr
	}
	if idea.ID == "" {
		idea.ID = core.NewID()
	}
	i.added = append(i.added, idea)
	return idea, nil
}

func (i *fakeInbox) Ask(_ context.Context, q core.Question) (core.Question, error) {
	q.ID, q.AskedAt = core.NewID(), time.Now()
	i.mu.Lock()
	i.qs[q.ID] = q
	i.mu.Unlock()
	i.bus.Publish(core.TopicQuestion, q)
	return q, nil
}

func (i *fakeInbox) Answer(ctx context.Context, id, answer string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	q, ok := i.qs[id]
	if !ok {
		return core.ErrNotFound
	}
	q.Answered, q.Answer, q.AnsweredAt, q.AnsweredBy = true, answer, time.Now(), core.Actor(ctx)
	i.qs[id] = q
	return nil
}

func (i *fakeInbox) put(q core.Question) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.qs[q.ID] = q
}

func (i *fakeInbox) Open(_ context.Context, projectID string) ([]core.Question, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	var out []core.Question
	for _, q := range i.qs {
		if !q.Answered && (projectID == "" || q.ProjectID == projectID) {
			out = append(out, q)
		}
	}
	return out, nil
}

func (i *fakeInbox) GetIdea(_ context.Context, id string) (core.Idea, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, i := range i.ideas {
		if i.ID == id {
			return i, nil
		}
	}
	return core.Idea{}, core.ErrNotFound
}

func (i *fakeInbox) Ideas(context.Context, string, bool) ([]core.Idea, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]core.Idea{{ID: "i1", ProjectID: "p1", Text: "a dark mode", CreatedAt: time.Now()}}, append(slices.Clone(i.ideas), i.added...)...), nil
}

func (i *fakeInbox) Get(_ context.Context, id string) (core.Question, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	q, ok := i.qs[id]
	if !ok {
		return q, core.ErrNotFound
	}
	return q, nil
}

func (i *fakeInbox) all() []core.Question {
	i.mu.Lock()
	defer i.mu.Unlock()
	var out []core.Question
	for _, q := range i.qs {
		out = append(out, q)
	}
	return out
}

func (i *fakeInbox) ask(sessionID string) string {
	q := core.Question{ID: core.NewID(), ProjectID: "p1", SessionID: sessionID, Text: "Which one?", AskedAt: time.Now()}
	i.mu.Lock()
	i.qs[q.ID] = q
	i.mu.Unlock()
	i.bus.Publish(core.TopicQuestion, q)
	return q.ID
}

func (i *fakeInbox) answer(id string, announce bool) {
	i.mu.Lock()
	q := i.qs[id]
	q.Answered, q.Answer, q.AnsweredAt = true, "that one", time.Now()
	i.qs[id] = q
	i.mu.Unlock()
	if announce {
		i.bus.Publish(core.TopicQuestion, q)
	}
}

// ------------------------------------------------------------------ socket

type fakeSocket struct {
	root   string
	mu     sync.Mutex
	open   map[string]bool
	opened []core.Session
	// active is what Active answers: the agent waits on a galactus call.
	active bool
	// asking is what Asking answers: the agent waits for an answer.
	asking bool
}

func (f *fakeSocket) Asking(string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asking
}

func (f *fakeSocket) setAsking(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asking = v
}

func (f *fakeSocket) Active(string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

func (f *fakeSocket) Open(_ context.Context, s core.Session, dir string) (string, func() error, error) {
	path := filepath.Join(f.root, "sockets", s.ID+".sock")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return "", nil, err
	}
	f.mu.Lock()
	f.open[s.ID] = true
	f.opened = append(f.opened, s)
	f.mu.Unlock()
	return path, func() error {
		f.mu.Lock()
		delete(f.open, s.ID)
		f.mu.Unlock()
		return nil
	}, nil
}

func (f *fakeSocket) isOpen(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open[id]
}

// ----------------------------------------------------------------- harness

type harness struct {
	t        *testing.T
	root     string
	cfg      config.Config
	store    *memStore
	bus      *memBus
	projects *fakeProjects
	accounts *fakeAccounts
	inbox    *fakeInbox
	socket   *fakeSocket
	m        *Manager
	// projectsDep is what the manager gets as Projects; h.projects unless a
	// test wraps it.
	projectsDep core.Projects
	// agentPolicy is Deps.AgentPolicy of the next open.
	agentPolicy func(ctx context.Context, projectID string) (AgentPolicy, error)
	ownIdea     func(ctx context.Context, projectID, ideaID string) (core.OwnPreset, string)
}

func newHarness(t *testing.T, sandboxCfg config.Sandbox) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{t: t, root: root, store: newStore(), bus: newBus()}
	h.projects = &fakeProjects{t: t, root: root, unsaved: map[string]bool{}, handed: map[string]bool{}}
	h.projectsDep = h.projects
	h.accounts = &fakeAccounts{accounts: map[string]core.Account{}, reports: map[string][]core.Usage{}}
	for _, a := range []struct {
		id   string
		kind core.AgentKind
	}{{"claude-a", core.AgentClaude}, {"claude-b", core.AgentClaude}, {"codex-a", core.AgentCodex}, {"gemini-a", core.AgentGemini}, {"agy-a", core.AgentAntigravity}} {
		dir := filepath.Join(root, "accounts", a.id)
		os.MkdirAll(dir, 0o700)
		h.accounts.accounts[a.id] = core.Account{ID: a.id, Provider: a.kind, Label: a.id, ConfigDir: dir, Usage: core.Usage{WindowPercent: -1, WeeklyPercent: -1}}
	}
	h.inbox = &fakeInbox{bus: h.bus, qs: map[string]core.Question{}}
	h.store.questions, h.store.putQuestion = h.inbox.all, h.inbox.put
	h.socket = &fakeSocket{root: root, open: map[string]bool{}}

	bin := filepath.Join(root, "bin")
	os.MkdirAll(bin, 0o755)
	h.cfg = config.Default()
	h.cfg.DataDir = filepath.Join(root, "data")
	h.cfg.Sandbox = sandboxCfg
	h.cfg.Agents = map[string]string{}
	for _, kind := range []string{"claude", "codex", "gemini", "antigravity"} {
		p, err := fakecli.Install(bin, kind, os.Args[0])
		if err != nil {
			t.Fatal(err)
		}
		h.cfg.Agents[kind] = p
	}
	// Marker files for the fake CLIs; see fakecli.MarkersEnv.
	os.MkdirAll(filepath.Join(root, "markers"), 0o755)
	testAgentEnv = []string{fakecli.MarkersEnv + "=" + filepath.Join(root, "markers")}
	t.Cleanup(func() {
		testAgentEnv = nil
		// A Nix store is read-only, and a shutdown may stop its deletion halfway:
		// the test could not remove its directory then.
		filepath.WalkDir(root, func(p string, d os.DirEntry, _ error) error {
			if d != nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	h.cfg.GalactusBin = filepath.Join(bin, "galactus-cli")
	os.WriteFile(h.cfg.GalactusBin, []byte("#!/bin/sh\necho fake galactus \"$@\"\n"), 0o755)
	// The tests of the follow-up switch it on.
	h.store.KVPut(context.Background(), kvNamespace, followKey, []byte(`{"enabled":false}`))
	h.open()
	return h
}

// open creates a manager on the harness's state, like galactusd starting.
func (h *harness) open() {
	h.t.Helper()
	m, err := New(h.cfg, Deps{Store: h.store, Projects: h.projectsDep, Accounts: h.accounts, Inbox: h.inbox, Bus: h.bus, AgentSocket: h.socket, AgentPolicy: h.agentPolicy, OwnIdea: h.ownIdea})
	if err != nil {
		h.t.Fatal(err)
	}
	h.m = m
	h.t.Cleanup(func() { h.shutdown(m) })
}

func (h *harness) shutdown(m *Manager) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := m.Shutdown(ctx); err != nil {
		h.t.Errorf("shutdown: %v", err)
	}
}

func (h *harness) start(in core.StartSession) core.Session {
	h.t.Helper()
	if in.ProjectID == "" {
		in.ProjectID = "p1"
	}
	s, err := h.m.Start(context.Background(), in)
	if err != nil {
		h.t.Fatalf("start: %v", err)
	}
	return s
}

func (h *harness) send(id, text string) {
	h.t.Helper()
	if err := h.m.Send(context.Background(), id, text); err != nil {
		h.t.Fatalf("send %q: %v", text, err)
	}
}

func (h *harness) events(id string) []core.Event {
	evs, _ := h.store.ListEvents(context.Background(), id, 0, 0)
	return evs
}

const waitFor = 30 * time.Second

func (h *harness) waitState(id string, want core.SessionState) core.Session {
	h.t.Helper()
	deadline := time.Now().Add(waitFor)
	for {
		s, err := h.m.Get(context.Background(), id)
		if err == nil && s.State == want {
			return s
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("session %s: state %q, want %q\n%s", id, s.State, want, h.dump(id))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitEvent waits for an event of the kind whose data contains text, after
// sequence number after, and returns it.
func (h *harness) waitEvent(id string, after int64, kind core.EventKind, text string) core.Event {
	h.t.Helper()
	deadline := time.Now().Add(waitFor)
	for {
		for _, e := range h.events(id) {
			if e.Seq > after && e.Kind == kind && strings.Contains(string(e.Data), text) {
				return e
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("session %s: no %s event containing %q after seq %d\n%s", id, kind, text, after, h.dump(id))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *harness) count(id string, kind core.EventKind, text string) int {
	n := 0
	for _, e := range h.events(id) {
		if e.Kind == kind && strings.Contains(string(e.Data), text) {
			n++
		}
	}
	return n
}

func (h *harness) lastSeq(id string) int64 {
	evs := h.events(id)
	if len(evs) == 0 {
		return 0
	}
	return evs[len(evs)-1].Seq
}

// dump renders a session's events without the raw CLI lines.
func (h *harness) dump(id string) string {
	var b strings.Builder
	for _, e := range h.events(id) {
		if e.Kind == core.EventRaw {
			continue
		}
		d := string(e.Data)
		if len(d) > 200 {
			d = d[:200] + "..."
		}
		fmt.Fprintf(&b, "  %3d %-11s %s\n", e.Seq, e.Kind, d)
	}
	return b.String()
}

// invocations returns how the fake CLI was started for an account: by its
// sessions, oldest session first, each in its own config directory, and by
// logins in the account's.
func (h *harness) invocations(accountID string) [][]string {
	acc, _ := h.accounts.Get(context.Background(), accountID)
	sub := ""
	switch acc.Provider {
	case core.AgentGemini:
		sub = ".gemini"
	case core.AgentAntigravity:
		sub = filepath.Join(".gemini", "antigravity-cli")
	}
	dirs := []string{acc.ConfigDir}
	sessions, _ := h.store.ListSessions(context.Background(), "")
	for _, s := range sessions {
		if s.AccountID == accountID {
			dirs = append(dirs, filepath.Join(h.cfg.SessionsDir(), s.ID, "config"))
		}
	}
	var out [][]string
	for _, dir := range dirs {
		b, _ := os.ReadFile(filepath.Join(dir, sub, "fake-invocations.log"))
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var rec struct {
				Args []string `json:"args"`
			}
			if json.Unmarshal([]byte(line), &rec) == nil && line != "" {
				out = append(out, rec.Args)
			}
		}
	}
	return out
}

// marker leaves a marker file for the fake CLIs of this harness.
func (h *harness) marker(_, name string) {
	os.WriteFile(filepath.Join(h.root, "markers", name), nil, 0o644)
}

func (h *harness) unmark(_, name string) { os.Remove(filepath.Join(h.root, "markers", name)) }

// deltas returns the streaming events published for a session so far.
func (h *harness) deltas(id string) []core.Event {
	var out []core.Event
	for _, p := range h.bus.published(core.TopicSessionDelta) {
		if e, ok := p.(core.Event); ok && e.SessionID == id {
			out = append(out, e)
		}
	}
	return out
}

// states returns the published session states without repetitions (an
// update of the queue length publishes the session too).
func (h *harness) states(id string) string {
	var states []string
	for _, p := range h.bus.published(core.TopicSessionState) {
		s := p.(core.Session)
		if s.ID != id {
			continue
		}
		if n := len(states); n == 0 || states[n-1] != string(s.State) {
			states = append(states, string(s.State))
		}
	}
	return strings.Join(states, " ")
}

// agentProcesses counts live processes whose command line mentions this
// harness's directory: the fake CLIs and everything wrapped around them.
func (h *harness) agentProcesses() []string {
	var found []string
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if e.Name()[0] < '0' || e.Name()[0] > '9' || e.Name() == fmt.Sprint(os.Getpid()) {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err == nil && strings.Contains(string(b), h.root) {
			found = append(found, e.Name()+": "+strings.ReplaceAll(string(b), "\x00", " "))
		}
	}
	return found
}

func (h *harness) waitNoProcesses() {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		found := h.agentProcesses()
		if len(found) == 0 {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("agent processes still alive:\n%s", strings.Join(found, "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func execGit(args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_COUNT=0")
	return cmd.CombinedOutput()
}

// plainTree hands out a repository without a commit.
type plainTree struct{ *fakeProjects }

func (p plainTree) Checkout(_ context.Context, _, sessionID string) (string, string, error) {
	dir := p.dir(sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		return "", "", err
	}
	cmd := exec.Command("git", "init", "-q", "-b", "galactus/"+sessionID)
	cmd.Dir = dir
	return dir, "galactus/" + sessionID, cmd.Run()
}
