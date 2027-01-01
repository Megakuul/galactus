// Package store implements core.Store on SQLite (modernc.org/sqlite, no cgo).
//
// Writes go through a single connection, so SQLite never has two writers
// competing for the lock and SQLITE_BUSY cannot surface to callers; database/sql
// queues them instead. Reads use a separate pool of read-only connections,
// which WAL lets run concurrently with the writer.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

var _ core.Store = (*Store)(nil)

const (
	// DefaultLimit applies to ListEvents and TailEvents when limit <= 0.
	DefaultLimit = 1000
	// MaxLimit caps any requested event limit so one call cannot pull a whole
	// session history into memory; callers page with `after` / `before`.
	MaxLimit = 10000

	// pruneBatch bounds how long one PruneEvents statement holds the single
	// writer, so appends from running sessions are not stalled by a large
	// cleanup.
	pruneBatch = 5000

	busyTimeoutMS = 10000
)

//go:embed migrations/*.sql
var migrationFS embed.FS

type Store struct {
	w *sql.DB // exactly one connection: the only writer
	r *sql.DB // read-only pool; the same as w for in-memory databases

	archive   string // directory of the old events, "" = none
	places    Places
	archiving sync.Mutex // held while files are added to the archive or moved

	stmts []*sql.Stmt

	putProject, getProject, getProjectBySlug, listProjects *sql.Stmt

	putAccount, getAccount, listAccounts, deleteAccount *sql.Stmt

	putSession, getSession, listSessions, listSessionsByProject    *sql.Stmt
	appendEvent, listEvents, tailEvents, kindEvents, deleteSession *sql.Stmt
	pruneEvents                                                    *sql.Stmt

	putNode, getNode, listNodes, deleteNode *sql.Stmt

	putJob, getJob, listJobs, listJobsBySession, countJobs *sql.Stmt

	putQuestion, getQuestion                          *sql.Stmt
	listQuestions, listQuestionsByProject             *sql.Stmt
	listOpenQuestions, listOpenQuestionsByProject     *sql.Stmt
	putIdea, getIdea, deleteIdea                      *sql.Stmt
	listIdeas, listIdeasByProject                     *sql.Stmt
	listUnassignedIdeas, listUnassignedIdeasByProject *sql.Stmt

	kvGet, kvPut, kvDelete, kvList *sql.Stmt
}

// Open opens (creating if needed) the database at path and runs pending
// migrations. path ":memory:" gives a private in-memory database, for tests.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("store: empty database path")
	}
	s := &Store{}
	var err error
	if path == ":memory:" {
		// Every connection to ":memory:" is a separate database, so reads
		// and writes must share the one connection. WAL does not apply.
		s.w, err = sql.Open("sqlite", ":memory:?"+pragmas(false, false))
		if err != nil {
			return nil, fmt.Errorf("store: open: %w", err)
		}
		s.w.SetMaxOpenConns(1)
		s.w.SetMaxIdleConns(1)
		s.w.SetConnMaxLifetime(0)
		s.w.SetConnMaxIdleTime(0)
		s.r = s.w
	} else {
		name := "file:" + escapePath(path)
		s.w, err = sql.Open("sqlite", name+"?"+pragmas(true, false)+"&_txlock=immediate")
		if err != nil {
			return nil, fmt.Errorf("store: open: %w", err)
		}
		s.w.SetMaxOpenConns(1)
		s.w.SetMaxIdleConns(1)
		s.w.SetConnMaxLifetime(0)
		s.w.SetConnMaxIdleTime(0)
	}

	if err := s.w.Ping(); err != nil {
		s.w.Close()
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	if err := enableAutoVacuum(context.Background(), s.w); err != nil {
		s.w.Close()
		return nil, err
	}
	if err := migrate(context.Background(), s.w); err != nil {
		s.w.Close()
		return nil, err
	}

	if s.r == nil {
		// Opened only after the writer has switched the file to WAL and
		// migrated it, so readers never see a half-built schema.
		s.r, err = sql.Open("sqlite", "file:"+escapePath(path)+"?"+pragmas(false, true))
		if err != nil {
			s.w.Close()
			return nil, fmt.Errorf("store: open readers: %w", err)
		}
		n := runtime.NumCPU()
		if n < 2 {
			n = 2
		}
		s.r.SetMaxOpenConns(n)
		s.r.SetMaxIdleConns(n)
		s.r.SetConnMaxIdleTime(0)
	}

	if err := s.prepare(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func pragmas(wal, readOnly bool) string {
	p := []string{
		"_pragma=busy_timeout(" + strconv.Itoa(busyTimeoutMS) + ")",
		"_pragma=foreign_keys(1)",
	}
	if wal {
		// synchronous=NORMAL is durable against application crashes in WAL
		// mode and avoids an fsync per event append.
		p = append(p, "_pragma=journal_mode(WAL)", "_pragma=synchronous(NORMAL)")
	}
	if readOnly {
		p = append(p, "_pragma=query_only(1)")
	}
	return strings.Join(p, "&")
}

// escapePath makes path safe inside a file: URI, where '?' and '#' would
// otherwise start the query or fragment.
func escapePath(path string) string {
	r := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")
	return r.Replace(path)
}

func (s *Store) Close() error {
	for _, st := range s.stmts {
		st.Close()
	}
	s.stmts = nil
	var err error
	if s.r != nil && s.r != s.w {
		err = s.r.Close()
	}
	if s.w != nil {
		if werr := s.w.Close(); werr != nil && err == nil {
			err = werr
		}
	}
	return err
}

// ---------------------------------------------------------------- migrations

type migration struct {
	version int
	name    string
	sql     string
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	var ms []migration
	for _, e := range entries {
		name := e.Name()
		num, _, ok := strings.Cut(name, "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil || v <= 0 {
			return nil, fmt.Errorf("store: migration %q: name must start with a positive number and '_'", name)
		}
		b, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, err
		}
		ms = append(ms, migration{version: v, name: name, sql: string(b)})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].version < ms[j].version })
	for i := 1; i < len(ms); i++ {
		if ms[i].version == ms[i-1].version {
			return nil, fmt.Errorf("store: duplicate migration version %d", ms[i].version)
		}
	}
	return ms, nil
}

