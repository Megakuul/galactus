package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

var ctx = context.Background()

func openMem(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func openFile(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "galactus.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

// both runs a test against the in-memory and the file-backed (WAL, separate
// reader pool) configuration, since they use different connection setups.
func both(t *testing.T, f func(t *testing.T, s *Store)) {
	t.Run("memory", func(t *testing.T) { f(t, openMem(t)) })
	t.Run("file", func(t *testing.T) { s, _ := openFile(t); f(t, s) })
}

// ts is a local, non-UTC time with nanoseconds and a monotonic reading, the
// hardest case for an exact round trip.
func ts(offset time.Duration) time.Time {
	loc := time.FixedZone("X", 5*3600+30*60)
	return time.Date(2026, 12, 21, 10, 11, 12, 123456789, loc).Add(offset)
}

func eq(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func isNotFound(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestProjects(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		_, err := s.GetProject(ctx, "nope")
		isNotFound(t, err)
		_, err = s.GetProjectBySlug(ctx, "nope")
		isNotFound(t, err)

		full := core.Project{ID: "p1", Slug: "alpha", Name: "Alpha", GitHubRepo: "o/alpha", DefaultBranch: "main",
			DefaultAgent: core.AgentCodex, AccountID: "a1", CreatedAt: ts(0), Archived: true, AutoPush: core.AutoPushOff,
			Isolated: true, Accounts: []string{"a1", "a2"}}
		zero := core.Project{ID: "p0", Slug: "zero", Accounts: []string{}}
		for _, p := range []core.Project{full, zero} {
			if err := s.PutProject(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
		want := full
		want.CreatedAt = full.CreatedAt.UTC()
		got, err := s.GetProject(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, want)
		got, err = s.GetProjectBySlug(ctx, "alpha")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, want)
		got, err = s.GetProject(ctx, "p0")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, zero)

		// Upsert by ID.
		want.Name, want.Archived = "Alpha 2", false
		if err := s.PutProject(ctx, want); err != nil {
			t.Fatal(err)
		}
		list, err := s.ListProjects(ctx)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Project{zero, want}) // zero CreatedAt sorts first

		// Slug is unique across projects.
		dup := core.Project{ID: "p2", Slug: "alpha"}
		if err := s.PutProject(ctx, dup); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("duplicate slug: want ErrConflict, got %v", err)
		}
	})
}

func TestAccounts(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		_, err := s.GetAccount(ctx, "nope")
		isNotFound(t, err)
		isNotFound(t, s.DeleteAccount(ctx, "nope"))

		full := core.Account{ID: "a1", Provider: core.AgentClaude, Label: "work", ConfigDir: "/var/lib/x", Disabled: true, KeepWindow: true, Headroom: 25, NeedsLogin: true, SizeSet: 2.5,
			Usage: core.Usage{WindowPercent: 42.5, WeeklyPercent: -1, WindowResets: ts(time.Hour), WeeklyResets: ts(48 * time.Hour),
				LimitedUntil: ts(2 * time.Hour), UpdatedAt: ts(0), ActiveSessions: 3}}
		zero := core.Account{ID: "a0"}
		for _, a := range []core.Account{full, zero} {
			if err := s.PutAccount(ctx, a); err != nil {
				t.Fatal(err)
			}
		}
		want := full
		want.Usage = normUsage(full.Usage)
		got, err := s.GetAccount(ctx, "a1")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, want)
		got, err = s.GetAccount(ctx, "a0")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, zero)

		list, err := s.ListAccounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Account{zero, want})

		if err := s.DeleteAccount(ctx, "a1"); err != nil {
			t.Fatal(err)
		}
		_, err = s.GetAccount(ctx, "a1")
		isNotFound(t, err)
	})
}

func TestSessions(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		_, err := s.GetSession(ctx, "nope")
		isNotFound(t, err)
		list, err := s.ListSessions(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		if list == nil || len(list) != 0 {
			t.Fatalf("empty list: got %#v, want non-nil empty", list)
		}

		full := core.Session{ID: "s1", ProjectID: "p1", AccountID: "a1", Agent: core.AgentGemini, Title: "t",
			State: core.SessionLimited, Branch: "galactus/s1", AgentRef: "ref", HandoffFrom: "s0",
			CreatedAt: ts(0), UpdatedAt: ts(time.Minute), CheckoutID: "s0", LimitedUntil: ts(3 * time.Hour),
			Model: "opus", Effort: "high", QueuedMessages: 2, AccountWhy: "most left"}
		newer := core.Session{ID: "s2", ProjectID: "p2", CreatedAt: ts(time.Hour)}
		zero := core.Session{ID: "s3"}
		for _, x := range []core.Session{full, newer, zero} {
			if err := s.PutSession(ctx, x); err != nil {
				t.Fatal(err)
			}
		}
		want := full
		want.CreatedAt, want.UpdatedAt, want.LimitedUntil = full.CreatedAt.UTC(), full.UpdatedAt.UTC(), full.LimitedUntil.UTC()
		wantNewer := newer
		wantNewer.CreatedAt = newer.CreatedAt.UTC()

		got, err := s.GetSession(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, want)
		got, err = s.GetSession(ctx, "s3")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, zero)

		list, err = s.ListSessions(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Session{wantNewer, want, zero})
		list, err = s.ListSessions(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Session{want})

		// The limit lifts: the zero time and zero counters must overwrite.
		want.State, want.LimitedUntil, want.QueuedMessages, want.Model = core.SessionIdle, time.Time{}, 0, ""
		if err := s.PutSession(ctx, want); err != nil {
			t.Fatal(err)
		}
		got, err = s.GetSession(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, want)
	})
}

