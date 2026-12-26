package api

import (
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
)

func TestAttachments(t *testing.T) {
	store := attach.New(t.TempDir())
	e := newEnv(t, func(s *envSetup) { s.deps.Attachments = store }).login()
	upload := func(name, body string) string {
		t.Helper()
		var out struct {
			ID, Name string
			Size     int64
		}
		b := wantStatus(t, e.do("POST", "/api/v1/attachments?name="+name, body, header("Content-Type", "image/png")), 200)
		if json.Unmarshal([]byte(b), &out) != nil || out.ID == "" || out.Name != name || out.Size != int64(len(body)) {
			t.Fatalf("upload: %s", b)
		}
		return out.ID
	}
	wantStatus(t, e.do("POST", "/api/v1/attachments", "x", header("Content-Type", "image/png")), 400)
	// The larger limit of uploads holds here.
	big := upload("big.bin", strings.Repeat("a", maxJSONBody+1))
	id := upload("shot.png", "PNG")

	wantStatus(t, e.do("POST", "/api/v1/sessions", `{"project_id":"p1","prompt":"go","files":["`+id+`"]}`), 200)
	if !e.rec.has(`Sessions.Start p1 "go" shot.png=PNG`) {
		t.Errorf("start:\n%s", e.rec.all())
	}
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/chat", `{"text":"what is this?","files":["`+id+`"]}`), 200)
	if !e.rec.has("Sessions.AskChat p1 what is this? shot.png=PNG") {
		t.Errorf("chat:\n%s", e.rec.all())
	}
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/asides", `{"text":"and this?","files":["`+id+`"]}`), 200)
	if !e.rec.has(`Sessions.Aside s1 "" and this? shot.png=PNG`) {
		t.Errorf("side question:\n%s", e.rec.all())
	}
	res := e.do("GET", "/api/v1/projects/p1/chat/files/shot.png", "")
	if ct := res.Header.Get("Content-Type"); ct != "application/octet-stream" || res.Header.Get("Content-Disposition") != "attachment" {
		t.Errorf("a file of a user is served as %q", ct)
	}
	wantStatus(t, res, 200)
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/chat/files/other", ""), 404)

	// An idea keeps a copy under the ID it gets.
	var idea core.Idea
	b := wantStatus(t, e.do("POST", "/api/v1/ideas", `{"project_id":"p1","text":"an idea","files":["`+id+`"]}`), 200)
	if json.Unmarshal([]byte(b), &idea) != nil || len(idea.Files) != 1 || idea.Files[0].Name != "shot.png" {
		t.Fatalf("idea: %s", b)
	}
	// The fake inbox gives every idea its own ID; only the text is looked at.
	calls := e.rec.all()
	wantStatus(t, e.do("DELETE", "/api/v1/attachments/"+big, ""), 200)
	wantStatus(t, e.do("DELETE", "/api/v1/attachments/"+id, ""), 200)
	for _, body := range []string{`["` + id + `"]`, `["../x"]`, `["idea:i1/none.png"]`, `["idea:nope/shot.png"]`, `["` + strings.Repeat(`x","`, attach.MaxFiles) + `x"]`} {
		if res := e.do("POST", "/api/v1/ideas", `{"project_id":"p1","text":"x","files":`+body+`}`); res.StatusCode != 400 && res.StatusCode != 404 {
			t.Errorf("files %.40s: %d", body, res.StatusCode)
		}
	}
	if now := e.rec.all(); strings.Count(now, "Inbox.AddIdea") != strings.Count(calls, "Inbox.AddIdea") {
		t.Error("an idea was stored without its files")
	}
}

// ideaWithFile is an inbox whose idea i1 has a file.
type ideaWithFile struct {
	*fakeInbox
	idea core.Idea
}

func (f ideaWithFile) GetIdea(context.Context, string) (core.Idea, error) { return f.idea, nil }
func (f ideaWithFile) ClaimIdea(context.Context, string) (core.Idea, func(), error) {
	return f.idea, func() {}, nil
}