// enableAutoVacuum switches a brand-new database to incremental auto-vacuum.
// The DSN has already put the file into WAL mode, where the pragma alone no
// longer changes the mode; a VACUUM applies it and costs nothing while the
// database is empty. Older databases are converted by the first Vacuum call.
func enableAutoVacuum(ctx context.Context, db *sql.DB) error {
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&n); err != nil {
		return fmt.Errorf("store: inspect schema: %w", err)
	}
	if n > 0 {
		return nil
	}
	for _, q := range []string{"PRAGMA auto_vacuum = INCREMENTAL", "VACUUM"} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("store: enable auto_vacuum: %w", err)
		}
	}
	return nil
}

// migrate applies every embedded migration newer than PRAGMA user_version,
// each in its own transaction together with the version bump, so a failed
// migration leaves the database at the previous version.
func migrate(ctx context.Context, db *sql.DB) error {
	ms, err := loadMigrations()
	if err != nil {
		return err
	}
	return applyMigrations(ctx, db, ms)
}

// applyMigrations is migrate with an explicit list, so tests can build a
// database at an older schema version.
func applyMigrations(ctx context.Context, db *sql.DB, ms []migration) error {
	var cur int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&cur); err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	if len(ms) > 0 && cur > ms[len(ms)-1].version {
		return fmt.Errorf("store: database schema version %d is newer than this binary (%d)", cur, ms[len(ms)-1].version)
	}
	for _, m := range ms {
		if m.version <= cur {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(m.version)); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: migration %s: %w", m.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: migration %s: %w", m.name, err)
		}
	}
	return nil
}

// ---------------------------------------------------------------- statements

const (
	projectCols = "id, slug, name, github_repo, default_branch, default_agent, account_id, created_at, archived, ai_traces, audience, delivery, auto_push, isolated, accounts, stand_in"
	accountCols = "id, provider, label, config_dir, disabled, usage, info, keep_window, headroom, needs_login, size_set"
	sessionCols = "id, project_id, account_id, agent, title, state, branch, agent_ref, handoff_from, created_at, updated_at, " +
		"checkout_id, limited_until, model, effort, queued_messages, account_why, own"
	eventCols    = "session_id, seq, time, kind, data"
	nodeCols     = "id, name, online, last_seen, capabilities, limits, load, enrolled_at, helper_version"
	jobCols      = "id, node_id, project_id, session_id, argv, state, exit, created_at, ended_at, detach, detail"
	questionCols = "id, project_id, session_id, text, options, answer, answered, asked_at, answered_at, images, option_notes, recommended, details, answered_by, for_user, passed_by, pass_note"
	ideaCols     = "id, project_id, text, source, created_at, session_id, user_id, hold, auto, priority, files, done, waits_for, reason"

	// Open questions are an inbox: oldest first. The full list is history:
	// newest first.
	questionsAllOrder  = " ORDER BY asked_at DESC, id DESC"
	questionsOpenOrder = " ORDER BY asked_at ASC, id ASC"
	ideasOrder         = " ORDER BY CASE priority WHEN 'high' THEN 0 WHEN 'low' THEN 2 ELSE 1 END, created_at DESC, id DESC"
)

func upsert(table, cols string) string {
	names := strings.Split(cols, ", ")
	ph := make([]string, len(names))
	var set []string
	for i, n := range names {
		ph[i] = "?"
		if n != "id" {
			set = append(set, n+" = excluded."+n)
		}
	}
	return "INSERT INTO " + table + " (" + cols + ") VALUES (" + strings.Join(ph, ", ") +
		") ON CONFLICT (id) DO UPDATE SET " + strings.Join(set, ", ")
}

