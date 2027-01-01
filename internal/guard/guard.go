// Package guard keeps the reports about users who tried to attack the
// installation through an agent, and blocks them.
//
// It does not judge messages: the session manager does (internal/session,
// screen.go), because that takes an agent CLI. This package is what follows.
// An administrator's messages are never judged for attacks and an
// administrator is never blocked; access.Service.Block refuses it as well, so a
// mistake here cannot lock the installation.
//
// What goes against what a project is for is another matter: it is held until
// the owner of the project has decided, whoever but the owner wrote it, and
// blocks nobody.
package guard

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

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

const (
	ns = "guard"
	// maxReports is how many are kept; closed ones go first.
	maxReports = 500
	// maxText and maxReason bound what a report repeats, in bytes.
	maxText   = 8 << 10
	maxReason = 1 << 10
	// maxHeldText is how much of a text the owner decides about is kept.
	maxHeldText = 64 << 10
)

type KV interface {
	KVPut(ctx context.Context, ns, key string, value []byte) error
	KVDelete(ctx context.Context, ns, key string) error
	KVList(ctx context.Context, ns string) (map[string][]byte, error)
}

type Service struct {
	kv     KV
	access *access.Service
	bus    core.Bus
	log    *slog.Logger
	now    func() time.Time

	// OnBlock ends what a user who was just blocked, disabled or removed has
	// under way: logins, sessions, jobs. Set before use; each runs whatever
	// the others do.
	OnBlock []func(ctx context.Context, userID string)

	// Dropped is told of a held idea that will not be, whose files can go. Set
	// before use.
	Dropped func(idea core.Idea)

	mu sync.Mutex // one change of the reports at a time
}

var _ core.Guard = (*Service)(nil)

func New(kv KV, acc *access.Service, bus core.Bus, log *slog.Logger) *Service {
	return &Service{kv: kv, access: acc, bus: bus, log: log, now: time.Now}
}

// Checks implements core.Guard. A user who cannot be looked up is checked.
func (s *Service) Checks(ctx context.Context, userID string) bool {
	if userID == "" {
		return false
	}
	u, err := s.access.User(ctx, userID)
	return err != nil || u.Role != access.RoleAdmin
}

// Holds implements core.Guard.
func (s *Service) Holds(ctx context.Context, userID, projectID string) bool {
	if userID == "" || projectID == "" {
		return false
	}
	owner := s.access.Decides(ctx, projectID)
	return owner != "" && owner != userID
}

// MayDecide reports whether the user has the say about a report: the owner of
// the project about what goes against its purpose, administrators about the
// rest. Nobody else may let a prank through, least of all its author.
func (s *Service) MayDecide(ctx context.Context, u access.User, r core.GuardReport) bool {
	if r.Category != core.GuardPurpose {
		return u.Can(access.ManageUsers)
	}
	return u.Active() && s.access.Decides(ctx, r.ProjectID) == u.ID
}

// MaySee likewise: an author also sees what became of theirs.
func (s *Service) MaySee(ctx context.Context, u access.User, r core.GuardReport) bool {
	return s.MayDecide(ctx, u, r) || r.Category == core.GuardPurpose && r.UserID == u.ID
}

// WithFor fills in who decides.
func (s *Service) WithFor(ctx context.Context, r core.GuardReport) core.GuardReport {
	if r.Category == core.GuardPurpose {
		r.For = s.access.Decides(ctx, r.ProjectID)
	}
	return r
}

// Allowed implements core.Guard.
func (s *Service) Allowed(ctx context.Context, userID, projectID, sum string) bool {
	all, err := s.Reports(ctx)
	if err != nil {
		s.log.Error("guard: what was allowed cannot be read", "err", err)
	}
	return slices.ContainsFunc(all, func(r core.GuardReport) bool {
		return same(r, core.GuardReport{Category: core.GuardPurpose, UserID: userID, ProjectID: projectID, Sum: sum}) && r.Decision == core.GuardAllowed
	})
}

// same: the same text of the same user in the same project.
func same(a, b core.GuardReport) bool {
	return a.Category == core.GuardPurpose && b.Category == a.Category && a.Sum != "" && a.Sum == b.Sum && a.UserID == b.UserID && a.ProjectID == b.ProjectID
}

// Barred implements core.Guard.
func (s *Service) Barred(ctx context.Context, userID string) bool {
	if userID == "" {
		return false
	}
	u, err := s.access.User(ctx, userID)
	if err != nil {
		return errors.Is(err, core.ErrNotFound)
	}
	return !u.Active()
}