func TestDeleteSession(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		isNotFound(t, s.DeleteSession(ctx, "nope"))
		for _, id := range []string{"s1", "s2"} {
			if err := s.PutSession(ctx, core.Session{ID: id}); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 3; i++ {
				if _, err := s.AppendEvent(ctx, core.Event{SessionID: id, Kind: core.EventUser}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := s.PutJob(ctx, core.Job{ID: "j", SessionID: "s1"}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteSession(ctx, "s1"); err != nil {
			t.Fatal(err)
		}
		_, err := s.GetSession(ctx, "s1")
		isNotFound(t, err)
		isNotFound(t, s.DeleteSession(ctx, "s1"))

		var n int
		if err := s.r.QueryRow("SELECT count(*) FROM events WHERE session_id = 's1'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%d events of the deleted session remain", n)
		}
		list, err := s.ListEvents(ctx, "s2", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 3 {
			t.Fatalf("other session has %d events, want 3", len(list))
		}
		if _, err := s.GetJob(ctx, "j"); err != nil {
			t.Fatalf("job history removed with the session: %v", err)
		}
	})
}

func TestEvents(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		if _, err := s.AppendEvent(ctx, core.Event{SessionID: "missing", Kind: core.EventUser}); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("append to missing session: want ErrNotFound, got %v", err)
		}
		for _, id := range []string{"s1", "s2"} {
			if err := s.PutSession(ctx, core.Session{ID: id}); err != nil {
				t.Fatal(err)
			}
		}

		in := []core.Event{
			{SessionID: "s1", Time: ts(0), Kind: core.EventUser, Data: json.RawMessage(`{"text":"hi"}`), Seq: 99},
			{SessionID: "s1", Time: ts(time.Second), Kind: core.EventToolUse, Data: json.RawMessage(`{"id":"1","name":"bash","input":{"cmd":["ls"]}}`)},
			{SessionID: "s1", Time: ts(2 * time.Second), Kind: core.EventState}, // nil Data
		}
		var want []core.Event
		for i, e := range in {
			got, err := s.AppendEvent(ctx, e)
			if err != nil {
				t.Fatal(err)
			}
			e.Seq = int64(i + 1)
			e.Time = e.Time.UTC()
			eq(t, got, e)
			want = append(want, e)
		}
		// Seq is per session.
		other, err := s.AppendEvent(ctx, core.Event{SessionID: "s2", Kind: core.EventRaw, Data: json.RawMessage(`[]`)})
		if err != nil {
			t.Fatal(err)
		}
		if other.Seq != 1 || other.Time.IsZero() || other.Time.Location() != time.UTC {
			t.Fatalf("s2 first event: %#v", other)
		}

		list, err := s.ListEvents(ctx, "s1", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, want)
		list, err = s.ListEvents(ctx, "s1", 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, want[1:2])
		list, err = s.ListEvents(ctx, "s1", 3, 0)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Event{})

		// Updating the session must not drop its events.
		if err := s.PutSession(ctx, core.Session{ID: "s1", Title: "renamed"}); err != nil {
			t.Fatal(err)
		}
		list, err = s.ListEvents(ctx, "s1", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 3 {
			t.Fatalf("events after session update: %d, want 3", len(list))
		}
		next, err := s.AppendEvent(ctx, core.Event{SessionID: "s1", Kind: core.EventAssistant})
		if err != nil {
			t.Fatal(err)
		}
		if next.Seq != 4 {
			t.Fatalf("seq after update: %d, want 4", next.Seq)
		}
	})
}

func TestTailEvents(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		list, err := s.TailEvents(ctx, "missing", 0, 5)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Event{})

		for _, id := range []string{"s", "other"} {
			if err := s.PutSession(ctx, core.Session{ID: id}); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < 10; i++ {
			if _, err := s.AppendEvent(ctx, core.Event{SessionID: "s", Time: ts(time.Duration(i)), Kind: core.EventUser}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AppendEvent(ctx, core.Event{SessionID: "other", Kind: core.EventUser}); err != nil {
				t.Fatal(err)
			}
		}
		seqs := func(es []core.Event) []int64 {
			out := []int64{}
			for _, e := range es {
				if e.SessionID != "s" {
					t.Fatalf("event of session %q", e.SessionID)
				}
				out = append(out, e.Seq)
			}
			return out
		}
		for _, c := range []struct {
			before int64
			limit  int
			want   []int64
		}{
			{0, 3, []int64{8, 9, 10}},
			{-1, 3, []int64{8, 9, 10}},
			{8, 3, []int64{5, 6, 7}},
			{3, 5, []int64{1, 2}},
			{1, 5, []int64{}},
			{100, 2, []int64{9, 10}},
			{0, 0, []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}}, // default cap
		} {
			list, err := s.TailEvents(ctx, "s", c.before, c.limit)
			if err != nil {
				t.Fatal(err)
			}
			if got := seqs(list); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("TailEvents(before=%d, limit=%d) = %v, want %v", c.before, c.limit, got, c.want)
			}
		}
		// Full events, not just seqs, come back.
		list, err = s.TailEvents(ctx, "s", 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Event{{SessionID: "s", Seq: 10, Time: ts(9).UTC(), Kind: core.EventUser}})
	})
}

