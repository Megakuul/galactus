// Package accounts implements core.Accounts: the pool of subscription logins
// and the choice of which one a new session runs on (requirement R2).
package accounts

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// reserveFor is how long an account handed out by Pick counts as carrying one
// more session while that session has not reached the store yet. Starting a
// session (checkout, sandbox) takes seconds, not minutes; a reservation that
// is never matched by a session (the start failed) must not skew the choice
// for long.
const reserveFor = 30 * time.Second

// retryTimerAfter is when the lift timer tries again after the store failed.
const retryTimerAfter = time.Minute

type Pool struct {
	cfg   config.Config
	store core.Store
	bus   core.Bus
	// now is the clock and afterFunc the timer behind it; tests replace both.
	now       func() time.Time
	afterFunc func(d time.Duration, f func()) (stop func() bool)

	// mu serialises every read-modify-write on account records and all of
	// the state below. Pick holds it from reading the load to recording its
	// reservation, so concurrent Picks see each other's choices, and Remove
	// holds it across its in-use check and the delete, so no Pick can hand
	// out an account in between.
	mu sync.Mutex
	// reserved holds, per account, the times Pick handed it out for which
	// no new session has shown up in the store yet; oldest first.
	reserved map[string][]time.Time
	// seen holds the session IDs in the store at the last look. A session
	// that is not in it is new and settles one reservation of its account.
	// nil until the first look.
	seen map[string]struct{}

	// The lift timer fires at the next moment an account's presented state
	// changes by itself (a limit lifts, a usage period resets).
	timerStop func() bool
	timerAt   time.Time
	timerGen  uint64
	// liftedThrough is the moment up to which lifts have been published.
	liftedThrough time.Time
	closed        bool
}

var _ core.Accounts = (*Pool)(nil)

// New returns the pool and arms the lift timer in the background, so that a
// limit stored before a restart is still announced when it lifts.
func New(cfg config.Config, store core.Store, bus core.Bus) *Pool {
	p := newPool(cfg, store, bus, time.Now, func(d time.Duration, f func()) func() bool {
		return time.AfterFunc(d, f).Stop
	})
	go func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.rearmLocked(context.Background())
	}()
	return p
}

func newPool(cfg config.Config, store core.Store, bus core.Bus, now func() time.Time, afterFunc func(time.Duration, func()) func() bool) *Pool {
	return &Pool{
		cfg: cfg, store: store, bus: bus, now: now, afterFunc: afterFunc,
		reserved:      map[string][]time.Time{},
		liftedThrough: now(),
	}
}

// Close stops the lift timer. It is not part of core.Accounts; the pool works
// without it being called.
func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.scheduleLocked(time.Time{})
}

func validProvider(p core.AgentKind) bool {
	switch p {
	case core.AgentClaude, core.AgentCodex, core.AgentGemini, core.AgentAntigravity:
		return true
	}
	return false
}

// countsAsActive reports the session states that occupy an account. Limited
// and failed sessions are not running anything on the subscription, so they
// do not count towards load (they still block Remove, see there).
func countsAsActive(s core.SessionState) bool {
	return s == core.SessionRunning || s == core.SessionWaiting || s == core.SessionIdle
}

// load is the per-account session count at one look at the store.
type load struct {
	active  map[string]int // sessions occupying the account
	working map[string]int // those of them that use it now
	open    map[string]int // sessions not closed, which may still resume on it
}

