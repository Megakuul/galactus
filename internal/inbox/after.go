package inbox

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/megakuul/galactus/internal/core"
)

// Ideas that wait for others (core.Idea.After). Whether an idea is done is
// decided here as the console does it (lib/finished.js): keep both alike.

// maxAfter bounds what one idea waits for.
const maxAfter = 20

// lines are all sessions, to follow the work on an idea through handoffs.
type lines struct {
	byID map[string]core.Session
	next map[string][]string
}

func (b *Inbox) lines(ctx context.Context) (lines, error) {
	all, err := b.store.ListSessions(ctx, "")
	if err != nil {
		return lines{}, fmt.Errorf("list sessions: %w", err)
	}
	l := lines{byID: map[string]core.Session{}, next: map[string][]string{}}
	for _, s := range all {
		l.byID[s.ID] = s
		if s.HandoffFrom != "" {
			l.next[s.HandoffFrom] = append(l.next[s.HandoffFrom], s.ID)
		}
	}
	return l, nil
}

// of returns the sessions that worked on an idea, and those still open.
func (l lines) of(idea core.Idea) (ids []string, open []core.Session) {
	if idea.SessionID == "" {
		return nil, nil
	}
	ids = []string{idea.SessionID}
	for k := 0; k < len(ids); k++ {
		if s, ok := l.byID[ids[k]]; ok && s.State != core.SessionClosed {
			open = append(open, s)
		}
		for _, n := range l.next[ids[k]] {
			if !slices.Contains(ids, n) {
				ids = append(ids, n)
			}
		}
	}
	return ids, open
}

// stager tells the stages of ideas, reading what it needs once.
type stager struct {
	b       *Inbox
	lines   lines
	asking  map[string]bool // sessions with an open question
	reached map[string][2]map[string]bool
}

func (b *Inbox) stager(ctx context.Context) (*stager, error) {
	l, err := b.lines(ctx)
	if err != nil {
		return nil, err
	}
	qs, err := b.store.ListQuestions(ctx, "", true)
	if err != nil {
		return nil, fmt.Errorf("list questions: %w", err)
	}
	s := &stager{b: b, lines: l, asking: map[string]bool{}, reached: map[string][2]map[string]bool{}}
	for _, q := range qs {
		s.asking[q.SessionID] = true
	}
	return s, nil
}

func (s *stager) stage(ctx context.Context, idea core.Idea) (core.IdeaStage, error) {
	switch {
	case idea.SessionID == "":
		return core.IdeaNotStarted, nil
	case idea.Done != "":
		return core.IdeaFinished, nil
	}
	got, ok := s.reached[idea.ProjectID]
	if !ok && s.b.Reached != nil {
		shipped, proposed, err := s.b.Reached(ctx, idea.ProjectID)
		if err != nil {
			return "", fmt.Errorf("what project %s delivered: %w", idea.ProjectID, err)
		}
		got = [2]map[string]bool{shipped, proposed}
		s.reached[idea.ProjectID] = got
	}
	ids, open := s.lines.of(idea)
	any := func(set map[string]bool) bool {
		return slices.ContainsFunc(ids, func(id string) bool { return set[id] })
	}
	busy := slices.ContainsFunc(open, func(x core.Session) bool {
		return x.State != core.SessionIdle || x.QueuedMessages > 0 || s.asking[x.ID]
	})
	switch {
	case any(got[0]) && !busy:
		return core.IdeaFinished, nil
	case len(open) > 0:
		return core.IdeaWorking, nil
	case any(got[1]):
		return core.IdeaPullRequest, nil
	}
	return core.IdeaStopped, nil
}

