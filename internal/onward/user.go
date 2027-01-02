package onward

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/ownpreset"
)

// What the user sees and does.

// said is why an idea, or taking it back, came to nothing. o.State is set.
func (s *Service) said(ctx context.Context, v situation, o own) string {
	id := o.UndoSession
	switch {
	case o.UndoClosed && o.Gone == "":
		return "The pull request that would undo it was closed."
	case o.State == core.OwnStopped && o.SessionID == "":
		return "It builds on another idea that was not delivered."
	case o.State == core.OwnStopped:
		id = o.SessionID
	case o.State != core.OwnUndoFailed:
		return ""
	}
	text := []rune(s.deps.Sessions.LastSaid(ctx, v.last(id).ID))
	if len(text) > maxShort {
		text = append(text[:maxShort], '…')
	}
	return string(text)
}

func (s *Service) view(ctx context.Context, v situation, r *record, state core.OnwardState, reason string, at time.Time) core.Onward {
	out := core.Onward{Enabled: r.On, UserID: r.User, State: state, Reason: reason, At: at, Direction: r.Direction, Ideas: []core.OwnIdeaView{}, Rounds: []core.RoundView{},
		Preset: r.Preset, Wish: r.Wish, Needs: append([]core.OwnNeed{}, r.Needs...), MaxIdeas: ownpreset.Of(r.Preset).Ideas}
	if out.Preset == "" && (r.On || len(r.Rounds) > 0) {
		out.Preset = core.OwnFree
	}
	for _, o := range slices.Backward(r.Ideas) {
		o.State, _ = s.state(v, o)
		w := o.OwnIdeaView
		w.Said = s.said(ctx, v, o)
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
	changed := s.catchUp(ctx, v, &r)
	// Kept as well: what this look used up, the automatic start does not see.
	state, reason, at, more := s.stand(ctx, v, &r)
	if changed || more {
		if err := s.save(ctx, projectID, r); err != nil {
			return core.Onward{}, err
		}
	}
	return s.view(ctx, v, &r, state, reason, at), nil
}

// Set switches it on for the user of ctx, or off, and chooses the preset. Off
// stops a round that is at work; an idea that is being built is finished,
// because half of it would be worse, and those that wait do not start. Another
// preset or wish holds from the next round, which begins as soon as what is open is
// done, also after "finished".
func (s *Service) Set(ctx context.Context, projectID string, in core.OnwardSet) error {
	p, err := s.deps.Projects.Get(ctx, projectID)
	if err != nil {
		return err
	}
	if in.Enabled != nil && *in.Enabled && p.Archived {
		return fmt.Errorf("%w: project %s is archived", core.ErrConflict, p.Name)
	}
	if in.Preset != nil && !ownpreset.Valid(*in.Preset) {
		return fmt.Errorf("%w: there is no preset %q; there are build, polish and free", core.ErrInvalid, *in.Preset)
	}
	v, err := s.look(ctx, projectID)
	if err != nil {
		return err
	}
	stop := ""
	err = s.change(ctx, projectID, func(r *record) error {
		again := false
		if in.Wish != nil {
			wish := strings.TrimSpace(*in.Wish)
			if len([]rune(wish)) > maxWish {
				return fmt.Errorf("%w: up to %d characters", core.ErrInvalid, maxWish)
			}
			if wish != r.Wish {
				r.wished(ctx, wish, s.now(), true)
				r.Wish, r.WishAt, again = wish, s.now(), cmp.Or(r.Preset, core.OwnFree) == core.OwnBuild
			}
		}
		if in.Preset != nil {
			again = again || *in.Preset != cmp.Or(r.Preset, core.OwnFree)
			r.Preset = *in.Preset
		}
		if r.Preset == core.OwnBuild && r.Wish == "" {
			return fmt.Errorf("%w: say in a few words what you want built", core.ErrInvalid)
		}
		if in.Enabled != nil && *in.Enabled != r.On {
			// Switching it on asks for a look, also after "finished".
			if r.On = *in.Enabled; r.On {
				r.User, again = core.Actor(ctx), true
			} else if n := len(r.Rounds); n > 0 && r.Rounds[n-1].Ended.IsZero() {
				stop = v.last(r.Rounds[n-1].SessionID).ID
				r.Rounds[n-1].Ended = s.now()
			}
		}
		if again && r.On {
			r.again()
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

// again has the next round begin whatever the last one said: the user had a
// say.
func (r *record) again() {
	r.Look, r.Fails, r.Row, r.Next = true, 0, 0, time.Time{}
}

// SetNeed changes the list of what a finished version has to do; needID "" adds
// to it. What the user says there stands, and what is planned only for
// something they took off is not built.
func (s *Service) SetNeed(ctx context.Context, projectID, needID string, in core.NeedEdit) error {
	v, err := s.look(ctx, projectID)
	if err != nil {
		return err
	}
	defer s.wake()
	return s.change(ctx, projectID, func(r *record) error {
		if needID == "" {
			if in.Text == nil {
				return fmt.Errorf("%w: what should it be able to do?", core.ErrInvalid)
			}
			if _, err := r.addNeed(core.OwnNeed{Text: *in.Text, ByUser: true}); err != nil {
				return err
			}
			r.wished(ctx, *in.Text, s.now(), false)
			r.again()
			return nil
		}
		k := slices.IndexFunc(r.Needs, func(n core.OwnNeed) bool { return n.ID == needID })
		if k < 0 {
			return fmt.Errorf("entry %s of the list: %w", needID, core.ErrNotFound)
		}
		n := &r.Needs[k]
		if in.Text != nil {
			text := strings.Join(strings.Fields(*in.Text), " ")
			if text == "" || len([]rune(text)) > maxNeed {
				return fmt.Errorf("%w: 1 to %d characters", core.ErrInvalid, maxNeed)
			}
			if text != n.Text {
				r.wished(ctx, text, s.now(), false)
				n.Text, n.ByUser, n.Assumed, n.Has, n.Seen, n.Round = text, true, false, false, "", 0
				r.again()
			}
		}
		if in.Dropped == nil || *in.Dropped == (n.Dropped != "") {
			return nil
		}
		if !*in.Dropped {
			r.wished(ctx, n.Text, s.now(), false)
			n.Dropped, n.Has, n.Seen, n.Round, n.ByUser, n.Assumed = "", false, "", 0, true, false
			r.again()
			return nil
		}
		n.Dropped, n.Seen = byUser, ""
		for i := range r.Ideas {
			o := &r.Ideas[i]
			st, _ := s.state(v, *o)
			needed := slices.ContainsFunc(o.Needs, func(id string) bool { _, err := r.need(id); return err == nil })
			if needed || !slices.Contains(o.Needs, needID) || st != core.OwnPlanned && st != core.OwnHeld {
				continue
			}
			// A conflict: a session has just been started for it.
			if err := s.deps.Ideas.RemoveIdea(ctx, o.ID); errors.Is(err, core.ErrConflict) {
				continue
			} else if err != nil && !errors.Is(err, core.ErrNotFound) {
				return err
			}
			o.Gone, o.Why, o.RefusedAt = core.OwnRefused, "Taken off the list: "+n.Text, s.now()
		}
		return nil
	})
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
		r.Words = nil // whoever writes it has read it, and answers for it
		if user := core.Actor(ctx); user != "" && text != "" {
			r.Words = []core.Asked{{UserID: user, How: core.AskedMessage, Text: text, At: s.now()}}
		}
		if text == r.Direction.Text {
			return nil
		}
		r.Direction, r.Corrected = core.OnwardDirection{Text: text, At: s.now(), ByUser: text != ""}, text
		r.Row = 0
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
		r.again()
		return nil
	})
}

func find(r *record, ideaID string) (*own, error) {
	for k := range r.Ideas {
		if r.Ideas[k].ID == ideaID {
			return &r.Ideas[k], nil
		}
	}
	return nil, fmt.Errorf("idea %s of Raincall: %w", ideaID, core.ErrNotFound)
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
		st, _ := s.state(v, *o)
		if st == core.OwnStopped && v.ideas[ideaID].SessionID == "" {
			st = core.OwnPlanned // it only waited for one that came to nothing
		}
		switch st {
		case core.OwnRefused, core.OwnUndone, core.OwnUndoing, core.OwnUndoFailed:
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

// Undo starts a session that takes back what was delivered for an idea. From
// now on it is not wanted; undone it is once that session delivered. When it
// came to nothing, this starts another.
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
		case st == core.OwnUndoing || st == core.OwnUndone:
			return fmt.Errorf("%w: it is undone, or a session is at it", core.ErrConflict)
		case st == core.OwnUndoFailed:
			// Not two that take back the same.
			if old := v.last(o.UndoSession); old.State != core.SessionClosed {
				if err := s.deps.Sessions.Close(ctx, old.ID); err != nil {
					return err
				}
			}
			why = cmp.Or(why, o.Why)
		case st != core.OwnDone:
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
		o.UndoClosed, o.Why, o.RefusedAt, o.UndoSession = false, why, s.now(), x.ID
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
		return "Raincall has no record of single commits; it was probably merged from a pull request." + branch + "\n", nil
	}
	return b.String(), nil
}

// Allow forgets that an idea was refused or undone, so that it may be proposed
// again. One that is still there, because undoing it came to nothing, stays.
func (s *Service) Allow(ctx context.Context, projectID, ideaID string) error {
	v, err := s.look(ctx, projectID)
	if err != nil {
		return err
	}
	return s.change(ctx, projectID, func(r *record) error {
		o, err := find(r, ideaID)
		if err != nil {
			return err
		}
		if st, _ := s.state(v, *o); st == core.OwnUndoFailed {
			o.UndoSession, o.UndoClosed, o.Why, o.RefusedAt = "", false, "", time.Time{}
			return nil
		}
		if o.Gone != core.OwnRefused && o.Gone != core.OwnUndone {
			return fmt.Errorf("%w: it was not refused", core.ErrConflict)
		}
		r.Ideas = slices.DeleteFunc(r.Ideas, func(x own) bool { return x.ID == ideaID })
		return nil
	})
}
