// Package autoidea implements core.AutoIdeas: it turns ideas into sessions
// while nobody is there, with the part of the subscriptions' allowance the
// user is not going to need.
//
// Once a minute it looks at the ideas without a session, by priority and then
// oldest first, and starts at most one. An idea starts when it has a project, has rested long
// enough, is not kept for later, all ideas it waits for are done, and an account of the project's agent has
// allowance to spare (see spare).
//
// While other such sessions work, one more starts beside them only if the
// allowance also covers what those are still going to use (see expect), the
// machines and the control plane have room for it (see room), and the user's
// limit on their number is not reached. Among ideas of equal priority those
// go first in whose project none works yet: they cannot get in each other's
// way. A session that joins others in its project is told about them.
//
// Ideas Galactus had itself ("Go on your own", internal/onward) and the rounds
// that look for them follow the same rules, after everything of the user's.
//
// A session whose work a restart of galactusd cut off is continued by the
// session manager and keeps its place meanwhile.
package autoidea

import (
	"cmp"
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
	// settingsVersion 2: MaxParallel 0 is automatic, and the default.
	settingsVersion = 2

	interval = time.Minute
	// usageMaxAge: older usage is read again before a session is started.
	usageMaxAge  = 5 * time.Minute
	checkTimeout = time.Minute
	// A failed start is tried again after retryMin, then twice that, ...
	retryMin = 5 * time.Minute
	retryMax = 6 * time.Hour
)

// Note follows the idea's text in the session's first message.
const Note = `

---
The text above is an idea the user wrote down earlier. Galactus started this session for it on its own, with allowance that was free, and the user is not watching.
- First check that the idea is not done already and still makes sense in the project as it is now. If not, say so and stop.
- Otherwise build it, try what you built, with the tests your instructions ask for and no more, and deliver it with ` + "`galactus ship`" + ` (it pushes to the default branch or opens a pull request, as the project is set up).
- Decisions that are the user's go to ` + "`galactus ask --no-wait`" + `; carry on with what does not depend on them. If the idea is too vague to build anything useful, ask what is meant and stop instead of guessing.`

// OwnNote follows the text of an idea Galactus had itself.
func OwnNote(reason, direction string) string {
	var b strings.Builder
	b.WriteString("\n\n---\nGalactus had the idea above itself: the user switched on \"Go on your own\" for this project, so that it is developed further without them writing requirements. Nobody asked for it in these words, and the user is not watching.\nWhy: " + strings.TrimSpace(reason) + "\n")
	if direction = strings.TrimSpace(direction); direction != "" {
		b.WriteString("\nHow Galactus understands the project, corrected by the user where they saw fit:\n> " + strings.ReplaceAll(direction, "\n", "\n> ") + "\n")
	}
	b.WriteString(`
- First check that it is not done already, that it still makes sense in the project as it is now, and that the user has not turned it down. If not, say so and stop.
- Otherwise build it, then look at the result as the user would (play it, click through it, measure it), with the tests your instructions ask for and no more. If the product is not better with it, deliver nothing: say what you saw and stop.
- Deliver it with ` + "`galactus ship`" + ` as one change: only what belongs to this idea, with commit messages that say clearly what it does, so that the user can have it undone by itself.
- Where it would change the direction of the project, or remove or rework something the user asked for, ask one short question with ` + "`galactus ask --no-wait`" + ` and carry on with what does not depend on it. Do not ask for approval of the rest.
- In the documents never write it down as something the user asked for.`)
	return b.String()
}

