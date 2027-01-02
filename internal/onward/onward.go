// Package onward is "Go on your own" (decision D197): Galactus develops a
// project further by itself, in rounds, without anybody writing requirements.
//
// A round is a session that understands the project, uses it, finds what holds
// it back and hands in ideas of its own, or says that nothing more is needed
// (internal/session/round.go has its task). This package decides when a round
// is due and keeps what is known of all of them: how the project is
// understood, which ideas came of it, and what the user refused or had undone.
//
// It starts nothing: internal/autoidea begins the rounds and the ideas, by the
// rules for all ideas and after those of the user.
package onward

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
	"github.com/megakuul/galactus/internal/ownpreset"
)

const (
	// Namespace holds one record per project, under its ID.
	Namespace = "onward"

	maxRounds    = 30
	maxIdeas     = 300
	maxDirection = 6000 // characters
	maxText      = 4000
	maxShort     = 1500

	// An idle session of a round without a result is told to go on by the
	// follow-up; after this long it has failed.
	roundPatience = 2 * time.Hour
	failPatience  = 24 * time.Hour
	// ideaPatience is how long the session of an idea may stand still without
	// a question before the idea counts as not delivered.
	ideaPatience = 6 * time.Hour
	maxFails     = 3
	retryAfter   = 6 * time.Hour
	maxWish      = 2000
	maxNeeds     = 40 // on the list at once
	maxNeed      = 300
	// askEvery bounds how often GitHub and the repository are asked.
	askEvery = 10 * time.Minute
)

type Deps struct {
	Store interface {
		KVGet(ctx context.Context, ns, key string) ([]byte, error)
		KVPut(ctx context.Context, ns, key string, value []byte) error
		KVList(ctx context.Context, ns string) (map[string][]byte, error)
	}
	Ideas interface {
		AddIdea(ctx context.Context, i core.Idea) (core.Idea, error)
		Ideas(ctx context.Context, projectID string, unassignedOnly bool) ([]core.Idea, error)
		RemoveIdea(ctx context.Context, ideaID string) error
		FinishIdea(ctx context.Context, ideaID string, done bool) error
		// Stages says how far the ideas of a project are, by ID.
		Stages(ctx context.Context, projectID string) (map[string]core.IdeaStage, error)
		Open(ctx context.Context, projectID string) ([]core.Question, error)
	}
	Sessions interface {
		List(ctx context.Context, projectID string) ([]core.Session, error)
		// AskedBy is who had a part in what a working tree's sessions did.
		AskedBy(ctx context.Context, projectID, checkoutID string) ([]core.Asked, error)
		Close(ctx context.Context, sessionID string) error
		Continuing(sessionID string) bool
		// LastSaid is the last message of a session's agent.
		LastSaid(ctx context.Context, sessionID string) string
		StartRound(ctx context.Context, in core.StartSession, history string) (core.Session, error)
		StartUndo(ctx context.Context, projectID, title, text, why, deliveries string) (core.Session, error)
	}
	Projects interface {
		Get(ctx context.Context, id string) (core.Project, error)
		CodeStates(ctx context.Context, projectID, before string, limit int) ([]core.CodeState, error)
		Deliveries(ctx context.Context, projectID string, limit int) ([]core.Delivered, error)
		Reached(ctx context.Context, projectID string) (shipped, proposed map[string]bool, err error)
		Merged(ctx context.Context, projectID string, sessionIDs []string) (bool, error)
		PullClosed(ctx context.Context, projectID string, sessionIDs []string) (bool, error)
	}
	// Wake has the automatic start look at once.
	Wake func()
	Log  *slog.Logger
}

type Service struct {
	deps Deps
	now  func() time.Time
	// mu guards the records from being read, changed and written at once.
	mu sync.Mutex
	// asked is when GitHub or a repository was last asked, by what about.
	asked map[string]time.Time
}

func New(deps Deps) *Service {
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	return &Service{deps: deps, now: time.Now, asked: map[string]time.Time{}}
}