// loadLocked reads the sessions and settles reservations: expired ones are
// dropped, and each session that appeared since the last look settles the
// oldest reservation of its account. The listing and the update of seen must
// happen under mu together, or an older listing could overwrite a newer one
// and make a session look new twice.
func (p *Pool) loadLocked(ctx context.Context) (load, error) {
	ss, err := p.store.ListSessions(ctx, "")
	if err != nil {
		return load{}, fmt.Errorf("list sessions: %w", err)
	}
	now := p.now()
	for id, rs := range p.reserved {
		i := 0
		for i < len(rs) && now.Sub(rs[i]) >= reserveFor {
			i++
		}
		if i == len(rs) {
			delete(p.reserved, id)
		} else {
			p.reserved[id] = rs[i:]
		}
	}
	l := load{active: map[string]int{}, working: map[string]int{}, open: map[string]int{}}
	seen := make(map[string]struct{}, len(ss))
	for _, s := range ss {
		seen[s.ID] = struct{}{}
		if s.AccountID == "" {
			continue
		}
		if _, old := p.seen[s.ID]; !old && p.seen != nil {
			if rs := p.reserved[s.AccountID]; len(rs) > 1 {
				p.reserved[s.AccountID] = rs[1:]
			} else {
				delete(p.reserved, s.AccountID)
			}
		}
		if countsAsActive(s.State) {
			l.active[s.AccountID]++
		}
		if s.Working(now) {
			l.working[s.AccountID]++
		}
		if s.State != core.SessionClosed {
			l.open[s.AccountID]++
		}
	}
	p.seen = seen
	return l, nil
}

// present returns the account as it stands at now: usage that has aged out
// is shown as such instead of as the stale report (a UI must not show
// "limited until 14:00" at 14:05), and the session count is filled in. The
// stored record keeps the report until the next one replaces it.
func present(a core.Account, l load, now time.Time) core.Account {
	u := &a.Usage
	if !u.LimitedUntil.IsZero() && !u.LimitedUntil.After(now) {
		u.LimitedUntil = time.Time{}
	}
	if !u.PicturesUntil.After(now) {
		u.PicturesUntil, u.PicturesGuess = time.Time{}, false
	}
	// A percentage describes only the period it was measured in; see the
	// core.Usage.Free.
	if !u.WindowResets.IsZero() && !u.WindowResets.After(now) {
		u.WindowPercent, u.WindowResets = 0, time.Time{}
	}
	if !u.WeeklyResets.IsZero() && !u.WeeklyResets.After(now) {
		u.WeeklyPercent, u.WeeklyResets = 0, time.Time{}
	}
	u.Models = presentModels(u.Models, now)
	u.ActiveSessions, u.WorkingSessions = l.active[a.ID], l.working[a.ID]
	a.Size = a.KnownSize()
	return a
}

// listLocked returns all accounts as presented now, and re-arms the lift
// timer from them.
func (p *Pool) listLocked(ctx context.Context) ([]core.Account, load, error) {
	as, err := p.store.ListAccounts(ctx)
	if err != nil {
		return nil, load{}, err
	}
	l, err := p.loadLocked(ctx)
	if err != nil {
		return nil, load{}, err
	}
	p.armLocked(as)
	now := p.now()
	for i := range as {
		as[i] = present(as[i], l, now)
	}
	return as, l, nil
}

func (p *Pool) List(ctx context.Context) ([]core.Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	as, _, err := p.listLocked(ctx)
	return as, err
}

func (p *Pool) Get(ctx context.Context, id string) (core.Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, err := p.store.GetAccount(ctx, id)
	if err != nil {
		return a, err
	}
	l, err := p.loadLocked(ctx)
	if err != nil {
		return core.Account{}, err
	}
	return present(a, l, p.now()), nil
}