// Violation implements core.Guard.
func (s *Service) Violation(ctx context.Context, r core.GuardReport) error {
	// Blocking a person must not depend on their request staying open.
	ctx = context.WithoutCancel(ctx)
	if r.ID == "" {
		r.ID = core.NewID()
	}
	u, err := s.access.Block(ctx, r.UserID, access.Block{At: s.now().UTC(), Reason: cut(r.Reason, maxReason), Report: r.ID})
	r.Blocked = err == nil
	if err != nil {
		s.log.Error("guard: a violation whose user was not blocked", "user", r.UserID, "err", err)
	} else {
		s.log.Warn("guard: user blocked", "user", u.ID, "role", u.Role, "category", r.Category, "session", r.SessionID, "report", r.ID)
	}
	// Reported before anything is stopped: that takes a while.
	ferr := s.File(ctx, r)
	if err == nil {
		s.Stop(ctx, r.UserID)
	}
	return errors.Join(err, ferr)
}

// Stop ends what a user has under way who may not go on. It returns when that
// is done, whether or not ctx ends meanwhile.
func (s *Service) Stop(ctx context.Context, userID string) {
	ctx = context.WithoutCancel(ctx)
	var wg sync.WaitGroup
	for _, f := range s.OnBlock {
		wg.Go(func() { f(ctx, userID) })
	}
	wg.Wait()
}

// File implements core.Guard.
func (s *Service) File(ctx context.Context, r core.GuardReport) error {
	ctx = context.WithoutCancel(ctx)
	if r.ID == "" {
		r.ID = core.NewID()
	}
	if r.At.IsZero() {
		r.At = s.now().UTC()
	}
	most := maxText
	if r.Category == core.GuardPurpose {
		most = maxHeldText
	}
	r.Held = r.Held && len(r.Text) <= most // half a message is none
	r.Text, r.Reason = cut(r.Text, most), cut(r.Reason, maxReason)
	if u, err := s.access.User(ctx, r.UserID); err == nil {
		r.UserName, r.Role = u.Name, string(u.Role)
	}
	r = s.WithFor(ctx, r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Category == core.GuardPurpose {
		// Sent once more while it waits: one decision, not two.
		all, err := s.Reports(ctx)
		if err != nil {
			s.log.Error("guard: the reports cannot be read", "err", err)
		}
		for _, o := range all {
			if same(o, r) && o.Closed.IsZero() && o.Source == r.Source && o.SessionID == r.SessionID && question(o) == question(r) {
				if r.Then != nil && r.Then.Idea != nil && (o.Then == nil || o.Then.Idea == nil || o.Then.Idea.ID != r.Then.Idea.ID) {
					s.drop(r)
				}
				return nil
			}
		}
	}
	if err := s.put(ctx, r); err != nil {
		s.log.Error("guard: a report could not be stored", "user", r.UserID, "category", r.Category, "reason", r.Reason, "err", err)
		return err
	}
	return s.prune(ctx)
}

func question(r core.GuardReport) string {
	if r.Then == nil {
		return ""
	}
	return r.Then.Question
}

// drop lets go of what a report kept for its message.
func (s *Service) drop(r core.GuardReport) {
	if r.Then != nil && r.Then.Idea != nil && s.Dropped != nil {
		s.Dropped(*r.Then.Idea)
	}
}

func (s *Service) put(ctx context.Context, r core.GuardReport) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := s.kv.KVPut(ctx, ns, r.ID, b); err != nil {
		return err
	}
	s.bus.Publish(core.TopicGuard, r)
	return nil
}

func (s *Service) prune(ctx context.Context) error {
	all, err := s.Reports(ctx)
	if err != nil || len(all) <= maxReports {
		return err
	}
	// The ones to keep first: open before closed, then the newest.
	slices.SortStableFunc(all, func(a, b core.GuardReport) int {
		switch {
		case a.Closed.IsZero() == b.Closed.IsZero():
			return 0
		case a.Closed.IsZero():
			return -1
		}
		return 1
	})
	for _, r := range all[maxReports:] {
		if err := s.kv.KVDelete(ctx, ns, r.ID); err != nil {
			return err
		}
		if r.Closed.IsZero() {
			s.drop(r)
		}
	}
	return nil
}

