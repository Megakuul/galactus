package main

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// t turns the placeholders of the canned texts into what they stand for, so
// Markdown with code and terminal output with colours can be written as raw
// strings: § is a backtick, ␛ the escape character.
var t = strings.NewReplacer("§", "`", "␛", "\x1b").Replace

// numbered prefixes lines the way Claude Code's Read tool prints them.
func numbered(first int, text string) string {
	var b strings.Builder
	for i, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		fmt.Fprintf(&b, "%6d→%s\n", first+i, l)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// todos builds a TodoWrite input. states has one letter per item: c
// completed, i in progress, p pending.
func todos(states string, items ...[2]string) obj {
	names := map[byte]string{'c': "completed", 'i': "in_progress", 'p': "pending"}
	list := make([]obj, len(items))
	for i, it := range items {
		list[i] = obj{"content": it[0], "activeForm": it[1], "status": names[states[i]]}
	}
	return obj{"todos": list}
}

const todoResult = "Todos have been modified successfully. Ensure that you continue to use the todo list to track your progress. Please proceed with the current tasks if applicable"

const (
	jobTestFail = "job-orbit-test-1"
	jobTestPass = "job-orbit-test-2"
	jobDev      = "job-orbit-dev"
	previewDev  = "k3v9orbitnotes5d"
	depShowcase = "dep-orbit-staging-12"
)

var syncPlan = [][2]string{
	{"Read the store and the HTTP handlers", "Reading the store and the HTTP handlers"},
	{"Decide the database for the change log", "Deciding the database for the change log"},
	{"Add the change log and the sync endpoint", "Adding the change log and the sync endpoint"},
	{"Queue edits in the browser while offline", "Queueing edits in the browser while offline"},
	{"Run the tests on a node and fix what fails", "Running the tests on a node"},
	{"Preview, deploy to staging, open a pull request", "Shipping to staging"},
}

// showcaseClaude is a session that uses everything Claude Code can emit, in
// the order a real session would. The tests check that it keeps doing so.
func showcaseClaude(now time.Time) *script {
	b := newScript(core.AgentClaude, "showcase-claude")
	min := time.Minute

	// ------------------------------------------------------------ turn 1
	mock := uploadPath("showcase-claude", "mock.png")
	b.Note(core.SessionIdle, "file attached: "+mock, obj{"file": obj{"path": mock, "name": "mock.png", "size": 184211}})
	b.Wait(20 * time.Second)
	b.Turn(t(`Notes get lost when the laptop is offline: the editor says "saved" but after a reload the text is gone. I want proper offline support.

What I have in mind:

- edits made offline are kept in the browser and sent when the connection is back
- two devices editing the same note must not silently overwrite each other
- the sync status is visible in the editor (see the mock-up)

Constraints:

1. no new service to operate, the notes server stays a single binary
2. keep the REST API backwards compatible, the mobile app still uses §GET /api/notes§

Start by reading the code and tell me your plan before you change anything.

Attached files: /var/lib/galactus/sessions/showcase-claude/uploads/mock.png`))
	b.Raw(obj{"type": "system", "subtype": "init", "session_id": "5b0e0c1a-8f43-4d0c-9a51-2f6f0e1b7c11", "cwd": "/work", "model": "claude-opus-4-7", "permissionMode": "bypassPermissions",
		"tools": []string{"Task", "Bash", "Glob", "Grep", "Read", "Edit", "MultiEdit", "Write", "NotebookEdit", "WebFetch", "WebSearch", "TodoWrite"}})
	b.Think("The user reports data loss when offline and wants offline edits, conflict handling between devices and a visible sync status. Constraints: single binary, backwards compatible REST API.\n\nBefore planning I need to know how notes are stored and how the editor saves. Look at the mock-up first, then the store package and the save path in the frontend.")
	b.Say(t("I'll look at the mock-up and the code first, then come back with a plan before changing anything."))
	b.Call("Read", obj{"file_path": "/var/lib/galactus/sessions/showcase-claude/uploads/mock.png"}, []obj{{"type": "text", "text": "[image: 1180x720 PNG. An editor with a note open; in the toolbar a pill reading \"3 changes waiting\" next to a cloud icon with a slash]"}})
	b.Call("TodoWrite", todos("ippppp", syncPlan...), todoResult)
	b.Call("Glob", obj{"pattern": "**/*.go", "path": "/work"}, "/work/cmd/notesd/main.go\n/work/internal/api/notes.go\n/work/internal/api/notes_test.go\n/work/internal/api/router.go\n/work/internal/store/migrate.go\n/work/internal/store/notes.go\n/work/internal/store/notes_test.go\n/work/internal/store/store.go")
	b.Call("Grep", obj{"pattern": "UpdatedAt|updated_at", "path": "/work/internal", "glob": "*.go", "output_mode": "content", "-n": true},
		"/work/internal/store/notes.go:18:\tUpdatedAt time.Time `json:\"updated_at\"`\n/work/internal/store/notes.go:61:\t\t`UPDATE notes SET title = ?, body = ?, updated_at = ? WHERE id = ?`,\n/work/internal/store/notes.go:62:\t\tn.Title, n.Body, n.UpdatedAt, n.ID)\n/work/internal/api/notes.go:74:\tn.UpdatedAt = time.Now().UTC()\n/work/internal/store/migrate.go:22:\t\tupdated_at TIMESTAMP NOT NULL")
	b.Call("Read", obj{"file_path": "/work/internal/store/notes.go", "offset": 10, "limit": 28}, numbered(10, t(`// Note is one note of one user.
type Note struct {
	ID        string    §json:"id"§
	Owner     string    §json:"owner"§
	Title     string    §json:"title"§
	Body      string    §json:"body"§
	CreatedAt time.Time §json:"created_at"§
	UpdatedAt time.Time §json:"updated_at"§
}

// Notes lists the notes of owner, newest first.
func (s *Store) Notes(ctx context.Context, owner string) ([]Note, error) {
	rows, err := s.db.QueryContext(ctx,
		§SELECT id, owner, title, body, created_at, updated_at FROM notes WHERE owner = ? ORDER BY updated_at DESC§, owner)
	if err != nil {
		return nil, fmt.Errorf("list notes: %w", err)
	}
	defer rows.Close()
	var out []Note
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.ID, &n.Owner, &n.Title, &n.Body, &n.CreatedAt, &n.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}`)))

	// A sub-agent explores the frontend.
	task := b.Use("Task", obj{"description": "Find how the editor saves", "subagent_type": "Explore",
		"prompt": "In /work/web/src find how the note editor saves: which function sends the request, what happens when fetch fails, and whether anything is kept in localStorage or IndexedDB. Report file paths with line numbers. Do not change files."})
	b.Sub(task, func() {
		b.Think("Start from the fetch calls, then follow the caller into the editor component.")
		b.Say("I'll search for the save path in the frontend.")
		b.Call("Grep", obj{"pattern": "fetch\\(", "path": "/work/web/src", "glob": "*.ts", "output_mode": "content", "-n": true},
			"/work/web/src/api.ts:14:  const res = await fetch(BASE + path, { ...init, headers });\n/work/web/src/api.ts:41:export const saveNote = (n: Note) => request<Note>(`/api/notes/${n.id}`, { method: 'PUT', body: JSON.stringify(n) });")
		b.Call("Read", obj{"file_path": "/work/web/src/editor.ts", "offset": 52, "limit": 14}, claudeText(numbered(52, t(`  private async save(): Promise<void> {
    this.status.textContent = 'Saving…';
    try {
      this.note = await saveNote({ ...this.note, body: this.area.value });
    } catch {
      // TODO: tell the user
    }
    this.status.textContent = 'Saved';
  }

  private onInput = debounce(() => void this.save(), 800);
}`))))
		b.Call("Grep", obj{"pattern": "localStorage|indexedDB|serviceWorker", "path": "/work/web/src", "output_mode": "files_with_matches"}, "No files found")
		id := b.Shell("wc -l web/src/*.ts && git log --oneline -3 -- web/src/editor.ts", "Size of the frontend and recent changes to the editor")
		b.Result(id, "   58 web/src/api.ts\n   71 web/src/editor.ts\n  133 web/src/list.ts\n   44 web/src/main.ts\n  306 total\n9c1d2aa editor: debounce saves\n41be07f editor: show status\n1a0f3d2 initial frontend")
		b.Say("Found it: the failure is swallowed and the status says \"Saved\" either way.")
	})
	b.Wait(2*time.Second).Result(task, claudeText(t("The editor saves through §saveNote§ in §web/src/api.ts:41§ (a plain §PUT /api/notes/{id}§).\n\n- §web/src/editor.ts:52-60§: §save()§ catches every error and then sets the status to \"Saved\" regardless, which is the reported data loss.\n- Nothing is kept locally: no §localStorage§, §indexedDB§ or service worker anywhere in §web/src§.\n- Saves are debounced by 800 ms (§editor.ts:62§).")))

	b.Sh("galactus nodes", "Which machines can run builds and tests", `NAME      STATE           PLATFORM       CPU                               CORES free/max  MEMORY free/max  GPU                                     FEATURES              LOAD
atlas     online          linux/amd64    AMD Ryzen 9 7950X 16c/32t avx512f 19.5/24         71G/96G          GeForce RTX 4090 24G cuda,opengl,vulkan container,nix,kvm,x11 2 jobs
callisto  offline 3d      linux/amd64    Intel Core i5-8500 6c/6t avx2     -/3             -/8G             -                                       container             -
europa    online,battery  darwin/arm64   Apple M4 Pro 14c/14t neon         7/7             24G/24G          Apple M4 Pro GPU 48G igpu metal         nix,quartz            idle
io-win    paused          windows/amd64 vm AMD Ryzen 9 7950X (virtual) 8c/8t -/4           -/8G             -                                       win32                 -
titan     online          linux/arm64    Ampere Altra 4c/4t neon           4/4             7.1G/8G          -                                       container,nix         idle
`)
	b.Usage(claudeRateUsage(0.31, 0.40, now.Add(3*time.Hour)))
	b.Call("WebSearch", obj{"query": "SQLite change log table last-write-wins vs revision conflict detection offline sync 2026"},
		t("Web search results for query: \"SQLite change log table last-write-wins vs revision conflict detection offline sync 2026\"\n\nLinks: [{\"title\":\"Offline-first sync: revisions beat timestamps\",\"url\":\"https://example.org/blog/offline-revisions\"},{\"title\":\"SQLite as an application server database\",\"url\":\"https://sqlite.org/whentouse.html\"},{\"title\":\"Designing data-intensive sync protocols\",\"url\":\"https://example.org/sync-protocols\"}]\n\nTimestamps from client clocks are unreliable for ordering edits. The common approach is a per-note integer revision: the client sends the revision it edited, and the server rejects the write with 409 when the stored revision is newer."))
	b.Call("WebFetch", obj{"url": "https://sqlite.org/whentouse.html", "prompt": "Is SQLite suitable for a single-binary web service with a few concurrent writers? Quote the relevant guidance."},
		"SQLite works well as the database engine for low to medium traffic websites. The guidance says: \"SQLite will normally work fine as the database backend to a website\" as long as writes are not heavily concurrent; with WAL mode, readers do not block the writer. The page recommends a client/server database when many writers on different machines need the same database at once.")
	ask := b.Shell(`galactus ask --option "Postgres" --option "SQLite" "Which database should the notes service use?"`, "Ask the user which database to build on")
	b.Hook(func(s *server, sid string, at time.Time) {
		s.questions["q-orbit-db"] = &core.Question{ID: "q-orbit-db", ProjectID: "orbit-notes", SessionID: sid,
			Text: "Which database should the notes service use?", Options: []string{"Postgres", "SQLite"}, AskedAt: at.UTC(),
			Answered: true, Answer: "SQLite", AnsweredAt: at.Add(4 * min).UTC()}
	})
	b.State(core.SessionWaiting, "the agent asked a question and waits for the answer")
	b.Wait(4*min).Result(ask, "galactus: asked the user (question q-orbit-db); waiting for the answer. If you stop waiting, the question stays open: galactus answer q-orbit-db\nSQLite\n")
	b.State(core.SessionRunning, "the question was answered")
	b.Call("TodoWrite", todos("ccippp", syncPlan...), todoResult)
	b.Say(t(`## Plan

The data loss has one cause: §editor.ts§ swallows a failed save and still says *Saved*. Fixing only that would stop the lie but not give you offline editing, so here is the whole plan.

### Server

1. Every note gets an integer **revision**. A §PUT§ carries the revision the client edited.
2. If the stored revision is newer, the server answers §409 Conflict§ with the current note instead of overwriting it.
3. A new endpoint §POST /api/sync§ takes a batch of queued edits and returns what changed since the client's cursor.

### Browser

- Edits go to an **outbox** in IndexedDB first, then to the server.
- The toolbar shows the state from your mock-up: *Saved*, *3 changes waiting*, *Conflict*.

| Concern | Decision | Why |
|:--|:--|:--|
| Database | SQLite (your answer) | single binary, WAL is enough for one writer |
| Ordering | revision per note | client clocks cannot be trusted |
| Old clients | §GET /api/notes§ unchanged | the mobile app keeps working |

> The mobile app sends no revision. Its writes are accepted as "edited the latest revision", which is today's behaviour.

Say **go** and I'll implement it in this order: server, browser, tests on §atlas§.`))
	b.Usage(claudeResultUsage(412000, 14, 0.4871, 9120, 2210))
	b.State(core.SessionIdle, "")

	// ------------------------------------------------------------ turn 2
	b.Wait(11 * min).Turn("go. Use a 409 with the server's note in the body like you said, and keep the mobile app working.")
	b.Raw(obj{"type": "system", "subtype": "status", "status": "compacting"})
	b.Think("Implement the server side first: migration for the revision column and a changes table, store methods, the sync handler. Then the browser outbox.")
	b.Call("TodoWrite", todos("ccippp", syncPlan...), todoResult)
	b.Call("Write", obj{"file_path": "/work/internal/sync/sync.go", "content": t(`// Package sync applies batches of offline edits and reports what changed.
package sync

import (
	"context"
	"errors"

	"orbit/notes/internal/store"
)

// Edit is one queued change from a client.
type Edit struct {
	NoteID   string §json:"note_id"§
	Revision int64  §json:"revision"§ // the revision the client edited
	Title    string §json:"title"§
	Body     string §json:"body"§
}

// Result tells the client what happened to one edit.
type Result struct {
	NoteID   string      §json:"note_id"§
	Applied  bool        §json:"applied"§
	Conflict *store.Note §json:"conflict,omitempty"§
}

// Apply writes the edits in order. An edit against an old revision is not
// applied; the stored note is returned so the client can show both.
func Apply(ctx context.Context, st *store.Store, owner string, edits []Edit) ([]Result, error) {
	out := make([]Result, 0, len(edits))
	for _, e := range edits {
		n, err := st.UpdateIfRevision(ctx, owner, e.NoteID, e.Revision, e.Title, e.Body)
		switch {
		case errors.Is(err, store.ErrStale):
			out = append(out, Result{NoteID: e.NoteID, Conflict: &n})
		case err != nil:
			return nil, err
		default:
			out = append(out, Result{NoteID: e.NoteID, Applied: true})
		}
	}
	return out, nil
}
`)}, "File created successfully at: /work/internal/sync/sync.go")
	b.Call("Edit", obj{"file_path": "/work/internal/store/notes.go",
		"old_string": t("func (s *Store) Update(ctx context.Context, n Note) error {\n\t_, err := s.db.ExecContext(ctx,\n\t\t§UPDATE notes SET title = ?, body = ?, updated_at = ? WHERE id = ?§,\n\t\tn.Title, n.Body, n.UpdatedAt, n.ID)\n\treturn err\n}"),
		"new_string": t("// ErrStale: the note changed since the revision the caller edited.\nvar ErrStale = errors.New(\"stale revision\")\n\n// UpdateIfRevision writes the note only if rev is its current revision and\n// returns the stored note either way.\nfunc (s *Store) UpdateIfRevision(ctx context.Context, owner, id string, rev int64, title, body string) (Note, error) {\n\tres, err := s.db.ExecContext(ctx,\n\t\t§UPDATE notes SET title = ?, body = ?, updated_at = ?, revision = revision + 1\n\t\t WHERE id = ? AND owner = ? AND revision = ?§,\n\t\ttitle, body, time.Now().UTC(), id, owner, rev)\n\tif err != nil {\n\t\treturn Note{}, fmt.Errorf(\"update note: %w\", err)\n\t}\n\tn, err := s.Note(ctx, owner, id)\n\tif err != nil {\n\t\treturn Note{}, err\n\t}\n\tif changed, _ := res.RowsAffected(); changed == 0 {\n\t\treturn n, ErrStale\n\t}\n\treturn n, nil\n}")},
		t("The file /work/internal/store/notes.go has been updated. Here's the result of running §cat -n§ on a snippet of the edited file:\n")+numbered(56, "// ErrStale: the note changed since the revision the caller edited.\nvar ErrStale = errors.New(\"stale revision\")\n\n// UpdateIfRevision writes the note only if rev is its current revision and\n// returns the stored note either way."))
	b.Call("MultiEdit", obj{"file_path": "/work/internal/store/migrate.go", "edits": []obj{
		{"old_string": "\t\tupdated_at TIMESTAMP NOT NULL", "new_string": "\t\tupdated_at TIMESTAMP NOT NULL,\n\t\trevision   INTEGER NOT NULL DEFAULT 1"},
		{"old_string": "const schemaVersion = 3", "new_string": "const schemaVersion = 4"},
		{"old_string": "\t3: migrateOwners,\n}", "new_string": "\t3: migrateOwners,\n\t4: func(tx *sql.Tx) error {\n\t\t_, err := tx.Exec(`ALTER TABLE notes ADD COLUMN revision INTEGER NOT NULL DEFAULT 1`)\n\t\treturn err\n\t},\n}"},
	}}, "Applied 3 edits to /work/internal/store/migrate.go:\n1. Replaced \"\t\tupdated_at TIMESTAMP NOT NULL\" with \"\t\tupdated_at TIMESTAMP NOT NULL,\n\t\trevision   INTEGER...\"\n2. Replaced \"const schemaVersion = 3\" with \"const schemaVersion = 4\"\n3. Replaced \"\t3: migrateOwners,\n}\" with \"\t3: migrateOwners,\n\t4: func(tx *sql.Tx) error {\n...\"")
	build := b.Shell("go build ./... 2>&1", "Build everything")
	b.Wait(2600*time.Millisecond).Fail(build, t("# orbit/notes/internal/api\n␛[1minternal/api/notes.go:76:17:␛[0m ␛[1;31merror:␛[0m s.store.Update undefined (type *store.Store has no field or method Update)\n␛[1minternal/api/notes.go:81:3:␛[0m ␛[1;31merror:␛[0m declared and not used: prev\n␛[38;5;244m   79 |␛[0m \tprev, err := s.store.Note(r.Context(), owner, id)\n␛[38;5;244m      |␛[0m \t␛[31m^~~~␛[0m\n␛[1;32mnote:␛[0m 2 errors in 1 package\n\nExit status 1"))
	b.Warn("API request failed (overloaded), retrying (attempt 1 of 10)")
	b.Say(t("The handler still calls the old §Update§. I'll switch it to §UpdateIfRevision§ and answer §409§ with the stored note."))
	b.Call("Edit", obj{"file_path": "/work/internal/api/notes.go",
		"old_string": "\tprev, err := s.store.Note(r.Context(), owner, id)\n\tif err != nil {\n\t\twriteErr(w, err)\n\t\treturn\n\t}\n\tn.UpdatedAt = time.Now().UTC()\n\tif err := s.store.Update(r.Context(), n); err != nil {\n\t\twriteErr(w, err)\n\t\treturn\n\t}\n\twriteJSON(w, http.StatusOK, n)",
		"new_string": "\t// Old clients send no revision: treat that as \"edited the latest\".\n\tif in.Revision == 0 {\n\t\tcur, err := s.store.Note(r.Context(), owner, id)\n\t\tif err != nil {\n\t\t\twriteErr(w, err)\n\t\t\treturn\n\t\t}\n\t\tin.Revision = cur.Revision\n\t}\n\tn, err := s.store.UpdateIfRevision(r.Context(), owner, id, in.Revision, in.Title, in.Body)\n\tif errors.Is(err, store.ErrStale) {\n\t\twriteJSON(w, http.StatusConflict, n)\n\t\treturn\n\t}\n\tif err != nil {\n\t\twriteErr(w, err)\n\t\treturn\n\t}\n\twriteJSON(w, http.StatusOK, n)"},
		"The file /work/internal/api/notes.go has been updated.")
	b.Sh("go build ./... && go vet ./...", "Build and vet", "")
	b.Call("TodoWrite", todos("cccipp", syncPlan...), todoResult)
	b.Call("Write", obj{"file_path": "/work/web/src/outbox.ts", "content": t(`import { openDB } from './idb';
import { sync, type Edit, type Note } from './api';

export type SyncState = { kind: 'saved' } | { kind: 'waiting'; count: number } | { kind: 'conflict'; theirs: Note };

const listeners = new Set<(s: SyncState) => void>();
export const onSyncState = (f: (s: SyncState) => void) => (listeners.add(f), () => listeners.delete(f));
const emit = (s: SyncState) => listeners.forEach((f) => f(s));

/** Queues an edit; the newest edit of a note replaces an older queued one. */
export async function enqueue(edit: Edit): Promise<void> {
  const db = await openDB();
  await db.put('outbox', edit, edit.note_id);
  emit({ kind: 'waiting', count: await db.count('outbox') });
  void flush();
}

/** Sends what is queued. Safe to call often: it does nothing while offline. */
export async function flush(): Promise<void> {
  if (!navigator.onLine) return;
  const db = await openDB();
  const edits = await db.getAll<Edit>('outbox');
  if (edits.length === 0) return emit({ kind: 'saved' });
  for (const r of await sync(edits)) {
    if (r.conflict) emit({ kind: 'conflict', theirs: r.conflict });
    else await db.delete('outbox', r.note_id);
  }
  const left = await db.count('outbox');
  emit(left ? { kind: 'waiting', count: left } : { kind: 'saved' });
}

window.addEventListener('online', () => void flush());
`)}, "File created successfully at: /work/web/src/outbox.ts")
	b.Call("Edit", obj{"file_path": "/work/web/src/editor.css",
		"old_string": ".status {\n  color: var(--muted);\n  font-size: 0.8rem;\n}",
		"new_string": ".status {\n  display: inline-flex;\n  align-items: center;\n  gap: 0.35rem;\n  padding: 0.15rem 0.6rem;\n  border-radius: 999px;\n  color: var(--muted);\n  font-size: 0.8rem;\n}\n\n.status[data-kind='waiting'] {\n  background: color-mix(in oklab, var(--warn) 18%, transparent);\n  color: var(--warn-text);\n}\n\n.status[data-kind='conflict'] {\n  background: color-mix(in oklab, var(--danger) 18%, transparent);\n  color: var(--danger-text);\n  font-weight: 600;\n}"},
		"The file /work/web/src/editor.css has been updated.")
	b.Call("TodoWrite", todos("ccccip", syncPlan...), todoResult)

	b.Run(runSpec{jobID: jobTestFail, command: "galactus run --os linux --gpu -- go test ./...", desc: "Run the Go tests on a Linux node",
		argv: []string{"go", "test", "./..."}, node: "atlas", exit: 1, wall: 41200 * time.Millisecond,
		output: t(`ok  	orbit/notes/internal/api	0.412s
--- FAIL: TestApplyConflict (0.01s)
    sync_test.go:48: second edit: got applied=true, want a conflict
    sync_test.go:52: stored body = "from the phone", want "from the laptop"
--- FAIL: TestApplyKeepsOrder (0.00s)
    sync_test.go:71: results[1].NoteID = "n2", want "n1"
FAIL
FAIL	orbit/notes/internal/sync	0.031s
ok  	orbit/notes/internal/store	0.287s
?   	orbit/notes/cmd/notesd	[no test files]
FAIL
`)})
	b.Think("Two failures in internal/sync. The conflict test: both edits carry revision 1, the first is applied and bumps to 2, so the second must be stale. It was applied, so the WHERE clause is not comparing the revision... I pass rev after owner but the query has id, owner, revision. Order is right. Look at the test: it builds the edits with Revision: 0. So the zero value hits the \"old client\" path? No, that path is in the HTTP handler. In Apply, revision 0 never matches... unless the migration default made rows revision 0. Check the test fixture.")
	b.Call("Read", obj{"file_path": "/work/internal/sync/sync_test.go", "offset": 30, "limit": 12}, numbered(30, "func seed(t *testing.T, st *store.Store) {\n\tt.Helper()\n\t// The fixture inserts with explicit columns and predates revisions.\n\tif _, err := st.DB().Exec(`INSERT INTO notes (id, owner, title, body, created_at, updated_at, revision)\n\t\tVALUES ('n1', 'ada', 'Groceries', '', ?, ?, 0), ('n2', 'ada', 'Ideas', '', ?, ?, 0)`,\n\t\tnow, now, now, now); err != nil {\n\t\tt.Fatal(err)\n\t}\n}"))
	b.Say(t("The fixture seeds notes with §revision = 0§, which a real note never has, and my §Apply§ also loses the order when it skips a conflict. Both are quick to fix:\n\n§§§diff\n--- a/internal/sync/sync.go\n+++ b/internal/sync/sync.go\n@@ -31,7 +31,9 @@ func Apply(ctx context.Context, st *store.Store, owner string, edits []Edit) ([]\n \tfor _, e := range edits {\n \t\tn, err := st.UpdateIfRevision(ctx, owner, e.NoteID, e.Revision, e.Title, e.Body)\n \t\tswitch {\n-\t\tcase errors.Is(err, store.ErrStale):\n+\t\tcase errors.Is(err, store.ErrStale), e.Revision < 1:\n+\t\t\t// Revision 0 is \"unknown\": never apply it blindly in a batch.\n \t\t\tout = append(out, Result{NoteID: e.NoteID, Conflict: &n})\n§§§"))
	b.Call("Edit", obj{"file_path": "/work/internal/sync/sync.go", "old_string": "\t\tcase errors.Is(err, store.ErrStale):", "new_string": "\t\tcase errors.Is(err, store.ErrStale), e.Revision < 1:\n\t\t\t// Revision 0 is \"unknown\": never apply it blindly in a batch.", "replace_all": false},
		"The file /work/internal/sync/sync.go has been updated.")
	b.Call("Edit", obj{"file_path": "/work/internal/sync/sync_test.go", "old_string": "VALUES ('n1', 'ada', 'Groceries', '', ?, ?, 0), ('n2', 'ada', 'Ideas', '', ?, ?, 0)`,", "new_string": "VALUES ('n1', 'ada', 'Groceries', '', ?, ?, 1), ('n2', 'ada', 'Ideas', '', ?, ?, 1)`,"},
		"The file /work/internal/sync/sync_test.go has been updated.")
	b.Run(runSpec{jobID: jobTestPass, command: "galactus run --os linux --gpu -- go test ./...", desc: "Run the Go tests again",
		argv: []string{"go", "test", "./..."}, node: "atlas", exit: 0, wall: 38700 * time.Millisecond,
		output: "ok  \torbit/notes/internal/api\t0.398s\nok  \torbit/notes/internal/sync\t0.029s\nok  \torbit/notes/internal/store\t0.291s\n?   \torbit/notes/cmd/notesd\t[no test files]\n"})

	// Two sub-agents in parallel; their events interleave.
	ta := b.Use("Task", obj{"description": "Review the migration", "subagent_type": "general-purpose",
		"prompt": "Review /work/internal/store/migrate.go for the new migration 4. Does it run on a database that already has rows? Is it safe to run twice? Answer in a few sentences."})
	tb := b.Use("Task", obj{"description": "Check the mobile API contract", "subagent_type": "Explore",
		"prompt": "Check that GET /api/notes and PUT /api/notes/{id} in /work/internal/api still accept the request bodies documented in /work/docs/api.md. List any field that became required."})
	var a1, a2, b1, b2 string
	b.Sub(ta, func() { a1 = b.Use("Read", obj{"file_path": "/work/internal/store/migrate.go"}) })
	b.Sub(tb, func() {
		b1 = b.Use("Grep", obj{"pattern": "revision", "path": "/work/docs/api.md", "output_mode": "content", "-n": true})
	})
	b.Sub(tb, func() { b.Result(b1, "No matches found") })
	b.Sub(ta, func() {
		b.Result(a1, claudeText(numbered(1, "package store\n\nimport \"database/sql\"\n\nconst schemaVersion = 4\n\nvar migrations = map[int]func(*sql.Tx) error{\n\t1: migrateInit,\n\t2: migrateIndexes,\n\t3: migrateOwners,\n\t4: func(tx *sql.Tx) error {\n\t\t_, err := tx.Exec(`ALTER TABLE notes ADD COLUMN revision INTEGER NOT NULL DEFAULT 1`)\n\t\treturn err\n\t},\n}")))
	})
	b.Sub(tb, func() { b2 = b.Use("Read", obj{"file_path": "/work/internal/api/notes.go", "offset": 60, "limit": 30}) })
	b.Sub(ta, func() {
		a2 = b.Shell("sqlite3 /tmp/m.db 'CREATE TABLE notes(id TEXT); INSERT INTO notes VALUES (1); ALTER TABLE notes ADD COLUMN revision INTEGER NOT NULL DEFAULT 1; SELECT * FROM notes;'", "Try the ALTER on a table with rows")
	})
	b.Sub(tb, func() {
		b.Result(b2, claudeText(numbered(60, "func (s *Server) putNote(w http.ResponseWriter, r *http.Request) {\n\tvar in struct {\n\t\tTitle    string `json:\"title\"`\n\t\tBody     string `json:\"body\"`\n\t\tRevision int64  `json:\"revision\"` // optional: old clients omit it\n\t}")))
	})
	b.Sub(ta, func() { b.Result(a2, "1|1") })
	b.Sub(tb, func() { b.Say("The handler treats a missing revision as the latest one, so nothing became required.") })
	b.Result(tb, claudeText(t("No field became required. §PUT /api/notes/{id}§ reads §revision§ as optional (§internal/api/notes.go:64§) and §GET /api/notes§ only gained a field in the response. §docs/api.md§ does not mention §revision§ yet; it should.")))
	b.Wait(1800*time.Millisecond).Result(ta, claudeText("Migration 4 is safe on a database with rows: SQLite fills the new column with the default 1 (verified on a scratch database). It is not idempotent by itself, a second ALTER fails with \"duplicate column name\", but the migration runner records schemaVersion and never runs a step twice."))

	b.Call("TodoWrite", todos("cccccp", syncPlan...), todoResult)
	b.Say(t(`## Done: offline edits and conflict detection

Both sub-agents agree with the tests: the migration is safe on existing data and the mobile app's requests still work.

### What changed

- **Server**
  - §internal/store§: notes have a §revision§; §UpdateIfRevision§ writes only when the caller edited the current one
    - migration 4 adds the column with default *1*
    - §ErrStale§ tells the handler to answer §409§
  - §internal/sync§: §Apply§ takes a batch and reports per edit whether it was applied
  - §PUT /api/notes/{id}§: §409 Conflict§ with the stored note in the body
- **Browser**
  - §web/src/outbox.ts§: an IndexedDB outbox, flushed when the browser comes back online
  - the status pill from the mock-up (*Saved*, *n changes waiting*, *Conflict*)

### How a conflict looks on the wire

§§§bash
curl -i -X PUT https://notes.example.org/api/notes/n1 \
  -H 'Content-Type: application/json' \
  -d '{"title":"Groceries","body":"from the laptop","revision":1}'
§§§

§§§json
{
  "id": "n1",
  "title": "Groceries",
  "body": "from the phone",
  "revision": 2,
  "updated_at": "2026-12-21T09:14:03Z"
}
§§§

The client keeps the edit in the outbox and shows both versions:

§§§typescript
for (const r of await sync(edits)) {
  if (r.conflict) emit({ kind: 'conflict', theirs: r.conflict });
  else await db.delete('outbox', r.note_id);
}
§§§

### Server side, the whole rule

§§§go
res, err := s.db.ExecContext(ctx,
	§UPDATE notes SET title = ?, body = ?, updated_at = ?, revision = revision + 1 WHERE id = ? AND owner = ? AND revision = ?§, title, body, time.Now().UTC(), id, owner, rev) // one statement, so two devices cannot both win even when their requests arrive in the same millisecond
if changed, _ := res.RowsAffected(); changed == 0 {
	return n, ErrStale
}
§§§

### If you deploy it yourself

The service needs nothing new. For reference, the module option that turns on WAL:

§§§nix
services.orbit-notes = {
  enable = true;
  database.path = "/var/lib/orbit-notes/notes.db";
  database.journalMode = "wal"; # readers no longer block the writer
};
§§§

And a one-off script to see how many notes were edited from two devices in the last week, should you want numbers before shipping:

§§§python
import sqlite3

db = sqlite3.connect("/var/lib/orbit-notes/notes.db")
rows = db.execute(
    "SELECT owner, count(*) FROM notes WHERE revision > 5 AND updated_at > date('now', '-7 day') GROUP BY owner"
).fetchall()
for owner, n in sorted(rows, key=lambda r: -r[1]):
    print(f"{owner:20} {n}")
§§§

### Not done yet

1. The conflict view only shows *their* version; a side-by-side merge is a separate piece of work.
2. §docs/api.md§ does not describe §revision§ and §POST /api/sync§ yet.
3. Nothing is deployed. See [the staging target](https://staging.notes.example.org) once you say so.

*Tests:* §go test ./...§ passes on §atlas§ (job §` + jobTestPass + `§).`))
	b.Synthetic("Stop hook feedback:\nBefore you stop: this turn changed files in the repository, but the project memory was not updated. Update docs/STATUS.md (and docs/DECISIONS.md if a decision was made), then stop.")
	b.Call("Edit", obj{"file_path": "/work/docs/DECISIONS.md", "old_string": "| D6 | Vite, no framework | The UI is three screens |",
		"new_string": "| D6 | Vite, no framework | The UI is three screens |\n| D7 | SQLite stays; conflicts by per-note revision | Single binary; client clocks cannot order edits |"},
		"The file /work/docs/DECISIONS.md has been updated.")
	b.Say(t("Memory updated: §docs/DECISIONS.md§ has **D7** (revisions instead of timestamps) and §docs/STATUS.md§ lists offline sync as implemented, not deployed."))
	b.Usage(claudeRateUsage(0.37, 0.42, now.Add(3*time.Hour)))
	b.Usage(claudeResultUsage(1284000, 41, 2.1873, 31840, 11920))
	b.State(core.SessionIdle, "")

	// ------------------------------------------------------------ turn 3
	b.Wait(23 * min).Turn("Nice. Start the dev server so I can try it on my phone, and send me a screenshot of the conflict state.")
	b.Run(runSpec{jobID: jobDev, command: "JOB=$(galactus run --detach -- npm run dev) && echo $JOB", desc: "Start the dev server on a node",
		argv: []string{"npm", "run", "dev"}, node: "atlas", detach: true,
		output: t("\n> orbit-notes-web@0.9.2 dev\n> vite --host 0.0.0.0\n\n\n  ␛[32m␛[1mVITE␛[22m v7.3.1␛[39m  ␛[2mready in␛[22m ␛[1m412␛[22m ms\n\n  ␛[32m➜␛[39m  ␛[1mLocal␛[22m:   ␛[36mhttp://localhost:␛[1m5173␛[22m/␛[39m\n  ␛[32m➜␛[39m  ␛[1mNetwork␛[22m: ␛[36mhttp://10.0.2.100:␛[1m5173␛[22m/␛[39m\n")})
	b.Hook(func(s *server, _ string, _ time.Time) {
		s.chatty[jobDev] = func(n int) string {
			files := []string{"src/editor.ts", "src/outbox.ts", "src/editor.css", "src/list.ts"}
			return fmt.Sprintf("\x1b[2m%s\x1b[22m \x1b[36m\x1b[1m[vite]\x1b[22m\x1b[39m \x1b[32mhmr update\x1b[39m \x1b[2m/%s\x1b[22m\n", time.Now().Format("3:04:05 PM"), files[n%len(files)])
		}
	})
	pv := b.Shell("galactus preview --port 5173 --job "+jobDev, "Expose the dev server")
	b.Hook(func(s *server, sid string, at time.Time) {
		s.previews[previewDev] = &core.Preview{ID: previewDev, ProjectID: "orbit-notes", SessionID: sid, NodeID: "atlas", JobID: jobDev,
			Port: 5173, URL: "https://" + previewDev + "." + previewDomain, CreatedAt: at.UTC()}
	})
	b.Result(pv, "https://"+previewDev+"."+previewDomain+"\n")
	b.Sh("galactus logs "+jobDev+" -f | head -n 12", "Check that vite is up", t("\n> orbit-notes-web@0.9.2 dev\n> vite --host 0.0.0.0\n\n\n  ␛[32m␛[1mVITE␛[22m v7.3.1␛[39m  ␛[2mready in␛[22m ␛[1m412␛[22m ms\n\n  ␛[32m➜␛[39m  ␛[1mLocal␛[22m:   ␛[36mhttp://localhost:␛[1m5173␛[22m/␛[39m\n  ␛[32m➜␛[39m  ␛[1mNetwork␛[22m: ␛[36mhttp://10.0.2.100:␛[1m5173␛[22m/␛[39m\n"))
	var long strings.Builder
	long.WriteString("\n> orbit-notes-web@0.9.2 test\n> vitest run --reporter verbose\n\n \x1b[1m\x1b[7m\x1b[36m RUN \x1b[39m\x1b[27m\x1b[22m \x1b[36mv4.1.2\x1b[39m \x1b[90m/work/web\x1b[39m\n\n")
	suites := []string{"outbox", "editor", "api", "list", "idb", "debounce", "status-pill", "conflict-view"}
	cases := []string{"keeps the newest edit per note", "does nothing while offline", "flushes when the browser comes online", "emits waiting with the queue length",
		"emits saved when the queue is empty", "keeps a conflicting edit queued", "survives a reload", "ignores an aborted request", "orders edits by time", "handles 5xx with backoff"}
	for i := 0; i < 392; i++ {
		fmt.Fprintf(&long, " \x1b[32m✓\x1b[39m src/%s.test.ts \x1b[2m>\x1b[22m %s \x1b[2m>\x1b[22m %s (%d)\x1b[33m %dms\x1b[39m\n",
			suites[i%len(suites)], suites[i%len(suites)], cases[(i/len(suites)+i)%len(cases)], i/len(cases)+1, 1+(i*7)%23)
	}
	long.WriteString("\n\x1b[2m Test Files \x1b[22m \x1b[1m\x1b[32m8 passed\x1b[39m\x1b[22m\x1b[90m (8)\x1b[39m\n\x1b[2m      Tests \x1b[22m \x1b[1m\x1b[32m392 passed\x1b[39m\x1b[22m\x1b[90m (392)\x1b[39m\n\x1b[2m   Duration \x1b[22m 6.41s\x1b[2m (transform 412ms, setup 0ms, collect 1.9s, tests 3.2s)\x1b[22m\n")
	vt := b.Shell("cd web && npm test -- --reporter verbose", "Run the frontend tests")
	b.Wait(7*time.Second).Result(vt, long.String())
	b.Sh("galactus screenshot --node atlas -o shot.png", "Capture the screen of atlas", "shot.png\n")
	b.Call("Read", obj{"file_path": "/work/shot.png"}, []obj{{"type": "text", "text": "[image: 1280x720 PNG. A browser window showing the notes editor; the status pill reads \"Conflict\" in red]"}})
	shotBody := fakeScreenshot(3)
	shot := b.Shell("galactus artifact shot.png", "Hand the screenshot to the user")
	b.Hook(func(s *server, sid string, at time.Time) {
		s.addArtifact(sid, "shot.png", shotBody, at)
	})
	b.Result(shot, artifactLine("shot.png", shotBody))
	issue := b.Use("mcp__linear__create_issue", obj{"team": "ORB", "title": "Conflict view: show both versions side by side", "priority": 3,
		"labels": []string{"editor", "offline"}, "description": "The conflict state only shows the server's version. Show both and let the user pick or merge."})
	b.Result(issue, claudeText(`{"id":"ORB-214","url":"https://linear.app/orbit/issue/ORB-214","title":"Conflict view: show both versions side by side","state":"Backlog"}`))
	nb := b.Use("NotebookEdit", obj{"notebook_path": "/work/analysis/conflicts.ipynb", "cell_id": "c3", "cell_type": "code", "edit_mode": "replace",
		"new_source": "df = pd.read_sql('SELECT owner, revision FROM notes', db)\ndf[df.revision > 5].groupby('owner').size().sort_values(ascending=False).head(10)"})
	b.Fail(nb, "Notebook /work/analysis/conflicts.ipynb does not exist")
	b.Err("MCP server \"linear\" disconnected: read ECONNRESET")
	b.Say(t("The dev server runs on §atlas§ and is reachable from your phone:\n\n**<https://" + previewDev + "." + previewDomain + ">**\n\nTo see the conflict state: open a note on two devices, switch one to flight mode, edit on both, then go back online. The screenshot of that state is attached as an artifact (§shot.png§).\n\nTwo side notes:\n\n- I filed [ORB-214](https://linear.app/orbit/issue/ORB-214) for the side-by-side conflict view.\n- The Linear connection dropped afterwards and the notebook I wanted to update does not exist; neither matters for this work.\n\nThe frontend tests pass (392 of 392)."))
	b.Usage(claudeResultUsage(196000, 12, 0.6132, 8870, 1930))
	b.State(core.SessionIdle, "")

	// A turn that is paused for a terminal and then interrupted.
	b.Wait(4 * min).Turn("While I test: add a changelog entry for this.")
	b.Think("A short entry under \"Unreleased\" in CHANGELOG.md, in the style of the existing ones.")
	b.Note(core.SessionRunning, "terminal attached; the headless run is paused until it is detached", obj{"attached": true})
	b.State(core.SessionIdle, "the turn was paused for a terminal")
	b.Wait(3*min).Note(core.SessionIdle, "terminal detached; the headless run continues", obj{"attached": false})
	b.State(core.SessionRunning, "")
	b.Say(t("Picking the changelog entry up again after the terminal session. I'll add it under §Unreleased§."))
	b.Synthetic("[Request interrupted by user]")
	b.Usage(obj{"duration_ms": 2100, "num_turns": 1, "total_cost_usd": 0.0002, "usage": obj{"input_tokens": 12, "output_tokens": 4}})
	b.State(core.SessionIdle, "turn interrupted")

	// ------------------------------------------------------------ turn 4
	b.Wait(9 * min).Turn("Works on the phone. Ship it to staging and open the PR.")
	b.Call("TodoWrite", todos("ccccci", syncPlan...), todoResult)
	b.Sh("GOOS=linux GOARCH=amd64 go build -o dist/notesd ./cmd/notesd && tar -C dist -czf dist/orbit-notes-linux-amd64.tar.gz notesd && ls -lh dist", "Build the release tarball",
		"total 31M\n-rwxr-xr-x 1 agent agent  22M Dec 21 10:02 notesd\n-rw-r--r-- 1 agent agent 8.4M Dec 21 10:02 orbit-notes-linux-amd64.tar.gz\n")
	const tarballName = "orbit-notes-linux-amd64.tar.gz"
	tarball := fakeTarball(8400 << 10) // the size ls printed above
	art := b.Shell("galactus artifact dist/"+tarballName, "Publish the tarball as an artifact")
	b.Hook(func(s *server, sid string, at time.Time) {
		s.addArtifact(sid, tarballName, tarball, at)
	})
	b.Result(art, artifactLine(tarballName, tarball))
	dep := b.Shell("galactus deploy staging", "Deploy the branch to the staging target")
	b.Hook(func(s *server, sid string, at time.Time) {
		s.deployments[depShowcase] = &core.Deployment{ID: depShowcase, ProjectID: "orbit-notes", TargetID: "tgt-staging", SessionID: sid,
			Commit: "a41c9e7d02b6", FlakeAttr: "staging", State: core.DeployLive, System: storePath("staging-26.11.a41c9e7"),
			PreviousSystem: storePath("staging-26.11.77d0b3a"), StartedAt: at.UTC(), EndedAt: at.Add(38 * time.Second).UTC()}
		s.logs["dep:"+depShowcase] = &logBuf{done: true, data: []byte(seedDeployLog("a41c9e7d02b6", "staging", "orbit-notes", ""))}
		s.addAudit("tgt-staging", "orbit-notes", sid, "deploy", "staging @ a41c9e7d02b6", "live", at.Add(38*time.Second))
	})
	b.Wait(38*time.Second).Result(dep, "galactus: deployment "+depShowcase+": commit a41c9e7d02b6 to staging (test)\ngalactus: building on the target\ngalactus: activating\ngalactus: LIVE: staging runs commit a41c9e7d02b6 after 38s (deployment "+depShowcase+")\n")
	b.Sh("galactus exec staging -- systemctl is-active orbit-notes && galactus exec staging -- journalctl -u orbit-notes -n 3 --no-pager", "Check the service on staging",
		"active\nDec 21 10:04:11 staging notesd[1841]: migrate: schema 3 -> 4\nDec 21 10:04:11 staging notesd[1841]: store: journal_mode=wal\nDec 21 10:04:11 staging notesd[1841]: listening on 127.0.0.1:8080\n")
	b.Hook(func(s *server, sid string, at time.Time) {
		s.addAudit("tgt-staging", "orbit-notes", sid, "exec", "systemctl is-active orbit-notes", "exit 0", at.Add(-2*time.Second))
		s.addAudit("tgt-staging", "orbit-notes", sid, "exec", "journalctl -u orbit-notes -n 3 --no-pager", "exit 0", at)
	})
	pr := b.Shell(`galactus pr --title "Offline edits with conflict detection" --body "Notes get a revision; a write against an old revision answers 409 with the stored note. The browser queues edits in IndexedDB and sends them when it is back online. Closes ORB-198."`, "Open the pull request")
	b.Hook(func(s *server, sid string, at time.Time) {
		s.prs = append(s.prs, core.PullRequestOpened{ProjectID: "orbit-notes", SessionID: sid, OpenedAt: at.UTC(),
			PR: core.PullRequest{Number: 58, URL: "https://github.com/megakuul/orbit-notes/pull/58", Branch: "galactus/offline-sync-for-notes", Title: "Offline edits with conflict detection"}})
	})
	b.Wait(3*time.Second).Result(pr, "https://github.com/megakuul/orbit-notes/pull/58\n")
	b.Call("TodoWrite", todos("cccccc", syncPlan...), todoResult)
	b.Say(t("Shipped.\n\n- **Staging**: deployment §" + depShowcase + "§ is live, the service migrated the schema from 3 to 4 on start\n- **Pull request**: [megakuul/orbit-notes#58](https://github.com/megakuul/orbit-notes/pull/58)\n- **Artifact**: §orbit-notes-linux-amd64.tar.gz§, the same binary that runs on staging\n\nThe dev server (job §" + jobDev + "§) is still running for the preview; cancel it when you are done testing."))
	b.Usage(claudeRateUsage(0.41, 0.43, now.Add(3*time.Hour)))
	b.Usage(claudeResultUsage(148000, 9, 0.3398, 6210, 1140))
	b.State(core.SessionIdle, "")
	return b
}

// showcaseCodex is the same kind of session in the shapes of Codex CLI.
func showcaseCodex() *script {
	b := newScript(core.AgentCodex, "showcase-codex")
	min := time.Minute
	todo := func(id string, done int, final bool) {
		texts := []string{"Read the scheduler queue", "Add the metrics endpoint", "Write tests", "Run the tests on a node", "Open a pull request"}
		items := make([]obj, len(texts))
		for i, x := range texts {
			items[i] = obj{"text": x, "completed": i < done}
		}
		item := obj{"id": id, "type": "todo_list", "items": items}
		if final {
			b.Result(id, item)
		} else {
			b.UseID(id, "todo_list", item)
		}
	}

	// ------------------------------------------------------------ turn 1
	b.Turn("The scheduler has no numbers. Add `GET /api/v1/metrics/queue` that reports how many jobs wait per node and how long the oldest one has waited. Prometheus text format, no new dependency.")
	b.Raw(obj{"type": "thread.started", "thread_id": "01a29a13-7016-77e1-807d-3c809af9cbea"})
	b.Warn("Falling back from WebSockets to HTTPS transport. stream closed before response.completed")
	b.Think("**Planning the change**\n\nThe queue lives in `internal/nodes/sched.go`. I need a snapshot method that is safe to call from an HTTP handler, then a handler that renders the Prometheus text exposition format by hand.")
	b.n++ // item_1 was the reasoning item
	todoID := b.nextID("todo_list")
	todo(todoID, 0, false)
	b.Sh("rg -n 'type queue|func \\(q \\*queue\\)' internal/nodes", "", "internal/nodes/sched.go:41:type queue struct {\ninternal/nodes/sched.go:58:func (q *queue) push(j *job) {\ninternal/nodes/sched.go:71:func (q *queue) pop(fits func(*job) bool) *job {\ninternal/nodes/sched.go:96:func (q *queue) len() int {\n")
	b.Sh("sed -n '36,70p' internal/nodes/sched.go", "", "// queue holds jobs that fit a node which is busy, offline or paused.\n//\n// It is ordered by arrival; pop takes the first job the freed node can run.\ntype queue struct {\n\tmu   sync.Mutex\n\tjobs []*job\n}\n\nfunc (q *queue) push(j *job) {\n\tq.mu.Lock()\n\tdefer q.mu.Unlock()\n\tj.queuedAt = time.Now()\n\tq.jobs = append(q.jobs, j)\n}\n")
	mcp := b.Use("galactus.nodes", obj{})
	b.Result(mcp, obj{"content": []obj{{"type": "text", "text": "[{\"name\":\"atlas\",\"online\":true,\"os\":\"linux\",\"arch\":\"amd64\",\"free_cores\":19.5,\"gpus\":[\"GeForce RTX 4090\"]},{\"name\":\"titan\",\"online\":true,\"os\":\"linux\",\"arch\":\"arm64\",\"free_cores\":4,\"gpus\":[]},{\"name\":\"europa\",\"online\":true,\"os\":\"darwin\",\"arch\":\"arm64\",\"free_cores\":7,\"gpus\":[\"Apple M4 Pro GPU\"]}]"}}, "structured_content": nil})
	ws := b.nextID("web_search")
	wsItem := obj{"id": ws, "type": "web_search", "query": "prometheus text exposition format gauge HELP TYPE lines specification", "action": obj{"type": "search"}}
	b.UseID(ws, "web_search", wsItem)
	b.Result(ws, wsItem)
	todo(todoID, 1, false)
	fc := b.Use("file_change", obj{"changes": []obj{
		{"path": "/work/internal/nodes/metrics.go", "kind": "add"},
		{"path": "/work/internal/nodes/sched.go", "kind": "update"},
		{"path": "/work/internal/api/routes.go", "kind": "update"},
	}})
	b.Result(fc, "completed")
	b.ShFail("go build ./...", "", "# github.com/megakuul/galactus/internal/api\ninternal/api/routes.go:88:31: s.deps.Nodes.QueueSnapshot undefined (type core.Nodes has no field or method QueueSnapshot)\n")
	b.Say("The API reaches the scheduler through `core.Nodes`, so the snapshot has to be part of that interface. I'll add it there rather than type-assert in the handler.")
	fc = b.Use("file_change", obj{"changes": []obj{
		{"path": "/work/internal/core/core.go", "kind": "update"},
		{"path": "/work/internal/api/fakes_test.go", "kind": "update"},
		{"path": "/work/internal/nodes/metrics_test.go", "kind": "add"},
		{"path": "/work/internal/nodes/stats_old.go", "kind": "delete"},
	}})
	b.Result(fc, "completed")
	todo(todoID, 3, false)
	b.Run(runSpec{jobID: "job-galactus-metrics-1", command: "galactus run --os linux -- go test ./internal/nodes/... ./internal/api/...", argv: []string{"go", "test", "./internal/nodes/...", "./internal/api/..."},
		node: "atlas", exit: 1, wall: 22400 * time.Millisecond,
		output: "--- FAIL: TestQueueMetrics (0.00s)\n    metrics_test.go:39: oldest wait for atlas = 0s, want >= 2s\nFAIL\nFAIL\tgithub.com/megakuul/galactus/internal/nodes\t0.214s\nok  \tgithub.com/megakuul/galactus/internal/api\t1.377s\nFAIL\n"})
	b.Think("**Fixing the age**\n\n`queuedAt` is set in push, but the test builds jobs directly. The snapshot should not depend on push having run; use the job's creation time when queuedAt is zero.")
	fc = b.Use("file_change", obj{"changes": []obj{{"path": "/work/internal/nodes/metrics.go", "kind": "update"}}})
	b.Result(fc, "completed")
	b.Run(runSpec{jobID: "job-galactus-metrics-2", command: "galactus run --os linux -- go test ./internal/nodes/... ./internal/api/...", argv: []string{"go", "test", "./internal/nodes/...", "./internal/api/..."},
		node: "atlas", exit: 0, wall: 21900 * time.Millisecond,
		output: "ok  \tgithub.com/megakuul/galactus/internal/nodes\t0.221s\nok  \tgithub.com/megakuul/galactus/internal/api\t1.402s\n"})
	todo(todoID, 4, false)
	todo(todoID, 4, true)
	b.Say("The endpoint works and the tests pass on `atlas`.\n\n```\n# HELP galactus_queue_jobs Jobs waiting for a node.\n# TYPE galactus_queue_jobs gauge\ngalactus_queue_jobs{node=\"atlas\"} 2\ngalactus_queue_jobs{node=\"io-win\"} 1\n# HELP galactus_queue_oldest_seconds Age of the oldest waiting job.\n# TYPE galactus_queue_oldest_seconds gauge\ngalactus_queue_oldest_seconds{node=\"atlas\"} 41.2\n```\n\n**Changes**\n\n- `internal/nodes/metrics.go` (new): `QueueSnapshot` and the text rendering\n- `internal/core/core.go`: `Nodes.QueueSnapshot` so the API does not reach into the scheduler\n- `internal/nodes/stats_old.go` deleted, it was unused\n\nI have not opened the pull request yet.")
	b.Usage(obj{"input_tokens": 184763, "cached_input_tokens": 161280, "cache_write_input_tokens": 0, "output_tokens": 4122, "reasoning_output_tokens": 1280})
	b.State(core.SessionIdle, "")

	// ------------------------------------------------------------ turn 2
	b.Wait(14 * min).Turn("Open the PR.")
	b.Err("Reconnecting... 2/5 (unexpected status 401 Unauthorized: Missing bearer or basic authentication in header, url: wss://api.openai.com/v1/responses, cf-ray: 9a1b2c3d4e5f-ZRH)")
	b.Warn("Falling back from WebSockets to HTTPS transport. unexpected status 401 Unauthorized: Missing bearer or basic authentication in header")
	b.Err("unexpected status 401 Unauthorized: Missing bearer or basic authentication in header, url: https://api.openai.com/v1/responses, cf-ray: 9a1b2c3d4e60-ZRH, request id: req_8f2c41d09a7e")
	b.State(core.SessionFailed, "unexpected status 401 Unauthorized: Missing bearer or basic authentication in header")

	// ------------------------------------------------------------ turn 3
	b.Wait(6 * min).Turn("I logged the account in again. Try once more.")
	b.Think("**Opening the pull request**")
	b.n++
	b.Sh("git status --short && git log --oneline -1", "", " M docs/STATUS.md\n3f9a2c1 nodes: queue metrics endpoint\n")
	fc = b.Use("file_change", obj{"changes": []obj{{"path": "/work/docs/STATUS.md", "kind": "update"}}})
	b.Result(fc, "completed")
	pr := b.Shell(`galactus pr --title "Queue metrics endpoint" --body "GET /api/v1/metrics/queue in the Prometheus text format: waiting jobs and the age of the oldest one, per node."`, "")
	b.Hook(func(s *server, sid string, at time.Time) {
		s.prs = append(s.prs, core.PullRequestOpened{ProjectID: "galactus", SessionID: sid, OpenedAt: at.UTC(),
			PR: core.PullRequest{Number: 131, URL: "https://github.com/megakuul/galactus/pull/131", Branch: "galactus/queue-metrics-endpoint-for-the-scheduler", Title: "Queue metrics endpoint"}})
	})
	b.Wait(3*time.Second).Result(pr, "https://github.com/megakuul/galactus/pull/131\n")
	todoID = b.nextID("todo_list")
	todo(todoID, 5, false)
	todo(todoID, 5, true)
	b.Say("Pull request opened: https://github.com/megakuul/galactus/pull/131\n\n`docs/STATUS.md` mentions the new endpoint.")
	b.Usage(obj{"input_tokens": 24763, "cached_input_tokens": 24448, "cache_write_input_tokens": 0, "output_tokens": 122, "reasoning_output_tokens": 0})
	b.State(core.SessionIdle, "")
	return b
}

// showcaseAgy is a session in the shapes of Gemini CLI, which Antigravity
// CLI keeps.
func showcaseAgy() *script {
	b := newScript(core.AgentAntigravity, "showcase-agy")
	b.Turn("Some renders have black or white pixels scattered over glossy surfaces (see renders/cornell-nan.png). It only happens with the wide BVH. Find the cause and fix it.")
	b.Raw(obj{"type": "init", "session_id": "d31d91ea-c348-442f-95f4-f4f42489955c", "model": "gemini-3.1-pro-preview"})
	b.Say("Scattered black and white pixels are usually NaNs or infinities that survive into the framebuffer. I'll look at the wide BVH traversal first.")
	b.Call("write_todos", obj{"todos": []obj{
		{"description": "Reproduce with a small scene", "status": "in_progress"},
		{"description": "Find where the NaN is produced", "status": "pending"},
		{"description": "Fix and add a regression test", "status": "pending"},
		{"description": "Render the reference scene on the GPU node", "status": "pending"},
	}}, "Successfully updated the todo list. The current list is now:\n1. [in_progress] Reproduce with a small scene\n2. [pending] Find where the NaN is produced\n3. [pending] Fix and add a regression test\n4. [pending] Render the reference scene on the GPU node")
	b.Call("read_file", obj{"file_path": "/work/src/bvh/traverse_wide.cpp", "offset": 80, "limit": 24},
		"    // Slab test against the 8 children at once.\n    const __m256 inv_dx = _mm256_set1_ps(1.0f / ray.dir.x);\n    const __m256 inv_dy = _mm256_set1_ps(1.0f / ray.dir.y);\n    const __m256 inv_dz = _mm256_set1_ps(1.0f / ray.dir.z);\n\n    __m256 t0x = _mm256_mul_ps(_mm256_sub_ps(node.min_x, ox), inv_dx);\n    __m256 t1x = _mm256_mul_ps(_mm256_sub_ps(node.max_x, ox), inv_dx);\n    __m256 tmin = _mm256_min_ps(t0x, t1x);\n    __m256 tmax = _mm256_max_ps(t0x, t1x);\n")
	b.Call("google_web_search", obj{"query": "ray AABB slab test NaN 0 * inf axis-aligned ray robust min max ordering"},
		"Web search results for \"ray AABB slab test NaN 0 * inf axis-aligned ray robust min max ordering\":\n\nWhen a ray direction component is zero and the origin lies exactly on a slab plane, (min - origin) * inv_dir evaluates 0 * inf = NaN. Whether the NaN propagates depends on the operand order of min/max: SSE/AVX min_ps and max_ps return the second operand when either is NaN.\n\nSources:\n[1] Robust BVH Ray Traversal (jcgt.org)\n[2] A Ray-Box Intersection Algorithm and Efficient Dynamic Voxel Rendering (jcgt.org)\n[3] tavianator.com/2022/ray_box_boundary.html")
	b.Sh("cmake --build build -j 16 --target bvh_tests 2>&1 | tail -n 4 && ./build/bvh_tests --gtest_filter='Wide*'", "",
		"[ 97%] Building CXX object CMakeFiles/bvh_tests.dir/tests/bvh_wide_test.cpp.o\n[100%] Linking CXX executable bvh_tests\n[100%] Built target bvh_tests\nNote: Google Test filter = Wide*\n[==========] Running 3 tests from 1 test suite.\n[ RUN      ] Wide.AxisAlignedRayOnSlab\n/work/tests/bvh_wide_test.cpp:61: Failure\nValue of: std::isfinite(hit.t)\n  Actual: false\nExpected: true\n[  FAILED  ] Wide.AxisAlignedRayOnSlab (0 ms)\n[       OK ] Wide.MatchesBinary (118 ms)\n[       OK ] Wide.EmptyLeaf (0 ms)\n[  PASSED  ] 2 tests.\n[  FAILED  ] 1 test, listed below:\n[  FAILED  ] Wide.AxisAlignedRayOnSlab\n")
	rep := b.Use("replace", obj{"file_path": "/work/src/bvh/traverse_wide.cpp",
		"old_string": "    __m256 tmin = _mm256_min_ps(t0x, t1x);\n    __m256 tmax = _mm256_max_ps(t0x, t1x);",
		"new_string": "    // min_ps/max_ps return the second operand if either is NaN. With the\n    // running value second, a NaN from 0 * inf on this axis is dropped.\n    __m256 tmin = _mm256_max_ps(_mm256_min_ps(t0x, t1x), ray_tmin);\n    __m256 tmax = _mm256_min_ps(_mm256_max_ps(t0x, t1x), ray_tmax);"})
	b.Fail(rep, obj{"type": "TOOL_EXECUTION_ERROR", "message": "Failed to edit, 0 occurrences found for old_string in /work/src/bvh/traverse_wide.cpp. Ensure you're not escaping content incorrectly and check whitespace, indentation, and context. Use read_file tool to verify."})
	b.Say("The file uses tabs after the first indentation level; I'll match the exact text.")
	b.Call("replace", obj{"file_path": "/work/src/bvh/traverse_wide.cpp",
		"old_string": "\t__m256 tmin = _mm256_min_ps(t0x, t1x);\n\t__m256 tmax = _mm256_max_ps(t0x, t1x);",
		"new_string": "\t// min_ps/max_ps return the second operand if either is NaN. With the\n\t// running value second, a NaN from 0 * inf on this axis is dropped.\n\t__m256 tmin = _mm256_max_ps(_mm256_min_ps(t0x, t1x), ray_tmin);\n\t__m256 tmax = _mm256_min_ps(_mm256_max_ps(t0x, t1x), ray_tmax);"},
		"Successfully modified file: /work/src/bvh/traverse_wide.cpp (1 replacements).")
	b.Call("write_file", obj{"file_path": "/work/tests/bvh_nan_test.cpp", "content": "#include <gtest/gtest.h>\n\n#include \"bvh/wide.hpp\"\n#include \"scene/cornell.hpp\"\n\n// A ray along +Y whose origin lies exactly on the X slab of the left wall.\nTEST(Wide, NoNaNOnSlabPlane) {\n  const auto scene = pt::cornell_box();\n  const pt::WideBVH bvh(scene.triangles());\n  const pt::Ray ray{{-1.0f, 0.0f, 0.0f}, {0.0f, 1.0f, 0.0f}};\n  const auto hit = bvh.intersect(ray);\n  ASSERT_TRUE(hit.valid());\n  EXPECT_TRUE(std::isfinite(hit.t));\n}\n"},
		"Successfully created and wrote to new file: /work/tests/bvh_nan_test.cpp.")
	b.Call("write_todos", obj{"todos": []obj{
		{"description": "Reproduce with a small scene", "status": "completed"},
		{"description": "Find where the NaN is produced", "status": "completed"},
		{"description": "Fix and add a regression test", "status": "completed"},
		{"description": "Render the reference scene on the GPU node", "status": "in_progress"},
	}}, "Successfully updated the todo list. The current list is now:\n1. [completed] Reproduce with a small scene\n2. [completed] Find where the NaN is produced\n3. [completed] Fix and add a regression test\n4. [in_progress] Render the reference scene on the GPU node")
	b.Run(runSpec{jobID: "job-pt-render-1", command: "galactus run --gpu --gpu-api vulkan --min-vram 8G -- ./scripts/render-reference.sh cornell", argv: []string{"./scripts/render-reference.sh", "cornell"},
		node: "atlas", exit: 0, wall: 96 * time.Second,
		output: "-- Configuring done (0.4s)\n[100%] Built target pathtracer\ndevice: NVIDIA GeForce RTX 4090 (Vulkan 1.3.296)\nscene: cornell, 36 triangles, wide BVH (8), 1024 spp\n[  12%] 124 spp  41.2 Mrays/s\n[  37%] 380 spp  41.6 Mrays/s\n[  68%] 700 spp  41.5 Mrays/s\n[ 100%] 1024 spp 41.4 Mrays/s\nwrote renders/cornell.exr\ncompare: 0 non-finite pixels, RMSE vs. reference 0.0031 (limit 0.0050)\n"})
	b.Warn("Agent execution blocked: Before you stop: this turn changed files in the repository, but the project memory was not updated.")
	b.Call("replace", obj{"file_path": "/work/docs/STATUS.md", "old_string": "- [ ] NaN pixels with the wide BVH", "new_string": "- [x] NaN pixels with the wide BVH (0 * inf in the slab test; fixed by operand order)"},
		"Successfully modified file: /work/docs/STATUS.md (1 replacements).")
	b.Say("**Cause:** for a ray parallel to an axis whose origin lies exactly on a slab plane, `(min - origin) * inv_dir` is `0 * inf = NaN`. The binary BVH happened to order `min`/`max` so the NaN was dropped; the wide traversal did not.\n\n**Fix:** keep the running `tmin`/`tmax` as the *second* operand of `_mm256_max_ps`/`_mm256_min_ps`, which is the operand they return when the other one is NaN.\n\n| Scene | non-finite pixels before | after |\n|---|---:|---:|\n| cornell | 212 | 0 |\n\nThe reference render on `atlas` (RTX 4090) matches within the RMSE limit, and `tests/bvh_nan_test.cpp` covers the case.")
	b.Usage(obj{"total_tokens": 48210, "input_tokens": 45120, "output_tokens": 3090, "cached": 30208, "input": 14912, "duration_ms": 184520, "tool_calls": 10,
		"models": obj{"gemini-3.1-pro-preview": obj{"total_tokens": 48210, "input_tokens": 45120, "output_tokens": 3090, "cached": 30208, "input": 14912}}})
	b.State(core.SessionIdle, "")
	return b
}

// fakeTarball is bytes that start like a gzip stream; nobody unpacks it.
func fakeTarball(n int) []byte {
	out := make([]byte, n)
	copy(out, []byte{0x1f, 0x8b, 0x08, 0, 0, 0, 0, 0, 0, 0x03})
	x := uint32(2463534242)
	for i := 10; i < n; i++ {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		out[i] = byte(x)
	}
	return out
}

// artifactLine is what `galactus artifact` prints for a stored file.
func artifactLine(name string, body []byte) string {
	sum := sha256.Sum256(body)
	return fmt.Sprintf("stored artifact %s (%s, sha256 %x); the user can download it from this session's page\n", name, formatBytes(uint64(len(body))), sum)
}

// formatBytes prints sizes the way the galactus CLI does (wire.FormatBytes).
func formatBytes(b uint64) string {
	units := []string{"B", "K", "M", "G", "T", "P"}
	v, i := float64(b), 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	switch {
	case i == 0:
		return fmt.Sprintf("%dB", b)
	case v < 10:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + units[i]
	}
	return fmt.Sprintf("%.0f%s", v, units[i])
}