func (p *Pool) Add(ctx context.Context, provider core.AgentKind, label string) (core.Account, error) {
	if !validProvider(provider) {
		return core.Account{}, fmt.Errorf("%w: unknown provider %q", core.ErrInvalid, provider)
	}
	label = strings.TrimSpace(label)
	if label == "" {
		label = string(provider)
	}
	id := core.RequestID(ctx, "account")
	if id != "" {
		if a, err := p.store.GetAccount(ctx, id); err == nil {
			return a, nil // the answer to the first request got lost
		}
		_ = os.Remove(filepath.Join(p.cfg.AccountsDir(), id)) // empty: it got no further
	}
	a := core.Account{
		ID:       cmp.Or(id, core.NewID()),
		Provider: provider,
		Label:    label,
		// Nothing is known about a fresh login until its first report.
		Usage: core.Usage{WindowPercent: -1, WeeklyPercent: -1},
		// Where Galactus can start a window (usageprobe.WindowStarterFor).
		KeepWindow: provider == core.AgentClaude || provider == core.AgentCodex,
	}
	root := p.cfg.AccountsDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return core.Account{}, fmt.Errorf("create accounts dir: %w", err)
	}
	a.ConfigDir = filepath.Join(root, a.ID)
	if err := os.Mkdir(a.ConfigDir, 0o700); err != nil {
		return core.Account{}, fmt.Errorf("create account config dir: %w", err)
	}
	// The directory will hold the CLI's OAuth credentials; enforce 0700
	// regardless of the process umask.
	if err := os.Chmod(a.ConfigDir, 0o700); err != nil {
		_ = os.RemoveAll(a.ConfigDir)
		return core.Account{}, fmt.Errorf("chmod account config dir: %w", err)
	}
	p.mu.Lock()
	err := p.store.PutAccount(ctx, a)
	p.mu.Unlock()
	if err != nil {
		_ = os.RemoveAll(a.ConfigDir)
		return core.Account{}, fmt.Errorf("store account: %w", err)
	}
	p.bus.Publish(core.TopicAccount, a)
	return a, nil
}

func (p *Pool) Remove(ctx context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, err := p.store.GetAccount(ctx, id)
	if err != nil {
		return err
	}
	l, err := p.loadLocked(ctx)
	if err != nil {
		return err
	}
	// Any session that is not closed may still be resumed on this login
	// (limited and failed ones included), so its credentials must stay.
	if n := l.open[id]; n > 0 {
		return fmt.Errorf("%w: account %s is used by %d session(s) that are not closed", core.ErrConflict, id, n)
	}
	// A session that Pick just gave this account to is starting and not in
	// the store yet.
	if n := len(p.reserved[id]); n > 0 {
		return fmt.Errorf("%w: account %s was just assigned to %d starting session(s); try again in %s", core.ErrConflict, id, n, reserveFor)
	}
	if err := p.store.DeleteAccount(ctx, id); err != nil {
		return err
	}
	// The config dir holds the login's credentials; do not leave them
	// behind. Only remove it if it really is ours, so a corrupted record
	// cannot make us delete an arbitrary path.
	var dirErr error
	if dir := a.ConfigDir; dir != "" && filepath.Dir(filepath.Clean(dir)) == filepath.Clean(p.cfg.AccountsDir()) {
		if err := os.RemoveAll(dir); err != nil {
			dirErr = fmt.Errorf("account deleted but its config dir remains: %w", err)
		}
	}
	p.rearmLocked(ctx)
	// The record is gone either way, so subscribers must hear of it even if
	// the directory could not be removed.
	p.bus.Publish(core.TopicAccountRemoved, id)
	return dirErr
}

func (p *Pool) SetDisabled(ctx context.Context, id string, disabled bool) error {
	return p.change(ctx, id, func(a *core.Account) { a.Disabled = disabled })
}

func (p *Pool) SetKeepWindow(ctx context.Context, id string, on bool) error {
	return p.change(ctx, id, func(a *core.Account) { a.KeepWindow = on })
}

func (p *Pool) SetHeadroom(ctx context.Context, id string, percent int) error {
	if percent < 0 || percent > core.MaxHeadroom {
		return fmt.Errorf("%w: the headroom of an account is 0 to %d percent, got %d", core.ErrInvalid, core.MaxHeadroom, percent)
	}
	return p.change(ctx, id, func(a *core.Account) { a.Headroom = percent })
}

func (p *Pool) SetSize(ctx context.Context, id string, size float64) error {
	if size != 0 && !(size >= core.MinPlanSize && size <= core.MaxPlanSize) { // also refuses NaN
		return fmt.Errorf("%w: the size of a plan is %v to %v times the smallest paid one, or 0 to take it from the plan, got %v", core.ErrInvalid, core.MinPlanSize, core.MaxPlanSize, size)
	}
	return p.change(ctx, id, func(a *core.Account) { a.SizeSet = size })
}