func (s *Store) prepare() error {
	var firstErr error
	p := func(db *sql.DB, q string) *sql.Stmt {
		if firstErr != nil {
			return nil
		}
		st, err := db.Prepare(q)
		if err != nil {
			firstErr = fmt.Errorf("store: prepare %q: %w", q, err)
			return nil
		}
		s.stmts = append(s.stmts, st)
		return st
	}
	w, r := s.w, s.r

	s.putProject = p(w, upsert("projects", projectCols))
	s.getProject = p(r, "SELECT "+projectCols+" FROM projects WHERE id = ?")
	s.getProjectBySlug = p(r, "SELECT "+projectCols+" FROM projects WHERE slug = ?")
	s.listProjects = p(r, "SELECT "+projectCols+" FROM projects ORDER BY created_at, id")

	s.putAccount = p(w, upsert("accounts", accountCols))
	s.getAccount = p(r, "SELECT "+accountCols+" FROM accounts WHERE id = ?")
	s.listAccounts = p(r, "SELECT "+accountCols+" FROM accounts ORDER BY id")
	s.deleteAccount = p(w, "DELETE FROM accounts WHERE id = ?")

	s.putSession = p(w, upsert("sessions", sessionCols))
	s.getSession = p(r, "SELECT "+sessionCols+" FROM sessions WHERE id = ?")
	s.listSessions = p(r, "SELECT "+sessionCols+" FROM sessions ORDER BY created_at DESC, id DESC")
	s.listSessionsByProject = p(r, "SELECT "+sessionCols+" FROM sessions WHERE project_id = ? ORDER BY created_at DESC, id DESC")
	// One statement computes and inserts the next Seq; with the single
	// writer connection there is no window between read and insert.
	s.appendEvent = p(w, "INSERT INTO events ("+eventCols+") "+
		"SELECT ?1, COALESCE(MAX(seq), 0) + 1, ?2, ?3, ?4 FROM events WHERE session_id = ?1 RETURNING seq")
	s.listEvents = p(r, "SELECT "+eventCols+" FROM events WHERE session_id = ? AND seq > ? ORDER BY seq LIMIT ?")
	s.kindEvents = p(r, "SELECT "+eventCols+" FROM events WHERE session_id = ? AND kind IN (SELECT value FROM json_each(?)) ORDER BY seq")
	s.tailEvents = p(r, "SELECT "+eventCols+" FROM (SELECT "+eventCols+" FROM events "+
		"WHERE session_id = ? AND seq < ? ORDER BY seq DESC LIMIT ?) ORDER BY seq")
	s.deleteSession = p(w, "DELETE FROM sessions WHERE id = ?")
	// The newest event of each session is never pruned: AppendEvent derives
	// the next Seq from MAX(seq), and deleting the tail would hand out Seqs
	// that clients have already seen.
	s.pruneEvents = p(w, "DELETE FROM events WHERE rowid IN (SELECT e.rowid FROM events e "+
		"WHERE e.kind IN (SELECT value FROM json_each(?1)) AND e.time < ?2 "+
		"AND e.seq < (SELECT MAX(m.seq) FROM events m WHERE m.session_id = e.session_id) LIMIT ?3)")

	s.putNode = p(w, upsert("nodes", nodeCols))
	s.getNode = p(r, "SELECT "+nodeCols+" FROM nodes WHERE id = ?")
	s.listNodes = p(r, "SELECT "+nodeCols+" FROM nodes ORDER BY name, id")
	s.deleteNode = p(w, "DELETE FROM nodes WHERE id = ?")

	s.putJob = p(w, upsert("jobs", jobCols))
	s.getJob = p(r, "SELECT "+jobCols+" FROM jobs WHERE id = ?")
	s.listJobs = p(r, "SELECT "+jobCols+" FROM jobs ORDER BY created_at DESC, id DESC LIMIT ?")
	s.listJobsBySession = p(r, "SELECT "+jobCols+" FROM jobs WHERE session_id = ? ORDER BY created_at DESC, id DESC LIMIT ?")
	s.countJobs = p(r, "SELECT count(*) FROM jobs WHERE created_at >= ?")

	s.putQuestion = p(w, upsert("questions", questionCols))
	s.getQuestion = p(r, "SELECT "+questionCols+" FROM questions WHERE id = ?")
	s.listQuestions = p(r, "SELECT "+questionCols+" FROM questions"+questionsAllOrder)
	s.listQuestionsByProject = p(r, "SELECT "+questionCols+" FROM questions WHERE project_id = ?"+questionsAllOrder)
	s.listOpenQuestions = p(r, "SELECT "+questionCols+" FROM questions WHERE answered = 0"+questionsOpenOrder)
	s.listOpenQuestionsByProject = p(r, "SELECT "+questionCols+" FROM questions WHERE project_id = ? AND answered = 0"+questionsOpenOrder)

	s.putIdea = p(w, upsert("ideas", ideaCols))
	s.getIdea = p(r, "SELECT "+ideaCols+" FROM ideas WHERE id = ?")
	s.deleteIdea = p(w, "DELETE FROM ideas WHERE id = ?")
	s.listIdeas = p(r, "SELECT "+ideaCols+" FROM ideas"+ideasOrder)
	s.listIdeasByProject = p(r, "SELECT "+ideaCols+" FROM ideas WHERE project_id = ?"+ideasOrder)
	s.listUnassignedIdeas = p(r, "SELECT "+ideaCols+" FROM ideas WHERE session_id = ''"+ideasOrder)
	s.listUnassignedIdeasByProject = p(r, "SELECT "+ideaCols+" FROM ideas WHERE project_id = ? AND session_id = ''"+ideasOrder)

	s.kvGet = p(r, "SELECT value FROM kv WHERE ns = ? AND key = ?")
	s.kvPut = p(w, "INSERT INTO kv (ns, key, value) VALUES (?, ?, ?) ON CONFLICT (ns, key) DO UPDATE SET value = excluded.value")
	s.kvDelete = p(w, "DELETE FROM kv WHERE ns = ? AND key = ?")
	s.kvList = p(r, "SELECT key, value FROM kv WHERE ns = ?")
	return firstErr
}

// ---------------------------------------------------------------- encoding

var (
	minTime = time.Unix(0, math.MinInt64)
	maxTime = time.Unix(0, math.MaxInt64)
)

// encTime stores the zero time as NULL and everything else as UTC Unix
// nanoseconds, which sort correctly and round-trip exactly.
func encTime(t time.Time) (any, error) {
	if t.IsZero() {
		return nil, nil
	}
	if t.Before(minTime) || t.After(maxTime) {
		return nil, fmt.Errorf("store: time %s outside the storable range (years 1678-2262)", t)
	}
	return t.UnixNano(), nil
}

func decTime(n sql.NullInt64) time.Time {
	if !n.Valid {
		return time.Time{}
	}
	return time.Unix(0, n.Int64).UTC()
}

func utc(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

func encJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("store: encode: %w", err)
	}
	return string(b), nil
}

func decJSON(s string, v any) error {
	if err := json.Unmarshal([]byte(s), v); err != nil {
		return fmt.Errorf("store: decode: %w", err)
	}
	return nil
}

func sqliteCode(err error) int {
	var e *sqlite.Error
	if errors.As(err, &e) {
		return e.Code()
	}
	return 0
}