func TestTailEventsDefaultLimit(t *testing.T) {
	s := openMem(t)
	if err := s.PutSession(ctx, core.Session{ID: "s"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < DefaultLimit+5; i++ {
		if _, err := s.AppendEvent(ctx, core.Event{SessionID: "s", Kind: core.EventRaw}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.TailEvents(ctx, "s", 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != DefaultLimit || list[0].Seq != 6 || list[len(list)-1].Seq != DefaultLimit+5 {
		t.Fatalf("default limit: got %d events from %d", len(list), list[0].Seq)
	}
}

func TestPruneEvents(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		if _, err := s.PruneEvents(ctx, ts(0)); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("no kinds: want ErrInvalid, got %v", err)
		}
		for _, id := range []string{"a", "b"} {
			if err := s.PutSession(ctx, core.Session{ID: id}); err != nil {
				t.Fatal(err)
			}
		}
		add := func(sid string, at time.Time, kind core.EventKind) {
			t.Helper()
			if _, err := s.AppendEvent(ctx, core.Event{SessionID: sid, Time: at, Kind: kind, Data: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
		}
		// a: 1 raw old, 2 user old, 3 raw old, 4 tool_use old, 5 raw new
		add("a", ts(-time.Hour), core.EventRaw)
		add("a", ts(-time.Hour), core.EventUser)
		add("a", ts(-time.Hour), core.EventRaw)
		add("a", ts(-time.Hour), core.EventToolUse)
		add("a", ts(time.Hour), core.EventRaw)
		// b: 1 raw old, 2 raw old (newest of b: kept so Seq continues)
		add("b", ts(-2*time.Hour), core.EventRaw)
		add("b", ts(-time.Hour), core.EventRaw)

		n, err := s.PruneEvents(ctx, ts(0), core.EventRaw)
		if err != nil {
			t.Fatal(err)
		}
		if n != 3 {
			t.Fatalf("pruned %d, want 3", n)
		}
		seqs := func(sid string) []int64 {
			t.Helper()
			list, err := s.ListEvents(ctx, sid, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			out := []int64{}
			for _, e := range list {
				out = append(out, e.Seq)
			}
			return out
		}
		eq(t, seqs("a"), []int64{2, 4, 5})
		eq(t, seqs("b"), []int64{2})

		// Several kinds at once; the cutoff is exclusive.
		n, err = s.PruneEvents(ctx, ts(-time.Hour), core.EventUser, core.EventToolUse)
		if err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("pruned %d events at exactly the cutoff, want 0", n)
		}
		n, err = s.PruneEvents(ctx, ts(0), core.EventUser, core.EventToolUse)
		if err != nil {
			t.Fatal(err)
		}
		if n != 2 {
			t.Fatalf("pruned %d, want 2", n)
		}
		eq(t, seqs("a"), []int64{5})

		// Seq continues after the high-water mark, never reusing pruned numbers.
		e, err := s.AppendEvent(ctx, core.Event{SessionID: "b", Kind: core.EventUser})
		if err != nil {
			t.Fatal(err)
		}
		if e.Seq != 3 {
			t.Fatalf("seq after prune: %d, want 3", e.Seq)
		}

		if n, err := s.PruneEvents(ctx, time.Time{}, core.EventRaw); err != nil || n != 0 {
			t.Fatalf("zero cutoff: %d, %v", n, err)
		}
	})
}

func TestPruneEventsBatches(t *testing.T) {
	s := openMem(t)
	if err := s.PutSession(ctx, core.Session{ID: "s"}); err != nil {
		t.Fatal(err)
	}
	const total = 2*pruneBatch + 7
	tx, err := s.w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	old := ts(-time.Hour).UnixNano()
	for i := 1; i <= total; i++ {
		if _, err := tx.Exec("INSERT INTO events (session_id, seq, time, kind) VALUES ('s', ?, ?, 'raw')", i, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneEvents(ctx, ts(0), core.EventRaw)
	if err != nil {
		t.Fatal(err)
	}
	if n != total-1 {
		t.Fatalf("pruned %d, want %d", n, total-1)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.PruneEvents(canceled, ts(0), core.EventRaw); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: got %v", err)
	}
}

func TestVacuum(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		var mode int
		if err := s.w.QueryRow("PRAGMA auto_vacuum").Scan(&mode); err != nil {
			t.Fatal(err)
		}
		if mode != 2 {
			t.Fatalf("new database auto_vacuum = %d, want 2 (incremental)", mode)
		}
		if err := s.PutSession(ctx, core.Session{ID: "s"}); err != nil {
			t.Fatal(err)
		}
		big := json.RawMessage(`"` + strings.Repeat("x", 4000) + `"`)
		for i := 0; i < 500; i++ {
			if _, err := s.AppendEvent(ctx, core.Event{SessionID: "s", Time: ts(-time.Hour), Kind: core.EventRaw, Data: big}); err != nil {
				t.Fatal(err)
			}
		}
		pages := func() (count, free int) {
			t.Helper()
			if err := s.w.QueryRow("PRAGMA page_count").Scan(&count); err != nil {
				t.Fatal(err)
			}
			if err := s.w.QueryRow("PRAGMA freelist_count").Scan(&free); err != nil {
				t.Fatal(err)
			}
			return
		}
		if _, err := s.PruneEvents(ctx, ts(0), core.EventRaw); err != nil {
			t.Fatal(err)
		}
		before, free := pages()
		if free < 100 {
			t.Fatalf("only %d free pages after prune", free)
		}
		if err := s.Vacuum(ctx); err != nil {
			t.Fatal(err)
		}
		after, free := pages()
		if free != 0 || after >= before {
			t.Fatalf("vacuum: pages %d -> %d, %d still free", before, after, free)
		}
		list, err := s.ListEvents(ctx, "s", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 {
			t.Fatalf("%d events after vacuum, want 1", len(list))
		}
	})
}

func TestEventLimitDefault(t *testing.T) {
	s := openMem(t)
	if err := s.PutSession(ctx, core.Session{ID: "s"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < DefaultLimit+5; i++ {
		if _, err := s.AppendEvent(ctx, core.Event{SessionID: "s", Kind: core.EventRaw}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.ListEvents(ctx, "s", 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != DefaultLimit {
		t.Fatalf("default limit: got %d events, want %d", len(list), DefaultLimit)
	}
	if clampLimit(MaxLimit+1) != MaxLimit {
		t.Fatal("limit not capped")
	}
}

func TestConcurrentAppendEvent(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		const sessions, writers, perWriter = 3, 8, 50
		for i := 0; i < sessions; i++ {
			if err := s.PutSession(ctx, core.Session{ID: fmt.Sprint("s", i)}); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		errs := make(chan error, sessions*writers*perWriter)
		var mu sync.Mutex
		seqs := map[string][]int64{}
		for i := 0; i < sessions; i++ {
			for w := 0; w < writers; w++ {
				wg.Add(1)
				go func(sid string) {
					defer wg.Done()
					for n := 0; n < perWriter; n++ {
						e, err := s.AppendEvent(ctx, core.Event{SessionID: sid, Kind: core.EventAssistant, Data: json.RawMessage(`{}`)})
						if err != nil {
							errs <- err
							return
						}
						mu.Lock()
						seqs[sid] = append(seqs[sid], e.Seq)
						mu.Unlock()
						// Interleave reads to exercise the reader pool against the writer.
						if _, err := s.ListEvents(ctx, sid, e.Seq-1, 1); err != nil {
							errs <- err
							return
						}
					}
				}(fmt.Sprint("s", i))
			}
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		for sid, got := range seqs {
			sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
			for i, seq := range got {
				if seq != int64(i+1) {
					t.Fatalf("%s: seqs not 1..n without gaps or duplicates at %d: %d", sid, i, seq)
				}
			}
			list, err := s.ListEvents(ctx, sid, 0, MaxLimit)
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != writers*perWriter {
				t.Fatalf("%s: %d events, want %d", sid, len(list), writers*perWriter)
			}
			for i, e := range list {
				if e.Seq != int64(i+1) {
					t.Fatalf("%s: listed out of order at %d: %d", sid, i, e.Seq)
				}
			}
		}
	})
}

func TestNodes(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		_, err := s.GetNode(ctx, "nope")
		isNotFound(t, err)
		isNotFound(t, s.DeleteNode(ctx, "nope"))

		full := core.Node{ID: "n1", Name: "workstation", Online: true, LastSeen: ts(0), EnrolledAt: ts(-time.Hour),
			Capabilities: proto.Capabilities{Hostname: "ws", OS: "linux", Arch: "amd64",
				CPU:   proto.CPU{Model: "Ryzen", Cores: 16, Threads: 32, MaxMHz: 5.1e3, Flags: []string{"avx2"}},
				Disks: []proto.Disk{{Mount: "/"}}, GPUs: []proto.GPU{{}}, Displays: []string{":0"},
				Tools: map[string]string{"go": "1.26"}, KVM: true, MemoryBytes: 64 << 30},
			Limits: proto.Limits{Cores: 7.5, MemoryBytes: 1 << 33, Paused: true},
			Load: proto.Load{Time: ts(0), CPUPercent: 12.5, RunningJobs: 2,
				GPUs: []proto.GPULoad{{UtilPercent: 50, VRAMUsedBytes: 1 << 30}}},
			HelperVersion: "v1.2.3"}
		zero := core.Node{ID: "n0"}
		for _, n := range []core.Node{full, zero} {
			if err := s.PutNode(ctx, n); err != nil {
				t.Fatal(err)
			}
		}
		want := full
		want.LastSeen, want.EnrolledAt, want.Load.Time = full.LastSeen.UTC(), full.EnrolledAt.UTC(), full.Load.Time.UTC()
		got, err := s.GetNode(ctx, "n1")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, want)
		got, err = s.GetNode(ctx, "n0")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, zero)

		list, err := s.ListNodes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Node{zero, want}) // by name; "" first

		if err := s.DeleteNode(ctx, "n1"); err != nil {
			t.Fatal(err)
		}
		_, err = s.GetNode(ctx, "n1")
		isNotFound(t, err)
	})
}

func TestJobs(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		list, err := s.ListJobs(ctx, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Job{})

		full := core.Job{ID: "j1", NodeID: "n1", ProjectID: "p1", SessionID: "s1", Argv: []string{"cargo", "test", ""},
			State: core.JobDone, Exit: &proto.JobExit{ExitCode: 3, Error: "boom", PeakMemoryBytes: 1 << 20, CPUSeconds: 1.5, WallSeconds: 2.25},
			CreatedAt: ts(0), EndedAt: ts(time.Minute), Detach: true}
		exitZero := core.Job{ID: "j2", SessionID: "s1", Argv: []string{}, Exit: &proto.JobExit{}, CreatedAt: ts(time.Hour)}
		_, err = s.GetJob(ctx, "j1")
		isNotFound(t, err)
		zero := core.Job{ID: "j0"}
		for _, j := range []core.Job{full, exitZero, zero} {
			if err := s.PutJob(ctx, j); err != nil {
				t.Fatal(err)
			}
		}
		want := full
		want.CreatedAt, want.EndedAt = full.CreatedAt.UTC(), full.EndedAt.UTC()
		wantExitZero := exitZero
		wantExitZero.CreatedAt = exitZero.CreatedAt.UTC()

		got, err := s.GetJob(ctx, "j1")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, want)
		got, err = s.GetJob(ctx, "j0")
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, zero)

		list, err = s.ListJobs(ctx, "s1", 0)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Job{wantExitZero, want})
		list, err = s.ListJobs(ctx, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Job{wantExitZero, want, zero})
		list, err = s.ListJobs(ctx, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Job{wantExitZero})

		list, err = s.ListJobs(ctx, "s1", 1)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Job{wantExitZero})
		list, err = s.ListJobs(ctx, "s1", -1)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Job{wantExitZero, want})

		// Upsert: the job ends.
		want.State = core.JobCanceled
		want.Exit = nil
		want.Detach = false
		if err := s.PutJob(ctx, want); err != nil {
			t.Fatal(err)
		}
		list, err = s.ListJobs(ctx, "s1", 0)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list[1], want)
	})
}

