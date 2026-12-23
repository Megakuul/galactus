// Package autoidea implements core.AutoIdeas: it turns ideas into sessions
// while nobody is there, with the part of the subscriptions' allowance the
// user is not going to need.
//
// Once a minute it looks at the ideas without a session, oldest first, and
// starts at most one. An idea starts when it has a project, has rested long
// enough, is not kept for later, fewer than the allowed number of such
// sessions work, and an account of the project's agent has allowance to
// spare (see spare).
//
// Before anything new starts, sessions started this way whose work a restart
// of galactusd cut off are continued. They keep their places meanwhile.
package autoidea

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

const (
	kvNamespace = "autoidea"
	kvSettings  = "settings"

	interval = time.Minute
	// usageMaxAge: older usage is read again before a session is started.
	usageMaxAge  = 5 * time.Minute
	checkTimeout = time.Minute
	// settle is how long a new session counts as working whatever its state
	// says: its first turn takes a moment to begin.
	settle = 2 * time.Minute
	// A failed start is tried again after retryMin, then twice that, ...
	retryMin = 5 * time.Minute
	retryMax = 6 * time.Hour
)

// Note follows the idea's text in the session's first message.
const Note = `

---
The text above is an idea the user wrote down earlier. Galactus started this session for it on its own, with allowance that was free, and the user is not watching.
- First check that the idea is not done already and still makes sense in the project as it is now. If not, say so and stop.
- Otherwise build it, check that it works, and deliver it with ` + "`galactus ship`" + ` (it pushes to the default branch or opens a pull request, as the project is set up).
- Decisions that are the user's go to ` + "`galactus ask --no-wait`" + `; carry on with what does not depend on them. If the idea is too vague to build anything useful, ask what is meant and stop instead of guessing.`

// Deps are the collaborators. Everything but Files and Log is required.
type Deps struct {
	Store interface {
		KVGet(ctx context.Context, ns, key string) ([]byte, error)
		KVPut(ctx context.Context, ns, key string, value []byte) error
	}
	Ideas interface {
		Ideas(ctx context.Context, projectID string, unassignedOnly bool) ([]core.Idea, error)
		ClaimIdea(ctx context.Context, ideaID string) (core.Idea, func(), error)
		AssignIdeaAuto(ctx context.Context, ideaID, sessionID string) error
	}
	Projects interface {
		List(ctx context.Context) ([]core.Project, error)
	}
	Accounts interface {
		List(ctx context.Context) ([]core.Account, error)
	}
	Sessions interface {
		List(ctx context.Context, projectID string) ([]core.Session, error)
		Start(ctx context.Context, in core.StartSession) (core.Session, error)
		Send(ctx context.Context, sessionID, text string) error
		// CutOff reports whether a restart of galactusd cut off the
		// session's work, and Continue picks that work up.
		CutOff(ctx context.Context, sessionID string) (bool, error)
		Continue(ctx context.Context, sessionID string) error
		// CheckAccount reads the account's usage from its CLI now.
		CheckAccount(ctx context.Context, accountID string) (core.Account, error)
	}
	Access core.Access
	// MayDrive says whether agents may be started for the user at all; the
	// error is shown as the reason.
	MayDrive func(ctx context.Context, userID string) error
	// Files hands over what was attached to an idea.
	Files interface {
		IdeaHasFiles(ctx context.Context, ideaID string) bool
		AddIdeaFiles(ctx context.Context, sessionID, ideaID, text string) string
	}
	Log *slog.Logger
}

type failure struct {
	n      int
	until  time.Time
	reason string
}

type Service struct {
	deps Deps
	now  func() time.Time
	wake chan struct{}

	// stepMu: one look at a time.
	stepMu sync.Mutex

	mu       sync.Mutex
	failures map[string]failure // by idea, or by session to continue
	// started are the ideas a session was started for in this process. An
	// idea whose assignment could not be stored must not start again.
	started map[string]bool
	checked map[string]time.Time // account ID -> last CheckAccount
}

var _ core.AutoIdeas = (*Service)(nil)

func New(deps Deps) *Service {
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	return &Service{deps: deps, now: time.Now, wake: make(chan struct{}, 1),
		failures: map[string]failure{}, started: map[string]bool{}, checked: map[string]time.Time{}}
}

func (s *Service) settings(ctx context.Context) (core.AutoIdeaSettings, error) {
	set := core.DefaultAutoIdeaSettings
	b, err := s.deps.Store.KVGet(ctx, kvNamespace, kvSettings)
	if errors.Is(err, core.ErrNotFound) {
		return set, nil
	}
	if err != nil {
		return set, err
	}
	if err := json.Unmarshal(b, &set); err != nil {
		return set, fmt.Errorf("autoidea: stored settings: %w", err)
	}
	return set, nil
}