// record is what is kept of a project.
type record struct {
	On        bool                 `json:"on"`
	User      string               `json:"user,omitempty"`
	Direction core.OnwardDirection `json:"direction,omitzero"`
	// Corrected is what the user made of the direction, which later rounds
	// may add to but not lose.
	Corrected string `json:"corrected,omitempty"`
	// Words are what people wrote to rounds and answered them. Later ideas
	// rest on it, whoever has it switched on then (D213), until somebody the
	// owner trusts, or the owner, writes the direction anew.
	Words  []core.Asked `json:"words,omitempty"`
	Rounds []round      `json:"rounds,omitempty"` // oldest first
	Ideas  []own        `json:"ideas,omitempty"`  // oldest first
	// Finished is why nothing more is needed, Commit what the default branch
	// was then. Look: the user wants it looked at again all the same.
	Finished   string    `json:"finished,omitempty"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
	Commit     string    `json:"commit,omitempty"`
	Look       bool      `json:"look,omitempty"`
	Fails      int       `json:"fails,omitempty"`
	Next       time.Time `json:"next,omitzero"` // no round before
	// Preset is what the next round works by; "" is core.OwnFree, which is all
	// there was at first.
	Preset core.OwnPreset `json:"preset,omitempty"`
	Wish   string         `json:"wish,omitempty"`
	// WishAt is when the user wrote it, Needs what it takes, NeedID the last ID
	// that was given out.
	WishAt time.Time `json:"wish_at,omitzero"`
	// Wished is who wrote the wish or changed the list. What is built for it
	// rests on their words, as on Words (D213).
	Wished []core.Asked   `json:"wished,omitempty"`
	Needs  []core.OwnNeed `json:"needs,omitempty"`
	NeedID int            `json:"need_id,omitempty"`
	// Row counts the rounds since the user last had a say.
	Row int `json:"row,omitempty"`
}

type round struct {
	core.RoundView
	Ideas int `json:"ideas"`
	// Listed: it changed what is needed, so somebody has to look afresh before
	// the project is finished.
	Listed bool `json:"listed,omitempty"`
}

type own struct {
	core.OwnIdeaView
	// Gone is refused, undone or moved once that is settled.
	Gone core.OwnIdeaState `json:"gone,omitempty"`
	// UndoClosed: the pull request that would undo it was closed.
	UndoClosed bool `json:"undo_closed,omitempty"`
	// Preset is that of the round it came from.
	Preset core.OwnPreset `json:"preset,omitempty"`
}

func (s *Service) load(ctx context.Context, projectID string) (record, error) {
	var r record
	b, err := s.deps.Store.KVGet(ctx, Namespace, projectID)
	if errors.Is(err, core.ErrNotFound) {
		return r, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		return r, fmt.Errorf("onward: the record of project %s: %w", projectID, err)
	}
	return r, nil
}

func (s *Service) save(ctx context.Context, projectID string, r record) error {
	if n := len(r.Rounds) - maxRounds; n > 0 {
		r.Rounds = r.Rounds[n:]
	}
	for i := 0; len(r.Ideas) > maxIdeas && i < len(r.Ideas); {
		if o := r.Ideas[i]; o.Gone == core.OwnRefused || o.UndoSession != "" {
			i++ // never forgotten
			continue
		}
		r.Ideas = slices.Delete(r.Ideas, i, i+1)
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.deps.Store.KVPut(ctx, Namespace, projectID, b)
}

// change reads, changes and stores the record of a project.
func (s *Service) change(ctx context.Context, projectID string, f func(*record) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load(ctx, projectID)
	if err != nil {
		return err
	}
	if err := f(&r); err != nil {
		return err
	}
	return s.save(ctx, projectID, r)
}

func (s *Service) wake() {
	if s.deps.Wake != nil {
		s.deps.Wake()
	}
}

// --------------------------------------------------------------- situation

// situation is what there is besides the record.
type situation struct {
	project  core.Project
	ideas    map[string]core.Idea
	stages   map[string]core.IdeaStage
	sessions map[string]core.Session
	next     map[string]string // the session that took over from one
	asking   map[string]bool
	// shipped and proposed are the sessions that put work onto the default
	// branch, and that opened a pull request.
	shipped, proposed map[string]bool
}

func (s *Service) look(ctx context.Context, projectID string) (situation, error) {
	v := situation{ideas: map[string]core.Idea{}, sessions: map[string]core.Session{}, next: map[string]string{}, asking: map[string]bool{}}
	var err error
	if v.project, err = s.deps.Projects.Get(ctx, projectID); err != nil {
		return v, err
	}
	// Of all projects: the user may have moved one.
	ideas, err := s.deps.Ideas.Ideas(ctx, "", false)
	if err != nil {
		return v, err
	}
	for _, i := range ideas {
		v.ideas[i.ID] = i
	}
	if v.stages, err = s.deps.Ideas.Stages(ctx, projectID); err != nil {
		return v, err
	}
	sessions, err := s.deps.Sessions.List(ctx, projectID)
	if err != nil {
		return v, err
	}
	for _, x := range sessions {
		v.sessions[x.ID] = x
		if x.HandoffFrom != "" {
			v.next[x.HandoffFrom] = x.ID
		}
	}
	questions, err := s.deps.Ideas.Open(ctx, projectID)
	if err != nil {
		return v, err
	}
	for _, q := range questions {
		v.asking[q.SessionID] = true
	}
	v.shipped, v.proposed, err = s.deps.Projects.Reached(ctx, projectID)
	return v, err
}

// any reports whether one of the sessions of a line is in the set.
func (v situation) any(set map[string]bool, id string) bool {
	return slices.ContainsFunc(v.line(id), func(x core.Session) bool { return set[x.ID] })
}

func (v situation) ids(id string) (out []string) {
	for _, x := range v.line(id) {
		out = append(out, x.ID)
	}
	return out
}

// line is the session with this ID and those that took over from it.
func (v situation) line(id string) (out []core.Session) {
	for id != "" && len(out) < 100 {
		if x, ok := v.sessions[id]; ok {
			out = append(out, x)
		}
		id = v.next[id]
	}
	return out
}

// last is the one that is at it now; its zero value is closed.
func (v situation) last(id string) core.Session {
	if l := v.line(id); len(l) > 0 {
		return l[len(l)-1]
	}
	return core.Session{State: core.SessionClosed}
}

// stands reports whether nothing more is to be expected of a session by
// itself: it is closed, or has stood still for so long without a question.
func (s *Service) stands(v situation, x core.Session, patience time.Duration) bool {
	switch x.State {
	case core.SessionClosed:
		return true
	case core.SessionIdle, core.SessionFailed, core.SessionPaused:
		return !v.asking[x.ID] && x.QueuedMessages == 0 && !s.deps.Sessions.Continuing(x.ID) && s.now().Sub(x.UpdatedAt) >= patience
	}
	return false
}

// state says how far one of its ideas is; busy, whether the next round waits
// for it.
func (s *Service) state(v situation, o own) (st core.OwnIdeaState, busy bool) {
	switch {
	case o.Gone != "":
		return o.Gone, false
	case o.UndoSession != "":
		return s.undoing(v, o)
	}
	i := v.ideas[o.ID]
	switch v.stages[o.ID] {
	case core.IdeaNotStarted:
		if i.Hold {
			return core.OwnHeld, false
		}
		return s.waiting(v, i)
	case core.IdeaFinished:
		return core.OwnDone, false
	case core.IdeaPullRequest:
		return core.OwnPullRequest, false
	case core.IdeaWorking:
		x := v.last(i.SessionID)
		switch {
		case v.asking[x.ID] && !x.AtWork():
			return core.OwnAsking, false
		case !s.stands(v, x, ideaPatience):
			return core.OwnWorking, true
		case v.any(v.shipped, i.SessionID):
			return core.OwnDone, false
		case v.any(v.proposed, i.SessionID):
			return core.OwnPullRequest, false
		}
	}
	return core.OwnStopped, false
}

// waiting is the state of an idea without a session. It comes to nothing with
// the one it builds on, and waits for the user where that one does.
func (s *Service) waiting(v situation, i core.Idea) (core.OwnIdeaState, bool) {
	busy := true
	for _, id := range i.After {
		first, ok := v.ideas[id]
		if !ok || v.stages[id] == core.IdeaFinished {
			continue
		}
		if !first.Own() {
			busy = false
			continue
		}
		st, b := s.state(v, own{OwnIdeaView: core.OwnIdeaView{ID: id}})
		if st == core.OwnStopped {
			return core.OwnStopped, false
		}
		busy = busy && b
	}
	return core.OwnPlanned, busy
}

// undoing is the state of an idea the user wants undone, as long as that is
// not settled.
func (s *Service) undoing(v situation, o own) (core.OwnIdeaState, bool) {
	x := v.last(o.UndoSession)
	switch {
	case o.UndoClosed:
		return core.OwnUndoFailed, false
	case v.asking[x.ID] && !x.AtWork():
		return core.OwnUndoing, false
	case !s.stands(v, x, roundPatience):
		return core.OwnUndoing, true
	case v.any(v.shipped, o.UndoSession) || v.any(v.proposed, o.UndoSession):
		return core.OwnUndoing, false
	}
	return core.OwnUndoFailed, false
}

// unwanted reports whether the user refused an idea or wants it undone.
func unwanted(st core.OwnIdeaState) bool {
	return st == core.OwnRefused || st == core.OwnUndone || st == core.OwnUndoing || st == core.OwnUndoFailed
}

// counts reports whether an idea takes one of the places (ownpreset.Limits).
func counts(st core.OwnIdeaState) bool {
	return st == core.OwnPlanned || st == core.OwnWorking || st == core.OwnAsking || st == core.OwnPullRequest
}

// catchUp brings the record up to what happened since: rounds that ended, and
// ideas the user removed, moved or changed. It reports whether it changed.
func (s *Service) catchUp(ctx context.Context, v situation, r *record) bool {
	changed, now := false, s.now()
	// One that was started when galactusd went down is not in the record.
	for _, x := range v.sessions {
		if x.Own == core.OwnRound && x.HandoffFrom == "" && x.State != core.SessionClosed &&
			!slices.ContainsFunc(r.Rounds, func(k round) bool { return k.SessionID == x.ID }) {
			r.begin(x)
			changed = true
		}
	}
	for k := range r.Rounds {
		o := &r.Rounds[k]
		if !o.Ended.IsZero() {
			continue
		}
		x := v.last(o.SessionID)
		has := o.Found != "" || o.Finished != ""
		still := now.Sub(x.UpdatedAt)
		over := x.State == core.SessionClosed ||
			x.State == core.SessionIdle && x.QueuedMessages == 0 && !s.deps.Sessions.Continuing(x.ID) && (has || still > roundPatience) ||
			x.State == core.SessionFailed && (has || still > failPatience) ||
			x.State == core.SessionPaused && has
		if !over {
			continue
		}
		changed = true
		o.Ended = now
		switch {
		case o.Finished != "":
			r.Finished, r.FinishedAt, r.Fails, r.Next = o.Finished, now, 0, time.Time{}
			r.Commit = s.tip(ctx, v.project.ID)
		case has || o.Ideas > 0:
			r.Fails, r.Next = 0, time.Time{}
			if o.Ideas == 0 {
				r.Next = now.Add(ownpreset.Of(o.Preset).EmptyWait)
			}
		default:
			o.Failed = true
			r.Fails++
			r.Next = now.Add(retryAfter << min(r.Fails-1, 4))
		}
	}
	for k := range r.Ideas {
		o := &r.Ideas[k]
		if o.Gone != "" {
			continue
		}
		if o.UndoSession != "" {
			changed = s.settleUndo(ctx, v, o) || changed
			continue
		}
		i, there := v.ideas[o.ID]
		switch {
		case !there:
			// Only somebody who does not want it removes one that waits.
			o.Gone, o.RefusedAt, changed = core.OwnRefused, now, true
			continue
		case i.ProjectID != v.project.ID:
			o.Gone, changed = core.OwnMoved, true
			continue
		}
		if i.SessionID != o.SessionID || i.Text != o.Text {
			o.SessionID, o.Text, o.Title, changed = i.SessionID, i.Text, i.Title(), true
		}
		if st, _ := s.state(v, *o); st == core.OwnPullRequest && s.mayAsk("pull:"+o.ID) {
			ids := v.ids(o.SessionID)
			if closed, err := s.deps.Projects.PullClosed(ctx, v.project.ID, ids); err != nil {
				s.deps.Log.Info("onward: asking about a pull request", "idea", o.ID, "err", err)
			} else if closed {
				o.Gone, o.RefusedAt, o.Why, changed = core.OwnRefused, now, "Its pull request was closed.", true
			} else if merged, err := s.deps.Projects.Merged(ctx, v.project.ID, ids); err == nil && merged {
				if err := s.deps.Ideas.FinishIdea(ctx, o.ID, true); err == nil {
					v.stages[o.ID] = core.IdeaFinished
				}
			}
		}
	}
	return changed
}

// settleUndo notes that an idea is out of the product, which is so only once
// that is delivered, or that its pull request was turned down.
func (s *Service) settleUndo(ctx context.Context, v situation, o *own) bool {
	if o.UndoClosed || v.last(o.UndoSession).AtWork() {
		return false
	}
	done := v.any(v.shipped, o.UndoSession)
	if !done && v.any(v.proposed, o.UndoSession) && s.mayAsk("pull:"+o.UndoSession) {
		ids := v.ids(o.UndoSession)
		closed, err := s.deps.Projects.PullClosed(ctx, v.project.ID, ids)
		if err == nil && !closed {
			done, err = s.deps.Projects.Merged(ctx, v.project.ID, ids)
		}
		if err != nil {
			s.deps.Log.Info("onward: asking about a pull request", "idea", o.ID, "err", err)
			return false
		}
		o.UndoClosed = closed
	}
	if done {
		o.Gone = core.OwnUndone
	}
	return done || o.UndoClosed
}

func (r *record) begin(x core.Session) {
	n := 1
	if len(r.Rounds) > 0 {
		n = r.Rounds[len(r.Rounds)-1].N + 1
	}
	r.Rounds = append(r.Rounds, round{RoundView: core.RoundView{N: n, SessionID: x.ID, Began: x.CreatedAt, Preset: r.Preset}})
	r.Row++
	// What was wanted is under way.
	r.Look, r.Finished, r.FinishedAt, r.Commit, r.Next = false, "", time.Time{}, "", time.Time{}
}

// mayAsk is true once in askEvery. Call it with mu held.
func (s *Service) mayAsk(what string) bool {
	if s.now().Sub(s.asked[what]) < askEvery {
		return false
	}
	s.asked[what] = s.now()
	return true
}

// tip is the commit of the default branch, "" if unknown.
func (s *Service) tip(ctx context.Context, projectID string) string {
	states, err := s.deps.Projects.CodeStates(ctx, projectID, "", 1)
	if err != nil || len(states) == 0 {
		return ""
	}
	return states[0].Commit
}

// stand says what happens next in a project.
func (s *Service) stand(ctx context.Context, v situation, r *record) (st core.OnwardState, reason string, at time.Time, changed bool) {
	now := s.now()
	if !r.On {
		return core.OnwardOff, "", time.Time{}, false
	}
	if n := len(r.Rounds); n > 0 && r.Rounds[n-1].Ended.IsZero() {
		return core.OnwardLooking, "", time.Time{}, false
	}
	taken := 0
	for _, o := range r.Ideas {
		state, busy := s.state(v, o)
		if busy {
			return core.OnwardBuilding, "", time.Time{}, false
		}
		if counts(state) {
			taken++
		}
	}
	limit := ownpreset.Of(r.Preset)
	switch {
	case r.Look:
	case r.Finished != "":
		if limit.Settled == 0 || now.Sub(r.FinishedAt) < limit.Settled || !s.mayAsk("tip:"+v.project.ID) {
			return core.OnwardFinished, r.Finished, r.FinishedAt, false
		}
		for _, x := range v.sessions {
			if x.Working(now) {
				return core.OnwardFinished, r.Finished, r.FinishedAt, false // it is just changing
			}
		}
		tip := s.tip(ctx, v.project.ID)
		if tip == "" || tip == r.Commit {
			return core.OnwardFinished, r.Finished, r.FinishedAt, false
		}
		r.Look, r.Row, changed = true, 0, true
	case limit.Rounds > 0 && r.Row >= limit.Rounds && r.Preset == core.OwnPolish:
		// It would always find something.
		r.Finished = fmt.Sprintf("It polished in %d rounds in a row. What is left to find is probably too small to matter.", r.Row)
		r.FinishedAt, r.Commit = now, s.tip(ctx, v.project.ID)
		return core.OnwardFinished, r.Finished, r.FinishedAt, true
	case limit.Rounds > 0 && r.Row >= limit.Rounds:
		return core.OnwardStuck, fmt.Sprintf("after %d rounds in a row not everything on the list works", r.Row), time.Time{}, false
	case r.Fails >= maxFails:
		return core.OnwardStuck, fmt.Sprintf("%d rounds in a row came to no result", r.Fails), time.Time{}, false
	case r.Next.After(now):
		return core.OnwardLater, "", r.Next, false
	}
	if taken >= limit.Ideas {
		return core.OnwardAnswers, fmt.Sprintf("%d of its ideas wait for you", taken), time.Time{}, changed
	}
	return core.OnwardDue, "", time.Time{}, changed
}

// ------------------------------------------------------- automatic start

// Look implements autoidea.Own.
func (s *Service) Look(ctx context.Context) (on map[string]string, due []core.OwnDue, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	on = map[string]string{}
	all, err := s.deps.Store.KVList(ctx, Namespace)
	if err != nil {
		return nil, nil, err
	}
	for id, b := range all {
		var r record
		if err := json.Unmarshal(b, &r); err != nil {
			s.deps.Log.Warn("onward: a record cannot be read", "project", id, "err", err)
			continue
		}
		if !r.On {
			continue
		}
		v, err := s.look(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			continue // deleted
		}
		if err != nil {
			return nil, nil, err
		}
		on[id] = cmp.Or(r.User, "-")
		if v.project.Archived {
			continue
		}
		changed := s.catchUp(ctx, v, &r)
		state, _, _, more := s.stand(ctx, v, &r)
		if changed || more {
			if err := s.save(ctx, id, r); err != nil {
				return nil, nil, err
			}
		}
		if state == core.OnwardDue {
			due = append(due, core.OwnDue{ProjectID: id, UserID: r.User})
		}
	}
	slices.SortFunc(due, func(a, b core.OwnDue) int { return cmp.Compare(a.ProjectID, b.ProjectID) })
	return on, due, nil
}

// Begin implements autoidea.Own.
func (s *Service) Begin(ctx context.Context, projectID string, with core.Picked) (x core.Session, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load(ctx, projectID)
	if err != nil {
		return x, err
	}
	v, err := s.look(ctx, projectID)
	if err != nil {
		return x, err
	}
	if n := len(r.Rounds); !r.On || n > 0 && r.Rounds[n-1].Ended.IsZero() {
		return x, fmt.Errorf("%w: no round is to begin", core.ErrConflict)
	}
	n := 1
	if len(r.Rounds) > 0 {
		n = r.Rounds[len(r.Rounds)-1].N + 1
	}
	x, err = s.deps.Sessions.StartRound(core.WithActor(ctx, r.User), core.StartSession{
		ProjectID: projectID, Agent: with.Provider, AccountID: with.ID, AccountWhy: with.Why,
		Title: fmt.Sprintf("Going on by itself, round %d", n), Preset: r.Preset,
	}, s.history(ctx, v, r))
	if x.ID == "" {
		return x, err
	}
	r.begin(x)
	return x, errors.Join(err, s.save(ctx, projectID, r))
}

// Direction implements autoidea.Own.
func (s *Service) Direction(ctx context.Context, projectID string) string {
	r, err := s.load(ctx, projectID)
	if err != nil {
		return ""
	}
	return r.Direction.Text
}

// ForIdea says by which preset an idea of Galactus is built, and what its
// session has to know of the wish, as text. It takes no lock: a session asks
// while it starts.
func (s *Service) ForIdea(ctx context.Context, projectID, ideaID string) (core.OwnPreset, string) {
	r, err := s.load(ctx, projectID)
	if err != nil {
		s.deps.Log.Warn("onward: the preset of an idea cannot be told", "idea", ideaID, "err", err)
		return "", ""
	}
	o, err := find(&r, ideaID)
	if err != nil {
		return "", ""
	}
	if o.Preset != core.OwnBuild {
		return o.Preset, ""
	}
	var b strings.Builder
	b.WriteString("What the user wished for, in their words:\n" + quote(r.Wish) + "\nWhat a finished version has to do:\n")
	for _, n := range r.Needs {
		if n.Dropped != "" {
			continue
		}
		b.WriteString("- " + needLine(n))
		if slices.Contains(o.Needs, n.ID) {
			b.WriteString(" <- this idea is for it")
		}
		b.WriteString("\n")
	}
	return o.Preset, b.String()
}

func quote(t string) string {
	return "> " + strings.ReplaceAll(strings.TrimSpace(t), "\n", "\n> ") + "\n"
}

// needLine is a need as agents read it.
func needLine(n core.OwnNeed) string {
	who := ""
	switch {
	case n.ByUser:
		who = " (the user's words)"
	case n.Assumed:
		who = " (assumed by Galactus)"
	}
	st := "not looked at yet"
	switch {
	case n.Has:
		st = fmt.Sprintf("works, seen in round %d", n.Round)
	case n.Round > 0:
		st = fmt.Sprintf("missing in round %d", n.Round)
	}
	if n.Seen != "" {
		st += ": " + strings.Join(strings.Fields(n.Seen), " ")
	}
	return fmt.Sprintf("%s: %s%s [%s]", n.ID, n.Text, who, st)
}

// wishes is what a round of a preset is told besides.
func (r *record) wishes(b *strings.Builder) {
	limit := ownpreset.Of(r.Preset)
	switch r.Preset {
	case core.OwnPolish:
		fmt.Fprintf(b, "\n# The user chose \"Polish it\"\n\nThis is round %d of at most %d in a row.\n", r.Row+1, limit.Rounds)
		return
	case core.OwnBuild:
	default:
		return
	}
	fmt.Fprintf(b, "\n# The user chose \"Build it\" and wishes for\n\n%s\nWritten %s.\n\n# What a finished version has to do\n\n", quote(r.Wish), r.WishAt.UTC().Format("2006-01-02 15:04"))
	var gone []core.OwnNeed
	n := 0
	for _, x := range r.Needs {
		if x.Dropped != "" {
			gone = append(gone, x)
			continue
		}
		n++
		b.WriteString("- " + needLine(x) + "\n")
	}
	if n == 0 {
		b.WriteString("Nothing is on the list yet.\n")
	}
	for i, x := range gone {
		if i == 0 {
			b.WriteString("\nTaken off the list; do not put it back or build it:\n\n")
		}
		by := "by Galactus"
		if x.Dropped == byUser {
			by = "by the user"
		}
		fmt.Fprintf(b, "- %s: %s (%s%s)\n", x.ID, x.Text, by, strings.TrimRight(": "+x.Seen, ": "))
	}
}

const (
	byUser     = "user"
	byGalactus = "galactus"
)

// history is what a round is told about those before it.
func (s *Service) history(ctx context.Context, v situation, r record) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# What Galactus did on its own in %s\n\nTimes are UTC.\n", v.project.Name)
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") }

	r.wishes(&b)
	b.WriteString("\n# How the project is understood so far\n\n")
	switch {
	case r.Direction.Text == "":
		b.WriteString("Nothing is written down yet.\n")
	case r.Direction.ByUser:
		fmt.Fprintf(&b, "The user corrected this on %s. Keep what it says; add only what is missing.\n\n%s", stamp(r.Direction.At), quote(r.Direction.Text))
	default:
		b.WriteString(quote(r.Direction.Text))
		if r.Corrected != "" && r.Corrected != r.Direction.Text {
			b.WriteString("\nThe user's own last correction, which must not get lost in it:\n\n" + quote(r.Corrected))
		}
	}

	var gone, others []own
	for _, o := range slices.Backward(r.Ideas) {
		if o.State, _ = s.state(v, o); unwanted(o.State) {
			gone = append(gone, o)
		} else {
			others = append(others, o)
		}
	}
	b.WriteString("\n# Refused or undone by the user: never again\n\n")
	if len(gone) == 0 {
		b.WriteString("Nothing.\n")
	}
	for _, o := range gone {
		what := string(o.State)
		switch o.State {
		case core.OwnUndoing:
			what = "is being undone, may still be in the product; asked for"
		case core.OwnUndoFailed:
			what = "still in the product, the session that was to undo it delivered nothing; asked for"
		}
		fmt.Fprintf(&b, "- %s (%s %s)\n", o.Title, what, stamp(o.RefusedAt))
		if o.Why != "" {
			b.WriteString("  The user: " + strings.Join(strings.Fields(o.Why), " ") + "\n")
		}
	}
	b.WriteString("\n# Other ideas of Galactus, newest first\n\n")
	if len(others) == 0 {
		b.WriteString("None.\n")
	}
	for _, o := range others {
		state := map[core.OwnIdeaState]string{
			core.OwnPlanned: "waits to be built", core.OwnHeld: "kept for later by the user", core.OwnWorking: "is being built",
			core.OwnAsking: "waits for an answer of the user", core.OwnPullRequest: "its pull request waits for the user",
			core.OwnDone: "built and delivered", core.OwnStopped: "not delivered: its session stopped", core.OwnMoved: "moved to another project by the user",
		}[o.State]
		fmt.Fprintf(&b, "- Round %d: %s: %s\n  Why: %s\n", o.Round, o.Title, state, strings.Join(strings.Fields(o.Reason), " "))
		if said := s.said(ctx, v, o); said != "" {
			b.WriteString("  What came of it: " + strings.Join(strings.Fields(said), " ") + "\n")
		}
	}
	b.WriteString("\n# What earlier rounds found, newest first\n")
	if len(r.Rounds) == 0 {
		b.WriteString("\nThis is the first round.\n")
	}
	for _, k := range slices.Backward(r.Rounds) {
		fmt.Fprintf(&b, "\n## Round %d, %s\n\n", k.N, stamp(k.Began))
		switch {
		case k.Failed:
			b.WriteString("It ended without a result.\n")
		case k.Finished != "":
			b.WriteString("It called the project finished:\n" + quote(k.Finished))
		}
		if k.Found != "" {
			b.WriteString(quote(k.Found))
		}
	}
	return b.String()
}

// ----------------------------------------------------- what a round hands in

// roundOf finds the round a session belongs to, whose ID may be that of a
// session that took over. Call it with mu held.
func (s *Service) roundOf(ctx context.Context, sessionID string) (situation, record, int, error) {
	fail := func(err error) (situation, record, int, error) { return situation{}, record{}, 0, err }
	no := fmt.Errorf("%w: this session is no round of “Go on your own”", core.ErrForbidden)
	sessions, err := s.deps.Sessions.List(ctx, "")
	if err != nil {
		return fail(err)
	}
	k := slices.IndexFunc(sessions, func(x core.Session) bool { return x.ID == sessionID })
	if k < 0 || sessions[k].Own != core.OwnRound {
		return fail(no)
	}
	projectID := sessions[k].ProjectID
	r, err := s.load(ctx, projectID)
	if err != nil {
		return fail(err)
	}
	v, err := s.look(ctx, projectID)
	if err != nil {
		return fail(err)
	}
	if !r.On {
		return fail(fmt.Errorf("%w: the user has switched “Go on your own” off. Stop here", core.ErrConflict))
	}
	for i := range slices.Backward(r.Rounds) {
		if slices.ContainsFunc(v.line(r.Rounds[i].SessionID), func(x core.Session) bool { return x.ID == sessionID }) {
			return v, r, i, nil
		}
	}
	return fail(no)
}

// asked is whose words an idea of a round with this preset rests on.
func (r *record) asked(p core.OwnPreset) []core.Asked {
	if p != core.OwnBuild {
		return slices.Clone(r.Words)
	}
	return slices.Concat(r.Words, r.Wished)
}

// wished notes that somebody wrote the wish, or an entry of the list.
func (r *record) wished(ctx context.Context, text string, at time.Time, wish bool) {
	user := core.Actor(ctx)
	if wish && !slices.ContainsFunc(r.Needs, func(n core.OwnNeed) bool { return n.ByUser }) {
		r.Wished = nil // nothing of what others wrote is left
	}
	if user == "" || slices.ContainsFunc(r.Wished, func(a core.Asked) bool { return a.UserID == user }) {
		return
	}
	if t := []rune(text); len(t) > maxShort {
		text = string(t[:maxShort]) + "…"
	}
	r.Wished = append(r.Wished, core.Asked{UserID: user, How: core.AskedMessage, Text: text, At: at})
}

// hear adds to r.Words what people said to the round that hands something in.
func (s *Service) hear(ctx context.Context, v situation, r *record, sessionID string) error {
	x, ok := v.sessions[sessionID]
	if !ok {
		return fmt.Errorf("session %s: %w", sessionID, core.ErrNotFound)
	}
	asked, err := s.deps.Sessions.AskedBy(ctx, v.project.ID, x.Checkout())
	if err != nil {
		return fmt.Errorf("who wrote to this round: %w", err)
	}
	for _, a := range asked {
		if a.How == core.AskedStart || slices.ContainsFunc(r.Words, func(o core.Asked) bool { return o.UserID == a.UserID && o.How == a.How }) {
			continue
		}
		if t := []rune(a.Text); len(t) > maxShort {
			a.Text = string(t[:maxShort]) + "…"
		}
		r.Words = append(r.Words, a)
	}
	return nil
}

// AddOwnIdea implements core.OwnRounds. It also takes what a round thinks of
// after it ended, when the answer to a question arrives.
func (s *Service) AddOwnIdea(ctx context.Context, sessionID string, in core.OwnIdeaInput) (core.Idea, error) {
	var none core.Idea
	in.Text, in.Reason = strings.TrimSpace(in.Text), strings.TrimSpace(in.Reason)
	defer s.wake()
	switch {
	case in.Text == "" || len([]rune(in.Text)) > maxText || len([]rune(in.Now)) > maxShort:
		return none, fmt.Errorf("%w: an idea has 1 to %d characters", core.ErrInvalid, maxText)
	case in.Reason == "" || len([]rune(in.Reason)) > maxShort:
		return none, fmt.Errorf("%w: every idea needs its reason, up to %d characters: why the project is better with it", core.ErrInvalid, maxShort)
	case in.Priority == core.PriorityHigh:
		return none, fmt.Errorf("%w: only the user says that something is urgent", core.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, r, k, err := s.roundOf(ctx, sessionID)
	if err != nil {
		return none, err
	}
	s.catchUp(ctx, v, &r)
	preset := r.Rounds[k].Preset
	limit := ownpreset.Of(preset)
	in.Now = strings.TrimSpace(in.Now)
	if in, err = r.fits(preset, limit, in); err != nil {
		return none, err
	}
	title, taken := core.Idea{Text: in.Text}.Title(), 0
	for _, o := range r.Ideas {
		st, _ := s.state(v, o)
		if counts(st) {
			taken++
		}
		if !strings.EqualFold(strings.TrimSpace(o.Title), title) {
			continue
		}
		switch {
		case unwanted(st):
			return none, fmt.Errorf("%w: the user did not want “%s”. Leave it", core.ErrConflict, o.Title)
		case counts(st) || st == core.OwnHeld || st == core.OwnDone:
			return none, fmt.Errorf("%w: “%s” is there already (%s)", core.ErrConflict, o.Title, st)
		}
	}
	if taken >= limit.Ideas {
		return none, fmt.Errorf("%w: %d ideas of Raincall wait or are being built in this project, and more are not allowed at once. The next round can take this up", core.ErrConflict, taken)
	}
	if err := s.hear(ctx, v, &r, sessionID); err != nil {
		return none, err
	}
	idea, err := s.deps.Ideas.AddIdea(core.WithActor(ctx, r.User), core.Idea{ProjectID: v.project.ID, UserID: r.User, Earlier: r.asked(preset),
		Text: in.Text, Reason: in.Reason, Source: core.IdeaSourceOwn, Priority: in.Priority, After: in.After})
	if err != nil {
		return none, err
	}
	r.Ideas = append(r.Ideas, own{Preset: preset, OwnIdeaView: core.OwnIdeaView{Needs: in.For, ID: idea.ID, Round: r.Rounds[k].N, Title: idea.Title(), Text: idea.Text, Reason: idea.Reason, At: idea.CreatedAt}})
	r.Rounds[k].Ideas++
	r.Rounds[k].Finished = "" // it thought of something after all
	if !r.Rounds[k].Ended.IsZero() {
		r.Finished, r.Next = "", time.Time{}
	}
	return idea, s.save(ctx, v.project.ID, r)
}

// fits refuses an idea that is not what the preset is for. It returns it with
// what its session has to know in the text.
func (r *record) fits(preset core.OwnPreset, limit ownpreset.Limits, in core.OwnIdeaInput) (core.OwnIdeaInput, error) {
	if n := len([]rune(in.Text)); n > limit.IdeaText {
		return in, fmt.Errorf("%w: the text has %d characters, at most %d in “%s”. What needs more words is more than one small change", core.ErrInvalid, n, limit.IdeaText, ownpreset.Name(preset))
	}
	if len(in.For) > 0 && preset != core.OwnBuild {
		return in, fmt.Errorf("%w: --for is for a project that is built after a wish", core.ErrInvalid)
	}
	switch preset {
	case core.OwnPolish:
		if in.Now == "" {
			return in, fmt.Errorf("%w: say how it is now with --now, measured or as you saw it. Without that nobody can compare before and after", core.ErrInvalid)
		}
	case core.OwnBuild:
		if len(in.For) == 0 {
			return in, fmt.Errorf("%w: say with --for which entries of the list it is for. What is for none of them is not needed for the wish; if something is missing on the list, add it with --need or --assumed first", core.ErrInvalid)
		}
		slices.Sort(in.For)
		in.For = slices.Compact(in.For)
		for _, id := range in.For {
			if _, err := r.need(id); err != nil {
				return in, err
			}
		}
	}
	if in.Now != "" {
		in.Text += "\n\nHow it is now: " + in.Now
	}
	return in, nil
}

// need finds an entry of the list that is still on it.
func (r *record) need(id string) (*core.OwnNeed, error) {
	k := slices.IndexFunc(r.Needs, func(n core.OwnNeed) bool { return n.ID == id })
	switch {
	case k < 0:
		return nil, fmt.Errorf("%w: there is no %q on the list of what is needed", core.ErrInvalid, id)
	case r.Needs[k].Dropped == byUser:
		return nil, fmt.Errorf("%w: the user took %s off the list: %s. Leave it", core.ErrConflict, id, r.Needs[k].Text)
	case r.Needs[k].Dropped != "":
		return nil, fmt.Errorf("%w: %s was taken off the list", core.ErrConflict, id)
	}
	return &r.Needs[k], nil
}

func (r *record) addNeed(n core.OwnNeed) (core.OwnNeed, error) {
	n.Text = strings.Join(strings.Fields(n.Text), " ")
	if n.Text == "" || len([]rune(n.Text)) > maxNeed {
		return n, fmt.Errorf("%w: an entry of the list has 1 to %d characters: one thing somebody can do or rely on", core.ErrInvalid, maxNeed)
	}
	live := 0
	for _, x := range r.Needs {
		same := strings.EqualFold(x.Text, n.Text)
		switch {
		case same && x.Dropped == byUser && !n.ByUser:
			return n, fmt.Errorf("%w: the user took this off the list: %s", core.ErrConflict, x.Text)
		case same && x.Dropped == "":
			return n, fmt.Errorf("%w: it is on the list already, as %s", core.ErrConflict, x.ID)
		case x.Dropped == "":
			live++
		}
	}
	if live >= maxNeeds {
		return n, fmt.Errorf("%w: the list has %d entries, the most it may have. Keep to what a finished version needs", core.ErrConflict, live)
	}
	r.NeedID++
	n.ID = fmt.Sprintf("n%d", r.NeedID)
	r.Needs = append(r.Needs, n)
	return n, nil
}

// judge takes what a round says of the list.
func (r *record) judge(k int, in core.RoundResult) (added []core.OwnNeed, err error) {
	round := &r.Rounds[k]
	if len(in.Need)+len(in.Assumed)+len(in.Has)+len(in.Lacks)+len(in.Drop) == 0 {
		return nil, nil
	}
	if round.Preset != core.OwnBuild {
		return nil, fmt.Errorf("%w: only a project that is built after a wish has a list of what is needed", core.ErrInvalid)
	}
	for _, l := range []struct {
		texts   []string
		assumed bool
	}{{in.Need, false}, {in.Assumed, true}} {
		for _, t := range l.texts {
			n, err := r.addNeed(core.OwnNeed{Text: t, Assumed: l.assumed, Seen: "new", Round: round.N})
			if err != nil {
				return nil, err
			}
			added, round.Listed = append(added, n), true
		}
	}
	for _, l := range []struct {
		says map[string]string
		do   func(n *core.OwnNeed) error
	}{
		{in.Has, func(n *core.OwnNeed) error { n.Has = true; return nil }},
		{in.Lacks, func(n *core.OwnNeed) error { n.Has = false; return nil }},
		{in.Drop, func(n *core.OwnNeed) error {
			if n.ByUser {
				return fmt.Errorf("%w: the user wrote %s, so it stays", core.ErrConflict, n.ID)
			}
			n.Dropped, round.Listed = byGalactus, true
			return nil
		}},
	} {
		for id, seen := range l.says {
			n, err := r.need(id)
			if err != nil {
				return nil, err
			}
			if seen = strings.TrimSpace(seen); seen == "" || len([]rune(seen)) > maxNeed {
				return nil, fmt.Errorf("%w: %s: say what you saw, in 1 to %d characters", core.ErrInvalid, id, maxNeed)
			}
			if err := l.do(n); err != nil {
				return nil, err
			}
			n.Seen, n.Round = seen, round.N
		}
	}
	return added, nil
}

// whole refuses the end of a round of core.OwnBuild that did not compare the
// product with the whole list, or that leaves a gap nobody is going to fill.
func (s *Service) whole(v situation, r *record, k int, finished bool) error {
	n := r.Rounds[k].N
	var unseen, lacks []string
	live := 0
	for _, x := range r.Needs {
		switch {
		case x.Dropped != "":
			continue
		case x.Round != n:
			unseen = append(unseen, x.ID)
		case !x.Has:
			lacks = append(lacks, x.ID)
		}
		live++
	}
	switch {
	case live == 0:
		return fmt.Errorf("%w: there is no list yet of what a finished version has to do. Make it with --need and --assumed first", core.ErrConflict)
	case len(unseen) > 0:
		return fmt.Errorf("%w: this round has not looked at %s. Try each in the running product and say --has \"ID: what you saw\" or --lacks \"ID: what is missing\"", core.ErrConflict, strings.Join(unseen, ", "))
	case finished && len(lacks) > 0:
		return fmt.Errorf("%w: it is not finished: %s is missing. Plan it, or take it off the list with --drop if the wish does not need it", core.ErrConflict, strings.Join(lacks, ", "))
	case finished && r.Rounds[k].Listed && n > 1:
		return fmt.Errorf("%w: this round changed the list, so it cannot call it finished as well. End it with --found alone; the next round looks at everything once more", core.ErrConflict)
	case len(lacks) == 0:
		return nil
	}
	// Somebody has to be at what is missing: an idea, or the user.
	for _, o := range r.Ideas {
		if st, _ := s.state(v, o); counts(st) || st == core.OwnHeld {
			return nil
		}
	}
	for id := range v.asking {
		if v.sessions[id].Own != "" {
			return nil
		}
	}
	return fmt.Errorf("%w: %s is missing, and nothing is planned for it. File an idea, or ask the user if it depends on them", core.ErrConflict, strings.Join(lacks, ", "))
}

// EndRound implements core.OwnRounds.
func (s *Service) EndRound(ctx context.Context, sessionID string, in core.RoundResult) ([]core.OwnNeed, error) {
	in.Direction, in.Found, in.Finished = strings.TrimSpace(in.Direction), strings.TrimSpace(in.Found), strings.TrimSpace(in.Finished)
	switch {
	case in.Empty():
		return nil, fmt.Errorf("%w: nothing was handed in", core.ErrInvalid)
	case len([]rune(in.Direction)) > maxDirection:
		return nil, fmt.Errorf("%w: the direction is a short text, up to %d characters", core.ErrInvalid, maxDirection)
	case len([]rune(in.Found)) > maxShort || len([]rune(in.Finished)) > maxShort:
		return nil, fmt.Errorf("%w: up to %d characters each", core.ErrInvalid, maxShort)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, r, k, err := s.roundOf(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if in.Finished != "" && r.Rounds[k].Ideas > 0 {
		return nil, fmt.Errorf("%w: this round has ideas, so the project is not finished. Leave --finished out", core.ErrConflict)
	}
	added, err := r.judge(k, in)
	if err != nil {
		return nil, err
	}
	if r.Rounds[k].Preset == core.OwnBuild && (in.Found != "" || in.Finished != "") {
		if err := s.whole(v, &r, k, in.Finished != ""); err != nil {
			return nil, err
		}
	}
	if err := s.hear(ctx, v, &r, sessionID); err != nil {
		return nil, err
	}
	if in.Direction != "" {
		if r.Direction.ByUser {
			r.Corrected = r.Direction.Text
		}
		r.Direction = core.OnwardDirection{Text: in.Direction, At: s.now()}
	}
	r.Rounds[k].Found = cmp.Or(in.Found, r.Rounds[k].Found)
	r.Rounds[k].Finished = cmp.Or(in.Finished, r.Rounds[k].Finished)
	return added, s.save(ctx, v.project.ID, r)
}
