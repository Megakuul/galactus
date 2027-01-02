package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Cleanup (decisions D82 and D84). A session holds a working tree, a home
// directory with whatever its agent installed (a private Nix store of
// gigabytes), and the CLI's own files. What a person wants to read later, the
// conversation, is in the Store, and artifacts are stored apart.
//
// Closing a session deletes the caches in its home (caches.go) and nothing
// else. CleanupSettings.FolderDays later the rest of <sessions>/<id> goes,
// and the working tree if it holds nothing that is nowhere else. Sessions
// that are done are closed by themselves some time after the last thing that
// happened in them. Being idle does not make a session done: see assess.
// Every step can be interrupted by the end of galactusd: the sweep looks at
// all closed sessions that still have files, whenever they were closed.

var (
	// cleanupPoll is how often finished sessions and leftovers are looked
	// for; 0 leaves it to the caller (tests).
	cleanupPoll = time.Minute
	// cleanupStart: a full disk should not wait long for the first look.
	cleanupStart = 10 * time.Second
)

const (
	cleanupKey = "cleanup" // the settings, in kvNamespace
	// recheckWork is how long the finding that a session's work is not
	// delivered stands before git is asked again.
	recheckWork = 15 * time.Minute
	// recheckTree is the same for the kept working tree of a closed session.
	recheckTree = 6 * time.Hour
	// orphanAge: a working tree without a session may belong to one that is
	// just being created.
	orphanAge = 24 * time.Hour

	removingPrefix = ".removing-"
)

// sessionDirRE matches the directories of sessions (core.NewID), as opposed
// to those of project chats, logins and account checks beside them.
var sessionDirRE = regexp.MustCompile(`^[0-9a-v]{26}$`)

type (
	// finisher (Projects): whether a checkout's work was delivered, its
	// removal if so, and whether removing it would lose anything.
	finisher interface {
		Unfinished(ctx context.Context, projectID, checkoutID string) (string, error)
		Unsaved(ctx context.Context, projectID, checkoutID string) (string, error)
		ReleaseFinished(ctx context.Context, projectID, checkoutID string) error
		Handed(ctx context.Context, projectID string, sessionIDs ...string) (bool, error)
	}
	// checkoutLister (Projects): the working trees on disk.
	checkoutLister interface {
		Checkouts(ctx context.Context, projectID string) (map[string]time.Time, error)
		SweepCheckouts(ctx context.Context, projectID string) error
	}
)

type cleanup struct {
	wake chan struct{}
	// stale are directories of logins and account checks of a galactusd
	// that did not get to remove them.
	stale []string
	// sweepMu: one sweep at a time.
	sweepMu sync.Mutex
	// trashMu: one deletion at a time.
	trashMu sync.Mutex
	// busyMu guards busy, the running processes by session and by project,
	// and is held while the caches of one that has none are moved away.
	busyMu sync.Mutex
	busy   map[string]int
	// caches are the names of the directories with what each project shares
	// that new processes use, where that is not known from the disk, and
	// renewed when a project at work was given another.
	caches  map[string]string
	renewed map[string]time.Time
	// owed are the projects at work when space got short, and when that was.
	owed map[string]time.Time

	mu      sync.Mutex
	past    map[string]past      // by session
	found   map[string]finding   // by session: what keeps it although it is due
	retries map[string]time.Time // by checkout: when to look at a kept tree again
}

// past is what a session's events say. It holds while nothing happens in it.
type past struct {
	at time.Time // Session.UpdatedAt
	// asked: somebody gave it something to do.
	asked bool
	// intervened: the user did more than start it.
	intervened bool
	// cut says why the last turn did not come to its end, "" if it did.
	cut string
}

type finding struct {
	at     time.Time // Session.UpdatedAt
	reason string
	until  time.Time
}

func newCleanup(dir string) *cleanup {
	c := &cleanup{wake: make(chan struct{}, 1), past: map[string]past{}, found: map[string]finding{}, retries: map[string]time.Time{}}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "login-") || strings.HasPrefix(e.Name(), "guard-") || strings.HasPrefix(e.Name(), "probe-") {
			c.stale = append(c.stale, e.Name())
		}
	}
	return c
}

// ---------------------------------------------------------------- settings

