package store

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Old events lie in files, one directory for each session, so that the
// database stays small and they can be on any disk. A file is compressed,
// never changed, and named
//
//	<first seq>-<last seq>-<time of the newest, Unix seconds>[-short].gz
//
// "short" ones hold kinds that are only kept for a time. The numbers of two
// files may interleave with each other and with the database: what a session
// is asked for most, its messages and states, stays there.

// Places makes and deletes the directories of the archive.
type Places interface {
	Mkdir(path string) error
	Remove(ctx context.Context, path string) (freed int64, err error)
}

const (
	archiveEvents = 1000    // events in one file
	archiveBytes  = 8 << 20 // of data in one file, before compression
	archiveLeast  = 100     // fewer wait, until the oldest is archiveLate
	archiveLate   = 7 * 24 * time.Hour
)

// stays are the kinds that are read over the whole length of a session at
// every message. They are small.
var stays = []core.EventKind{core.EventUser, core.EventState}

// ArchiveTo names the directory of the archive. Without it there is none.
// Call it before the store is used by others.
func (s *Store) ArchiveTo(dir string, places Places) {
	s.archive, s.places = dir, places
}

// Archives lists the directories with old events, by session.
func (s *Store) Archives() map[string]string {
	if s.archive == "" {
		return nil
	}
	entries, _ := os.ReadDir(s.archive) // none before the first
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		out[e.Name()] = filepath.Join(s.archive, e.Name())
	}
	return out
}

// ArchiveUndisturbed calls do while nothing is added to the archive; false:
// something is being added now.
func (s *Store) ArchiveUndisturbed(ctx context.Context, do func(ctx context.Context) error) (bool, error) {
	if !s.archiving.TryLock() {
		return false, nil
	}
	defer s.archiving.Unlock()
	return true, do(ctx)
}

// archiveDir is the directory with a session's old events.
func (s *Store) archiveDir(sessionID string) string {
	if s.archive == "" || sessionID == "" || sessionID != filepath.Base(sessionID) || strings.HasPrefix(sessionID, ".") {
		return ""
	}
	return filepath.Join(s.archive, sessionID)
}

type chunk struct {
	path        string
	first, last int64
	newest      time.Time
	short       bool
}

func parseChunk(dir, name string) (chunk, bool) {
	base, ok := strings.CutSuffix(name, ".gz")
	if !ok {
		return chunk{}, false
	}
	base, short := strings.CutSuffix(base, "-short")
	parts := strings.Split(base, "-")
	if len(parts) != 3 {
		return chunk{}, false
	}
	var n [3]int64
	for i, p := range parts {
		var err error
		if n[i], err = strconv.ParseInt(p, 10, 64); err != nil {
			return chunk{}, false
		}
	}
	return chunk{path: filepath.Join(dir, name), first: n[0], last: n[1], newest: time.Unix(n[2], 0), short: short}, true
}

// chunks lists the files of a session, by their first number. What lies on a
// disk that is not there is left out: the session goes on without it.
func (s *Store) chunks(sessionID string) []chunk {
	dir := s.archiveDir(sessionID)
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if _, lerr := os.Lstat(dir); lerr == nil {
			slog.Warn("the old events of a session cannot be read", "session", sessionID, "error", err)
		}
		return nil
	}
	var out []chunk
	for _, e := range entries {
		if c, ok := parseChunk(dir, e.Name()); ok {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b chunk) int { return cmp.Or(cmp.Compare(a.first, b.first), cmp.Compare(a.last, b.last)) })
	return out
}

// load reads a file; a damaged one gives what can be read of it.
func (c chunk) load(sessionID string) []core.Event {
	evs, err := readChunk(c.path, sessionID)
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // deleted just now
		slog.Warn("old events of a session are damaged", "session", sessionID, "file", c.path, "error", err)
	}
	return evs
}