// limit <= 0 means no limit for jobs, unlike events: the first wave capped it.
func TestListJobsUnlimited(t *testing.T) {
	s := openMem(t)
	const n = MaxLimit + 5
	tx, err := s.w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if _, err := tx.Exec("INSERT INTO jobs (id, node_id, project_id, session_id, argv, state, created_at) VALUES (?, '', '', 's', '[]', 'done', ?)",
			fmt.Sprintf("j%05d", i), int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"", "s"} {
		for _, limit := range []int{0, -1} {
			list, err := s.ListJobs(ctx, sid, limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != n || list[0].ID != fmt.Sprintf("j%05d", n-1) {
				t.Fatalf("ListJobs(%q, %d): %d jobs, first %q", sid, limit, len(list), list[0].ID)
			}
		}
	}
	list, err := s.ListJobs(ctx, "", MaxLimit+2)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != MaxLimit+2 {
		t.Fatalf("explicit limit: %d jobs", len(list))
	}
}

func TestQuestions(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		_, err := s.GetQuestion(ctx, "nope")
		isNotFound(t, err)

		old := core.Question{ID: "q1", ProjectID: "p1", SessionID: "s1", Text: "Which auth?", Options: []string{"a", "b"}, AskedAt: ts(0)}
		newer := core.Question{ID: "q2", ProjectID: "p2", SessionID: "s2", Text: "Deploy?", Options: []string{}, AskedAt: ts(time.Hour)}
		answered := core.Question{ID: "q3", ProjectID: "p1", Text: "Name?", Answer: "Galactus", Answered: true,
			AskedAt: ts(2 * time.Hour), AnsweredAt: ts(3 * time.Hour)}
		zero := core.Question{ID: "q0"}
		for _, q := range []core.Question{old, newer, answered, zero} {
			if err := s.PutQuestion(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		u := func(q core.Question) core.Question {
			q.AskedAt, q.AnsweredAt = utc(q.AskedAt), utc(q.AnsweredAt)
			return q
		}
		for _, q := range []core.Question{old, newer, answered, zero} {
			got, err := s.GetQuestion(ctx, q.ID)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, got, u(q))
		}

		list, err := s.ListQuestions(ctx, "", true)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Question{zero, u(old), u(newer)})
		list, err = s.ListQuestions(ctx, "p1", true)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Question{u(old)})
		list, err = s.ListQuestions(ctx, "p1", false)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Question{u(answered), u(old)})
		list, err = s.ListQuestions(ctx, "", false)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Question{u(answered), u(newer), u(old), zero})

		// Answering is an upsert and removes the question from the open list.
		old.Answer, old.Answered, old.AnsweredAt = "a", true, ts(5*time.Hour)
		if err := s.PutQuestion(ctx, old); err != nil {
			t.Fatal(err)
		}
		list, err = s.ListQuestions(ctx, "p1", true)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Question{})
	})
}