func (f ideaWithFile) EditIdea(ctx context.Context, id, user, text string, files []core.Attachment) (core.Idea, error) {
	if f.idea.SessionID != "" {
		return core.Idea{}, core.ErrConflict
	}
	return f.fakeInbox.EditIdea(ctx, id, user, text, files)
}

func TestStartIdeaWithFiles(t *testing.T) {
	store := attach.New(t.TempDir())
	open := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("PNG")), nil }
	kept, err := store.KeepForIdea("i1", []core.InFile{{Name: "shot.png", Open: open}})
	if err != nil {
		t.Fatal(err)
	}
	idea := core.Idea{ID: "i1", ProjectID: "p1", Text: "fix it", Files: append(kept, core.Attachment{Name: "lost"})}
	e := newEnv(t, func(s *envSetup) {
		s.deps.Attachments = store
		s.deps.Inbox = ideaWithFile{s.deps.Inbox.(*fakeInbox), idea}
	}).login()
	for body, want := range map[string]string{
		`{}`: `Sessions.Start p1 "fix it\n\n(These attached files could not be passed on: lost)" shot.png=PNG`,
		`{"prompt":"fix it now","files":["idea:i1/shot.png"]}`: `Sessions.Start p1 "fix it now" shot.png=PNG`,
		`{"files":[]}`: `Sessions.Start p1 "fix it"`,
	} {
		e.rec.calls = nil
		wantStatus(t, e.do("POST", "/api/v1/ideas/i1/start", body), 200)
		if !e.rec.has(want) {
			t.Errorf("%s: %s", body, e.rec.all())
		}
	}
	if b := wantStatus(t, e.do("GET", "/api/v1/ideas/i1/files/shot.png", ""), 200); b != "PNG" {
		t.Errorf("file %q", b)
	}
	wantStatus(t, e.do("GET", "/api/v1/ideas/i1/files/lost", ""), 404)
}

func TestQuestionImage(t *testing.T) {
	store := attach.New(t.TempDir())
	open := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("PNG")), nil }
	if _, err := store.KeepForQuestion("q1", []core.InFile{{Name: "1.png", Open: open}}); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, func(s *envSetup) { s.deps.Attachments = store }).login()
	res := e.do("GET", "/api/v1/questions/q1/images/1.png", "")
	if ct := res.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("served as %q", ct)
	}
	if b := wantStatus(t, res, 200); b != "PNG" {
		t.Errorf("got %q", b)
	}
	wantStatus(t, e.do("GET", "/api/v1/questions/q1/images/2.png", ""), 404)
	wantStatus(t, e.do("GET", "/api/v1/questions/q1/images/..%2f..%2fx", ""), 404)
}

func TestEditIdeaFiles(t *testing.T) {
	store := attach.New(t.TempDir())
	open := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("PNG")), nil }
	kept, err := store.KeepForIdea("i1", []core.InFile{{Name: "a.png", Open: open}, {Name: "b.png", Open: open}})
	if err != nil {
		t.Fatal(err)
	}
	has := func(name string) bool { _, err := store.IdeaFile("i1", name); return err == nil }
	setup := func(session string) *env {
		return newEnv(t, func(s *envSetup) {
			s.deps.Attachments = store
			s.deps.Inbox = ideaWithFile{s.deps.Inbox.(*fakeInbox), core.Idea{ID: "i1", ProjectID: "p1", Text: "x", Files: kept, SessionID: session}}
		}).login()
	}
	upload := func(e *env, name string) string {
		var up struct{ ID string }
		if err := json.Unmarshal([]byte(wantStatus(t, e.do("POST", "/api/v1/attachments?name="+name, "NEW"), 200)), &up); err != nil {
			t.Fatal(err)
		}
		return up.ID
	}
	e := setup("")
	wantStatus(t, e.do("PUT", "/api/v1/ideas/i1", `{"text":" "}`), 400)
	wantStatus(t, e.do("PUT", "/api/v1/ideas/i1", `{"text":"y","files":["idea:i1/none.png"]}`), 404)
	wantStatus(t, e.do("PUT", "/api/v1/ideas/i1", `{"text":"only the text"}`), 200)
	if !has("a.png") || !has("b.png") {
		t.Fatal("an edit of the text took the files away")
	}
	wantStatus(t, e.do("PUT", "/api/v1/ideas/i1", `{"text":"y","files":["idea:i1/b.png","`+upload(e, "c.png")+`"]}`), 200)
	if has("a.png") || !has("b.png") || !has("c.png") {
		t.Errorf("files after the edit: a %v, b %v, c %v", has("a.png"), has("b.png"), has("c.png"))
	}
	if !e.rec.has(`Inbox.EditIdea i1 "y" [{b.png 3} {c.png 3}]`) {
		t.Errorf("%s", e.rec.all())
	}
	// Started meanwhile: nothing is changed, no file is left behind or lost.
	e = setup("s0")
	wantStatus(t, e.do("PUT", "/api/v1/ideas/i1", `{"text":"y","files":["`+upload(e, "d.png")+`"]}`), 409)
	if has("d.png") || !has("b.png") {
		t.Error("a refused edit changed the files")
	}
	e = setup("")
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/editing", `{}`), 400)
	wantStatus(t, e.do("DELETE", "/api/v1/ideas/i1", ""), 200)
	if has("b.png") || !e.rec.has("Inbox.RemoveIdea i1") {
		t.Error("a removed idea keeps its files")
	}
}

