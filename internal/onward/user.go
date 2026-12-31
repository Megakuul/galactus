package onward

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// What the user sees and does.

func view(s *Service, v situation, r *record) core.Onward {
	state, reason, at, _ := s.stand(context.Background(), v, r)
	out := core.Onward{Enabled: r.On, UserID: r.User, State: state, Reason: reason, At: at, Direction: r.Direction, Ideas: []core.OwnIdeaView{}, Rounds: []core.RoundView{}}
	for _, o := range slices.Backward(r.Ideas) {
		w := o.OwnIdeaView
		w.State, _ = s.state(v, o)
		if len(v.line(w.SessionID)) == 0 {
			w.SessionID = "" // deleted
		}
		out.Ideas = append(out.Ideas, w)
	}
	for _, k := range slices.Backward(r.Rounds) {
		w := k.RoundView
		if len(v.line(w.SessionID)) == 0 {
			w.SessionID = ""
		}
		out.Rounds = append(out.Rounds, w)
	}
	return out
}

// Status says where a project stands.
func (s *Service) Status(ctx context.Context, projectID string) (core.Onward, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load(ctx, projectID)
	if err != nil {
		return core.Onward{}, err
	}
	v, err := s.look(ctx, projectID)
	if err != nil {
		return core.Onward{}, err
	}
	if s.catchUp(ctx, v, &r) {
		if err := s.save(ctx, projectID, r); err != nil {
			return core.Onward{}, err
		}
	}
	return view(s, v, &r), nil
}