// CleanupSettings is what is in force, without looking at the sessions.
func (m *Manager) CleanupSettings(ctx context.Context) (core.CleanupSettings, error) {
	return m.cleanupSettings(ctx)
}

func (m *Manager) cleanupSettings(ctx context.Context) (core.CleanupSettings, error) {
	set := core.DefaultCleanupSettings
	b, err := m.deps.Store.KVGet(ctx, kvNamespace, cleanupKey)
	if errors.Is(err, core.ErrNotFound) {
		return set, nil
	}
	if err != nil {
		return set, err
	}
	if err := json.Unmarshal(b, &set); err != nil {
		return set, fmt.Errorf("session: stored cleanup settings: %w", err)
	}
	return set, nil
}

// ConfigureCleanup stores when sessions close by themselves and applies it
// at once.
func (m *Manager) ConfigureCleanup(ctx context.Context, set core.CleanupSettings) error {
	if err := set.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(set)
	if err != nil {
		return err
	}
	if err := m.deps.Store.KVPut(ctx, kvNamespace, cleanupKey, b); err != nil {
		return err
	}
	select {
	case m.cleanup.wake <- struct{}{}:
	default:
	}
	return nil
}

// CleanupStatus says for every idle session when it closes or what keeps it.
func (m *Manager) CleanupStatus(ctx context.Context) (core.CleanupStatus, error) {
	out := core.CleanupStatus{Sessions: []core.CleanupSession{}}
	var err error
	if out.Settings, err = m.cleanupSettings(ctx); err != nil || !out.Settings.Enabled {
		return out, err
	}
	v, err := m.survey(ctx)
	if err != nil {
		return out, err
	}
	for _, s := range v.sessions {
		a, err := m.assess(ctx, v, s, out.Settings)
		if err != nil {
			return out, err
		}
		if a.State == "" {
			continue
		}
		if f, ok := m.finding(s); ok && a.State == core.CleanupScheduled {
			a.State, a.Reason, a.At = core.CleanupKept, f.reason, time.Time{}
		}
		out.Sessions = append(out.Sessions, a.CleanupSession)
	}
	return out, nil
}

// ---------------------------------------------------------------- deciding

// survey is what the decisions about all sessions start from.
type survey struct {
	sessions  []core.Session
	byID      map[string]core.Session
	ideas     map[string]bool // sessions started from an idea
	questions map[string][]core.Question
	approvals map[string]bool // working trees whose work the owner has to approve
}

func (m *Manager) survey(ctx context.Context) (survey, error) {
	v := survey{byID: map[string]core.Session{}, ideas: map[string]bool{}, questions: map[string][]core.Question{}}
	var err error
	if v.sessions, err = m.deps.Store.ListSessions(ctx, ""); err != nil {
		return v, err
	}
	for _, s := range v.sessions {
		v.byID[s.ID] = s
	}
	ideas, err := m.deps.Inbox.Ideas(ctx, "", false)
	if err != nil {
		return v, err
	}
	for _, i := range ideas {
		if i.SessionID != "" {
			v.ideas[i.SessionID] = true
		}
	}
	questions, err := m.deps.Store.ListQuestions(ctx, "", false)
	if err != nil {
		return v, err
	}
	for _, q := range questions {
		v.questions[q.SessionID] = append(v.questions[q.SessionID], q)
	}
	if m.deps.Approvals != nil {
		if v.approvals, err = m.deps.Approvals(ctx); err != nil {
			return v, err
		}
	}
	return v, nil
}

// line returns the session and those it continues after handoffs: their
// questions and jobs are now its own.
func (v survey) line(s core.Session) []string {
	ids := []string{s.ID}
	for s.HandoffFrom != "" && !slices.Contains(ids, s.HandoffFrom) {
		ids = append(ids, s.HandoffFrom)
		s = v.byID[s.HandoffFrom] // zero, which ends this, if it was deleted
	}
	return ids
}

// assessment is where a session stands; State is empty for one that is not
// at rest.
type assessment struct {
	core.CleanupSession
	// tree: closing it gives its working tree back, so its work must have
	// been delivered. Not for a delegate, which works in its parent's.
	tree bool
	// detail is what its last event says when it is closed.
	detail string
}