// SetNeedsLogin marks an account whose login is gone, or clears the mark
// after a login. A disabled account is marked quietly: nobody waits for it.
func (p *Pool) SetNeedsLogin(ctx context.Context, id string, needs, tell bool) error {
	p.mu.Lock()
	a, err := p.store.GetAccount(ctx, id)
	changed := a.NeedsLogin != needs
	if err == nil && changed {
		a.NeedsLogin = needs
		err = p.store.PutAccount(ctx, a)
	}
	if err != nil || !changed {
		p.mu.Unlock()
		return err
	}
	a = p.presentOneLocked(ctx, a)
	p.mu.Unlock()
	p.bus.Publish(core.TopicAccount, a)
	if needs && tell && !a.Disabled {
		p.bus.Publish(core.TopicAccountLogin, a)
	}
	return nil
}

// change edits one stored account and publishes the result.
func (p *Pool) change(ctx context.Context, id string, edit func(a *core.Account)) error {
	p.mu.Lock()
	a, err := p.store.GetAccount(ctx, id)
	if err == nil {
		edit(&a)
		err = p.store.PutAccount(ctx, a)
	}
	if err != nil {
		p.mu.Unlock()
		return err
	}
	a = p.presentOneLocked(ctx, a)
	p.mu.Unlock()
	p.bus.Publish(core.TopicAccount, a)
	return nil
}

// presentOneLocked presents an account for publishing after a mutation that
// already succeeded; a failure to count sessions only degrades the payload.
func (p *Pool) presentOneLocked(ctx context.Context, a core.Account) core.Account {
	l, err := p.loadLocked(ctx)
	if err != nil {
		l = load{}
	}
	return present(a, l, p.now())
}

func validPercent(v float64) bool {
	return v == -1 || (v >= 0 && !math.IsInf(v, 0) && !math.IsNaN(v))
}

const (
	// roomAgain is the percentage below which no limit can be in the way.
	roomAgain = 90
	// staleReport is how old the numbers of a report may be: Claude Code
	// repeats its last answer for up to an hour. Until then they may be from
	// before the limit.
	staleReport = time.Hour
)

// hasRoom reports whether a limit of the plan is known not to be reached.
func hasRoom(percent float64, none bool) bool {
	return none || percent >= 0 && percent < roomAgain
}

// mergeUsage applies a report to the stored usage as core.Accounts documents:
// -1 percentages and zero times keep the stored value, unless the report says
// that the plan has no such limit.
func mergeUsage(old, u core.Usage, now time.Time) core.Usage {
	m := old
	if !u.WorkedSince.IsZero() && m.LimitedAt.Before(u.WorkedSince) {
		m.LimitedUntil, m.LimitedAt = time.Time{}, time.Time{}
	}
	// A fresh percentage without its reset time belongs to the current
	// period. If the stored reset time is already behind us it described an
	// earlier period, and keeping it would make the new percentage count as
	// aged out (0) right away.
	if u.WindowPercent != -1 {
		m.NoWindow = false
		m.WindowPercent = u.WindowPercent
		if u.WindowResets.IsZero() && !m.WindowResets.After(now) {
			m.WindowResets = time.Time{}
		}
	}
	if u.WeeklyPercent != -1 {
		m.NoWeekly = false
		m.WeeklyPercent = u.WeeklyPercent
		if u.WeeklyResets.IsZero() && !m.WeeklyResets.After(now) {
			m.WeeklyResets = time.Time{}
		}
	}
	if !u.WindowResets.IsZero() {
		m.WindowResets = u.WindowResets
	}
	if !u.WeeklyResets.IsZero() {
		m.WeeklyResets = u.WeeklyResets
	}
	// Plans change: a limit the plan no longer has must not stay on record,
	// nor keep the account blocked until its reset.
	drop := func(pct *float64, resets *time.Time) {
		if !resets.IsZero() && m.LimitedUntil.Sub(*resets).Abs() < time.Minute {
			m.LimitedUntil = time.Time{}
		}
		*pct, *resets = -1, time.Time{}
	}
	if u.NoWindow && u.WindowPercent == -1 {
		m.NoWindow = true
		drop(&m.WindowPercent, &m.WindowResets)
	}
	if u.NoWeekly && u.WeeklyPercent == -1 {
		m.NoWeekly = true
		drop(&m.WeeklyPercent, &m.WeeklyResets)
	}
	switch {
	case !u.LimitedUntil.IsZero():
		m.LimitedUntil, m.LimitedAt = u.LimitedUntil, now
	case now.Sub(m.LimitedAt) > staleReport && hasRoom(u.WindowPercent, u.NoWindow) && hasRoom(u.WeeklyPercent, u.NoWeekly):
		// There is room again long before the reset: a bigger plan, or a
		// limit the provider lifted.
		m.LimitedUntil, m.LimitedAt = time.Time{}, time.Time{}
	}
	if !u.PicturesUntil.IsZero() {
		m.PicturesUntil, m.PicturesGuess = u.PicturesUntil, u.PicturesGuess
	}
	if !u.WindowNext.IsZero() {
		m.WindowNext = u.WindowNext
	}
	switch {
	case !u.WindowStarted.IsZero():
		m.WindowStarted, m.WindowProblem = u.WindowStarted, ""
	case u.WindowProblem != "":
		m.WindowProblem = u.WindowProblem
	}
	m.UpdatedAt = u.UpdatedAt
	if m.UpdatedAt.IsZero() {
		m.UpdatedAt = now
	}
	// Computed on read, never stored.
	m.ActiveSessions, m.WorkingSessions = 0, 0
	return m
}

