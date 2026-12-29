package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

type plainDirs struct{}

func (plainDirs) Mkdir(p string) error { return os.MkdirAll(p, 0o700) }
func (plainDirs) Remove(_ context.Context, p string) (int64, error) {
	return 0, os.RemoveAll(p)
}

// TestArchiveEvents: every way of reading a session gives the same before and
// after its old events were moved to files, the database gets smaller, and
// numbers go on.
func TestArchiveEvents(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.ArchiveTo(filepath.Join(dir, "events"), plainDirs{})
	if err := s.PutProject(ctx, core.Project{ID: "p", Slug: "p", Name: "p"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSession(ctx, core.Session{ID: "s", ProjectID: "p"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	kinds := []core.EventKind{core.EventUser, core.EventAssistant, core.EventToolResult, core.EventRaw, core.EventState}
	const n = 3000
	tx, err := s.w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= n; i++ {
		var data any
		if i%7 != 0 {
			data = []byte(fmt.Sprintf(`{"text":  "%d <&>\n%s"}`, i, strings.Repeat("x", 500)))
		}
		at := now.Add(-time.Duration(n-i) * time.Minute) // two days
		if _, err := tx.Exec("INSERT INTO events ("+eventCols+") VALUES (?,?,?,?,?)", "s", i, at.UnixNano(), string(kinds[i%5]), data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	read := func() (out [][]core.Event) {
		for _, before := range []int64{0, 2990, 1500, 40, 1} {
			for _, limit := range []int{1, 90, 700} {
				evs, err := s.TailEvents(ctx, "s", before, limit)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, evs)
				if evs, err = s.ListEvents(ctx, "s", before, limit); err != nil {
					t.Fatal(err)
				}
				out = append(out, evs)
			}
		}
		for _, k := range [][]core.EventKind{{core.EventUser}, {core.EventUser, core.EventAssistant}} {
			evs, err := s.EventsOfKinds(ctx, "s", k...)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, evs)
		}
		return out
	}
	same := func(want [][]core.Event) {
		t.Helper()
		for i, got := range read() {
			if len(got) != len(want[i]) || len(got) > 0 && !reflect.DeepEqual(got, want[i]) {
				t.Fatalf("reading %d gives %d events, before it gave %d", i, len(got), len(want[i]))
			}
		}
	}
	want := read()
	large, _ := s.Size(ctx)
	a := Archive{OlderThan: now.Add(-12 * time.Hour), Keep: 50, Short: []core.EventKind{core.EventRaw}}
	moved, err := s.ArchiveEvents(ctx, a)
	if err != nil || moved < 1200 {
		t.Fatalf("moved %d: %v", moved, err)
	}
	same(want)
	if small, _ := s.Size(ctx); small > large*3/4 {
		t.Fatalf("the database has %d bytes, before %d", small, large)
	}
	if again, err := s.ArchiveEvents(ctx, a); err != nil || again != 0 {
		t.Fatalf("a second run moved %d: %v", again, err)
	}

	// Cut off between the file and the database: the events are in both.
	doubled := s.chunks("s")[0].load("s")
	for _, ev := range doubled[:10] {
		if _, err := s.w.Exec("INSERT INTO events ("+eventCols+") VALUES (?,?,?,?,?)", "s", ev.Seq, ev.Time.UnixNano(), string(ev.Kind), []byte(ev.Data)); err != nil {
			t.Fatal(err)
		}
	}
	want2 := read()
	for i := range want {
		if len(want[i]) != len(want2[i]) {
			t.Fatalf("reading %d counts events twice", i)
		}
	}

	ev, err := s.AppendEvent(ctx, core.Event{SessionID: "s", Kind: core.EventAssistant, Data: json.RawMessage(`{}`)})
	if err != nil || ev.Seq != n+1 {
		t.Fatalf("the next number is %d: %v", ev.Seq, err)
	}

	// Kinds that are kept for a time go with their files, the others stay.
	a.Until = now
	if _, err := s.ArchiveEvents(ctx, a); err != nil {
		t.Fatal(err)
	}
	files := s.chunks("s")
	if len(files) == 0 || slices.ContainsFunc(files, func(c chunk) bool { return c.short }) {
		t.Fatalf("files left: %v", files)
	}

	// A disk that is not there takes only what is on it.
	gone := filepath.Join(dir, "events", "s")
	os.Rename(gone, gone+".away")
	os.Symlink(filepath.Join(dir, "nowhere"), gone)
	if evs, err := s.TailEvents(ctx, "s", 0, 700); err != nil || len(evs) != 700 {
		t.Fatalf("without the archive: %d events: %v", len(evs), err)
	}
	os.Remove(gone)
	os.Rename(gone+".away", gone)

	if err := s.DeleteSession(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the files of a deleted session are left")
	}
}
