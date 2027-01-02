// Package inbox implements core.Inbox: questions agents file while blocked
// on a decision (requirement R1.5) and ideas the user drops without a session.
package inbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// waiter is shared by every Wait call on one question. ch is closed when the
// question is answered; n counts the Wait calls still holding it so the entry
// can be dropped when the last one gives up.
type waiter struct {
	ch chan struct{}
	n  int
}

type Inbox struct {
	store core.Store
	bus   core.Bus
	now   func() time.Time

	// Barred reports whether a session must not work, because its user is
	// blocked, disabled or removed. Set before use; nil bars none.
	Barred func(ctx context.Context, sessionID string) bool

	// Concerns is whom a question of a session is for, MayAnswer whether a user
	// can answer one of the project. Set before use; without them every
	// question is for everyone.
	Concerns  func(ctx context.Context, sessionID, projectID string) string
	MayAnswer func(ctx context.Context, userID, projectID string) bool

	// KeepImages gives the pictures of a question to the idea of the same ID.
	// Set before use; nil keeps none.
	KeepImages func(q core.Question) ([]core.Attachment, error)

	// Reached returns the sessions of a project that delivered onto the
	// default branch and those that opened a pull request; Merged asks GitHub
	// whether the newest pull request of some sessions was merged. Set before
	// use; without them only an idea marked as done counts as done.
	Reached func(ctx context.Context, projectID string) (shipped, proposed map[string]bool, err error)
	Merged  func(ctx context.Context, projectID string, sessionIDs []string) (bool, error)

	// mu makes "read the question, register as waiter" in Wait atomic with
	// "persist the answer, wake waiters" in Answer, so an answer can never
	// fall between a waiter's check and its registration. It also serialises
	// answers so a question is answered exactly once.
	mu      sync.Mutex
	waiters map[string]*waiter

	// ideaMu serialises the read-modify-write cycles of AssignIdea and
	// MoveIdea, so neither can undo the other.
	ideaMu sync.Mutex
	// claimed holds the ideas a session is being started for (ideaMu).
	claimed map[string]bool
	// editing holds until when the ideas somebody is changing do not start by
	// themselves (ideaMu).
	editing map[string]time.Time
}

// editLease is how long an open editor keeps its idea from starting by
// itself without saying that it is still open.
const editLease = 10 * time.Minute

var _ core.Inbox = (*Inbox)(nil)

func New(store core.Store, bus core.Bus) *Inbox {
	return &Inbox{store: store, bus: bus, now: time.Now, waiters: map[string]*waiter{}, claimed: map[string]bool{}, editing: map[string]time.Time{}}
}

func (b *Inbox) Ask(ctx context.Context, q core.Question) (core.Question, error) {
	q.Text = strings.TrimSpace(q.Text)
	if q.Text == "" {
		return core.Question{}, fmt.Errorf("%w: question text is empty", core.ErrInvalid)
	}
	q.Answer, q.Answered, q.AnsweredAt = "", false, time.Time{}
	if q.AskedAt.IsZero() {
		q.AskedAt = b.now()
	}
	q.PassedBy, q.PassNote = "", ""
	q = b.addressed(ctx, q)
	if q.ID == "" {
		q.ID = core.NewID()
		if err := b.store.PutQuestion(ctx, q); err != nil {
			return core.Question{}, fmt.Errorf("store question: %w", err)
		}
	} else if err := b.putNewQuestion(ctx, q); err != nil {
		return core.Question{}, err
	}
	b.bus.Publish(core.TopicQuestion, q)
	return q, nil
}

// putNewQuestion stores a question whose ID the caller chose. Writing it over
// an existing question would silently reopen an answered one or swap the text
// under a waiting agent, so a taken ID is a conflict. b.mu keeps the check and
// the write together against a concurrent Answer or Ask.
func (b *Inbox) putNewQuestion(ctx context.Context, q core.Question) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, err := b.store.GetQuestion(ctx, q.ID)
	switch {
	case err == nil:
		return fmt.Errorf("%w: question %s already exists", core.ErrConflict, q.ID)
	case !errors.Is(err, core.ErrNotFound):
		return fmt.Errorf("look up question: %w", err)
	}
	if err := b.store.PutQuestion(ctx, q); err != nil {
		return fmt.Errorf("store question: %w", err)
	}
	return nil
}