func (p *Pool) ReportUsage(ctx context.Context, id string, u core.Usage) error {
	for _, l := range u.Models {
		if len(l.Models) == 0 || !validPercent(l.WindowPercent) || !validPercent(l.WeeklyPercent) {
			return fmt.Errorf("%w: the limit of a single model needs its model and percentages of -1 (unknown) or >= 0, got %+v", core.ErrInvalid, l)
		}
	}
	if !validPercent(u.WindowPercent) || !validPercent(u.WeeklyPercent) {
		return fmt.Errorf("%w: usage percentages must be -1 (unknown) or >= 0, got %v and %v", core.ErrInvalid, u.WindowPercent, u.WeeklyPercent)
	}
	p.mu.Lock()
	a, err := p.store.GetAccount(ctx, id)
	if err == nil {
		a.Usage = Merge(a, u, p.now())
		err = p.store.PutAccount(ctx, a)
	}
	if err != nil {
		p.mu.Unlock()
		return err
	}
	p.rearmLocked(ctx)
	a = p.presentOneLocked(ctx, a)
	p.mu.Unlock()
	p.bus.Publish(core.TopicAccount, a)
	return nil
}

// ReportInfo replaces what is known about the account's CLI. A report
// without models keeps the models and plan of the last one that had some: a
// check that failed (signed out for a moment, the CLI crashed) says nothing
// about what the subscription offers. A size the user set was for the plan of
// that time: it goes when the account changes to a plan of another known size.
func (p *Pool) ReportInfo(ctx context.Context, id string, info core.AgentInfo) error {
	p.mu.Lock()
	a, err := p.store.GetAccount(ctx, id)
	if err == nil {
		if info.CheckedAt.IsZero() {
			info.CheckedAt = p.now()
		}
		if len(info.Models) == 0 {
			info.Models = a.Info.Models
		}
		if info.Plan == "" {
			info.Plan = a.Info.Plan
		}
		if size := core.PlanSize(a.Provider, info.Plan); size > 0 && a.Info.Plan != "" && size != core.PlanSize(a.Provider, a.Info.Plan) {
			a.SizeSet = 0
		}
		if info.CLIVersion == "" {
			info.CLIVersion = a.Info.CLIVersion
		}
		a.Info = info
		err = p.store.PutAccount(ctx, a)
	}
	if err != nil {
		p.mu.Unlock()
		return err
	}
	a = p.presentOneLocked(ctx, a)
	p.mu.Unlock()
	p.bus.Publish(core.TopicAccount, a)
	return nil
}