// Configure implements core.AutoIdeas.
func (s *Service) Configure(ctx context.Context, set core.AutoIdeaSettings) error {
	if err := set.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(set)
	if err != nil {
		return err
	}
	if err := s.deps.Store.KVPut(ctx, kvNamespace, kvSettings, b); err != nil {
		return err
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

// Run looks for work until ctx ends.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	// What a restart cut off does not wait for the first tick.
	if err := s.resume(ctx); err != nil && ctx.Err() == nil {
		s.deps.Log.Warn("autoidea: continuing sessions after the restart", "err", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
		if err := s.step(ctx); err != nil && ctx.Err() == nil {
			s.deps.Log.Warn("autoidea: looking for ideas to start", "err", err)
		}
	}
}

// Status implements core.AutoIdeas.
func (s *Service) Status(ctx context.Context) (core.AutoIdeaStatus, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return core.AutoIdeaStatus{}, err
	}
	p, err := s.plan(ctx, set)
	if err != nil {
		return core.AutoIdeaStatus{}, err
	}
	out := core.AutoIdeaStatus{Settings: set, Working: p.working, Ideas: []core.AutoIdea{}}
	for _, it := range p.items {
		out.Ideas = append(out.Ideas, it.AutoIdea)
	}
	return out, nil
}

type item struct {
	core.AutoIdea
	idea    core.Idea
	agent   core.AgentKind
	account core.Account // for AutoIdeaNext
}

type plan struct {
	working int            // with those in cut
	cut     []core.Session // to continue; none while switched off
	items   []item         // none while switched off
}

// plan says for every idea without a session what keeps it from starting.
func (s *Service) plan(ctx context.Context, set core.AutoIdeaSettings) (plan, error) {
	var p plan
	now := s.now()
	ideas, err := s.deps.Ideas.Ideas(ctx, "", false)
	if err != nil {
		return p, err
	}
	sessions, err := s.deps.Sessions.List(ctx, "")
	if err != nil {
		return p, err
	}
	auto := map[string]core.Idea{}
	for _, i := range ideas {
		if i.Auto {
			auto[i.SessionID] = i
		}
	}
	var idle []core.Session
	for _, x := range sessions {
		if _, ok := auto[x.ID]; !ok {
			continue
		}
		if x.State == core.SessionIdle {
			idle = append(idle, x)
		}
		if works(x, now) {
			p.working++
		}
	}
	if !set.Enabled {
		return p, nil
	}
	projects, err := s.deps.Projects.List(ctx)
	if err != nil {
		return p, err
	}
	byID := map[string]core.Project{}
	for _, x := range projects {
		byID[x.ID] = x
	}
	accounts, err := s.deps.Accounts.List(ctx)
	if err != nil {
		return p, err
	}

	for _, x := range idle {
		cut, err := s.deps.Sessions.CutOff(ctx, x.ID)
		if err != nil {
			return p, err
		}
		s.mu.Lock()
		waits := s.failures[x.ID].until.After(now)
		s.mu.Unlock()
		project, known := byID[x.ProjectID]
		if !cut || waits || !known || project.Archived || !s.mayContinue(ctx, auto[x.ID], x, accounts) {
			continue
		}
		p.cut = append(p.cut, x)
		if !works(x, now) {
			p.working++
		}
	}

	slots := set.MaxParallel - p.working
	for _, i := range slices.Backward(ideas) { // the list is newest first
		s.mu.Lock()
		done, fail := s.started[i.ID], s.failures[i.ID]
		s.mu.Unlock()
		if i.SessionID != "" || done {
			continue
		}
		it := item{idea: i, AutoIdea: core.AutoIdea{IdeaID: i.ID, ProjectID: i.ProjectID}}
		mark := func(st core.AutoIdeaState, reason string, at time.Time) { it.State, it.Reason, it.At = st, reason, at }
		project, known := byID[i.ProjectID]
		rested := i.CreatedAt.Add(time.Duration(set.WaitMinutes) * time.Minute)
		switch {
		case i.Hold:
			mark(core.AutoIdeaHeld, "", time.Time{})
		case i.ProjectID == "":
			mark(core.AutoIdeaUnsorted, "it needs a project first", time.Time{})
		case !known || project.Archived:
			mark(core.AutoIdeaBlocked, "its project is archived", time.Time{})
		case fail.until.After(now):
			mark(core.AutoIdeaBlocked, "the last start failed: "+fail.reason, fail.until)
		default:
			if reason := s.refused(ctx, i, project); reason != "" {
				mark(core.AutoIdeaBlocked, reason, time.Time{})
				break
			}
			if rested.After(now) {
				mark(core.AutoIdeaResting, "", rested)
				break
			}
			it.agent = agentOf(project)
			acc, ok, at, reason := s.account(ctx, accounts, it.agent, project.AccountID, i.UserID, float64(set.ReservePercent), now)
			switch {
			case !ok:
				mark(core.AutoIdeaCapacity, reason, at)
			case slots <= 0:
				mark(core.AutoIdeaQueued, "", time.Time{})
			default:
				slots--
				it.account = acc
				mark(core.AutoIdeaNext, "", time.Time{})
			}
		}
		p.items = append(p.items, it)
	}
	return p, nil
}

// mayContinue reports whether the session of an idea may still work without
// the user. The reserve does not count: like for a session that is working,
// half-done work costs more than it saves.
func (s *Service) mayContinue(ctx context.Context, i core.Idea, x core.Session, accounts []core.Account) bool {
	k := slices.IndexFunc(accounts, func(a core.Account) bool { return a.ID == x.AccountID })
	return k >= 0 && !accounts[k].Disabled &&
		s.deps.Access.MayUse(ctx, i.UserID, core.KindAccount, x.AccountID) &&
		s.refused(ctx, i, core.Project{ID: x.ProjectID, DefaultAgent: x.Agent}) == ""
}

// works reports whether a session occupies one of the parallel places. One
// that waits for its limit to lift or for the user's next message does not.
func works(x core.Session, now time.Time) bool {
	switch x.State {
	case core.SessionRunning, core.SessionWaiting:
		return true
	case core.SessionIdle:
		return x.QueuedMessages > 0 || now.Sub(x.CreatedAt) < settle
	}
	return false
}

func agentOf(p core.Project) core.AgentKind {
	if p.DefaultAgent == "" {
		return core.AgentClaude // as the session manager does
	}
	return p.DefaultAgent
}

// refused returns why the idea may not start by itself whatever the
// capacity, "" if it may.
func (s *Service) refused(ctx context.Context, i core.Idea, p core.Project) string {
	if pol, ok := usageprobe.PolicyFor(agentOf(p)); ok && !pol.Background {
		// See docs/spikes/subscription-usage.md.
		return "its project uses " + string(agentOf(p)) + ", whose provider does not allow automatic background use on personal plans"
	}
	if !s.deps.Access.MayUse(ctx, i.UserID, core.KindProject, p.ID) {
		return "the user who wrote it down may not work in this project"
	}
	if err := s.deps.MayDrive(ctx, i.UserID); err != nil {
		return err.Error()
	}
	return ""
}

// account chooses the account with the most allowance left among those that
// have some to spare. A project that is pinned to an account waits for it.
func (s *Service) account(ctx context.Context, all []core.Account, agent core.AgentKind, pinned, user string, reserve float64, now time.Time) (best core.Account, ok bool, at time.Time, reason string) {
	usable := 0
	for _, a := range all {
		if a.Provider != agent || a.Disabled || (pinned != "" && a.ID != pinned) ||
			!s.deps.Access.MayUse(ctx, user, core.KindAccount, a.ID) {
			continue
		}
		if !a.Info.CheckedAt.IsZero() && !a.Info.LoggedIn {
			continue
		}
		usable++
		free, t := spare(a.Usage, reserve, now)
		if !free {
			if !t.IsZero() && (at.IsZero() || t.Before(at)) {
				at = t
			}
			continue
		}
		if !ok || left(a.Usage, now) > left(best.Usage, now) {
			best, ok = a, true
		}
	}
	switch {
	case ok:
		return best, true, time.Time{}, ""
	case usable == 0:
		return best, false, time.Time{}, "no " + string(agent) + " account is signed in and enabled for it"
	}
	return best, false, at, "no " + string(agent) + " allowance to spare"
}

// resume continues the sessions a restart cut off.
func (s *Service) resume(ctx context.Context) error {
	s.stepMu.Lock()
	defer s.stepMu.Unlock()
	set, err := s.settings(ctx)
	if err != nil || !set.Enabled {
		return err
	}
	p, err := s.plan(ctx, set)
	if err != nil {
		return err
	}
	return s.continueCut(ctx, p)
}

func (s *Service) continueCut(ctx context.Context, p plan) error {
	for _, x := range p.cut {
		err := s.deps.Sessions.Continue(ctx, x.ID)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			s.failed(x.ID, err)
			s.deps.Log.Warn("autoidea: a session could not be continued after the restart", "session", x.ID, "err", err)
			continue
		}
		s.mu.Lock()
		delete(s.failures, x.ID)
		s.mu.Unlock()
		s.deps.Log.Info("autoidea: continued a session after the restart", "session", x.ID, "project", x.ProjectID)
	}
	return nil
}