func TestIdeas(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		a := core.Idea{ID: "i1", ProjectID: "p1", Text: "dark mode", Source: "web", Done: core.IdeaDoneUser, CreatedAt: ts(0), Files: []core.Attachment{{Name: "a.png", Size: 7}}, After: []string{"i2", "i3"}}
		b := core.Idea{ID: "i2", ProjectID: "p1", Text: "export", Source: "discord", CreatedAt: ts(time.Hour), SessionID: "s1"}
		c := core.Idea{ID: "i3", Text: "unsorted", CreatedAt: ts(2 * time.Hour)}
		for _, i := range []core.Idea{a, b, c} {
			if err := s.PutIdea(ctx, i); err != nil {
				t.Fatal(err)
			}
		}
		u := func(i core.Idea) core.Idea { i.CreatedAt = i.CreatedAt.UTC(); return i }

		_, err := s.GetIdea(ctx, "nope")
		isNotFound(t, err)
		for _, i := range []core.Idea{a, b, c} {
			got, err := s.GetIdea(ctx, i.ID)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, got, u(i))
		}

		list, err := s.ListIdeas(ctx, "", false)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Idea{u(c), u(b), u(a)}) // newest first, unsorted included
		list, err = s.ListIdeas(ctx, "", true)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Idea{u(c), u(a)})
		list, err = s.ListIdeas(ctx, "p1", false)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Idea{u(b), u(a)})
		list, err = s.ListIdeas(ctx, "p1", true)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Idea{u(a)})

		// Priority goes before age.
		a.Priority, c.Priority = core.PriorityHigh, core.PriorityLow
		for _, i := range []core.Idea{a, c} {
			if err := s.PutIdea(ctx, i); err != nil {
				t.Fatal(err)
			}
		}
		list, err = s.ListIdeas(ctx, "", false)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Idea{u(a), u(b), u(c)})

		a.SessionID = "s9"
		if err := s.PutIdea(ctx, a); err != nil {
			t.Fatal(err)
		}
		list, err = s.ListIdeas(ctx, "p1", true)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Idea{})

		zero := core.Idea{ID: "i0", ProjectID: "pz"}
		if err := s.PutIdea(ctx, zero); err != nil {
			t.Fatal(err)
		}
		list, err = s.ListIdeas(ctx, "pz", false)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, list, []core.Idea{zero})
	})
}