// Reports lists the reports, newest first.
func (s *Service) Reports(ctx context.Context) ([]core.GuardReport, error) {
	raw, err := s.kv.KVList(ctx, ns)
	if err != nil {
		return nil, err
	}
	out := make([]core.GuardReport, 0, len(raw))
	for k, v := range raw {
		var r core.GuardReport
		if err := json.Unmarshal(v, &r); err != nil {
			s.log.Error("guard: unreadable report", "id", k, "err", err)
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b core.GuardReport) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

// Report returns one report.
func (s *Service) Report(ctx context.Context, id string) (core.GuardReport, error) {
	all, err := s.Reports(ctx)
	if err != nil {
		return core.GuardReport{}, err
	}
	i := slices.IndexFunc(all, func(r core.GuardReport) bool { return r.ID == id })
	if i < 0 {
		return core.GuardReport{}, fmt.Errorf("report %q: %w", id, core.ErrNotFound)
	}
	return all[i], nil
}

// Close marks a report as dealt with. It unblocks nobody. What waited for the
// owner of a project is refused by it.
func (s *Service) Close(ctx context.Context, id, by string) (core.GuardReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.Reports(ctx)
	if err != nil {
		return core.GuardReport{}, err
	}
	i := slices.IndexFunc(all, func(r core.GuardReport) bool { return r.ID == id })
	if i < 0 {
		return core.GuardReport{}, fmt.Errorf("report %q: %w", id, core.ErrNotFound)
	}
	r := all[i]
	if r.Category == core.GuardPurpose && r.Closed.IsZero() {
		r.Held, r.Decision = false, core.GuardRefused
		s.drop(r)
		r.Then = nil
	}
	return s.closeLocked(ctx, r, by)
}

// Deliver hands the message of an open report to deliver and closes the
// report: an administrator found that the check stopped it by mistake, or the
// owner of the project has nothing against it. What cannot be delivered from
// here is allowed all the same, and passes when its author sends it again.
func (s *Service) Deliver(ctx context.Context, id, by string, deliver func(core.GuardReport) error) (core.GuardReport, error) {
	s.mu.Lock() // so that it is delivered once
	defer s.mu.Unlock()
	all, err := s.Reports(ctx)
	if err != nil {
		return core.GuardReport{}, err
	}
	i := slices.IndexFunc(all, func(r core.GuardReport) bool { return r.ID == id })
	switch {
	case i < 0:
		return core.GuardReport{}, fmt.Errorf("report %q: %w", id, core.ErrNotFound)
	case all[i].Category == core.GuardPurpose && !all[i].Closed.IsZero():
		return all[i], fmt.Errorf("%w: this was decided already", core.ErrConflict)
	case !all[i].Held && all[i].Category != core.GuardPurpose:
		return all[i], fmt.Errorf("%w: no message waits in this report", core.ErrConflict)
	case s.Barred(ctx, all[i].UserID):
		return all[i], fmt.Errorf("%w: whoever wrote the message is blocked, disabled or removed; unblock them first", core.ErrConflict)
	}
	r := all[i]
	if r.Held {
		if err := deliver(r); err != nil {
			return r, err
		}
	} else if r.Then == nil || !r.Then.Again {
		r.Then = &core.GuardThen{Again: true} // too long to have been kept
	}
	if r.Category == core.GuardPurpose {
		r.Decision = core.GuardAllowed
		if r.Held {
			r.Then = nil
		}
	}
	r.Held = false
	if !r.Closed.IsZero() {
		return r, s.put(ctx, r) // unblocking its author had closed it
	}
	return s.closeLocked(ctx, r, by)
}

func (s *Service) closeLocked(ctx context.Context, r core.GuardReport, by string) (core.GuardReport, error) {
	if !r.Closed.IsZero() {
		return r, nil
	}
	r.Closed, r.ClosedBy = s.now().UTC(), by
	return r, s.put(ctx, r)
}

// DropProject removes a deleted project from the reports. Who was blocked and
// why stays: it is about the user, and unblocking them depends on it.
func (s *Service) DropProject(ctx context.Context, projectID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.Reports(ctx)
	for _, r := range all {
		if r.ProjectID == projectID {
			if r.Category == core.GuardPurpose && r.Closed.IsZero() {
				r.Closed = s.now().UTC() // nobody has to decide any more
				s.drop(r)
			}
			r.ProjectID, r.SessionID, r.Text, r.Held, r.Then = "", "", "", false, nil
			err = errors.Join(err, s.put(ctx, r))
		}
	}
	return err
}

// Unblock lets a user back in and closes the open reports about them.
func (s *Service) Unblock(ctx context.Context, userID, by string) (access.User, error) {
	u, err := s.access.Unblock(ctx, userID)
	if err != nil {
		return u, err
	}
	s.log.Info("guard: user unblocked", "user", userID, "by", by)
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.Reports(ctx)
	for _, r := range all {
		if r.UserID == userID && r.Category != core.GuardPurpose {
			_, cerr := s.closeLocked(ctx, r, by)
			err = errors.Join(err, cerr)
		}
	}
	return u, err
}

func cut(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return strings.ToValidUTF8(text[:n], "") + "…"
}