// Own (internal/onward) says what Galactus does on its own.
type Own interface {
	// Look returns who switched it on, by project, and the rounds that are
	// to begin.
	Look(ctx context.Context) (on map[string]string, due []core.OwnDue, err error)
	// Begin starts a round.
	Begin(ctx context.Context, projectID string, with core.Picked) (core.Session, error)
	Direction(ctx context.Context, projectID string) string
}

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
		IdeaInEdit(ideaID string) bool
		// Ahead returns what ideas without a session still wait for.
		Ahead(ctx context.Context) (map[string][]core.IdeaAhead, error)
		// NoteMerged marks ideas others wait for as done once their pull
		// request was merged.
		NoteMerged(ctx context.Context) error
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
		Events(ctx context.Context, sessionID string, after int64, limit int) ([]core.Event, error)
		// Continuing reports whether the session is about to be continued
		// after a restart of galactusd.
		Continuing(sessionID string) bool
		// CheckAccount reads the account's usage from its CLI now.
		CheckAccount(ctx context.Context, accountID string) (core.Account, error)
	}
	Nodes interface {
		List(ctx context.Context) ([]core.Node, error)
	}
	Access core.Access
	// Own: nil for none.
	Own Own
	// Models is the model a session gets when none is named, per provider.
	Models map[string]string
	// MayDrive says whether agents may be started for the user at all; the
	// error is shown as the reason.
	MayDrive func(ctx context.Context, userID string) error
	// Files hands over what was attached to an idea.
	Files interface {
		IdeaHasFiles(ctx context.Context, ideaID string) bool
		AddIdeaFiles(ctx context.Context, sessionID, ideaID, text string) string
	}
	// Room says why the server cannot carry one more session, "" if it can.
	// Without it the memory of this machine decides.
	Room func() string
	// DiskFull, when set, returns why nothing new may start for want of disk
	// space, nil if it may.
	DiskFull func(ctx context.Context) error
	Log      *slog.Logger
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
	// hostMemory is what the control plane has available, false if unknown.
	hostMemory func() (uint64, bool)

	// stepMu: one look at a time.
	stepMu sync.Mutex

	mu       sync.Mutex
	failures map[string]failure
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
	return &Service{deps: deps, now: time.Now, wake: make(chan struct{}, 1), hostMemory: hostMemory,
		failures: map[string]failure{}, started: map[string]bool{}, checked: map[string]time.Time{}}
}

type storedSettings struct {
	Version int `json:"version"`
	core.AutoIdeaSettings
}

func (s *Service) settings(ctx context.Context) (core.AutoIdeaSettings, error) {
	set := storedSettings{AutoIdeaSettings: core.DefaultAutoIdeaSettings}
	b, err := s.deps.Store.KVGet(ctx, kvNamespace, kvSettings)
	if errors.Is(err, core.ErrNotFound) {
		return set.AutoIdeaSettings, nil
	}
	if err != nil {
		return set.AutoIdeaSettings, err
	}
	if err := json.Unmarshal(b, &set); err != nil {
		return set.AutoIdeaSettings, fmt.Errorf("autoidea: stored settings: %w", err)
	}
	if set.Version < 2 && set.MaxParallel == 1 {
		set.MaxParallel = 0 // 1 was the default, stored with every other change
	}
	return set.AutoIdeaSettings, nil
}

// Configure implements core.AutoIdeas.
func (s *Service) Configure(ctx context.Context, set core.AutoIdeaSettings) error {
	if err := set.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(storedSettings{Version: settingsVersion, AutoIdeaSettings: set})
	if err != nil {
		return err
	}
	if err := s.deps.Store.KVPut(ctx, kvNamespace, kvSettings, b); err != nil {
		return err
	}
	s.Wake()
	return nil
}

// Wake has it look at once.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run looks for work until ctx ends.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	if err := s.deliver(ctx); err != nil && ctx.Err() == nil {
		s.deps.Log.Warn("autoidea: looking for sessions without their idea", "err", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
		// Also while nothing starts by itself: a start by hand asks as well.
		if err := s.noteMerged(ctx); err != nil && ctx.Err() == nil {
			s.deps.Log.Warn("autoidea: asking about merged pull requests", "err", err)
		}
		if err := s.step(ctx); err != nil && ctx.Err() == nil {
			s.deps.Log.Warn("autoidea: looking for ideas to start", "err", err)
		}
	}
}

func (s *Service) noteMerged(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return s.deps.Ideas.NoteMerged(ctx)
}