type scanner interface{ Scan(dest ...any) error }

// encoder collects the first error of a sequence of conversions so the Put
// methods stay readable.
type encoder struct{ err error }

func (e *encoder) time(t time.Time) any {
	v, err := encTime(t)
	if err != nil && e.err == nil {
		e.err = err
	}
	return v
}

func (e *encoder) json(v any) string {
	s, err := encJSON(v)
	if err != nil && e.err == nil {
		e.err = err
	}
	return s
}

func (s *Store) exec(ctx context.Context, st *sql.Stmt, what string, args ...any) (sql.Result, error) {
	res, err := st.ExecContext(ctx, args...)
	if err != nil {
		if sqliteCode(err) == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
			return nil, fmt.Errorf("store: %s: %w: %v", what, core.ErrConflict, err)
		}
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	return res, nil
}

func notFound(what, id string) error {
	return fmt.Errorf("store: %s %q: %w", what, id, core.ErrNotFound)
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return DefaultLimit
	}
	if limit > MaxLimit {
		return MaxLimit
	}
	return limit
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func collect[T any](ctx context.Context, st *sql.Stmt, scan func(scanner) (T, error), args ...any) ([]T, error) {
	rows, err := st.QueryContext(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query: %w", err)
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: query: %w", err)
	}
	return out, nil
}

func one[T any](ctx context.Context, st *sql.Stmt, scan func(scanner) (T, error), what, id string) (T, error) {
	v, err := scan(st.QueryRowContext(ctx, id))
	if errors.Is(err, sql.ErrNoRows) {
		var zero T
		return zero, notFound(what, id)
	}
	return v, err
}

// ---------------------------------------------------------------- projects

func (s *Store) PutProject(ctx context.Context, p core.Project) error {
	var e encoder
	created := e.time(p.CreatedAt)
	accounts := e.json(append([]string{}, p.Accounts...))
	if e.err != nil {
		return e.err
	}
	_, err := s.exec(ctx, s.putProject, "put project",
		p.ID, p.Slug, p.Name, p.GitHubRepo, p.DefaultBranch, string(p.DefaultAgent), p.AccountID, created, boolInt(p.Archived),
		p.AITraces, p.Audience, p.Delivery, p.AutoPush, boolInt(p.Isolated), accounts, p.StandIn)
	return err
}

func scanProject(r scanner) (core.Project, error) {
	var p core.Project
	var created sql.NullInt64
	var agent, accounts string
	if err := r.Scan(&p.ID, &p.Slug, &p.Name, &p.GitHubRepo, &p.DefaultBranch, &agent, &p.AccountID, &created, &p.Archived, &p.AITraces, &p.Audience, &p.Delivery, &p.AutoPush, &p.Isolated, &accounts, &p.StandIn); err != nil {
		return p, wrapScan(err)
	}
	p.DefaultAgent = core.AgentKind(agent)
	p.CreatedAt = decTime(created)
	return p, decJSON(accounts, &p.Accounts)
}

func (s *Store) GetProject(ctx context.Context, id string) (core.Project, error) {
	return one(ctx, s.getProject, scanProject, "project", id)
}

func (s *Store) GetProjectBySlug(ctx context.Context, slug string) (core.Project, error) {
	return one(ctx, s.getProjectBySlug, scanProject, "project with slug", slug)
}

func (s *Store) ListProjects(ctx context.Context) ([]core.Project, error) {
	return collect(ctx, s.listProjects, scanProject)
}

