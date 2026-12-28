// Package testlog remembers per project which tests ran on which content, how
// long they take and which of them fail without a reason (decision D189). With
// it nothing has to run twice, a suite that outgrows the project's profile is
// noticed, and an unreliable test is investigated once and not by every session.
package testlog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	namespace = "testlog"

	maxRuns = 300
	runAge  = 30 * 24 * time.Hour
	// lostAfter: a run whose end nobody saw (galactusd stopped) is forgotten.
	lostAfter = 6 * time.Hour

	// How long one test command may take. The shortest of the last runs on any
	// machine counts, so a slow or busy one makes no suite heavy.
	limitShort = 5 * time.Minute
	limitFull  = 20 * time.Minute
	lastRuns   = 5
	minRuns    = 2
	// recent: older runs do not hide that a suite has grown.
	recent = 7 * 24 * time.Hour

	// One session at a time is asked to shorten a suite.
	shortenFor = 3 * 24 * time.Hour

	maxUnreliable = 50
	// An unreliable test is forgotten after this: the reason may be gone.
	unreliableAge = 90 * 24 * time.Hour
	maxName       = 200
	maxWhy        = 300
)

// Store keeps one record per project (*store.Store).
type Store interface {
	KVGet(ctx context.Context, ns, key string) ([]byte, error)
	KVPut(ctx context.Context, ns, key string, value []byte) error
	KVDelete(ctx context.Context, ns, key string) error
}

type Service struct {
	store Store
	// full says whether a project tests thoroughly.
	full func(ctx context.Context, projectID string) bool
	log  *slog.Logger
	now  func() time.Time
	mu   sync.Mutex
}

var _ core.TestLog = (*Service)(nil)

func New(store Store, full func(ctx context.Context, projectID string) bool, log *slog.Logger) *Service {
	return &Service{store: store, full: full, log: log, now: time.Now}
}

type record struct {
	Runs       []core.TestRun        `json:"runs,omitempty"` // oldest first
	Unreliable []core.UnreliableTest `json:"unreliable,omitempty"`
	// Shorten is who was asked to shorten which command. It is one suite in
	// whatever environment it runs, so there is one entry for all of them.
	Shorten map[string]asked `json:"shorten,omitempty"`
}

type asked struct {
	Session string `json:"session"`
	// Variant is that of the runs that took too long: only they show that it
	// was shortened. In another environment a part of it may run.
	Variant string    `json:"variant,omitempty"`
	At      time.Time `json:"at"`
}

func (s *Service) load(ctx context.Context, projectID string) (record, error) {
	var r record
	b, err := s.store.KVGet(ctx, namespace, projectID)
	if errors.Is(err, core.ErrNotFound) {
		return r, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		return r, err
	}
	now := s.now()
	r.Runs = slices.DeleteFunc(r.Runs, func(x core.TestRun) bool {
		return now.Sub(x.At) > runAge || !x.Ended && now.Sub(x.At) > lostAfter
	})
	r.Unreliable = slices.DeleteFunc(r.Unreliable, func(u core.UnreliableTest) bool { return now.Sub(u.At) > unreliableAge })
	return r, nil
}

