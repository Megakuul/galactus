package api

import (
	"context"
	"encoding/json"
	"io"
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