func (b *Inbox) Wait(ctx context.Context, questionID string) (core.Question, error) {
	b.mu.Lock()
	q, err := b.store.GetQuestion(ctx, questionID)
	if err != nil || q.Answered {
		b.mu.Unlock()
		return q, err
	}
	w := b.waiters[questionID]
	if w == nil {
		w = &waiter{ch: make(chan struct{})}
		b.waiters[questionID] = w
	}
	w.n++
	b.mu.Unlock()

	select {
	case <-w.ch:
		// Answer removed the entry already. The store is the source of
		// truth for the answer text. The answer has arrived, so a ctx
		// cancelled in the meantime must not turn it into an error.
		return b.store.GetQuestion(context.WithoutCancel(ctx), questionID)
	case <-ctx.Done():
		b.mu.Lock()
		w.n--
		if w.n == 0 && b.waiters[questionID] == w {
			delete(b.waiters, questionID)
		}
		b.mu.Unlock()
		return core.Question{}, ctx.Err()
	}
}

func (b *Inbox) Answer(ctx context.Context, questionID, answer string) error {
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return fmt.Errorf("%w: answer is empty", core.ErrInvalid)
	}
	b.mu.Lock()
	q, err := b.store.GetQuestion(ctx, questionID)
	if err != nil {
		b.mu.Unlock()
		return err
	}
	if q.Answered {
		b.mu.Unlock()
		if q.Answer == answer && core.RequestID(ctx, "answer") != "" {
			return nil // sent again
		}
		return fmt.Errorf("%w: question %s is already answered", core.ErrConflict, questionID)
	}
	q.Answer, q.Answered, q.AnsweredAt, q.AnsweredBy = answer, true, b.now(), core.Actor(ctx)
	if q.SessionID == "" && q.ProjectID != "" {
		// It came with an imported project, whose sessions did not. The answer
		// waits as an idea for the session that does what follows from it.
		// Before the question is closed, so that a crash does not lose it.
		idea := core.Idea{ID: q.ID, ProjectID: q.ProjectID, UserID: core.Actor(ctx), Source: "web", CreatedAt: b.now(),
			Text: fmt.Sprintf("Do what follows from this answer.\n\nQuestion: %s\n\nAnswer: %s", q.Text, answer)}
		if len(q.Images) > 0 && b.KeepImages != nil {
			if idea.Files, err = b.KeepImages(q); err != nil {
				b.mu.Unlock()
				return fmt.Errorf("keep the pictures of the question: %w", err)
			}
		}
		if err := b.store.PutIdea(ctx, idea); err != nil {
			b.mu.Unlock()
			return fmt.Errorf("store answer: %w", err)
		}
		defer b.bus.Publish(core.TopicIdea, idea)
	}
	if err := b.store.PutQuestion(ctx, q); err != nil {
		b.mu.Unlock()
		return fmt.Errorf("store answer: %w", err)
	}
	if w := b.waiters[questionID]; w != nil {
		close(w.ch)
		delete(b.waiters, questionID)
	}
	b.mu.Unlock()
	b.bus.Publish(core.TopicQuestion, q)
	return nil
}