// DeleteProject removes the project with its sessions, their events, and its
// jobs, questions and ideas, and the records in the key-value namespaces that
// name one of these. Until Rewrite is called their contents are still in the
// file.
func (s *Store) DeleteProject(ctx context.Context, id string, namespaces []string) error {
	fail := func(err error) error { return fmt.Errorf("store: delete project: %w", err) }
	sessions, err := s.ListSessions(ctx, id)
	if err != nil {
		return fail(err)
	}
	for _, x := range sessions {
		if err := s.dropArchive(ctx, x.ID); err != nil {
			return fail(err)
		}
	}
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	ids := map[string]bool{id: true}
	const mine = "(project_id = ?1 OR session_id IN (SELECT id FROM sessions WHERE project_id = ?1))"
	rows, err := tx.QueryContext(ctx, "SELECT id FROM sessions WHERE project_id = ?1"+
		" UNION ALL SELECT id FROM jobs WHERE "+mine+
		" UNION ALL SELECT id FROM questions WHERE "+mine+
		" UNION ALL SELECT id FROM ideas WHERE project_id = ?1", id)
	if err != nil {
		return fail(err)
	}
	for rows.Next() {
		var x string
		if err := rows.Scan(&x); err != nil {
			rows.Close()
			return fail(err)
		}
		ids[x] = true
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	for _, ns := range namespaces {
		if err := purgeKV(ctx, tx, ns, ids); err != nil {
			return fail(err)
		}
	}
	for _, q := range []string{
		"DELETE FROM jobs WHERE " + mine,
		"DELETE FROM questions WHERE " + mine,
		"DELETE FROM ideas WHERE project_id = ?1",
		"DELETE FROM sessions WHERE project_id = ?1",
		"DELETE FROM projects WHERE id = ?1",
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return fail(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return nil
}

// purgeKV deletes the records of a namespace whose key or value contains one
// of the IDs as a word.
func purgeKV(ctx context.Context, tx *sql.Tx, ns string, ids map[string]bool) error {
	rows, err := tx.QueryContext(ctx, "SELECT key, value FROM kv WHERE ns = ?1", ns)
	if err != nil {
		return err
	}
	defer rows.Close()
	separates := func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}
	var gone []string
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return err
		}
		for _, text := range []string{key, string(value)} {
			if slices.ContainsFunc(strings.FieldsFunc(text, separates), func(w string) bool { return ids[w] }) {
				gone = append(gone, key)
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, key := range gone {
		if _, err := tx.ExecContext(ctx, "DELETE FROM kv WHERE ns = ?1 AND key = ?2", ns, key); err != nil {
			return err
		}
	}
	return nil
}

// wrapScan keeps sql.ErrNoRows recognisable for one() and adds context to
// everything else.
func wrapScan(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return fmt.Errorf("store: scan: %w", err)
}

// ---------------------------------------------------------------- accounts

func normUsage(u core.Usage) core.Usage {
	u.WindowResets = utc(u.WindowResets)
	u.WeeklyResets = utc(u.WeeklyResets)
	u.LimitedUntil = utc(u.LimitedUntil)
	u.WindowStarted = utc(u.WindowStarted)
	u.WindowNext = utc(u.WindowNext)
	u.LimitedAt = utc(u.LimitedAt)
	u.UpdatedAt = utc(u.UpdatedAt)
	u.Models = slices.Clone(u.Models) // the caller keeps its own
	for i := range u.Models {
		l := &u.Models[i]
		l.WindowResets, l.WeeklyResets = utc(l.WindowResets), utc(l.WeeklyResets)
		l.LimitedUntil, l.LimitedAt = utc(l.LimitedUntil), utc(l.LimitedAt)
	}
	return u
}

func (s *Store) PutAccount(ctx context.Context, a core.Account) error {
	var e encoder
	usage := e.json(normUsage(a.Usage))
	a.Info.CheckedAt = utc(a.Info.CheckedAt)
	info := e.json(a.Info)
	if math.IsNaN(a.SizeSet) || math.IsInf(a.SizeSet, 0) {
		return fmt.Errorf("store: put account: the size %v is no number to store", a.SizeSet)
	}
	if e.err != nil {
		return e.err
	}
	_, err := s.exec(ctx, s.putAccount, "put account",
		a.ID, string(a.Provider), a.Label, a.ConfigDir, boolInt(a.Disabled), usage, info, boolInt(a.KeepWindow), a.Headroom, boolInt(a.NeedsLogin), a.SizeSet)
	return err
}

func scanAccount(r scanner) (core.Account, error) {
	var a core.Account
	var provider, usage, info string
	if err := r.Scan(&a.ID, &provider, &a.Label, &a.ConfigDir, &a.Disabled, &usage, &info, &a.KeepWindow, &a.Headroom, &a.NeedsLogin, &a.SizeSet); err != nil {
		return a, wrapScan(err)
	}
	a.Provider = core.AgentKind(provider)
	if err := decJSON(usage, &a.Usage); err != nil {
		return a, err
	}
	return a, decJSON(info, &a.Info)
}

func (s *Store) GetAccount(ctx context.Context, id string) (core.Account, error) {
	return one(ctx, s.getAccount, scanAccount, "account", id)
}

func (s *Store) ListAccounts(ctx context.Context) ([]core.Account, error) {
	return collect(ctx, s.listAccounts, scanAccount)
}

// DeleteAccount returns core.ErrNotFound if the account does not exist.
func (s *Store) DeleteAccount(ctx context.Context, id string) error {
	return s.deleteByID(ctx, s.deleteAccount, "account", id)
}

func (s *Store) deleteByID(ctx context.Context, st *sql.Stmt, what, id string) error {
	res, err := s.exec(ctx, st, "delete "+what, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete %s: %w", what, err)
	}
	if n == 0 {
		return notFound(what, id)
	}
	return nil
}

// ---------------------------------------------------------------- sessions

func (s *Store) PutSession(ctx context.Context, x core.Session) error {
	var e encoder
	created, updated, limited := e.time(x.CreatedAt), e.time(x.UpdatedAt), e.time(x.LimitedUntil)
	if e.err != nil {
		return e.err
	}
	_, err := s.exec(ctx, s.putSession, "put session",
		x.ID, x.ProjectID, x.AccountID, string(x.Agent), x.Title, string(x.State), x.Branch, x.AgentRef, x.HandoffFrom, created, updated,
		x.CheckoutID, limited, x.Model, x.Effort, x.QueuedMessages, x.AccountWhy, string(x.Own))
	return err
}

func scanSession(r scanner) (core.Session, error) {
	var x core.Session
	var agent, state string
	var created, updated, limited sql.NullInt64
	if err := r.Scan(&x.ID, &x.ProjectID, &x.AccountID, &agent, &x.Title, &state, &x.Branch, &x.AgentRef, &x.HandoffFrom, &created, &updated,
		&x.CheckoutID, &limited, &x.Model, &x.Effort, &x.QueuedMessages, &x.AccountWhy, &x.Own); err != nil {
		return x, wrapScan(err)
	}
	x.LimitedUntil = decTime(limited)
	x.Agent = core.AgentKind(agent)
	x.State = core.SessionState(state)
	x.CreatedAt = decTime(created)
	x.UpdatedAt = decTime(updated)
	return x, nil
}

func (s *Store) GetSession(ctx context.Context, id string) (core.Session, error) {
	return one(ctx, s.getSession, scanSession, "session", id)
}

// ListSessions returns the sessions of a project ("" = all), newest first.
func (s *Store) ListSessions(ctx context.Context, projectID string) ([]core.Session, error) {
	if projectID == "" {
		return collect(ctx, s.listSessions, scanSession)
	}
	return collect(ctx, s.listSessionsByProject, scanSession, projectID)
}

// AppendEvent assigns the next Seq of the session (starting at 1) and stores
// the event. A zero Time is set to now. The session must exist; otherwise the
// error wraps core.ErrNotFound.
func (s *Store) AppendEvent(ctx context.Context, ev core.Event) (core.Event, error) {
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	ev.Time = ev.Time.UTC()
	var e encoder
	t := e.time(ev.Time)
	if e.err != nil {
		return core.Event{}, e.err
	}
	var data any
	if ev.Data != nil {
		data = []byte(ev.Data)
	}
	err := s.appendEvent.QueryRowContext(ctx, ev.SessionID, t, string(ev.Kind), data).Scan(&ev.Seq)
	if err != nil {
		if sqliteCode(err) == sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
			return core.Event{}, notFound("session", ev.SessionID)
		}
		return core.Event{}, fmt.Errorf("store: append event: %w", err)
	}
	return ev, nil
}

func scanEvent(r scanner) (core.Event, error) {
	var ev core.Event
	var t sql.NullInt64
	var kind string
	var data []byte
	if err := r.Scan(&ev.SessionID, &ev.Seq, &t, &kind, &data); err != nil {
		return ev, wrapScan(err)
	}
	ev.Time = decTime(t)
	ev.Kind = core.EventKind(kind)
	if data != nil {
		ev.Data = json.RawMessage(data)
	}
	return ev, nil
}

// ListEvents returns the session's events with Seq > after in Seq order, at
// most limit of them (DefaultLimit if limit <= 0, never more than MaxLimit).
func (s *Store) ListEvents(ctx context.Context, sessionID string, after int64, limit int) ([]core.Event, error) {
	limit = clampLimit(limit)
	evs, err := collect(ctx, s.listEvents, scanEvent, sessionID, after, limit)
	if err != nil {
		return nil, err
	}
	return s.withNewer(sessionID, after, limit, evs), nil
}

// TailEvents returns the last limit events of the session with Seq < before
// (before <= 0 = from the newest), in ascending Seq order. limit is clamped
// like ListEvents.
func (s *Store) TailEvents(ctx context.Context, sessionID string, before int64, limit int) ([]core.Event, error) {
	if before <= 0 {
		before = math.MaxInt64
	}
	limit = clampLimit(limit)
	evs, err := collect(ctx, s.tailEvents, scanEvent, sessionID, before, limit)
	if err != nil {
		return nil, err
	}
	return s.withOlder(sessionID, before, limit, evs), nil
}

// EventsOfKinds returns all events of the session that have one of the
// kinds, in Seq order. It has no limit: use it for kinds that are few.
func (s *Store) EventsOfKinds(ctx context.Context, sessionID string, kinds ...core.EventKind) ([]core.Event, error) {
	list, err := json.Marshal(kinds)
	if err != nil {
		return nil, err
	}
	evs, err := collect(ctx, s.kindEvents, scanEvent, sessionID, string(list))
	if err != nil {
		return nil, err
	}
	return s.ofKinds(sessionID, kinds, evs), nil
}

// DeleteSession removes the session and, by cascade, its events. It returns
// core.ErrNotFound if the session does not exist. Jobs, questions and ideas
// that mention the session are history and stay.
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	if err := s.deleteByID(ctx, s.deleteSession, "session", id); err != nil {
		return err
	}
	return s.dropArchive(ctx, id)
}

// PruneEvents deletes events of the given kinds whose Time is before
// olderThan and returns how many it deleted. The newest event of every
// session is kept regardless, so Seq keeps increasing. At least one kind is
// required: an empty list is far more likely a bug than a wish to drop every
// transcript. Deletion happens in batches; ctx is checked between them.
func (s *Store) PruneEvents(ctx context.Context, olderThan time.Time, kinds ...core.EventKind) (int64, error) {
	if len(kinds) == 0 {
		return 0, fmt.Errorf("store: prune events: %w: no event kinds given", core.ErrInvalid)
	}
	var e encoder
	cutoff := e.time(olderThan)
	ks := make([]string, len(kinds))
	for i, k := range kinds {
		ks[i] = string(k)
	}
	kj := e.json(ks)
	if e.err != nil {
		return 0, e.err
	}
	if cutoff == nil {
		return 0, nil // nothing is older than the zero time
	}
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		res, err := s.exec(ctx, s.pruneEvents, "prune events", kj, cutoff, pruneBatch)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("store: prune events: %w", err)
		}
		total += n
		if n < pruneBatch {
			return total, nil
		}
	}
}