func TestKV(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		_, err := s.KVGet(ctx, "ca", "key")
		isNotFound(t, err)

		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(s.KVPut(ctx, "ca", "key", []byte{0, 1, 2, 0xff}))
		must(s.KVPut(ctx, "ca", "cert", []byte("pem")))
		must(s.KVPut(ctx, "tokens", "key", []byte("other namespace")))
		must(s.KVPut(ctx, "tokens", "empty", nil))

		v, err := s.KVGet(ctx, "ca", "key")
		must(err)
		eq(t, v, []byte{0, 1, 2, 0xff})
		v, err = s.KVGet(ctx, "tokens", "key")
		must(err)
		eq(t, string(v), "other namespace")
		v, err = s.KVGet(ctx, "tokens", "empty")
		must(err)
		eq(t, v, []byte{})

		m, err := s.KVList(ctx, "ca")
		must(err)
		eq(t, m, map[string][]byte{"key": {0, 1, 2, 0xff}, "cert": []byte("pem")})
		m, err = s.KVList(ctx, "none")
		must(err)
		eq(t, m, map[string][]byte{})

		must(s.KVPut(ctx, "ca", "key", []byte("replaced")))
		v, err = s.KVGet(ctx, "ca", "key")
		must(err)
		eq(t, string(v), "replaced")

		must(s.KVDelete(ctx, "ca", "key"))
		must(s.KVDelete(ctx, "ca", "key")) // idempotent
		_, err = s.KVGet(ctx, "ca", "key")
		isNotFound(t, err)
		v, err = s.KVGet(ctx, "tokens", "key")
		must(err)
		eq(t, string(v), "other namespace")
	})
}

func TestTimeRoundTrip(t *testing.T) {
	s := openMem(t)
	cases := []time.Time{
		{},
		time.Unix(0, 0),
		time.Unix(0, 1),
		time.Unix(-1, 999999999),
		time.Date(1700, 1, 1, 0, 0, 0, 1, time.UTC),
		time.Date(2262, 1, 1, 0, 0, 0, 999999999, time.UTC),
		time.Now(), // carries a monotonic reading
		ts(0),
	}
	for i, tm := range cases {
		id := fmt.Sprint("t", i)
		if err := s.PutIdea(ctx, core.Idea{ID: id, CreatedAt: tm}); err != nil {
			t.Fatal(err)
		}
		got, err := s.ListIdeas(ctx, "", false)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, g := range got {
			if g.ID == id {
				found = true
				if !g.CreatedAt.Equal(tm) || g.CreatedAt != utc(tm) {
					t.Fatalf("case %d: got %v, want %v", i, g.CreatedAt, tm)
				}
			}
		}
		if !found {
			t.Fatalf("case %d not found", i)
		}
	}
	if err := s.PutIdea(ctx, core.Idea{ID: "far", CreatedAt: time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC)}); err == nil {
		t.Fatal("time outside the storable range was accepted")
	}
}

func TestMigrationsIdempotent(t *testing.T) {
	s, path := openFile(t)
	if err := s.PutProject(ctx, core.Project{ID: "p", Slug: "p"}); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, s.w); err != nil {
		t.Fatalf("second migrate on open store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if _, err := s2.GetProject(ctx, "p"); err != nil {
		t.Fatalf("data lost across reopen: %v", err)
	}
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var v int
	if err := s2.w.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != ms[len(ms)-1].version {
		t.Fatalf("user_version %d, want %d", v, ms[len(ms)-1].version)
	}
	var mode string
	if err := s2.w.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode %q, want wal", mode)
	}
	var fk int
	if err := s2.r.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Fatal("foreign keys off on reader")
	}

	// A database from a newer binary is refused rather than misread.
	if _, err := s2.w.Exec(fmt.Sprintf("PRAGMA user_version = %d", v+1)); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, s2.w); err == nil {
		t.Fatal("newer schema version accepted")
	}
}

