// Package guard keeps the reports about users who tried to attack the
// installation through an agent, and blocks them.
//
// It does not judge messages: the session manager does (internal/session,
// screen.go), because that takes an agent CLI. This package is what follows.
// An administrator's messages are never judged and an administrator is never
// blocked; access.Service.Block refuses it as well, so a mistake here cannot
// lock the installation.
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
	r.Held = r.Held && len(r.Text) <= maxText // half a message is none
	r.Text, r.Reason = cut(r.Text, maxText), cut(r.Reason, maxReason)
	if u, err := s.access.User(ctx, r.UserID); err == nil {
		r.UserName, r.Role = u.Name, string(u.Role)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.put(ctx, r); err != nil {
		s.log.Error("guard: a report could not be stored", "user", r.UserID, "category", r.Category, "reason", r.Reason, "err", err)
		return err
	}
	return s.prune(ctx)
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

// Close marks a report as dealt with. It unblocks nobody.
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
	return s.closeLocked(ctx, all[i], by)
}

// Deliver hands the message of an open report to deliver and closes the
// report: an administrator found that the check stopped it by mistake.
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
	case !all[i].Held:
		return all[i], fmt.Errorf("%w: no message waits in this report", core.ErrConflict)
	case s.Barred(ctx, all[i].UserID):
		return all[i], fmt.Errorf("%w: whoever wrote the message is blocked, disabled or removed; unblock them first", core.ErrConflict)
	}
	if err := deliver(all[i]); err != nil {
		return all[i], err
	}
	r := all[i]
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
			r.ProjectID, r.SessionID, r.Text, r.Held = "", "", "", false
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
		if r.UserID == userID {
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