// Vacuum returns free pages to the file system. Databases created by this
// package use incremental auto-vacuum, so this only moves free pages and is
// cheap. A database created before that (first-wave schema) is converted
// once with a full VACUUM, which rewrites the file and holds the writer while
// it runs. For file databases the WAL is then checkpointed and truncated.
func (s *Store) Vacuum(ctx context.Context) error {
	var mode int
	if err := s.w.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode); err != nil {
		return fmt.Errorf("store: vacuum: %w", err)
	}
	const incremental = 2
	if mode != incremental {
		if _, err := s.w.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL"); err != nil {
			return fmt.Errorf("store: vacuum: %w", err)
		}
		if _, err := s.w.ExecContext(ctx, "VACUUM"); err != nil {
			return fmt.Errorf("store: vacuum: %w", err)
		}
	} else if err := s.shrink(ctx); err != nil {
		return fmt.Errorf("store: vacuum: %w", err)
	}
	if s.r != s.w {
		// Readers holding an old snapshot can keep part of the WAL alive;
		// that makes the truncation partial, not an error.
		if err := drain(ctx, s.w, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			return fmt.Errorf("store: vacuum: checkpoint: %w", err)
		}
	}
	return nil
}

// Rewrite writes the whole database anew, so that nothing remains of what was
// deleted or replaced: SQLite leaves that in the unused parts of its pages.
// Nothing else can be written meanwhile, and it takes the space of the
// database once more.
func (s *Store) Rewrite(ctx context.Context) error {
	if _, err := s.w.ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("store: rewrite: %w", err)
	}
	return s.Vacuum(ctx)
}