// Open implements core.Inbox. Questions are left out by what their session is
// now and not marked, so those of a blocked user return with the user.
func (b *Inbox) Open(ctx context.Context, projectID string) ([]core.Question, error) {
	all, err := b.store.ListQuestions(ctx, projectID, true)
	if err != nil || len(all) == 0 {
		return all, err
	}
	sessions, err := b.store.ListSessions(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	asked := map[string]bool{}
	for _, q := range all {
		asked[q.SessionID] = true
	}
	from := make(map[string]string, len(sessions))
	for _, s := range sessions {
		from[s.ID] = s.HandoffFrom
	}
	// Who reads the answer: the session itself, or the one that continues it
	// after handoffs.
	read := map[string]bool{"": true}
	for _, s := range sessions {
		if s.State == core.SessionClosed {
			continue
		}
		var line []string
		seen := map[string]bool{}
		for id := s.ID; id != "" && !seen[id]; id = from[id] {
			seen[id] = true
			if asked[id] {
				line = append(line, id)
			}
		}
		if len(line) == 0 || b.Barred != nil && b.Barred(ctx, s.ID) {
			continue
		}
		for _, id := range line {
			read[id] = true
		}
	}
	all = slices.DeleteFunc(all, func(q core.Question) bool { return !read[q.SessionID] })
	for i, q := range all {
		all[i] = b.addressed(ctx, q)
	}
	return all, nil
}

func (b *Inbox) Get(ctx context.Context, questionID string) (core.Question, error) {
	q, err := b.store.GetQuestion(ctx, questionID)
	if err != nil {
		return q, err
	}
	return b.addressed(ctx, q), nil
}

func (b *Inbox) Asked(ctx context.Context, projectID string) ([]core.Question, error) {
	return b.store.ListQuestions(ctx, projectID, false)
}

// AddIdea stores a new idea. Its ID is only set by a caller that has stored
// the idea's files under it already.
func (b *Inbox) AddIdea(ctx context.Context, idea core.Idea) (core.Idea, error) {
	idea.Text = strings.TrimSpace(idea.Text)
	if idea.Text == "" {
		return core.Idea{}, fmt.Errorf("%w: idea text is empty", core.ErrInvalid)
	}
	if !idea.Priority.Valid() {
		return core.Idea{}, fmt.Errorf("%w: unknown priority %q", core.ErrInvalid, idea.Priority)
	}
	if id := core.RequestID(ctx, "idea"); id != "" && idea.ID == "" {
		if there, err := b.store.GetIdea(ctx, id); err == nil {
			return there, nil // sent again
		}
		idea.ID = id
	}
	if idea.ID == "" {
		idea.ID = core.NewID()
	}
	idea.CreatedAt = b.now()
	idea.SessionID, idea.Auto, idea.Done = "", false, ""
	if idea.Source == "" {
		idea.Source = "web"
	}
	if len(idea.After) > 0 {
		// So that none of them is removed meanwhile.
		b.ideaMu.Lock()
		defer b.ideaMu.Unlock()
		var err error
		after := idea.After
		idea.After = nil
		if idea.After, err = b.checkAfter(ctx, idea, after); err != nil {
			return core.Idea{}, err
		}
	}
	if err := b.store.PutIdea(ctx, idea); err != nil {
		return core.Idea{}, fmt.Errorf("store idea: %w", err)
	}
	b.bus.Publish(core.TopicIdea, idea)
	return idea, nil
}

// Ideas: projectID "" = all projects and unsorted ideas.
func (b *Inbox) Ideas(ctx context.Context, projectID string, unassignedOnly bool) ([]core.Idea, error) {
	return b.store.ListIdeas(ctx, projectID, unassignedOnly)
}

// PrioritizeIdea sets how early an idea is listed among those that wait.
func (b *Inbox) PrioritizeIdea(ctx context.Context, ideaID string, p core.Priority) error {
	if !p.Valid() {
		return fmt.Errorf("%w: unknown priority %q", core.ErrInvalid, p)
	}
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	idea, err := b.store.GetIdea(ctx, ideaID)
	if err != nil {
		return err
	}
	if idea.Priority == p {
		return nil
	}
	idea.Priority = p
	if err := b.store.PutIdea(ctx, idea); err != nil {
		return fmt.Errorf("store idea: %w", err)
	}
	b.bus.Publish(core.TopicIdea, idea)
	return nil
}

func (b *Inbox) GetIdea(ctx context.Context, ideaID string) (core.Idea, error) {
	return b.store.GetIdea(ctx, ideaID)
}

// MoveIdea files an idea under another project ("" = unsorted). An idea that
// was handed to a session stays where it is: the session belongs to the old
// project, and moving the idea would detach it from the work done on it.
func (b *Inbox) MoveIdea(ctx context.Context, ideaID, projectID string) error {
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	idea, err := b.store.GetIdea(ctx, ideaID)
	if err != nil {
		return err
	}
	if idea.SessionID != "" {
		return fmt.Errorf("%w: idea %s is already assigned to session %s", core.ErrConflict, ideaID, idea.SessionID)
	}
	if idea.ProjectID == projectID {
		return nil
	}
	if b.claimed[ideaID] {
		return fmt.Errorf("%w: a session is being started for idea %s", core.ErrConflict, ideaID)
	}
	if projectID != "" {
		p, err := b.store.GetProject(ctx, projectID)
		switch {
		case errors.Is(err, core.ErrNotFound):
			return fmt.Errorf("%w: project %s does not exist", core.ErrInvalid, projectID)
		case err != nil:
			return fmt.Errorf("look up project: %w", err)
		case p.Archived:
			return fmt.Errorf("%w: project %s is archived", core.ErrInvalid, projectID)
		}
	}
	idea.ProjectID = projectID
	if err := b.store.PutIdea(ctx, idea); err != nil {
		return fmt.Errorf("store idea: %w", err)
	}
	b.bus.Publish(core.TopicIdea, idea)
	return nil
}

// waiting returns an idea no session was ever started for, and nobody is
// starting one for now. Call it with ideaMu held.
func (b *Inbox) waiting(ctx context.Context, ideaID string) (core.Idea, error) {
	idea, err := b.store.GetIdea(ctx, ideaID)
	if err != nil {
		return core.Idea{}, err
	}
	if idea.SessionID != "" || b.claimed[ideaID] {
		return core.Idea{}, fmt.Errorf("%w: idea %s has already been started", core.ErrConflict, ideaID)
	}
	return idea, nil
}

// EditIdea replaces the text and the files of an idea that waits. The words
// are now those of userID, whose rights a session started from them has.
func (b *Inbox) EditIdea(ctx context.Context, ideaID, userID, text string, files []core.Attachment) (core.Idea, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return core.Idea{}, fmt.Errorf("%w: idea text is empty", core.ErrInvalid)
	}
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	idea, err := b.waiting(ctx, ideaID)
	if err != nil {
		return core.Idea{}, err
	}
	if idea.Own() && idea.Text != text {
		idea.Source, idea.Reason = "web", "" // the user's words from now on
	}
	if idea.UserID != userID {
		idea.Earlier = append(slices.Clone(idea.Earlier), core.Asked{UserID: idea.UserID, How: core.AskedMessage, Text: idea.Text, At: idea.CreatedAt})
	}
	idea.Text, idea.Files, idea.UserID = text, files, userID
	if err := b.store.PutIdea(ctx, idea); err != nil {
		return core.Idea{}, fmt.Errorf("store idea: %w", err)
	}
	b.bus.Publish(core.TopicIdea, idea)
	return idea, nil
}