// assess decides from everything but git whether and when an open session
// may be closed. The work itself is looked at once it is due.
func (m *Manager) assess(ctx context.Context, v survey, s core.Session, set core.CleanupSettings) (assessment, error) {
	a := assessment{CleanupSession: core.CleanupSession{SessionID: s.ID, ProjectID: s.ProjectID}, tree: true}
	if s.State != core.SessionIdle || m.Continuing(s.ID) {
		return a, nil // at work, or stopped in a way its state tells
	}
	kept := func(reason string) (assessment, error) {
		a.State, a.Reason = core.CleanupKept, reason
		return a, nil
	}
	if r := m.lookup(s.ID); r != nil && !r.atRest() {
		return kept("it is in use right now")
	}
	if len(m.loadQueue(ctx, s.ID)) > 0 {
		return kept("a message still waits in its queue")
	}
	meta, err := m.loadMeta(ctx, s.ID)
	if err != nil {
		return a, err
	}
	if meta.Pause != nil {
		return a, nil
	}
	if meta.Turn != "" {
		return kept("its last turn was cut off")
	}
	if v.approvals[s.Checkout()] {
		return kept("its work waits for the approval of the project's owner")
	}
	since, answered := s.UpdatedAt, false
	later := func(t time.Time) {
		if t.After(since) {
			since = t
		}
	}
	line := v.line(s)
	for _, id := range line {
		for _, q := range v.questions[id] {
			if !q.Answered {
				return kept("a question of its agent is not answered yet")
			}
			answered = true
			later(q.AnsweredAt)
		}
		jobs, err := m.deps.Store.ListJobs(ctx, id, 0)
		if err != nil {
			return a, err
		}
		for _, j := range jobs {
			switch j.State {
			case core.JobDone, core.JobFailed, core.JobCanceled:
				later(j.EndedAt)
			default:
				return kept(fmt.Sprintf("its job %q has not ended", clip(strings.Join(j.Argv, " "), 80)))
			}
		}
	}
	if m.deps.Deploying != nil {
		if on, err := m.deps.Deploying(ctx, s.ProjectID, line); err != nil {
			return a, err
		} else if on {
			return kept("a deployment it started has not ended")
		}
	}
	for _, o := range v.sessions {
		if o.ID == s.ID || o.Checkout() != s.Checkout() || o.State == core.SessionClosed {
			continue
		}
		if o.ID == meta.DelegateOf {
			a.tree = false
			continue
		}
		om, err := m.loadMeta(ctx, o.ID)
		if err != nil {
			return a, err
		}
		if om.DelegateOf == s.ID && o.State != core.SessionIdle && o.State != core.SessionFailed {
			return kept("a delegate of it is still at work")
		}
	}
	p, err := m.pastOf(ctx, s)
	if err != nil {
		return a, err
	}
	switch {
	case !p.asked:
		return kept("nothing was asked of it yet")
	case p.cut != "":
		return kept(p.cut)
	}
	pending, confirmed, err := m.followed(ctx, v, s, meta)
	if err != nil {
		return a, err
	}
	if pending {
		return kept("it is still checked for what you asked for")
	}
	handed := false
	if f, ok := m.deps.Projects.(finisher); ok {
		if handed, err = f.Handed(ctx, s.ProjectID, line...); err != nil {
			return a, err
		}
	}
	intervened := p.intervened || answered || s.HandoffFrom != ""
	fromIdea := slices.ContainsFunc(line, func(id string) bool { return v.ideas[id] })
	minutes := set.OtherMinutes
	switch {
	case confirmed:
		minutes = set.IdeaMinutes
		a.detail = "closed automatically: everything you asked for is done"
		if handed {
			a.detail += " and delivered"
		}
	case fromIdea && handed && !intervened:
		minutes = set.IdeaMinutes
		a.detail = "closed automatically: the idea is implemented and delivered"
	case meta.DelegateOf != "" && !a.tree && !intervened:
		minutes = set.IdeaMinutes
		a.detail = "closed automatically: the delegated task is done"
	default:
		if fromIdea && intervened {
			minutes = set.IntervenedMinutes
		}
		a.detail = "closed automatically: its work is delivered"
		if !handed {
			a.detail = "closed automatically: it left no work to deliver"
		}
		a.detail += fmt.Sprintf(", and nothing happened in it for %s", minutesText(minutes))
	}
	a.State, a.At = core.CleanupScheduled, since.Add(time.Duration(minutes)*time.Minute)
	return a, nil
}