// Set switches it on for the user of ctx, or off. Off stops a round that is at
// work; an idea that is being built is finished, because half of it would be
// worse, and those that wait do not start.
func (s *Service) Set(ctx context.Context, projectID string, on bool) error {
	p, err := s.deps.Projects.Get(ctx, projectID)
	if err != nil {
		return err
	}
	if on && p.Archived {
		return fmt.Errorf("%w: project %s is archived", core.ErrConflict, p.Name)
	}
	v, err := s.look(ctx, projectID)
	if err != nil {
		return err
	}
	stop := ""
	err = s.change(ctx, projectID, func(r *record) error {
		if on == r.On {
			return nil
		}
		r.On = on
		if on {
			// Switching it on asks for a look, also after "finished".
			r.User, r.Look, r.Fails, r.Next = core.Actor(ctx), true, 0, time.Time{}
			return nil
		}
		if n := len(r.Rounds); n > 0 && r.Rounds[n-1].Ended.IsZero() {
			stop = v.last(r.Rounds[n-1].SessionID).ID
			r.Rounds[n-1].Ended = s.now()
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.wake()
	if stop != "" {
		if err := s.deps.Sessions.Close(ctx, stop); err != nil {
			return fmt.Errorf("it is off, but the round at work could not be stopped: %w", err)
		}
	}
	return nil
}

// SetDirection takes the user's version of how the project is to be
// understood. What was called finished is looked at again with it.
func (s *Service) SetDirection(ctx context.Context, projectID, text string) error {
	text = strings.TrimSpace(text)
	if len([]rune(text)) > maxDirection {
		return fmt.Errorf("%w: up to %d characters", core.ErrInvalid, maxDirection)
	}
	defer s.wake()
	return s.change(ctx, projectID, func(r *record) error {
		if text == r.Direction.Text {
			return nil
		}
		r.Direction, r.Corrected = core.OnwardDirection{Text: text, At: s.now(), ByUser: text != ""}, text
		r.Look = r.Look || r.Finished != ""
		return nil
	})
}

// LookAgain has the next round begin although the project is finished, or a
// round came to no result.
func (s *Service) LookAgain(ctx context.Context, projectID string) error {
	defer s.wake()
	return s.change(ctx, projectID, func(r *record) error {
		if !r.On {
			return fmt.Errorf("%w: “Go on your own” is switched off", core.ErrConflict)
		}
		r.Look, r.Fails, r.Next = true, 0, time.Time{}
		return nil
	})
}

func find(r *record, ideaID string) (*own, error) {
	for k := range r.Ideas {
		if r.Ideas[k].ID == ideaID {
			return &r.Ideas[k], nil
		}
	}
	return nil, fmt.Errorf("idea %s of Galactus: %w", ideaID, core.ErrNotFound)
}

func reason(why string) (string, error) {
	why = strings.TrimSpace(why)
	if len([]rune(why)) > maxShort {
		return "", fmt.Errorf("%w: the reason has up to %d characters", core.ErrInvalid, maxShort)
	}
	return why, nil
}

// Refuse drops an idea that is not delivered: one that waits is removed, one
// that is being built is stopped. It is not proposed again.
func (s *Service) Refuse(ctx context.Context, projectID, ideaID, why string) error {
	why, err := reason(why)
	if err != nil {
		return err
	}
	v, err := s.look(ctx, projectID)
	if err != nil {
		return err
	}
	defer s.wake()
	return s.change(ctx, projectID, func(r *record) error {
		o, err := find(r, ideaID)
		if err != nil {
			return err
		}
		switch st, _ := s.state(v, *o); st {
		case core.OwnRefused, core.OwnUndone:
			o.Why = why
			return nil
		case core.OwnMoved:
			return fmt.Errorf("%w: it is in another project now", core.ErrConflict)
		case core.OwnDone:
			return fmt.Errorf("%w: it is delivered already; have it undone instead", core.ErrConflict)
		case core.OwnPlanned, core.OwnHeld:
			// A conflict: a session has just been started for it.
			if err := s.deps.Ideas.RemoveIdea(ctx, ideaID); err != nil && !errors.Is(err, core.ErrNotFound) {
				return err
			}
		default:
			if x := v.last(v.ideas[ideaID].SessionID); x.ID != "" && x.State != core.SessionClosed {
				if err := s.deps.Sessions.Close(ctx, x.ID); err != nil {
					return err
				}
			}
			if err := s.deps.Ideas.FinishIdea(ctx, ideaID, true); err != nil && !errors.Is(err, core.ErrNotFound) {
				return err
			}
		}
		o.Gone, o.Why, o.RefusedAt = core.OwnRefused, why, s.now()
		return nil
	})
}

// Undo starts a session that takes back what was delivered for an idea.
func (s *Service) Undo(ctx context.Context, projectID, ideaID, why string) (x core.Session, err error) {
	if why, err = reason(why); err != nil {
		return x, err
	}
	v, err := s.look(ctx, projectID)
	if err != nil {
		return x, err
	}
	err = s.change(ctx, projectID, func(r *record) error {
		o, err := find(r, ideaID)
		if err != nil {
			return err
		}
		switch st, _ := s.state(v, *o); {
		case st == core.OwnUndone && len(v.line(o.UndoSession)) > 0 && v.last(o.UndoSession).State != core.SessionClosed:
			return fmt.Errorf("%w: a session is taking it back already", core.ErrConflict)
		case st != core.OwnDone && st != core.OwnUndone:
			return fmt.Errorf("%w: it is not delivered; refuse it instead", core.ErrConflict)
		}
		what, err := s.delivered(ctx, projectID, v, v.ideas[ideaID].SessionID)
		if err != nil {
			return err
		}
		x, err = s.deps.Sessions.StartUndo(ctx, projectID, o.Title, o.Text, why, what)
		if x.ID == "" {
			return err
		}
		o.Gone, o.Why, o.RefusedAt, o.UndoSession = core.OwnUndone, why, s.now(), x.ID
		return nil
	})
	return x, err
}

// delivered lists what the sessions of an idea put onto the default branch.
func (s *Service) delivered(ctx context.Context, projectID string, v situation, sessionID string) (string, error) {
	all, err := s.deps.Projects.Deliveries(ctx, projectID, 1<<30)
	if err != nil {
		return "", err
	}
	mine := v.line(sessionID)
	var b strings.Builder
	for i, d := range all { // newest first
		if !slices.ContainsFunc(mine, func(x core.Session) bool { return x.ID == d.SessionID }) {
			continue
		}
		before := ""
		if i+1 < len(all) {
			before = ", after " + all[i+1].Commit + ", the delivery before it"
		}
		fmt.Fprintf(&b, "- %s: up to commit %s%s: %s\n", d.DeliveredAt.UTC().Format("2006-01-02 15:04"), d.Commit, before, strings.Join(strings.Fields(d.Title), " "))
	}
	if b.Len() == 0 {
		branch := ""
		if len(mine) > 0 {
			branch = " Its session worked on the branch " + mine[0].Branch + "."
		}
		return "Galactus has no record of single commits; it was probably merged from a pull request." + branch + "\n", nil
	}
	return b.String(), nil
}

// Allow forgets that an idea was refused or undone, so that it may be proposed
// again.
func (s *Service) Allow(ctx context.Context, projectID, ideaID string) error {
	return s.change(ctx, projectID, func(r *record) error {
		o, err := find(r, ideaID)
		if err != nil {
			return err
		}
		if o.Gone != core.OwnRefused && o.Gone != core.OwnUndone {
			return fmt.Errorf("%w: it was not refused", core.ErrConflict)
		}
		r.Ideas = slices.DeleteFunc(r.Ideas, func(x own) bool { return x.ID == ideaID })
		return nil
	})
}