// step starts the first idea that can start, if there is one.
func (s *Service) step(ctx context.Context) error {
	s.stepMu.Lock()
	defer s.stepMu.Unlock()
	set, err := s.settings(ctx)
	if err != nil || !set.Enabled {
		return err
	}
	for {
		p, err := s.plan(ctx, set)
		if err != nil {
			return err
		}
		if len(p.cut) > 0 {
			// Look again afterwards. This ends: each of them works now or
			// waits after its failure.
			if err := s.continueCut(ctx, p); err != nil {
				return err
			}
			continue
		}
		k := slices.IndexFunc(p.items, func(it item) bool { return it.State == core.AutoIdeaNext })
		if k < 0 {
			return nil
		}
		it := p.items[k]
		if !s.refresh(ctx, it.account) {
			return s.start(ctx, it)
		}
		// The usage was read again: decide again. This ends, because no
		// account is read twice within usageMaxAge.
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// refresh reads the account's usage again when it is old. It reports whether
// it did.
func (s *Service) refresh(ctx context.Context, a core.Account) bool {
	now := s.now()
	s.mu.Lock()
	recent := now.Sub(a.Usage.UpdatedAt) < usageMaxAge || now.Sub(s.checked[a.ID]) < usageMaxAge
	if !recent {
		s.checked[a.ID] = now
	}
	s.mu.Unlock()
	if recent {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if _, err := s.deps.Sessions.CheckAccount(ctx, a.ID); err != nil {
		s.deps.Log.Info("autoidea: reading an account's usage", "account", a.ID, "err", err)
	}
	return true
}

func (s *Service) start(ctx context.Context, it item) error {
	idea, release, err := s.deps.Ideas.ClaimIdea(ctx, it.idea.ID)
	if errors.Is(err, core.ErrConflict) || errors.Is(err, core.ErrNotFound) {
		return nil // somebody else was faster
	}
	if err != nil {
		return err
	}
	defer release()
	if idea.Hold || idea.ProjectID != it.idea.ProjectID {
		return nil // changed since the plan; the next look sees it
	}

	text := idea.Text + Note
	files := s.deps.Files != nil && s.deps.Files.IdeaHasFiles(ctx, idea.ID)
	in := core.StartSession{ProjectID: idea.ProjectID, Agent: it.agent, AccountID: it.account.ID, Title: title(idea.Text), Prompt: text}
	if files {
		in.Prompt = "" // files need a session to go to; the text follows them
	}
	// A shutdown must not leave a session behind that its idea does not know:
	// the idea would start a second time.
	x, err := s.deps.Sessions.Start(core.WithActor(context.WithoutCancel(ctx), idea.UserID), in)
	if x.ID == "" {
		if err == nil {
			err = errors.New("no session was started")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.failed(idea.ID, err)
		s.deps.Log.Warn("autoidea: an idea could not be started", "idea", idea.ID, "project", idea.ProjectID, "err", err)
		return nil
	}
	// A session exists, so the idea is taken, also when its first turn could
	// not begin: the session shows why. Shutdown must not undo this.
	ctx = context.WithoutCancel(ctx)
	s.mu.Lock()
	s.started[idea.ID] = true
	delete(s.failures, idea.ID)
	s.mu.Unlock()
	aerr := s.deps.Ideas.AssignIdeaAuto(ctx, idea.ID, x.ID)
	if err == nil && files {
		err = s.deps.Sessions.Send(ctx, x.ID, s.deps.Files.AddIdeaFiles(ctx, x.ID, idea.ID, text))
	}
	s.deps.Log.Info("autoidea: started an idea", "idea", idea.ID, "session", x.ID, "project", idea.ProjectID, "account", x.AccountID)
	return errors.Join(err, aerr)
}

func (s *Service) failed(ideaID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.failures[ideaID]
	wait := min(retryMin<<min(f.n, 10), retryMax)
	s.failures[ideaID] = failure{n: f.n + 1, until: s.now().Add(wait), reason: err.Error()}
}

func title(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if r := []rune(strings.TrimSpace(line)); len(r) > 80 {
		return string(r[:79]) + "…"
	} else {
		return string(r)
	}
}