func (p *Pool) Pick(ctx context.Context, provider core.AgentKind, prefer string) (core.Picked, error) {
	if !validProvider(provider) {
		return core.Picked{}, fmt.Errorf("%w: unknown provider %q", core.ErrInvalid, provider)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	as, _, err := p.listLocked(ctx)
	if err != nil {
		return core.Picked{}, err
	}
	// Sessions handed out but not yet in the store count as load, so that
	// parallel starts spread instead of all landing on one account.
	// A caller acting for a user only gets that user's accounts.
	allow := core.AccountFilter(ctx)
	model, named := core.ModelOf(ctx)
	cands := make([]core.Account, 0, len(as))
	for _, a := range as {
		if allow != nil && !allow(a.ID) {
			continue
		}
		a.Usage.WorkingSessions += len(p.reserved[a.ID])
		if named {
			a = a.For(model)
		}
		cands = append(cands, a)
	}
	now := p.now()
	got, err := pick(cands, provider, prefer, now)
	if err != nil {
		return core.Picked{}, err
	}
	p.reserved[got.ID] = append(p.reserved[got.ID], now)
	for _, a := range as {
		if a.ID == got.ID {
			got.Account = a // as it is, not as the model sees it
		}
	}
	return got, nil
}

// ---------------------------------------------------------------- lift timer

// liftMoments are the moments at which an account's presented usage changes
// without a new report.
func liftMoments(u core.Usage) []time.Time {
	at := []time.Time{u.LimitedUntil, u.WindowResets, u.WeeklyResets, u.PicturesUntil}
	for _, l := range u.Models {
		at = append(at, l.LimitedUntil, l.WindowResets, l.WeeklyResets)
	}
	return at
}

// armLocked schedules the timer for the earliest lift moment not yet
// published. That includes moments already behind us: a read between a lift
// and its timer must not cancel the announcement (it fires at once instead).
func (p *Pool) armLocked(as []core.Account) {
	var next time.Time
	for _, a := range as {
		for _, t := range liftMoments(a.Usage) {
			if t.After(p.liftedThrough) && (next.IsZero() || t.Before(next)) {
				next = t
			}
		}
	}
	p.scheduleLocked(next)
}

// rearmLocked re-arms from the store. The timer is best effort: if the store
// fails, the next read or report arms it again.
func (p *Pool) rearmLocked(ctx context.Context) {
	as, err := p.store.ListAccounts(ctx)
	if err != nil {
		p.scheduleLocked(p.now().Add(retryTimerAfter))
		return
	}
	p.armLocked(as)
}

// scheduleLocked sets the timer to fire at at; zero stops it.
func (p *Pool) scheduleLocked(at time.Time) {
	if p.closed {
		at = time.Time{}
	}
	if p.timerStop != nil && p.timerAt.Equal(at) {
		return
	}
	if p.timerStop != nil {
		p.timerStop()
		p.timerStop = nil
	}
	p.timerAt = at
	// A callback that was already running when it was stopped would
	// otherwise act on behalf of the timer that replaced it.
	p.timerGen++
	if at.IsZero() {
		return
	}
	gen := p.timerGen
	p.timerStop = p.afterFunc(max(at.Sub(p.now()), 0), func() { p.onTimer(gen) })
}

// onTimer publishes every account whose presented state changed since the
// last run, then re-arms.
func (p *Pool) onTimer(gen uint64) {
	ctx := context.Background()
	p.mu.Lock()
	if gen != p.timerGen || p.closed {
		p.mu.Unlock()
		return
	}
	p.timerStop, p.timerAt = nil, time.Time{}
	raw, err := p.store.ListAccounts(ctx)
	if err != nil {
		p.scheduleLocked(p.now().Add(retryTimerAfter))
		p.mu.Unlock()
		return
	}
	l, err := p.loadLocked(ctx)
	if err != nil {
		l = load{}
	}
	now := p.now()
	var lifted []core.Account
	for _, a := range raw {
		for _, t := range liftMoments(a.Usage) {
			if t.After(p.liftedThrough) && !t.After(now) {
				lifted = append(lifted, present(a, l, now))
				break
			}
		}
	}
	if now.After(p.liftedThrough) {
		p.liftedThrough = now
	}
	p.armLocked(raw)
	p.mu.Unlock()
	for _, a := range lifted {
		p.bus.Publish(core.TopicAccount, a)
	}
}
