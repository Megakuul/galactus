package testlog

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

type kv map[string][]byte

func (m kv) KVGet(_ context.Context, _, key string) ([]byte, error) {
	if b, ok := m[key]; ok {
		return b, nil
	}
	return nil, core.ErrNotFound
}
func (m kv) KVPut(_ context.Context, _, key string, v []byte) error { m[key] = v; return nil }
func (m kv) KVDelete(_ context.Context, _, key string) error        { delete(m, key); return nil }

type fixture struct {
	*Service
	t    *testing.T
	env  string // core.TestRun.Variant of the next runs
	full bool
	at   time.Time
	n    int
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, at: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)}
	f.Service = New(kv{}, func(context.Context, string) bool { return f.full }, slog.New(slog.DiscardHandler))
	f.now = func() time.Time { return f.at }
	return f
}

// ran records one run of the browser tests and returns what is said of it.
func (f *fixture) ran(session, node, tree string, took time.Duration, code int, output string) string {
	f.n++
	f.at = f.at.Add(time.Minute)
	job := "job" + string(rune('a'+f.n))
	f.Began(f.t.Context(), "claw", core.TestRun{Job: job, Session: session, Command: "npm run e2e", Variant: f.env, Tree: tree, NodeID: "id-" + node, Node: node, Platform: "linux/amd64", At: f.at})
	return strings.Join(f.Ended(f.t.Context(), "claw", job, proto.JobExit{ExitCode: code, WallSeconds: took.Seconds()}, output, session != "delegate"), "\n")
}

func has(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s: %q lacks %q", what, got, w)
		}
	}
}

func TestHeavySuite(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	// Slow on the laptop only: nobody is bothered, however often it runs there.
	f.ran("s1", "beast", "", 2*time.Minute, 0, "")
	for range 2 * lastRuns {
		if s := f.ran("s1", "laptop", "", 9*time.Minute, 0, ""); s != "" {
			t.Fatalf("a suite is heavy because of a slow machine: %q", s)
		}
	}
	// What was fast long ago does not hide that it has grown.
	f.at = f.at.Add(recent)
	f.ran("s1", "laptop", "", 9*time.Minute, 0, "")
	has(t, "grown", f.ran("s1", "laptop", "", 9*time.Minute, 0, ""), "9m0s")
	f = newFixture(t)
	f.ran("s1", "beast", "", 14*time.Minute, 0, "")
	f.ran("s1", "beast", "", 20*time.Second, 1, "") // says nothing about the length
	if s := f.ran("delegate", "beast", "", 14*time.Minute, 1, ""); !strings.Contains(s, "only the part") || strings.Contains(s, "You are") {
		t.Errorf("a delegate is asked to shorten: %q", s)
	}
	has(t, "first", f.ran("s1", "beast", "", 14*time.Minute, 0, ""), "14m0s", "You are the one session")
	has(t, "second", f.ran("s2", "beast", "", 14*time.Minute, 0, ""), "Another session was asked", "Add nothing")
	// One part of it, or all of it, in another environment.
	for i, took := range []time.Duration{10 * time.Second, 10 * time.Second, 14 * time.Minute, 14 * time.Minute} {
		if f.env = "part"; i > 1 {
			f.env = "CI"
		}
		if s := f.ran("s2", "beast", "", took, 0, ""); strings.Contains(s, "You are") {
			t.Errorf("run %d: a second session is asked: %q", i, s)
		}
	}
	f.env = ""
	has(t, "still the first", f.ran("s3", "beast", "", 14*time.Minute, 0, ""), "Another session was asked")
	has(t, "notes", f.Notes(ctx, "claw"), "npm run e2e", "Do not add to it")
	f.full = true
	if s := f.ran("s3", "beast", "", 14*time.Minute, 0, ""); s != "" {
		t.Errorf("in production it may take that long: %q", s)
	}
	f.full = false
	f.ran("s1", "beast", "", 3*time.Minute, 0, "")
	f.env = "CI"
	f.ran("s1", "beast", "", 3*time.Minute, 0, "")
	if s := f.Notes(ctx, "claw"); s != "" {
		t.Errorf("shortened, and still: %q", s)
	}
}

func TestSameContent(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	again := func(tree, os string) string {
		return f.Before(ctx, "claw", core.TestRun{Session: "s2", Command: "npm run e2e", Tree: tree}, os)
	}
	f.ran("s1", "beast", "t1", time.Minute, 0, "")
	has(t, "repeated", again("t1", ""), "passed already", "beast")
	for _, c := range [][2]string{{"t2", ""}, {"", ""}, {"t1", "windows"}} {
		if s := again(c[0], c[1]); s != "" {
			t.Errorf("%v: %q", c, s)
		}
	}
	has(t, "contradiction", f.ran("s1", "laptop", "t1", time.Minute, 1, ""), "passed in 1m0s on beast", "--unreliable")
	if s := again("t1", ""); s != "" {
		t.Errorf("it failed last: %q", s)
	}
	f.Began(ctx, "claw", core.TestRun{Job: "later", Session: "s2", Command: "npm run e2e", At: f.at})
	f.RanOn(ctx, "claw", "later", "t3")
	has(t, "under way", again("t3", ""), "runs already", "galactus logs later -f")
}

func TestUnreliable(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	u := core.UnreliableTest{Name: "checkout.spec.ts", NodeID: "id-laptop", Node: "laptop", Why: "browser start\ntakes over 30 s"}
	if err := f.Unreliable(ctx, "claw", u); err != nil {
		t.Fatal(err)
	}
	has(t, "there", f.ran("s2", "laptop", "", time.Minute, 1, "FAIL checkout.spec.ts"), "known to be unreliable here", "browser start takes", "Any other failure counts")
	has(t, "elsewhere", f.ran("s2", "beast", "", time.Minute, 1, "FAIL checkout.spec.ts"), "take a failure seriously")
	if s := f.ran("s2", "laptop", "", time.Minute, 1, "FAIL login.spec.ts") + f.ran("s2", "laptop", "", time.Minute, 0, "ok checkout.spec.ts"); s != "" {
		t.Errorf("excused: %q", s)
	}
	has(t, "notes", f.Notes(ctx, "claw"), "Unreliable on laptop", "checkout.spec.ts")
	if s := f.Notes(ctx, "other"); s != "" {
		t.Errorf("another project knows it: %q", s)
	}
	for _, bad := range []core.UnreliableTest{{Name: "ok", Why: "x"}, {Name: "a test"}} {
		if err := f.Unreliable(ctx, "claw", bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if err := f.Reliable(ctx, "claw", u.Name, ""); err != nil || f.Notes(ctx, "claw") != "" {
		t.Errorf("not taken back: %v", err)
	}
	if err := f.Unreliable(ctx, "claw", u); err != nil {
		t.Fatal(err)
	}
	f.at = f.at.Add(unreliableAge + time.Hour)
	if s := f.Notes(ctx, "claw"); s != "" {
		t.Errorf("never forgotten: %q", s)
	}
}