func TestUploadInPieces(t *testing.T) {
	store := attach.New(t.TempDir())
	e := newEnv(t, func(s *envSetup) { s.deps.Attachments = store }).login()
	begin := func(body string, want int) (up attach.Upload) {
		t.Helper()
		b := wantStatus(t, e.do("POST", "/api/v1/attachments/uploads", body), want)
		if want != 200 && (!strings.Contains(b, "300 MiB") || !strings.Contains(b, "256 MiB")) {
			t.Errorf("the refusal names no sizes: %s", b)
		}
		_ = json.Unmarshal([]byte(b), &up)
		return up
	}
	put := func(id, offset, body string, want int) (up attach.Upload) {
		t.Helper()
		b := wantStatus(t, e.do("PUT", "/api/v1/attachments/uploads/"+id+"?offset="+offset, body, header("Content-Type", "application/octet-stream")), want)
		_ = json.Unmarshal([]byte(b), &up)
		return up
	}
	begin(`{"name":"Iron Golem.glb","size":314572800}`, 400)
	wantStatus(t, e.do("POST", "/api/v1/attachments/uploads", `{"name":"a"}`), 400)
	wantStatus(t, e.do("POST", "/api/v1/attachments/uploads", `{"name":"a/b","size":1}`), 400)

	big := strings.Repeat("a", maxJSONBody+1) // a piece may be larger than JSON
	up := begin(`{"name":"golem.glb","size":`+strconv.Itoa(len(big)+3)+`,"session":"s1"}`, 200)
	if got := put(up.ID, "0", big, 200); got.Offset != int64(len(big)) {
		t.Fatalf("%+v", got)
	}
	if got := put(up.ID, "0", "x", 409); got.Offset != int64(len(big)) {
		t.Errorf("a wrong offset does not say the right one: %+v", got)
	}
	put(up.ID, "x", "x", 400)
	put("nope", "0", "x", 404)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/files/"+up.ID, "{}"), 400) // not complete
	if got := put(up.ID, strconv.Itoa(len(big)), "GLB", 200); got.Offset != got.Size {
		t.Fatalf("%+v", got)
	}
	var state attach.Upload
	if b := wantStatus(t, e.do("GET", "/api/v1/attachments/uploads/"+up.ID, ""), 200); json.Unmarshal([]byte(b), &state) != nil || state.Offset != state.Size {
		t.Errorf("state %s", b)
	}
	// Handed over once, also when the answer got lost and it is asked again.
	for range 2 {
		b := wantStatus(t, e.do("POST", "/api/v1/sessions/s1/files/"+up.ID, "{}", header("Idempotency-Key", "k1")), 200)
		if !strings.Contains(b, "golem.glb") {
			t.Errorf("answer %s", b)
		}
	}
	if _, err := store.Staged("", up.ID); err == nil {
		t.Error("the upload is still there")
	}
}