// drain runs a statement and steps through all its result rows.
// incremental_vacuum frees one page per row, so Exec, which may stop at the
// first row, would leave most pages in place.
func drain(ctx context.Context, db *sql.DB, q string) error {
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

// ---------------------------------------------------------------- nodes

func (s *Store) PutNode(ctx context.Context, n core.Node) error {
	var e encoder
	n.Load.Time = utc(n.Load.Time)
	lastSeen, enrolled := e.time(n.LastSeen), e.time(n.EnrolledAt)
	caps, limits, load := e.json(n.Capabilities), e.json(n.Limits), e.json(n.Load)
	if e.err != nil {
		return e.err
	}
	_, err := s.exec(ctx, s.putNode, "put node",
		n.ID, n.Name, boolInt(n.Online), lastSeen, caps, limits, load, enrolled, n.HelperVersion)
	return err
}

func scanNode(r scanner) (core.Node, error) {
	var n core.Node
	var lastSeen, enrolled sql.NullInt64
	var caps, limits, load string
	if err := r.Scan(&n.ID, &n.Name, &n.Online, &lastSeen, &caps, &limits, &load, &enrolled, &n.HelperVersion); err != nil {
		return n, wrapScan(err)
	}
	n.LastSeen = decTime(lastSeen)
	n.EnrolledAt = decTime(enrolled)
	if err := decJSON(caps, &n.Capabilities); err != nil {
		return n, err
	}
	if err := decJSON(limits, &n.Limits); err != nil {
		return n, err
	}
	return n, decJSON(load, &n.Load)
}

func (s *Store) GetNode(ctx context.Context, id string) (core.Node, error) {
	return one(ctx, s.getNode, scanNode, "node", id)
}

// ListNodes returns all nodes ordered by name.
func (s *Store) ListNodes(ctx context.Context) ([]core.Node, error) {
	return collect(ctx, s.listNodes, scanNode)
}

// DeleteNode returns core.ErrNotFound if the node does not exist.
func (s *Store) DeleteNode(ctx context.Context, id string) error {
	return s.deleteByID(ctx, s.deleteNode, "node", id)
}

// ---------------------------------------------------------------- jobs

func (s *Store) PutJob(ctx context.Context, j core.Job) error {
	var e encoder
	created, ended := e.time(j.CreatedAt), e.time(j.EndedAt)
	argv := e.json(j.Argv)
	var exit any
	if j.Exit != nil {
		exit = e.json(j.Exit)
	}
	if e.err != nil {
		return e.err
	}
	_, err := s.exec(ctx, s.putJob, "put job",
		j.ID, j.NodeID, j.ProjectID, j.SessionID, argv, string(j.State), exit, created, ended, boolInt(j.Detach), j.Detail)
	return err
}

func scanJob(r scanner) (core.Job, error) {
	var j core.Job
	var argv, state string
	var exit sql.NullString
	var created, ended sql.NullInt64
	if err := r.Scan(&j.ID, &j.NodeID, &j.ProjectID, &j.SessionID, &argv, &state, &exit, &created, &ended, &j.Detach, &j.Detail); err != nil {
		return j, wrapScan(err)
	}
	j.State = core.JobState(state)
	j.CreatedAt = decTime(created)
	j.EndedAt = decTime(ended)
	if err := decJSON(argv, &j.Argv); err != nil {
		return j, err
	}
	if exit.Valid {
		j.Exit = new(proto.JobExit)
		if err := decJSON(exit.String, j.Exit); err != nil {
			return j, err
		}
	}
	return j, nil
}

func (s *Store) GetJob(ctx context.Context, id string) (core.Job, error) {
	return one(ctx, s.getJob, scanJob, "job", id)
}

// ListJobs returns the jobs of a session ("" = all), newest first, at most
// limit of them (limit <= 0 = all).
func (s *Store) ListJobs(ctx context.Context, sessionID string, limit int) ([]core.Job, error) {
	if limit <= 0 {
		limit = -1 // a negative LIMIT means none in SQLite
	}
	if sessionID == "" {
		return collect(ctx, s.listJobs, scanJob, limit)
	}
	return collect(ctx, s.listJobsBySession, scanJob, sessionID, limit)
}

// CountJobs returns how many jobs were started at or after since.
func (s *Store) CountJobs(ctx context.Context, since time.Time) (int, error) {
	t, err := encTime(since)
	if err != nil {
		return 0, err
	}
	var n int
	err = s.countJobs.QueryRowContext(ctx, t).Scan(&n)
	return n, err
}

// ---------------------------------------------------------------- questions

func (s *Store) PutQuestion(ctx context.Context, q core.Question) error {
	var e encoder
	asked, answered := e.time(q.AskedAt), e.time(q.AnsweredAt)
	opts := e.json(q.Options)
	images := ""
	if len(q.Images) > 0 {
		images = e.json(q.Images)
	}
	notes := ""
	if len(q.OptionNotes) > 0 {
		notes = e.json(q.OptionNotes)
	}
	if e.err != nil {
		return e.err
	}
	_, err := s.exec(ctx, s.putQuestion, "put question",
		q.ID, q.ProjectID, q.SessionID, q.Text, opts, q.Answer, boolInt(q.Answered), asked, answered, images, notes, q.Recommended, q.Details, q.AnsweredBy, q.For, q.PassedBy, q.PassNote)
	return err
}

func scanQuestion(r scanner) (core.Question, error) {
	var q core.Question
	var opts, images, notes string
	var asked, answered sql.NullInt64
	if err := r.Scan(&q.ID, &q.ProjectID, &q.SessionID, &q.Text, &opts, &q.Answer, &q.Answered, &asked, &answered, &images, &notes, &q.Recommended, &q.Details, &q.AnsweredBy, &q.For, &q.PassedBy, &q.PassNote); err != nil {
		return q, wrapScan(err)
	}
	q.AskedAt = decTime(asked)
	q.AnsweredAt = decTime(answered)
	if images != "" {
		if err := decJSON(images, &q.Images); err != nil {
			return q, err
		}
	}
	if notes != "" {
		if err := decJSON(notes, &q.OptionNotes); err != nil {
			return q, err
		}
	}
	return q, decJSON(opts, &q.Options)
}

func (s *Store) GetQuestion(ctx context.Context, id string) (core.Question, error) {
	return one(ctx, s.getQuestion, scanQuestion, "question", id)
}

// ListQuestions returns the questions of a project ("" = all). With openOnly
// it returns the unanswered ones oldest first (an inbox); otherwise all of
// them newest first (history).
func (s *Store) ListQuestions(ctx context.Context, projectID string, openOnly bool) ([]core.Question, error) {
	switch {
	case openOnly && projectID == "":
		return collect(ctx, s.listOpenQuestions, scanQuestion)
	case openOnly:
		return collect(ctx, s.listOpenQuestionsByProject, scanQuestion, projectID)
	case projectID == "":
		return collect(ctx, s.listQuestions, scanQuestion)
	default:
		return collect(ctx, s.listQuestionsByProject, scanQuestion, projectID)
	}
}

// ---------------------------------------------------------------- ideas

func (s *Store) PutIdea(ctx context.Context, i core.Idea) error {
	var e encoder
	created := e.time(i.CreatedAt)
	if e.err != nil {
		return e.err
	}
	files := ""
	if len(i.Files) > 0 {
		b, err := json.Marshal(i.Files)
		if err != nil {
			return fmt.Errorf("store: put idea: %w", err)
		}
		files = string(b)
	}
	after := ""
	if len(i.After) > 0 {
		b, err := json.Marshal(i.After)
		if err != nil {
			return fmt.Errorf("store: put idea: %w", err)
		}
		after = string(b)
	}
	_, err := s.exec(ctx, s.putIdea, "put idea",
		i.ID, i.ProjectID, i.Text, i.Source, created, i.SessionID, i.UserID, boolInt(i.Hold), boolInt(i.Auto), string(i.Priority), files, string(i.Done), after, i.Reason)
	return err
}

func scanIdea(r scanner) (core.Idea, error) {
	var i core.Idea
	var created sql.NullInt64
	var files, after string
	if err := r.Scan(&i.ID, &i.ProjectID, &i.Text, &i.Source, &created, &i.SessionID, &i.UserID, &i.Hold, &i.Auto, &i.Priority, &files, &i.Done, &after, &i.Reason); err != nil {
		return i, wrapScan(err)
	}
	if files != "" {
		if err := json.Unmarshal([]byte(files), &i.Files); err != nil {
			return i, fmt.Errorf("store: files of idea %s: %w", i.ID, err)
		}
	}
	if after != "" {
		if err := json.Unmarshal([]byte(after), &i.After); err != nil {
			return i, fmt.Errorf("store: what idea %s waits for: %w", i.ID, err)
		}
	}
	i.CreatedAt = decTime(created)
	return i, nil
}

func (s *Store) GetIdea(ctx context.Context, id string) (core.Idea, error) {
	return one(ctx, s.getIdea, scanIdea, "idea", id)
}

// DeleteIdea returns core.ErrNotFound if the idea does not exist.
func (s *Store) DeleteIdea(ctx context.Context, id string) error {
	return s.deleteByID(ctx, s.deleteIdea, "idea", id)
}

// ListIdeas returns the ideas of a project ("" = all projects, including
// unsorted ideas), highest priority first, then newest. unassignedOnly drops ideas already handed to
// a session.
func (s *Store) ListIdeas(ctx context.Context, projectID string, unassignedOnly bool) ([]core.Idea, error) {
	switch {
	case unassignedOnly && projectID == "":
		return collect(ctx, s.listUnassignedIdeas, scanIdea)
	case unassignedOnly:
		return collect(ctx, s.listUnassignedIdeasByProject, scanIdea, projectID)
	case projectID == "":
		return collect(ctx, s.listIdeas, scanIdea)
	default:
		return collect(ctx, s.listIdeasByProject, scanIdea, projectID)
	}
}

// ---------------------------------------------------------------- kv

func (s *Store) KVGet(ctx context.Context, ns, key string) ([]byte, error) {
	var v []byte
	err := s.kvGet.QueryRowContext(ctx, ns, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("kv "+ns+" key", key)
	}
	if err != nil {
		return nil, fmt.Errorf("store: kv get: %w", err)
	}
	if v == nil {
		v = []byte{}
	}
	return v, nil
}

func (s *Store) KVPut(ctx context.Context, ns, key string, value []byte) error {
	if value == nil {
		value = []byte{}
	}
	_, err := s.exec(ctx, s.kvPut, "kv put", ns, key, value)
	return err
}

// KVDelete is idempotent: deleting a missing key is not an error.
func (s *Store) KVDelete(ctx context.Context, ns, key string) error {
	_, err := s.exec(ctx, s.kvDelete, "kv delete", ns, key)
	return err
}

// KVList returns every key of the namespace; an empty namespace gives an
// empty, non-nil map.
func (s *Store) KVList(ctx context.Context, ns string) (map[string][]byte, error) {
	rows, err := s.kvList.QueryContext(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("store: kv list: %w", err)
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var k string
		var v []byte
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("store: kv list: %w", err)
		}
		if v == nil {
			v = []byte{}
		}
		out[k] = v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: kv list: %w", err)
	}
	return out, nil
}