// RemoveIdea deletes an idea that waits.
func (b *Inbox) RemoveIdea(ctx context.Context, ideaID string) error {
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	if _, err := b.waiting(ctx, ideaID); err != nil {
		return err
	}
	return b.remove(ctx, ideaID)
}

// remove deletes an idea for good. Call it with ideaMu held.
func (b *Inbox) remove(ctx context.Context, ideaID string) error {
	if err := b.store.DeleteIdea(ctx, ideaID); err != nil {
		return err
	}
	delete(b.editing, ideaID)
	b.bus.Publish(core.TopicIdeaRemoved, ideaID)
	return b.forget(ctx, ideaID)
}

// EditingIdea says that somebody has the idea open to change it, or has not
// any more. Meanwhile it does not start by itself; people can still start it.
func (b *Inbox) EditingIdea(ctx context.Context, ideaID string, editing bool) error {
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	if !editing {
		delete(b.editing, ideaID)
		return nil
	}
	if _, err := b.waiting(ctx, ideaID); err != nil {
		return err
	}
	now := b.now()
	maps.DeleteFunc(b.editing, func(_ string, until time.Time) bool { return !until.After(now) })
	b.editing[ideaID] = now.Add(editLease)
	return nil
}

// IdeaInEdit reports whether somebody is changing the idea.
func (b *Inbox) IdeaInEdit(ideaID string) bool {
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	return b.editing[ideaID].After(b.now())
}

// AssignIdea hands an idea to a session. Assigning it again to the same
// session is a no-op; to a different session it is a conflict while the first
// one works on it. Once that has ended the idea starts again.
func (b *Inbox) AssignIdea(ctx context.Context, ideaID, sessionID string) error {
	return b.assign(ctx, ideaID, sessionID, false)
}