// change edits the record of a project.
func (s *Service) change(ctx context.Context, projectID string, edit func(*record) error) error {
	ctx = context.WithoutCancel(ctx) // the client may be gone, its run counts
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load(ctx, projectID)
	if err != nil {
		return err
	}
	if err := edit(&r); err != nil {
		return err
	}
	if n := len(r.Runs) - maxRuns; n > 0 {
		r.Runs = slices.Delete(r.Runs, 0, n)
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.store.KVPut(ctx, namespace, projectID, b)
}

// Forget drops what is known of a deleted project.
func (s *Service) Forget(ctx context.Context, projectID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store.KVDelete(ctx, namespace, projectID)
}

func (s *Service) limit(ctx context.Context, projectID string) time.Duration {
	if s.full(ctx, projectID) {
		return limitFull
	}
	return limitShort
}

func same(a, b core.TestRun) bool { return a.Command == b.Command && a.Variant == b.Variant }

func (s *Service) Before(ctx context.Context, projectID string, run core.TestRun, os string) string {
	if run.Tree == "" {
		return ""
	}
	r, err := s.load(ctx, projectID)
	if err != nil {
		s.log.Warn("testlog: reading", "project", projectID, "err", err)
		return ""
	}
	for _, x := range slices.Backward(r.Runs) {
		if !same(x, run) || x.Tree != run.Tree || x.Broken != "" || os != "" && !strings.HasPrefix(x.Platform, os+"/") {
			continue
		}
		at := x.At.UTC().Format("2006-01-02 15:04 UTC")
		switch {
		case !x.Ended && x.Session == run.Session:
			return fmt.Sprintf("this runs already on the same content, as job %s on %s: `galactus logs %s -f` waits for it", x.Job, x.Node, x.Job)
		case x.Passed():
			return fmt.Sprintf("this passed already on exactly this content, on %s at %s (job %s). Use that result, unless you have a reason to doubt it", x.Node, at, x.Job)
		}
		return ""
	}
	return ""
}

func (s *Service) Began(ctx context.Context, projectID string, run core.TestRun) {
	if err := s.change(ctx, projectID, func(r *record) error {
		r.Runs = append(r.Runs, run)
		return nil
	}); err != nil {
		s.log.Warn("testlog: a test run could not be recorded", "project", projectID, "job", run.Job, "err", err)
	}
}

func (s *Service) RanOn(ctx context.Context, projectID, jobID, tree string) {
	if err := s.change(ctx, projectID, func(r *record) error {
		if i := slices.IndexFunc(r.Runs, func(x core.TestRun) bool { return x.Job == jobID }); i >= 0 {
			r.Runs[i].Tree = tree
		}
		return nil
	}); err != nil {
		s.log.Warn("testlog: the content of a test run could not be recorded", "project", projectID, "job", jobID, "err", err)
	}
}

func (s *Service) Ended(ctx context.Context, projectID, jobID string, exit proto.JobExit, output string, mayShorten bool) (say []string) {
	limit := s.limit(ctx, projectID)
	err := s.change(ctx, projectID, func(r *record) error {
		i := slices.IndexFunc(r.Runs, func(x core.TestRun) bool { return x.Job == jobID })
		if i < 0 {
			return nil
		}
		x := &r.Runs[i]
		x.Ended, x.Seconds, x.ExitCode = true, exit.WallSeconds, exit.ExitCode
		if x.Broken = exit.Reason; x.Broken == "" {
			x.Broken = clip(exit.Error, maxWhy)
		}
		if x.Broken == "" && x.ExitCode != 0 {
			if known := s.known(*r, x.NodeID, output); known != "" {
				say = append(say, known)
			}
		}
		if other := contradicts(r.Runs[:i], *x); other != nil {
			say = append(say, fmt.Sprintf("the same command on the same content %s on %s (job %s) and %s on %s now. If one test is the reason and not your change, note it for all sessions: galactus tests --unreliable NAME --on MACHINE --why WHY",
				other.Outcome(), other.Node, other.Job, x.Outcome(), x.Node))
		}
		switch best, ok := shortest(r.Runs, *x, limit); {
		case !ok: // too few to tell
		case best > limit:
			say = append(say, r.heavy(*x, best, limit, mayShorten, s.now()))
		case r.Shorten[x.Command].Variant == x.Variant:
			delete(r.Shorten, x.Command) // it is short enough now
		}
		return nil
	})
	if err != nil {
		s.log.Warn("testlog: the end of a test run could not be recorded", "project", projectID, "job", jobID, "err", err)
	}
	return say
}

// contradicts finds an earlier run of the same on the same content that ended
// the other way.
func contradicts(before []core.TestRun, x core.TestRun) *core.TestRun {
	if x.Tree == "" || x.Broken != "" {
		return nil
	}
	for i := len(before) - 1; i >= 0; i-- {
		if b := before[i]; same(b, x) && b.Tree == x.Tree && b.Ended && b.Broken == "" {
			if b.Passed() == x.Passed() {
				return nil // said before, or nothing to say
			}
			return &b
		}
	}
	return nil
}

// shortest is the shortest of the last runs of a command on each machine, so
// that many runs on a slow one do not push out those on a fast one. A run that
// failed early says nothing about how long the command takes; ok is false when
// too few say something.
func shortest(runs []core.TestRun, x core.TestRun, limit time.Duration) (best time.Duration, ok bool) {
	n, on := 0, map[string]int{}
	best = math.MaxInt64
	for _, r := range slices.Backward(runs) {
		took := time.Duration(r.Seconds * float64(time.Second))
		if !same(r, x) || !r.Passed() && (!r.Ended || took <= limit) || on[r.NodeID] == lastRuns || x.At.Sub(r.At) > recent {
			continue
		}
		best = min(best, took)
		on[r.NodeID]++
		n++
	}
	return best, n >= minRuns
}

func (r *record) heavy(x core.TestRun, best, limit time.Duration, mayShorten bool, now time.Time) string {
	text := fmt.Sprintf("`%s` takes %s even at its fastest lately; one test command of this project may take %s. ", x.Command, best.Round(time.Second), limit)
	a, held := r.Shorten[x.Command]
	held = held && now.Sub(a.At) < shortenFor
	switch {
	case held && a.Session != x.Session:
		return text + "Another session was asked to shorten it. Add nothing to it, and run only the part of it you need"
	case !held && !mayShorten:
		return text + "Run only the part of it you need"
	case !held:
		if r.Shorten == nil {
			r.Shorten = map[string]asked{}
		}
		r.Shorten[x.Command] = asked{x.Session, x.Variant, now}
	}
	return text + "You are the one session asked to shorten it: once your request is delivered, merge tests that walk the same path, remove what a cheaper test or another one covers, and split off what belongs to one part only, " +
		"so that it can run alone. Keep what guards data, money, logins and bugs that were real. Deliver that as a commit of its own. Until then add nothing to it"
}

func (s *Service) known(r record, nodeID, output string) string {
	var here, elsewhere []string
	for _, u := range r.Unreliable {
		if !strings.Contains(output, u.Name) {
			continue
		}
		text := fmt.Sprintf("%s (%s, noted %s: %s)", u.Name, u.Where(), u.At.UTC().Format("2006-01-02"), u.Why)
		if u.NodeID == "" || u.NodeID == nodeID {
			here = append(here, text)
		} else {
			elsewhere = append(elsewhere, text)
		}
	}
	var out []string
	if len(here) > 0 {
		out = append(out, "the output names tests that are known to be unreliable here: "+strings.Join(here, "; ")+
			". Do not investigate that again: if one of them failed and your change does not touch what it tests, run it alone once more, best on another machine, and go on when it passes. Any other failure counts")
	}
	if len(elsewhere) > 0 {
		out = append(out, "the output names tests that are unreliable on other machines, but not known to be on this one, so take a failure seriously: "+strings.Join(elsewhere, "; "))
	}
	return strings.Join(out, ". ")
}

func (s *Service) Known(ctx context.Context, projectID, nodeID, output string) string {
	r, err := s.load(ctx, projectID)
	if err != nil {
		return ""
	}
	return s.known(r, nodeID, output)
}

func (s *Service) Overview(ctx context.Context, projectID string) (core.TestOverview, error) {
	r, err := s.load(ctx, projectID)
	if err != nil {
		return core.TestOverview{}, err
	}
	limit := s.limit(ctx, projectID)
	out := core.TestOverview{Full: s.full(ctx, projectID), LimitSeconds: limit.Seconds(), Runs: r.Runs, Heavy: []core.HeavySuite{}, Unreliable: r.Unreliable}
	if out.Runs == nil {
		out.Runs = []core.TestRun{}
	}
	if out.Unreliable == nil {
		out.Unreliable = []core.UnreliableTest{}
	}
	seen := map[string]bool{}
	for _, x := range slices.Backward(r.Runs) {
		if seen[x.Command+"\x00"+x.Variant] {
			continue
		}
		seen[x.Command+"\x00"+x.Variant] = true
		if best, ok := shortest(r.Runs, x, limit); ok && best > limit {
			h := core.HeavySuite{Command: x.Command, Seconds: best.Seconds()}
			if a, ok := r.Shorten[x.Command]; ok && s.now().Sub(a.At) < shortenFor {
				h.Session = a.Session
			}
			out.Heavy = append(out.Heavy, h)
		}
	}
	slices.SortStableFunc(out.Heavy, func(a, b core.HeavySuite) int { return cmp.Compare(b.Seconds, a.Seconds) })
	return out, nil
}

// Notes is what a session is told when it starts, "" for nothing.
func (s *Service) Notes(ctx context.Context, projectID string) string {
	o, err := s.Overview(ctx, projectID)
	if err != nil {
		s.log.Warn("testlog: reading", "project", projectID, "err", err)
		return ""
	}
	const most = 8
	var b strings.Builder
	for i, h := range o.Heavy {
		if i == most {
			break
		}
		fmt.Fprintf(&b, "- `%s` takes %s at its fastest, more than the %s one test command may take here. Do not add to it, and run only the part you need.\n",
			h.Command, time.Duration(h.Seconds*float64(time.Second)).Round(time.Second), time.Duration(o.LimitSeconds)*time.Second)
	}
	for i, u := range o.Unreliable {
		if i == most {
			fmt.Fprintf(&b, "- %d more unreliable tests: `galactus tests`.\n", len(o.Unreliable)-most)
			break
		}
		fmt.Fprintf(&b, "- Unreliable on %s since %s: %s (%s).\n", u.Where(), u.At.UTC().Format("2006-01-02"), u.Name, u.Why)
	}
	if b.Len() == 0 {
		return ""
	}
	return "# What is known of this project's tests\n\n" + strings.TrimSpace(b.String())
}

func (s *Service) Unreliable(ctx context.Context, projectID string, u core.UnreliableTest) error {
	u.Name, u.Why = oneLine(u.Name), oneLine(u.Why)
	switch {
	case len([]rune(u.Name)) < 4 || len([]rune(u.Name)) > maxName:
		// A shorter one would be found in any output.
		return fmt.Errorf("%w: name the test as its output does, in 4 to %d characters", core.ErrInvalid, maxName)
	case u.Why == "" || len([]rune(u.Why)) > maxWhy:
		return fmt.Errorf("%w: say why it fails without a fault in the work, in at most %d characters", core.ErrInvalid, maxWhy)
	}
	u.At = s.now()
	return s.change(ctx, projectID, func(r *record) error {
		r.Unreliable = slices.DeleteFunc(r.Unreliable, func(o core.UnreliableTest) bool { return o.Name == u.Name && o.NodeID == u.NodeID })
		if len(r.Unreliable) >= maxUnreliable {
			return fmt.Errorf("%w: %d unreliable tests are noted already. Repair or remove some, then `galactus tests --reliable NAME`", core.ErrInvalid, maxUnreliable)
		}
		r.Unreliable = append(r.Unreliable, u)
		return nil
	})
}

func (s *Service) Reliable(ctx context.Context, projectID, name, nodeID string) error {
	name = oneLine(name)
	return s.change(ctx, projectID, func(r *record) error {
		n := len(r.Unreliable)
		r.Unreliable = slices.DeleteFunc(r.Unreliable, func(o core.UnreliableTest) bool { return o.Name == name && (nodeID == "" || o.NodeID == nodeID) })
		if len(r.Unreliable) == n {
			return fmt.Errorf("%w: no test %q is noted as unreliable there (see galactus tests)", core.ErrNotFound, name)
		}
		return nil
	})
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