func minutesText(n int) string {
	unit := "minute"
	switch {
	case n >= 1440 && n%1440 == 0:
		n, unit = n/1440, "day"
	case n >= 60 && n%60 == 0:
		n, unit = n/60, "hour"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

// pastOf reads from the events what the user did in a session and how its
// last turn ended.
func (m *Manager) pastOf(ctx context.Context, s core.Session) (past, error) {
	m.cleanup.mu.Lock()
	p, ok := m.cleanup.past[s.ID]
	m.cleanup.mu.Unlock()
	if ok && p.at.Equal(s.UpdatedAt) {
		return p, nil
	}
	events, err := m.deps.Store.EventsOfKinds(ctx, s.ID, core.EventUser, core.EventState)
	if err != nil {
		return past{}, err
	}
	p = readPast(events)
	p.at = s.UpdatedAt
	m.cleanup.mu.Lock()
	m.cleanup.past[s.ID] = p
	m.cleanup.mu.Unlock()
	return p, nil
}

func readPast(events []core.Event) past {
	var p past
	for _, e := range events {
		var d struct {
			Auto     bool              `json:"auto"`
			State    core.SessionState `json:"state"`
			Detail   string            `json:"detail"`
			Attached bool              `json:"attached"`
			Pausing  bool              `json:"pausing"`
			File     json.RawMessage   `json:"file"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		if e.Kind == core.EventUser {
			// The first message is what the session was started with.
			p.intervened = p.intervened || (p.asked && !d.Auto)
			p.asked, p.cut = true, ""
			continue
		}
		// Files that came with an idea are there before its text.
		if d.Attached || d.Pausing || d.State == core.SessionPaused || (len(d.File) > 0 && p.asked) {
			p.intervened = true
		}
		if d.State != core.SessionIdle {
			continue
		}
		switch {
		case d.Detail == interruptedDetail:
			p.cut, p.intervened = "its last turn was interrupted", true
		case strings.HasPrefix(d.Detail, shutdownDetail), strings.HasPrefix(d.Detail, crashDetail):
			p.cut = "a restart of Galactus cut off its last turn"
		}
	}
	return p
}

// atRest reports whether nothing at all happens in the session.
func (r *run) atRest() bool {
	select {
	case <-r.ready:
	default:
		return false
	}
	if r.err != nil {
		return true
	}
	if ac, ok := r.m.deps.AgentSocket.(activeCalls); ok && ac.Active(r.id) {
		return false
	}
	r.asides.mu.Lock()
	for _, a := range r.asides.open {
		if a.busy {
			r.asides.mu.Unlock()
			return false
		}
	}
	r.asides.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.atRestLocked()
}

func (r *run) atRestLocked() bool {
	return !r.closed && r.s.State == core.SessionIdle && r.turn == nil && len(r.queue) == 0 && len(r.tasks) == 0 &&
		!r.selfTurn && !r.attached && !r.moving && !r.pushing && r.meta.Pause == nil
}

func (m *Manager) finding(s core.Session) (finding, bool) {
	m.cleanup.mu.Lock()
	defer m.cleanup.mu.Unlock()
	f, ok := m.cleanup.found[s.ID]
	return f, ok && f.at.Equal(s.UpdatedAt)
}

// ---------------------------------------------------------------- the sweep

func (m *Manager) watchCleanup(start, poll time.Duration) {
	defer m.wg.Done()
	ctx, cancel := m.stopContext()
	defer cancel()
	timer := time.NewTimer(start)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.cleanup.wake:
		case <-timer.C:
		}
		m.sweep(ctx)
		timer.Reset(poll)
	}
}

// sweep deletes what closed sessions left and closes the sessions that are
// due. The leftovers go first: they need no disk space to decide about.
func (m *Manager) sweep(ctx context.Context) {
	m.cleanup.sweepMu.Lock()
	defer m.cleanup.sweepMu.Unlock()
	warn := func(what string, err error) {
		if err != nil && ctx.Err() == nil {
			m.log.Warn("session: cleanup: "+what, "err", err)
		}
	}
	set, err := m.cleanupSettings(ctx)
	if err != nil {
		warn("reading the settings", err)
		return
	}
	warn("leftover session directories", m.sweepDirs(ctx, set))
	warn("leftover working trees", m.sweepCheckouts(ctx, set))
	warn("caches of projects at rest", m.sweepCaches(ctx, set.FolderDays))
	warn("archives of packed sessions", m.sweepPacks(ctx))
	warn("leftovers on further disks", m.disks.Sweep(ctx))
	warn("finished sessions", m.sweepFinished(ctx))
}

func (m *Manager) sweepFinished(ctx context.Context) error {
	set, err := m.cleanupSettings(ctx)
	if err != nil || !set.Enabled {
		return err
	}
	v, err := m.survey(ctx)
	if err != nil {
		return err
	}
	m.forgetClosed(v)
	var errs []error
	for _, s := range v.sessions {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a, err := m.assess(ctx, v, s, set)
		if err != nil {
			errs = append(errs, fmt.Errorf("session %s: %w", s.ID, err))
			continue
		}
		if f, ok := m.finding(s); a.State != core.CleanupScheduled || a.At.After(time.Now()) || (ok && time.Now().Before(f.until)) {
			continue
		}
		left, err := m.closeFinished(ctx, s, a)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			left = "whether its work is delivered cannot be told: " + err.Error()
		}
		m.cleanup.mu.Lock()
		if left == "" {
			delete(m.cleanup.found, s.ID)
		} else {
			m.cleanup.found[s.ID] = finding{at: s.UpdatedAt, reason: left, until: time.Now().Add(recheckWork)}
		}
		m.cleanup.mu.Unlock()
	}
	return errors.Join(errs...)
}

// forgetClosed drops what is remembered about sessions that are gone.
func (m *Manager) forgetClosed(v survey) {
	m.cleanup.mu.Lock()
	defer m.cleanup.mu.Unlock()
	open := func(id string) bool { s, ok := v.byID[id]; return ok && s.State != core.SessionClosed }
	for id := range m.cleanup.past {
		if !open(id) {
			delete(m.cleanup.past, id)
		}
	}
	for id := range m.cleanup.found {
		if !open(id) {
			delete(m.cleanup.found, id)
		}
	}
}

// closeFinished closes a session that is due if its work was delivered.
// Otherwise the session stays as it is, and left says what is missing. A
// session in which something happened meanwhile is left alone as well.
func (m *Manager) closeFinished(ctx context.Context, s core.Session, a assessment) (left string, err error) {
	f, ok := m.deps.Projects.(finisher)
	if !ok {
		return "", errors.New("the project store does not know")
	}
	if a.tree {
		// First without disturbing the session.
		if left, err = f.Unfinished(ctx, s.ProjectID, s.Checkout()); left != "" || err != nil {
			return left, err
		}
	}

	// From here on nothing can start in it.
	m.mu.Lock()
	if m.closed || m.moves[s.ID] != moveNone {
		m.mu.Unlock()
		return "", nil
	}
	m.moves[s.ID] = moveClosing
	r := m.runs[s.ID]
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if m.moves[s.ID] == moveClosing {
			delete(m.moves, s.ID)
		}
		m.mu.Unlock()
	}()
	if r != nil {
		if !r.atRest() {
			return "", nil
		}
		if r.err == nil && !r.shutdownIf("", func() bool { return r.atRestLocked() && r.s.UpdatedAt.Equal(s.UpdatedAt) }) {
			return "", nil
		}
	}
	now, err := m.deps.Store.GetSession(ctx, s.ID)
	if err != nil {
		return "", err
	}
	if now.State != core.SessionIdle || !now.UpdatedAt.Equal(s.UpdatedAt) || len(m.loadQueue(ctx, s.ID)) > 0 {
		return "", nil
	}

	if a.tree && !m.shared(ctx, s) {
		// Again, now that nothing changes it any more.
		if left, err := f.Unfinished(ctx, s.ProjectID, s.Checkout()); left != "" || err != nil {
			return left, err
		}
	}
	set, err := m.cleanupSettings(ctx)
	if err != nil {
		return "", err
	}
	// Not given up halfway.
	ctx = context.WithoutCancel(ctx)
	when := "at once"
	if set.FolderDays > 0 {
		when = "in " + minutesText(set.FolderDays*24*60)
	}
	if err := m.closeWith(ctx, s.ID, a.detail+". The conversation stays. Its caches are deleted now, its other files "+when, false, map[string]any{"auto_closed": true}); err != nil {
		return "", err
	}
	m.log.Info("session: closed automatically", "session", s.ID, "project", s.ProjectID, "why", a.detail)
	return "", nil
}

// shared reports whether another open session works in the same tree. In
// doubt it does.
func (m *Manager) shared(ctx context.Context, s core.Session) bool {
	others, err := m.deps.Store.ListSessions(ctx, s.ProjectID)
	return err != nil || slices.ContainsFunc(others, func(o core.Session) bool {
		return o.ID != s.ID && o.State != core.SessionClosed && o.Checkout() == s.Checkout()
	})
}

// ---------------------------------------------------------------- deleting

// tidyLater gives back in the background what a session that was just closed
// does not need. What a shutdown interrupts, the next sweep finishes.
func (m *Manager) tidyLater(s core.Session) {
	m.later(s.ID, func(ctx context.Context) error {
		set, err := m.cleanupSettings(ctx)
		if err != nil {
			return err
		}
		return m.tidy(ctx, s, set)
	})
}

// discardFiles deletes the directory of a deleted session in the background.
func (m *Manager) discardFiles(id string) {
	m.later(id, func(ctx context.Context) error { return m.removeFiles(ctx, id) })
}

func (m *Manager) later(id string, do func(ctx context.Context) error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		ctx, cancel := m.stopContext()
		defer cancel()
		if err := do(ctx); err != nil && ctx.Err() == nil {
			m.log.Warn("session: deleting the files of a closed session; it is tried again", "session", id, "err", err)
		}
	}()
}

// tidy deletes what the closed session s has no use for any more: its caches,
// and once its time is over its whole directory.
func (m *Manager) tidy(ctx context.Context, s core.Session, set core.CleanupSettings) error {
	if expired(s, set) {
		return m.whileClosed(ctx, s.ID, func() error { return m.removeFiles(ctx, s.ID) })
	}
	// Not under a process: the user may have written to it again.
	_, err := m.cleanCaches(ctx, s.ID, true)
	return err
}

// expired reports whether the files of a closed session have had their time.
func expired(s core.Session, set core.CleanupSettings) bool {
	return time.Since(s.UpdatedAt) >= time.Duration(set.FolderDays)*24*time.Hour
}

func (m *Manager) removeFiles(ctx context.Context, id string) error {
	_, err := m.removeDir(ctx, m.cfg.SessionsDir(), id)
	return err
}

// removeDir deletes parent/name. It is moved away first: a last write, of the
// CLI's credentials for one, must not bring it back.
func (m *Manager) removeDir(ctx context.Context, parent, name string) (freed int64, err error) {
	m.cleanup.trashMu.Lock()
	defer m.cleanup.trashMu.Unlock()
	base, gone := filepath.Join(parent, name), filepath.Join(parent, removingPrefix+name)
	if _, err := os.Lstat(base); err == nil {
		if freed, err = m.disks.Remove(ctx, gone); err != nil {
			return freed, err
		}
		if err := os.Rename(base, gone); err != nil {
			return freed, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	n, err := m.disks.Remove(ctx, gone)
	if freed += n; freed > 0 {
		m.log.Info("session: deleted files nobody needs any more", "dir", base, "freed_mib", freed>>20, "complete", err == nil)
	}
	return freed, err
}

// sweepDirs tidies up after sessions that are closed or deleted.
func (m *Manager) sweepDirs(ctx context.Context, set core.CleanupSettings) error {
	dir := m.cfg.SessionsDir()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := e.Name()
		if id, ok := strings.CutPrefix(name, removingPrefix); ok {
			errs = append(errs, m.removeFiles(ctx, id))
			continue
		}
		if slices.Contains(m.cleanup.stale, name) {
			_, err := m.disks.Remove(ctx, filepath.Join(dir, name))
			errs = append(errs, err)
			continue
		}
		if !sessionDirRE.MatchString(name) || m.lookup(name) != nil {
			continue
		}
		// A session is stored before its directory is made, so one the
		// store does not know was deleted.
		s, err := m.deps.Store.GetSession(ctx, name)
		switch {
		case err == nil && s.State == core.SessionClosed:
			errs = append(errs, m.tidy(ctx, s, set))
		case errors.Is(err, core.ErrNotFound):
			errs = append(errs, m.removeFiles(ctx, name))
		case err != nil:
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// sweepCheckouts gives back the working trees no open session used for the
// time their files are kept, unless they hold something that is nowhere else.
func (m *Manager) sweepCheckouts(ctx context.Context, set core.CleanupSettings) error {
	cl, ok := m.deps.Projects.(checkoutLister)
	if !ok {
		return nil
	}
	projects, err := m.deps.Projects.List(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range projects {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		errs = append(errs, cl.SweepCheckouts(ctx, p.ID))
		trees, err := cl.Checkouts(ctx, p.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		// After the trees: a session that shares one is known by then.
		sessions, err := m.deps.Store.ListSessions(ctx, p.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for key, changed := range trees {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var last core.Session
			open := false
			for _, s := range sessions {
				if s.Checkout() != key {
					continue
				}
				open = open || s.State != core.SessionClosed
				if last.ID == "" || s.UpdatedAt.After(last.UpdatedAt) {
					last = s
				}
			}
			m.cleanup.mu.Lock()
			wait := time.Now().Before(m.cleanup.retries[key])
			m.cleanup.mu.Unlock()
			if open || wait || (last.ID == "" && time.Since(changed) < orphanAge) || (last.ID != "" && !expired(last, set)) {
				continue
			}
			release := func() error { return m.releaseLeftover(ctx, p.ID, key, last) }
			if last.ID != "" {
				err = m.whileClosed(ctx, last.ID, release)
			} else {
				err = release()
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("working tree %s: %w", key, err))
			}
			m.cleanup.mu.Lock()
			m.cleanup.retries[key] = time.Now().Add(recheckTree)
			m.cleanup.mu.Unlock()
		}
	}
	return errors.Join(errs...)
}

// releaseLeftover gives back the tree of the closed session s; s is empty
// when the session was deleted.
func (m *Manager) releaseLeftover(ctx context.Context, projectID, key string, s core.Session) error {
	if s.ID == "" {
		if err := m.deps.Projects.ReleaseCheckout(ctx, projectID, key); err != nil && !errors.Is(err, core.ErrConflict) {
			return err
		}
		return nil
	}
	before, err := m.loadMeta(ctx, s.ID)
	if err != nil {
		return err
	}
	// Delivered work first: of a pull request that was merged by squashing
	// releaseCheckout only sees commits that are nowhere else.
	f, ok := m.deps.Projects.(finisher)
	if !ok || m.shared(ctx, s) || f.ReleaseFinished(ctx, s.ProjectID, s.Checkout()) != nil {
		if kept, err := m.releaseCheckout(ctx, s, false); err != nil || kept != "" {
			return err
		}
	} else if before.CheckoutKept != "" {
		after := before
		after.CheckoutKept = ""
		_ = m.saveMeta(ctx, s.ID, after)
	}
	if before.CheckoutKept != "" {
		m.recordState(ctx, s.ID, core.SessionClosed, "the working tree was removed: it holds nothing any more that is not saved elsewhere", map[string]any{"checkout_released": true})
	}
	return nil
}

// Delete removes a closed session with everything kept about it. A working
// tree that holds unsaved work stays on disk.
func (m *Manager) Delete(ctx context.Context, sessionID string) error {
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if s.State != core.SessionClosed {
		return fmt.Errorf("session %s is not closed: %w", sessionID, core.ErrConflict)
	}
	if err := m.rememberAsked(ctx, s); err != nil {
		return fmt.Errorf("keep who had a part in the session: %w", err)
	}
	if err := m.deps.Store.DeleteSession(ctx, sessionID); err != nil {
		return err
	}
	for _, key := range []string{"meta/", "queue/"} {
		if err := m.deps.Store.KVDelete(ctx, kvNamespace, key+sessionID); err != nil && !errors.Is(err, core.ErrNotFound) {
			m.log.Warn("session: deleting the record of a session", "session", sessionID, "err", err)
		}
	}
	m.dropPack(ctx, sessionID)
	m.discardFiles(sessionID)
	return nil
}