// TestUpgradeFrom0001 builds a database the way the first-wave binary did
// (schema 0001 only, no auto-vacuum), fills it, and opens it with the current
// code.
func TestUpgradeFrom0001(t *testing.T) {
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if ms[0].version != 1 || len(ms) < 2 {
		t.Fatalf("unexpected migrations %v", ms)
	}
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", "file:"+escapePath(path)+"?"+pragmas(true, false))
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, old, ms[:1]); err != nil {
		t.Fatal(err)
	}
	created, updated := ts(0).UnixNano(), ts(time.Minute).UnixNano()
	for _, q := range []string{
		fmt.Sprintf(`INSERT INTO sessions VALUES ('s1', 'p1', 'a1', 'claude', 'title', 'idle', 'galactus/s1', 'ref', 's0', %d, %d)`, created, updated),
		`INSERT INTO events VALUES ('s1', 1, NULL, 'user', '{"text":"hi"}')`,
		`INSERT INTO events VALUES ('s1', 2, NULL, 'raw', NULL)`,
		fmt.Sprintf(`INSERT INTO nodes VALUES ('n1', 'ws', 1, %d, '{}', '{}', '{}', NULL)`, created),
		fmt.Sprintf(`INSERT INTO jobs VALUES ('j1', 'n1', 'p1', 's1', '["make"]', 'done', '{"exit_code":0}', %d, NULL)`, created),
		fmt.Sprintf(`INSERT INTO ideas VALUES ('i1', 'p1', 'idea', 'web', %d, '')`, created),
		`INSERT INTO kv VALUES ('ns', 'k', x'0102')`,
		fmt.Sprintf(`INSERT INTO sessions VALUES ('over', 'p1', 'a1', 'claude', 't', 'closed', 'b', 'r', '', %d, %[1]d)`, created),
		fmt.Sprintf(`INSERT INTO sessions VALUES ('handed', 'p1', 'a1', 'claude', 't', 'closed', 'b', 'r', '', %d, %[1]d)`, created),
		fmt.Sprintf(`INSERT INTO sessions VALUES ('next', 'p1', 'a1', 'claude', 't', 'limited', 'b', 'r', 'handed', %d, %[1]d)`, created),
		fmt.Sprintf(`INSERT INTO ideas VALUES ('i-over', 'p1', 'x', 'web', %d, 'over')`, created),
		fmt.Sprintf(`INSERT INTO ideas VALUES ('i-deleted', 'p1', 'x', 'web', %d, 'nowhere')`, created),
		fmt.Sprintf(`INSERT INTO ideas VALUES ('i-handed', '', 'x', 'web', %d, 'handed')`, created),
		fmt.Sprintf(`INSERT INTO projects VALUES ('p1', 'demo', 'Demo', 'u/demo', 'main', 'claude', '', %d, 0)`, created),
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open old database: %v", err)
	}
	defer s.Close()
	var v int
	if err := s.w.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != ms[len(ms)-1].version {
		t.Fatalf("user_version %d after upgrade, want %d", v, ms[len(ms)-1].version)
	}

	// A project from before the delivery setting pushes, like new ones.
	if p, err := s.GetProject(ctx, "p1"); err != nil || p.Delivery != core.DeliveryPush || p.DefaultBranch != "main" {
		t.Fatalf("old project after upgrade: %+v %v", p, err)
	}
	p := core.Project{ID: "p9", Slug: "pr", Name: "PR", Delivery: core.DeliveryPullRequest}
	if err := s.PutProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetProject(ctx, "p9"); err != nil || got.Delivery != core.DeliveryPullRequest {
		t.Fatalf("delivery round trip: %+v %v", got, err)
	}

	sess, err := s.GetSession(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, sess, core.Session{ID: "s1", ProjectID: "p1", AccountID: "a1", Agent: core.AgentClaude, Title: "title",
		State: core.SessionIdle, Branch: "galactus/s1", AgentRef: "ref", HandoffFrom: "s0",
		CreatedAt: ts(0).UTC(), UpdatedAt: ts(time.Minute).UTC()})
	if sess.Checkout() != "s1" {
		t.Fatalf("Checkout() of an upgraded session = %q", sess.Checkout())
	}
	evs, err := s.ListEvents(ctx, "s1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, evs, []core.Event{
		{SessionID: "s1", Seq: 1, Kind: core.EventUser, Data: json.RawMessage(`{"text":"hi"}`)},
		{SessionID: "s1", Seq: 2, Kind: core.EventRaw},
	})
	n, err := s.GetNode(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if n.Name != "ws" || !n.Online || n.HelperVersion != "" || !n.LastSeen.Equal(ts(0)) {
		t.Fatalf("node after upgrade: %#v", n)
	}
	j, err := s.GetJob(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, j, core.Job{ID: "j1", NodeID: "n1", ProjectID: "p1", SessionID: "s1", Argv: []string{"make"},
		State: core.JobDone, Exit: &proto.JobExit{}, CreatedAt: ts(0).UTC()})
	idea, err := s.GetIdea(ctx, "i1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, idea, core.Idea{ID: "i1", ProjectID: "p1", Text: "idea", Source: "web", CreatedAt: ts(0).UTC()})
	// Ideas that ended long ago do not come back as stopped ones; what is
	// still worked on, here after a handoff, is not touched.
	for id, want := range map[string]core.IdeaDone{"i-over": core.IdeaDonePast, "i-deleted": core.IdeaDonePast, "i-handed": ""} {
		if i, err := s.GetIdea(ctx, id); err != nil || i.Done != want || i.ProjectID != "p1" {
			t.Errorf("%s after upgrade: %+v %v, want done %q", id, i, err, want)
		}
	}
	kv, err := s.KVGet(ctx, "ns", "k")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, kv, []byte{1, 2})

	// The new columns are writable on upgraded rows.
	sess.CheckoutID, sess.LimitedUntil, sess.Model, sess.Effort, sess.QueuedMessages = "s0", ts(time.Hour).UTC(), "o", "e", 1
	if err := s.PutSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSession(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got, sess)
	if e, err := s.AppendEvent(ctx, core.Event{SessionID: "s1", Kind: core.EventUser}); err != nil || e.Seq != 3 {
		t.Fatalf("append after upgrade: %v, %v", e, err)
	}

	// The first Vacuum converts the old database to incremental auto-vacuum.
	var mode int
	if err := s.w.QueryRow("PRAGMA auto_vacuum").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != 0 {
		t.Fatalf("old database auto_vacuum = %d, want 0", mode)
	}
	if err := s.Vacuum(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.w.QueryRow("PRAGMA auto_vacuum").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != 2 {
		t.Fatalf("auto_vacuum after Vacuum = %d, want 2", mode)
	}
	if err := s.Vacuum(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSession(ctx, "s1"); err != nil {
		t.Fatalf("data lost by vacuum: %v", err)
	}
}

func TestReadersAreReadOnly(t *testing.T) {
	s, _ := openFile(t)
	if _, err := s.r.Exec("INSERT INTO kv (ns, key, value) VALUES ('a', 'b', x'00')"); err == nil {
		t.Fatal("reader pool accepted a write")
	}
}

func TestPathWithSpecialCharacters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "we?ird#name%20.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.KVPut(ctx, "a", "b", []byte("c")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database not created at the literal path: %v", err)
	}
}