// Stages says how far the ideas of a project are, by ID; "" = all projects.
func (b *Inbox) Stages(ctx context.Context, projectID string) (map[string]core.IdeaStage, error) {
	ideas, err := b.store.ListIdeas(ctx, projectID, false)
	if err != nil {
		return nil, err
	}
	s, err := b.stager(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]core.IdeaStage{}
	for _, i := range ideas {
		if out[i.ID], err = s.stage(ctx, i); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Ahead returns, for each idea without a session that waits for others, those
// that are not done.
func (b *Inbox) Ahead(ctx context.Context) (map[string][]core.IdeaAhead, error) {
	out := map[string][]core.IdeaAhead{}
	ideas, err := b.store.ListIdeas(ctx, "", false)
	if err != nil {
		return nil, err
	}
	byID := map[string]core.Idea{}
	wait := false
	for _, i := range ideas {
		byID[i.ID] = i
		wait = wait || i.SessionID == "" && len(i.After) > 0
	}
	if !wait {
		return out, nil
	}
	s, err := b.stager(ctx)
	if err != nil {
		return nil, err
	}
	for _, i := range ideas {
		if i.SessionID != "" {
			continue
		}
		for _, id := range i.After {
			first, ok := byID[id]
			if !ok {
				continue // deleted with its project
			}
			stage, err := s.stage(ctx, first)
			if err != nil {
				return nil, err
			}
			if stage != core.IdeaFinished {
				out[i.ID] = append(out[i.ID], core.IdeaAhead{Idea: first, Stage: stage})
			}
		}
	}
	return out, nil
}

// checkAfter returns ids without repetitions if idea may wait for them: each
// is an idea of the same project, or one it waits for already, and none waits
// for idea itself. Call it with ideaMu held.
func (b *Inbox) checkAfter(ctx context.Context, idea core.Idea, ids []string) ([]string, error) {
	var out []string
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) > maxAfter {
		return nil, fmt.Errorf("%w: an idea can wait for at most %d others", core.ErrInvalid, maxAfter)
	}
	for _, id := range out {
		if id == idea.ID {
			return nil, fmt.Errorf("%w: an idea cannot wait for itself", core.ErrInvalid)
		}
		first, err := b.store.GetIdea(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			return nil, fmt.Errorf("%w: the idea %q it is to wait for does not exist", core.ErrInvalid, id)
		}
		if err != nil {
			return nil, err
		}
		if first.ProjectID != idea.ProjectID && !slices.Contains(idea.After, id) {
			return nil, fmt.Errorf("%w: an idea can only wait for others of its project", core.ErrInvalid)
		}
		// All that first waits for, however far away.
		for line, k := []core.Idea{first}, 0; k < len(line); k++ {
			for _, next := range line[k].After {
				if next == idea.ID {
					return nil, fmt.Errorf("%w: “%s” waits for this idea already, so neither would ever start", core.ErrInvalid, first.Title())
				}
				if slices.ContainsFunc(line, func(i core.Idea) bool { return i.ID == next }) {
					continue
				}
				if i, err := b.store.GetIdea(ctx, next); err == nil {
					line = append(line, i)
				} else if !errors.Is(err, core.ErrNotFound) {
					return nil, err
				}
			}
		}
	}
	return out, nil
}

// OrderIdea sets which ideas have to be done before this one, which must not
// have been started.
func (b *Inbox) OrderIdea(ctx context.Context, ideaID string, after []string) (core.Idea, error) {
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	idea, err := b.waiting(ctx, ideaID)
	if err != nil {
		return core.Idea{}, err
	}
	ids, err := b.checkAfter(ctx, idea, after)
	if err != nil {
		return core.Idea{}, err
	}
	if slices.Equal(ids, idea.After) {
		return idea, nil
	}
	idea.After = ids
	if err := b.store.PutIdea(ctx, idea); err != nil {
		return core.Idea{}, fmt.Errorf("store idea: %w", err)
	}
	b.bus.Publish(core.TopicIdea, idea)
	return idea, nil
}

// forget takes a removed idea out of what others wait for. Call it with
// ideaMu held.
func (b *Inbox) forget(ctx context.Context, ideaID string) error {
	ideas, err := b.store.ListIdeas(ctx, "", false)
	if err != nil {
		return err
	}
	for _, i := range ideas {
		if !slices.Contains(i.After, ideaID) {
			continue
		}
		i.After = slices.DeleteFunc(slices.Clone(i.After), func(id string) bool { return id == ideaID })
		if err := b.store.PutIdea(ctx, i); err != nil {
			return fmt.Errorf("store idea: %w", err)
		}
		b.bus.Publish(core.TopicIdea, i)
	}
	return nil
}

// NoteMerged marks ideas others wait for as done when GitHub says that their
// pull request was merged. Nothing else tells Galactus.
func (b *Inbox) NoteMerged(ctx context.Context) error {
	if b.Merged == nil {
		return nil
	}
	waits, err := b.Ahead(ctx)
	if err != nil || len(waits) == 0 {
		return err
	}
	l, err := b.lines(ctx)
	if err != nil {
		return err
	}
	var errs []error
	asked := map[string]bool{}
	for _, ahead := range waits {
		for _, a := range ahead {
			if a.Stage == core.IdeaNotStarted || asked[a.Idea.ID] {
				continue
			}
			asked[a.Idea.ID] = true
			ids, open := l.of(a.Idea)
			if slices.ContainsFunc(open, func(s core.Session) bool { return s.State != core.SessionIdle }) {
				continue // it may be about to open another one
			}
			merged, err := b.Merged(ctx, a.Idea.ProjectID, ids)
			if err == nil && merged {
				err = b.merged(ctx, a.Idea)
			}
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (b *Inbox) merged(ctx context.Context, was core.Idea) error {
	b.ideaMu.Lock()
	defer b.ideaMu.Unlock()
	idea, err := b.store.GetIdea(ctx, was.ID)
	if err != nil || idea.SessionID != was.SessionID || idea.Done != "" {
		return err // started again meanwhile
	}
	idea.Done = core.IdeaDoneMerged
	if err := b.store.PutIdea(ctx, idea); err != nil {
		return fmt.Errorf("store idea: %w", err)
	}
	b.bus.Publish(core.TopicIdea, idea)
	return nil
}