// lifted returns the rank of each idea that can start: its own, or that of
// the most urgent idea that waits for it, which cannot start earlier.
func lifted(ideas []core.Idea, ahead map[string][]core.IdeaAhead) map[string]int {
	rank := map[string]int{}
	for _, i := range ideas {
		rank[i.ID] = i.Priority.Rank()
	}
	var lift func(id string, to int)
	lift = func(id string, to int) {
		for _, a := range ahead[id] {
			if rank[a.Idea.ID] < to { // ends, also in a circle
				rank[a.Idea.ID] = to
				lift(a.Idea.ID, to)
			}
		}
	}
	for _, i := range ideas {
		if !i.Hold {
			lift(i.ID, rank[i.ID])
		}
	}
	return rank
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
	out := core.AutoIdeaStatus{Settings: set, Working: p.working, Ideas: []core.AutoIdea{}, Rounds: []core.AutoIdea{}}
	for _, it := range p.items {
		if it.round {
			it.IdeaID = ""
			out.Rounds = append(out.Rounds, it.AutoIdea)
			continue
		}
		out.Ideas = append(out.Ideas, it.AutoIdea)
	}
	return out, nil
}

type item struct {
	core.AutoIdea
	round   bool // of Own; its idea has only a made up ID, the project and the user
	idea    core.Idea
	account core.Picked // for AutoIdeaNext
	// beside are the sessions that work in the project right now.
	beside []core.Session
}

type plan struct {
	working int
	items   []item // none while switched off
}

// class orders what is planned before anything else: what the user wants, what
// Galactus thought of, and looking for more of that.
func class(i core.Idea, round bool, wanted map[string]bool) int {
	switch {
	case round:
		return 2
	case i.Own() && !wanted[i.ID] && i.Priority != core.PriorityHigh:
		return 1
	}
	return 0
}