// AssignIdeaAuto is AssignIdea for a session that was started without the
// user (Idea.Auto).
func (b *Inbox) AssignIdeaAuto(ctx context.Context, ideaID, sessionID string) error {
	return b.assign(ctx, ideaID, sessionID, true)
}

// HoldIdea keeps an idea from starting by itself, or lets it again. For an
// idea that has a session there is nothing left to hold.
func (b *Inbox) HoldIdea(ctx context.Context, ideaID string, hold bool) error {
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	idea, err := b.store.GetIdea(ctx, ideaID)
	if err != nil {
		return err
	}
	if idea.SessionID != "" || b.claimed[ideaID] {
		return fmt.Errorf("%w: idea %s has already been started", core.ErrConflict, ideaID)
	}
	if idea.Hold == hold {
		return nil
	}
	idea.Hold = hold
	if err := b.store.PutIdea(ctx, idea); err != nil {
		return fmt.Errorf("store idea: %w", err)
	}
	b.bus.Publish(core.TopicIdea, idea)
	return nil
}

// FinishIdea marks an idea that was started as done, or takes that back.
func (b *Inbox) FinishIdea(ctx context.Context, ideaID string, done bool) error {
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	idea, err := b.store.GetIdea(ctx, ideaID)
	if err != nil {
		return err
	}
	if idea.SessionID == "" {
		return fmt.Errorf("%w: idea %s has not been started", core.ErrConflict, ideaID)
	}
	var want core.IdeaDone
	if done {
		want = core.IdeaDoneUser
	}
	if idea.Done == want {
		return nil
	}
	idea.Done = want
	if err := b.store.PutIdea(ctx, idea); err != nil {
		return fmt.Errorf("store idea: %w", err)
	}
	b.bus.Publish(core.TopicIdea, idea)
	return nil
}

// workedOn reports whether the session an idea was handed to is open, or one
// that continues it after handoffs.
func (b *Inbox) workedOn(ctx context.Context, idea core.Idea) (bool, error) {
	if idea.SessionID == "" {
		return false, nil
	}
	all, err := b.lines(ctx)
	if err != nil {
		return false, err
	}
	_, open := all.of(idea)
	return len(open) > 0, nil
}

// ClaimIdea implements core.Inbox. Claims live in memory: they last as long
// as one start does, and a restart ends both.
func (b *Inbox) ClaimIdea(ctx context.Context, ideaID string) (core.Idea, func(), error) {
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	idea, err := b.store.GetIdea(ctx, ideaID)
	if err != nil {
		return core.Idea{}, nil, err
	}
	if open, err := b.workedOn(ctx, idea); err != nil {
		return core.Idea{}, nil, err
	} else if open {
		return core.Idea{}, nil, fmt.Errorf("%w: idea was already handed to session %s", core.ErrConflict, idea.SessionID)
	}
	if b.claimed[ideaID] {
		return core.Idea{}, nil, fmt.Errorf("%w: a session is already being started for this idea", core.ErrConflict)
	}
	b.claimed[ideaID] = true
	return idea, sync.OnceFunc(func() {
		b.ideaMu.Lock()
		delete(b.claimed, ideaID)
		b.ideaMu.Unlock()
	}), nil
}

func (b *Inbox) assign(ctx context.Context, ideaID, sessionID string, auto bool) error {
	if sessionID == "" {
		return fmt.Errorf("%w: session id is empty", core.ErrInvalid)
	}
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	idea, err := b.store.GetIdea(ctx, ideaID)
	if err != nil {
		return err
	}
	if idea.SessionID == sessionID {
		return nil
	}
	if open, err := b.workedOn(ctx, idea); err != nil {
		return err
	} else if open {
		return fmt.Errorf("%w: idea %s is already assigned to session %s", core.ErrConflict, ideaID, idea.SessionID)
	}
	idea.SessionID, idea.Auto, idea.Done = sessionID, auto, ""
	if idea.ProjectID == "" {
		// Nobody would find it again in the project it was started in.
		if s, err := b.store.GetSession(ctx, sessionID); err == nil {
			idea.ProjectID = s.ProjectID
		}
	}
	if err := b.store.PutIdea(ctx, idea); err != nil {
		return fmt.Errorf("store idea: %w", err)
	}
	b.bus.Publish(core.TopicIdea, idea)
	return nil
}