func BenchmarkAppendEvent(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	if err := s.PutSession(ctx, core.Session{ID: "s"}); err != nil {
		b.Fatal(err)
	}
	data := json.RawMessage(`{"text":"some assistant output of a typical length for one streamed chunk"}`)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := s.AppendEvent(ctx, core.Event{SessionID: "s", Kind: core.EventAssistant, Data: data}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestEventsOfKinds(t *testing.T) {
	s := openMem(t)
	ctx := context.Background()
	if err := s.PutProject(ctx, core.Project{ID: "p", Slug: "p", Name: "p"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s1", "s2"} {
		if err := s.PutSession(ctx, core.Session{ID: id, ProjectID: "p"}); err != nil {
			t.Fatal(err)
		}
		for _, k := range []core.EventKind{core.EventUser, core.EventRaw, core.EventState, core.EventUser} {
			if _, err := s.AppendEvent(ctx, core.Event{SessionID: id, Kind: k, Time: time.Now(), Data: []byte(`{}`)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := s.EventsOfKinds(ctx, "s1", core.EventUser, core.EventState)
	if err != nil || len(got) != 3 || got[0].Seq != 1 || got[1].Seq != 3 || got[2].Seq != 4 || got[0].SessionID != "s1" {
		t.Errorf("%+v %v", got, err)
	}
	if got, err := s.EventsOfKinds(ctx, "s1"); err != nil || len(got) != 0 {
		t.Errorf("no kinds: %+v %v", got, err)
	}
}

func TestQuestionImages(t *testing.T) {
	s := openMem(t)
	want := core.Question{ID: "q1", Text: "Which?", Options: []string{"a", "b"}, Images: []core.Attachment{{Name: "1.png", Size: 3}, {Name: "2.jpg", Size: 4}},
		OptionNotes: []string{"cheap", ""}, Recommended: "a", Details: "Why."}
	if err := s.PutQuestion(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetQuestion(ctx, "q1")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestDeleteIdea(t *testing.T) {
	s := openMem(t)
	for _, id := range []string{"i1", "i2"} {
		if err := s.PutIdea(ctx, core.Idea{ID: id, CreatedAt: ts(0)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteIdea(ctx, "i1"); err != nil {
		t.Fatal(err)
	}
	isNotFound(t, s.DeleteIdea(ctx, "i1"))
	if l, err := s.ListIdeas(ctx, "", false); err != nil || len(l) != 1 || l[0].ID != "i2" {
		t.Errorf("%+v %v", l, err)
	}
}

func TestCountJobs(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		for i := range 4 {
			if err := s.PutJob(ctx, core.Job{ID: fmt.Sprint("j", i), CreatedAt: ts(time.Duration(i) * time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := s.CountJobs(ctx, ts(time.Hour)); n != 3 || err != nil {
			t.Fatalf("%d, %v", n, err)
		}
	})
}