// wanted are the ideas an idea of the user waits for.
func wanted(ideas []core.Idea, ahead map[string][]core.IdeaAhead) map[string]bool {
	out := map[string]bool{}
	var mark func(id string)
	mark = func(id string) {
		for _, a := range ahead[id] {
			if !out[a.Idea.ID] {
				out[a.Idea.ID] = true
				mark(a.Idea.ID)
			}
		}
	}
	for _, i := range ideas {
		if !i.Own() && !i.Hold {
			mark(i.ID)
		}
	}
	return out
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
	auto := map[string]bool{}
	for _, i := range ideas {
		if i.Auto {
			auto[i.SessionID] = true
		}
	}
	deciding := map[string]bool{} // a round is at work in the project
	inProject := map[string]int{} // of those that count as p.working
	beside := map[string][]core.Session{}
	onAccount := map[string]int{} // whoever started them: the user's own work needs its share as well
	for _, x := range sessions {
		if !x.Working(now) && !s.deps.Sessions.Continuing(x.ID) {
			continue
		}
		beside[x.ProjectID] = append(beside[x.ProjectID], x)
		onAccount[x.AccountID]++ // the user's own work needs its share as well
		if x.Own == core.OwnRound && (x.State != core.SessionIdle || x.QueuedMessages > 0) {
			deciding[x.ProjectID] = true
		}
		if auto[x.ID] || x.Own == core.OwnRound {
			p.working++
			inProject[x.ProjectID]++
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

	load := func() {
		for i := range accounts {
			accounts[i].Usage.WorkingSessions = onAccount[accounts[i].ID]
		}
	}
	accounts = slices.Clone(accounts)
	for i, a := range accounts { // as the model of the ideas' sessions sees them
		accounts[i] = a.For(s.deps.Models[string(a.Provider)])
	}
	load()

	nodes, err := s.deps.Nodes.List(ctx)
	if err != nil {
		return p, err
	}

	ahead, err := s.deps.Ideas.Ahead(ctx)
	if err != nil {
		return p, err
	}
	rank := lifted(ideas, ahead)

	noSpace := s.deps.DiskFull != nil && s.deps.DiskFull(ctx) != nil

	limit, perProject := set.MaxParallel, set.MaxParallel
	if limit == 0 {
		limit, perProject = core.MaxAutoIdeas, maxPerProject
	}
	working := p.working // and those that start before the idea at hand
	joins := func(i core.Idea) int { return min(inProject[i.ProjectID], 1) }
	ideas = slices.Clone(ideas)
	slices.Reverse(ideas) // the list is newest first
	on, rounds := map[string]string{}, map[string]bool{}
	if s.deps.Own != nil {
		var due []core.OwnDue
		if on, due, err = s.deps.Own.Look(ctx); err != nil {
			// The user's ideas do not wait for this.
			s.deps.Log.Warn("autoidea: what Galactus does on its own", "err", err)
			on, due = map[string]string{}, nil
		}
		for _, d := range due {
			id := "round:" + d.ProjectID
			rounds[id] = true
			ideas = append(ideas, core.Idea{ID: id, ProjectID: d.ProjectID, UserID: d.UserID})
		}
	}
	need := wanted(ideas, ahead)
	classOf := func(i core.Idea) int { return class(i, rounds[i.ID], need) }
	slices.SortStableFunc(ideas, func(a, b core.Idea) int {
		return cmp.Or(classOf(a)-classOf(b), rank[b.ID]-rank[a.ID], joins(a)-joins(b))
	})
	// The user's ideas that will start before long: in a project, and anywhere
	// for want of room.
	soon, crowded := map[string]bool{}, false
	for _, i := range ideas {
		s.mu.Lock()
		done, fail := s.started[i.ID], s.failures[i.ID]
		s.mu.Unlock()
		if i.SessionID != "" || done {
			continue
		}
		it := item{idea: i, round: rounds[i.ID], AutoIdea: core.AutoIdea{IdeaID: i.ID, ProjectID: i.ProjectID}}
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
		case i.Own() && on[i.ProjectID] == "":
			mark(core.AutoIdeaBlocked, "“Go on your own” is switched off for its project", time.Time{})
		case s.deps.Ideas.IdeaInEdit(i.ID):
			mark(core.AutoIdeaEditing, "", time.Time{})
		case len(ahead[i.ID]) > 0:
			mark(core.AutoIdeaAfter, core.AheadReason(i.ProjectID, ahead[i.ID]), time.Time{})
		case fail.until.After(now):
			mark(core.AutoIdeaBlocked, "the last start failed: "+fail.reason, fail.until)
		default:
			agents := []core.AgentKind{agentOf(project)}
			if standsIn := !usageprobe.Unattended(agents[0]); standsIn {
				why := usageprobe.StandInWhy(agents[0])
				if agents = usageprobe.StandIns(project); len(agents) > 0 {
					it.StandIn = fmt.Sprintf("with %s, because %s", usageprobe.Names(agents), why)
				}
				if reason := usageprobe.NoStandIn(project, agents, accounts); reason != "" {
					it.StandIn = ""
					mark(core.AutoIdeaBlocked, why+"; "+reason, time.Time{})
					break
				}
				project.AccountID = "" // an account of the agent that may not
			}
			if reason := s.refused(ctx, i, project); reason != "" {
				mark(core.AutoIdeaBlocked, reason, time.Time{})
				break
			}
			if rested.After(now) {
				mark(core.AutoIdeaResting, "", rested)
				break
			}
			if noSpace {
				mark(core.AutoIdeaCapacity, "the server's disk is nearly full", time.Time{})
				break
			}
			if i.Own() && deciding[i.ProjectID] {
				mark(core.AutoIdeaQueued, "the round it comes from is still deciding", time.Time{})
				break
			}
			if classOf(i) > 0 && (soon[i.ProjectID] || crowded) {
				mark(core.AutoIdeaQueued, "your own ideas go first", time.Time{})
				break
			}
			alone := func(core.Account) int { return 0 }
			shared := func(a core.Account) int { return onAccount[a.ID] }
			choose := func(others func(core.Account) int) (core.Picked, bool, time.Time, string) {
				return s.account(ctx, accounts, agents, project, i.UserID, float64(set.ReservePercent), others, now)
			}
			if _, ok, at, reason := choose(alone); !ok {
				mark(core.AutoIdeaCapacity, reason, at)
				break
			}
			acc, ok, _, _ := choose(shared)
			full := ""
			if working > 0 {
				full = s.room(ctx, nodes, i.UserID, working)
			}
			switch {
			case working >= limit:
				crowded = true
				mark(core.AutoIdeaQueued, "", time.Time{})
			case inProject[i.ProjectID] >= perProject:
				mark(core.AutoIdeaQueued, fmt.Sprintf("%d are being worked on in its project", perProject), time.Time{})
			case !ok:
				crowded = true
				mark(core.AutoIdeaQueued, "the "+usageprobe.Names(agents)+" allowance to spare is needed for those", time.Time{})
			case full != "":
				crowded = true
				mark(core.AutoIdeaQueued, full, time.Time{})
			default:
				working++
				onAccount[acc.ID]++
				load()
				inProject[i.ProjectID]++
				if it.StandIn != "" {
					acc.Why = "it stands in, because " + usageprobe.StandInWhy(agentOf(project)) + "; " + acc.Why
				}
				it.account, it.beside = acc, beside[i.ProjectID]
				mark(core.AutoIdeaNext, "", time.Time{})
			}
		}
		if it.State == core.AutoIdeaResting || it.State == core.AutoIdeaQueued {
			soon[i.ProjectID] = soon[i.ProjectID] || classOf(i) == 0
		}
		p.items = append(p.items, it)
	}
	return p, nil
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
	if !s.deps.Access.MayUse(ctx, i.UserID, core.KindProject, p.ID) {
		return "the user who wrote it down may not work in this project"
	}
	if err := s.deps.MayDrive(ctx, i.UserID); err != nil {
		return err.Error()
	}
	return ""
}

// account chooses among the accounts that have allowance to spare, by the
// rule for all sessions (core.ChooseAccount), except where another one is
// about to lose what it has left at a reset (lapsing). A project that is pinned to an account waits for it.
// agents are those that may do it. others says how many sessions started for ideas already work on an account.
func (s *Service) account(ctx context.Context, all []core.Account, agents []core.AgentKind, project core.Project, user string, reserve float64, others func(core.Account) int, now time.Time) (best core.Picked, ok bool, at time.Time, reason string) {
	usable := 0
	var can []core.Account
	for _, a := range all {
		if !slices.Contains(agents, a.Provider) || a.Disabled || (project.AccountID != "" && a.ID != project.AccountID) ||
			!project.AllowsAccount(a.ID) ||
			!s.deps.Access.MayUse(ctx, user, core.KindAccount, a.ID) {
			continue
		}
		if a.NeedsLogin || !a.Info.CheckedAt.IsZero() && !a.Info.LoggedIn {
			continue
		}
		usable++
		// What the account's owner keeps free is off limits up to the reset;
		// the reserve comes on top, as far as the rest has room for it.
		usage := expect(a, others(a), now)
		free, t := spare(usage, min(reserve, float64(100-a.Headroom-minLeft)), now)
		if !free {
			if !t.IsZero() && (at.IsZero() || t.Before(at)) {
				at = t
			}
			continue
		}
		can = append(can, a)
	}
	switch {
	case len(can) > 0:
		i, why := core.ChooseAccount(can, now)
		if k := lapsing(can, i, others, now); k != i {
			i, why = k, "most would be lost there at the next reset"
		}
		if project.AccountID != "" {
			why = "set for this project"
		}
		return core.Picked{Account: can[i], Why: why}, true, time.Time{}, ""
	case usable == 0:
		return best, false, time.Time{}, "no " + usageprobe.Names(agents) + " account is signed in and enabled for it"
	}
	return best, false, at, "no " + usageprobe.Names(agents) + " allowance to spare"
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
		k := slices.IndexFunc(p.items, func(it item) bool { return it.State == core.AutoIdeaNext })
		if k < 0 {
			return nil
		}
		it := p.items[k]
		if !s.refresh(ctx, it.account.Account) {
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
	if it.round {
		// A shutdown must not leave a round behind that nobody knows.
		x, err := s.deps.Own.Begin(context.WithoutCancel(ctx), it.ProjectID, it.account)
		switch {
		case x.ID != "":
			s.mu.Lock()
			delete(s.failures, it.idea.ID)
			s.mu.Unlock()
			s.deps.Log.Info("autoidea: started a round", "session", x.ID, "project", it.ProjectID, "account", x.AccountID)
			return err
		case errors.Is(err, core.ErrConflict) || ctx.Err() != nil:
			return nil // switched off meanwhile
		case err != nil:
			s.failed(it.idea.ID, err)
			s.deps.Log.Warn("autoidea: a round could not be started", "project", it.ProjectID, "err", err)
		}
		return nil
	}
	idea, release, err := s.deps.Ideas.ClaimIdea(ctx, it.idea.ID)
	if errors.Is(err, core.ErrConflict) || errors.Is(err, core.ErrNotFound) {
		return nil // somebody else was faster
	}
	if err != nil {
		return err
	}
	defer release()
	if idea.Hold || idea.ProjectID != it.idea.ProjectID || s.deps.Ideas.IdeaInEdit(idea.ID) {
		return nil // changed since the plan; the next look sees it
	}
	if ahead, err := s.deps.Ideas.Ahead(ctx); err != nil || len(ahead[idea.ID]) > 0 {
		return err
	}

	text, own := s.message(ctx, idea)
	text += besideNote(it.beside)
	files := s.deps.Files != nil && s.deps.Files.IdeaHasFiles(ctx, idea.ID)
	in := core.StartSession{ProjectID: idea.ProjectID, Agent: it.account.Provider, AccountID: it.account.ID, AccountWhy: it.account.Why, Title: title(idea.Text), Prompt: text, IdeaID: idea.ID, IdeaAuto: true, Own: own}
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
		err = s.deps.Sessions.Send(core.WithActor(ctx, idea.UserID), x.ID, s.deps.Files.AddIdeaFiles(core.WithActor(ctx, idea.UserID), x.ID, idea.ID, text))
	}
	s.deps.Log.Info("autoidea: started an idea", "idea", idea.ID, "session", x.ID, "project", idea.ProjectID, "account", x.AccountID)
	return errors.Join(err, aerr)
}

// message is what the session of an idea is told.
func (s *Service) message(ctx context.Context, i core.Idea) (string, core.OwnWork) {
	if i.Own() && s.deps.Own != nil {
		return i.Text + OwnNote(i.Reason, s.deps.Own.Direction(ctx, i.ProjectID)), core.OwnIdea
	}
	return i.Text + Note, ""
}

// deliverMaxAge bounds deliver: the events of an old session may be gone.
const deliverMaxAge = 24 * time.Hour

// deliver sends ideas with files that never reached their session: the files
// are fetched after the session exists, and galactusd may stop in between.
func (s *Service) deliver(ctx context.Context) error {
	if s.deps.Files == nil {
		return nil
	}
	ideas, err := s.deps.Ideas.Ideas(ctx, "", false)
	if err != nil {
		return err
	}
	sessions, err := s.deps.Sessions.List(ctx, "")
	if err != nil {
		return err
	}
	for _, i := range ideas {
		k := slices.IndexFunc(sessions, func(x core.Session) bool { return x.ID == i.SessionID })
		if !i.Auto || k < 0 {
			continue
		}
		x := sessions[k]
		// Failed: its runtime could not be set up because of the shutdown.
		if (x.State != core.SessionIdle && x.State != core.SessionFailed) || x.QueuedMessages > 0 ||
			s.now().Sub(x.CreatedAt) > deliverMaxAge || !s.deps.Files.IdeaHasFiles(ctx, i.ID) {
			continue
		}
		events, err := s.deps.Sessions.Events(ctx, x.ID, 0, 100)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(events, func(e core.Event) bool { return e.Kind == core.EventUser }) {
			continue
		}
		as := core.WithActor(ctx, i.UserID)
		text, _ := s.message(ctx, i)
		if err := s.deps.Sessions.Send(as, x.ID, s.deps.Files.AddIdeaFiles(as, x.ID, i.ID, text)); err != nil {
			s.deps.Log.Warn("autoidea: an idea could not be delivered to its session", "idea", i.ID, "session", x.ID, "err", err)
		}
	}
	return nil
}

func (s *Service) failed(ideaID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.failures[ideaID]
	wait := min(retryMin<<min(f.n, 10), retryMax)
	s.failures[ideaID] = failure{n: f.n + 1, until: s.now().Add(wait), reason: err.Error()}
}

// besideNote tells a session about the others at work in its project.
func besideNote(others []core.Session) string {
	if len(others) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n- Other sessions are working in this project right now, each in a working tree and on a branch of its own:\n")
	for _, x := range others {
		fmt.Fprintf(&b, "  - %q on %s\n", title(x.Title), x.Branch)
	}
	b.WriteString("  Stay clear of what is theirs. Where your idea needs or reworks what one of them is changing, do the rest first. What they push shows after `galactus sync` as origin/<branch>. Before you ship, sync and bring in the default branch: they may have shipped meanwhile. Test again only what their changes can affect in your work, or yours in theirs; if they have nothing to do with each other, nothing.")
	return b.String()
}

func title(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if r := []rune(strings.TrimSpace(line)); len(r) > 80 {
		return string(r[:79]) + "…"
	} else {
		return string(r)
	}
}