func readChunk(path, sessionID string) (out []core.Event, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	r := bufio.NewReader(z)
	for {
		head, err := r.ReadString('\n')
		if err == io.EOF && head == "" {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		ev := core.Event{SessionID: sessionID}
		var nanos int64
		var size int
		if _, err := fmt.Sscanf(head, "%d %d %s %d\n", &ev.Seq, &nanos, &ev.Kind, &size); err != nil {
			return out, fmt.Errorf("%.100q: %w", head, err)
		}
		if nanos != 0 {
			ev.Time = time.Unix(0, nanos).UTC()
		}
		if size >= 0 {
			// Grown as it comes: a damaged length must not take the memory.
			var data bytes.Buffer
			if _, err := io.CopyN(&data, r, int64(size)); err != nil {
				return out, err
			}
			ev.Data = json.RawMessage(data.Bytes())
			if size == 0 {
				ev.Data = json.RawMessage{}
			}
		}
		if _, err := r.Discard(1); err != nil {
			return out, err
		}
		out = append(out, ev)
	}
}

func writeChunk(path string, evs []core.Event) (err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(path)
		}
	}()
	z := gzip.NewWriter(f)
	for _, ev := range evs {
		size, nanos := len(ev.Data), int64(0)
		if ev.Data == nil {
			size = -1
		}
		if !ev.Time.IsZero() {
			nanos = ev.Time.UnixNano()
		}
		if _, err := fmt.Fprintf(z, "%d %d %s %d\n%s\n", ev.Seq, nanos, ev.Kind, size, []byte(ev.Data)); err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

// merge puts both in the order of their numbers; one that is in both, because
// it was moved between the two readings, counts once.
func merge(a, b []core.Event) []core.Event {
	if len(b) == 0 {
		return a
	}
	a = append(a, b...)
	slices.SortStableFunc(a, func(x, y core.Event) int { return cmp.Compare(x.Seq, y.Seq) })
	return slices.CompactFunc(a, func(x, y core.Event) bool { return x.Seq == y.Seq })
}

func only(evs []core.Event, keep func(core.Event) bool) []core.Event {
	return slices.DeleteFunc(evs, func(ev core.Event) bool { return !keep(ev) })
}

// withOlder adds what the archive has to the last limit events before a
// number that the database gave. The database was read first: what is moved
// meanwhile is then in the files.
func (s *Store) withOlder(sessionID string, before int64, limit int, evs []core.Event) []core.Event {
	files := s.chunks(sessionID)
	slices.SortFunc(files, func(a, b chunk) int { return cmp.Compare(b.last, a.last) })
	for _, c := range files {
		if c.first >= before {
			continue
		}
		if len(evs) >= limit && c.last < evs[len(evs)-limit].Seq {
			break
		}
		evs = merge(evs, only(c.load(sessionID), func(ev core.Event) bool { return ev.Seq < before }))
	}
	return evs[max(0, len(evs)-limit):]
}

// withNewer is withOlder for the first limit events after a number.
func (s *Store) withNewer(sessionID string, after int64, limit int, evs []core.Event) []core.Event {
	for _, c := range s.chunks(sessionID) {
		if c.last <= after {
			continue
		}
		if len(evs) >= limit && c.first > evs[limit-1].Seq {
			break
		}
		evs = merge(evs, only(c.load(sessionID), func(ev core.Event) bool { return ev.Seq > after }))
	}
	return evs[:min(len(evs), limit)]
}

// ofKinds adds the archived events of the kinds.
func (s *Store) ofKinds(sessionID string, kinds []core.EventKind, evs []core.Event) []core.Event {
	if !slices.ContainsFunc(kinds, func(k core.EventKind) bool { return !slices.Contains(stays, k) }) {
		return evs
	}
	for _, c := range s.chunks(sessionID) {
		evs = merge(evs, only(c.load(sessionID), func(ev core.Event) bool { return slices.Contains(kinds, ev.Kind) }))
	}
	return evs
}

// Archive says what ArchiveEvents moves.
type Archive struct {
	OlderThan time.Time        // events before it
	Keep      int              // the newest events of every session stay in the database
	Short     []core.EventKind // kinds that are only kept for a time ...
	Until     time.Time        // ... and deleted when they are older than this; zero = never
}

// ArchiveEvents moves old events out of the database into files, and returns
// how many. A file is written, on the disk, and read back before its events
// are deleted from the database. The space goes back to the file system as it
// goes along.
func (s *Store) ArchiveEvents(ctx context.Context, a Archive) (moved int64, err error) {
	if s.archive == "" {
		return 0, nil
	}
	s.archiving.Lock()
	defer s.archiving.Unlock()
	sessions, err := s.ListSessions(ctx, "")
	if err != nil {
		return 0, err
	}
	known := map[string]bool{}
	var errs []error
	for _, x := range sessions {
		known[x.ID] = true
		s.dropShort(x.ID, a.Until)
		for _, short := range []bool{true, false} {
			for {
				if err := ctx.Err(); err != nil {
					return moved, err
				}
				n, err := s.archiveSome(ctx, x.ID, a, short)
				moved += int64(n)
				if err != nil {
					errs = append(errs, fmt.Errorf("session %s: %w", x.ID, err))
					break
				}
				if n == 0 {
					break
				}
				if err := s.shrink(ctx); err != nil {
					return moved, err
				}
			}
		}
	}
	// Left by a session that was deleted while its disk was away.
	entries, err := os.ReadDir(s.archive)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	for _, e := range entries {
		if known[e.Name()] {
			continue
		}
		if _, err := s.GetSession(ctx, e.Name()); errors.Is(err, core.ErrNotFound) {
			errs = append(errs, s.dropArchive(ctx, e.Name()))
		}
	}
	return moved, errors.Join(errs...)
}

// archiveSome writes one file of a session and returns how many events it
// took; 0 when nothing is left to move.
func (s *Store) archiveSome(ctx context.Context, id string, a Archive, short bool) (int, error) {
	q := "SELECT " + eventCols + " FROM events WHERE session_id = ?1 AND time < ?2 " +
		"AND seq < (SELECT MAX(seq) FROM events WHERE session_id = ?1) - ?3 " +
		"AND kind NOT IN (SELECT value FROM json_each(?4)) " +
		"AND (kind IN (SELECT value FROM json_each(?5))) = ?6 ORDER BY seq LIMIT ?7"
	rows, err := s.r.QueryContext(ctx, q, id, a.OlderThan.UnixNano(), max(a.Keep, 1), encodeKinds(stays), encodeKinds(a.Short), boolInt(short), archiveEvents)
	if err != nil {
		return 0, err
	}
	var evs []core.Event
	size, all := 0, true
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		evs = append(evs, ev)
		if size += len(ev.Data); size >= archiveBytes {
			all = false
			break
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(evs) == 0 || all && len(evs) < archiveLeast && a.OlderThan.Sub(evs[0].Time) < archiveLate {
		return 0, nil
	}
	dir := s.archiveDir(id)
	if dir == "" {
		return 0, fmt.Errorf("%w: session ID %q", core.ErrInvalid, id)
	}
	if err := os.MkdirAll(s.archive, 0o700); err != nil {
		return 0, err
	}
	if err := s.places.Mkdir(dir); err != nil {
		return 0, err
	}
	newest := evs[0].Time
	for _, ev := range evs {
		if ev.Time.After(newest) {
			newest = ev.Time
		}
	}
	name := fmt.Sprintf("%d-%d-%d", evs[0].Seq, evs[len(evs)-1].Seq, newest.Unix()+1)
	if short {
		name += "-short"
	}
	path := filepath.Join(dir, name+".gz")
	tmp := filepath.Join(dir, "new.tmp")
	if err := writeChunk(tmp, evs); err != nil {
		return 0, err
	}
	back, err := readChunk(tmp, id)
	if err == nil && !slices.EqualFunc(evs, back, func(x, y core.Event) bool {
		return x.Seq == y.Seq && x.Kind == y.Kind && x.Time.Equal(y.Time) && bytes.Equal(x.Data, y.Data) && (x.Data == nil) == (y.Data == nil)
	}) {
		err = errors.New("the file does not read back as it was written")
	}
	if err != nil {
		os.Remove(tmp)
		return 0, err
	}
	// Cut off before it could delete them, an earlier run left a file with
	// the start of these events.
	stale := s.chunks(id)
	if err := os.Rename(tmp, path); err != nil {
		return 0, err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	for _, c := range stale {
		if c.path != path && c.short == short && c.first == evs[0].Seq && c.last <= evs[len(evs)-1].Seq {
			os.Remove(c.path)
		}
	}
	seqs := make([]int64, len(evs))
	for i, ev := range evs {
		seqs[i] = ev.Seq
	}
	list, err := json.Marshal(seqs)
	if err != nil {
		return 0, err
	}
	if _, err := s.w.ExecContext(ctx, "DELETE FROM events WHERE session_id = ?1 AND seq IN (SELECT value FROM json_each(?2))", id, string(list)); err != nil {
		return 0, fmt.Errorf("store: archive events: %w", err)
	}
	return len(evs), nil
}

func encodeKinds(kinds []core.EventKind) string {
	if kinds == nil {
		return "[]"
	}
	b, _ := json.Marshal(kinds) // strings
	return string(b)
}

// dropShort deletes the files whose events were only kept for a time.
func (s *Store) dropShort(sessionID string, until time.Time) {
	if until.IsZero() {
		return
	}
	for _, c := range s.chunks(sessionID) {
		if c.short && c.newest.Before(until) {
			os.Remove(c.path)
		}
	}
}

func (s *Store) dropArchive(ctx context.Context, sessionID string) error {
	dir := s.archiveDir(sessionID)
	if dir == "" {
		return nil
	}
	if _, err := os.Lstat(dir); err != nil {
		return nil
	}
	_, err := s.places.Remove(ctx, dir)
	return err
}

// shrinkPages is how much one step gives back: small, because others wait to
// write meanwhile and the log grows by what is moved.
const shrinkPages = 2000

// shrink returns the free pages to the file system, a few at a time.
func (s *Store) shrink(ctx context.Context) error {
	free := int64(math.MaxInt64)
	for {
		var now int64
		if err := s.w.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&now); err != nil {
			return err
		}
		if now == 0 || now >= free {
			return nil
		}
		free = now
		if err := drain(ctx, s.w, fmt.Sprintf("PRAGMA incremental_vacuum(%d)", shrinkPages)); err != nil {
			return err
		}
	}
}

// Size is how large the database is on the disk, without its log.
func (s *Store) Size(ctx context.Context) (int64, error) {
	var pages, size int64
	if err := s.r.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		return 0, err
	}
	if err := s.r.QueryRowContext(ctx, "PRAGMA page_size").Scan(&size); err != nil {
		return 0, err
	}
	return pages * size, nil
}
