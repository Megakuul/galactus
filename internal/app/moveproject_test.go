package app

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func exportOf(t *testing.T, a *App, id string) []byte {
	t.Helper()
	name, write, done, err := a.ExportProject(context.Background(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if !strings.HasSuffix(name, ".galactus.tar") {
		t.Errorf("name %q", name)
	}
	var b bytes.Buffer
	if err := write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func bytesFile(name, data string) core.InFile {
	return core.InFile{Name: name, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(data)), nil }}
}

// noneMoving fails when an export or import left something in the data folder.
func noneMoving(t *testing.T, a *App) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(a.cfg.DataDir, movingPrefix+"*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestMoveProjectToAnotherGalactus(t *testing.T) {
	ctx := context.Background()
	from, _ := startApp(t, testConfig(t), nil)
	to, _ := startApp(t, testConfig(t), nil)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(from.Store.PutAccount(ctx, core.Account{ID: "mine", Provider: core.AgentClaude}))
	p, err := from.Projects.Create(ctx, core.CreateProject{Name: "Bird Song", Delivery: core.DeliveryPullRequest})
	must(err)
	p.AccountID = "mine"
	must(from.Store.PutProject(ctx, p))
	now := time.Now().UTC().Truncate(time.Second)
	s := core.Session{ID: core.NewID(), ProjectID: p.ID, Title: "Songs", State: core.SessionIdle, CreatedAt: now, UpdatedAt: now}
	must(from.Store.PutSession(ctx, s))
	tree, _, err := from.Projects.Checkout(ctx, p.ID, s.ID)
	must(err)
	must(os.WriteFile(filepath.Join(tree, "song.txt"), []byte("tweet"), 0o600))
	git := func(dir string, args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=n", "-c", "user.email=e@x", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(tree, "add", "song.txt")
	git(tree, "commit", "-qm", "feat: a song")
	commit := git(tree, "rev-parse", "HEAD")
	must(os.WriteFile(filepath.Join(tree, "draft.txt"), []byte("not committed"), 0o600))

	withFile, started, done, held := core.NewID(), core.NewID(), core.NewID(), core.NewID()
	heavy := strings.Repeat("triangle", 5<<20) // 40 MiB, as large as models are
	kept, err := from.Attachments.KeepForIdea(withFile, []core.InFile{bytesFile("look.png", "a picture"), bytesFile("golem.glb", heavy)})
	must(err)
	question := core.NewID()
	images, err := from.Attachments.KeepForQuestion(question, []core.InFile{bytesFile("choice.png", "red")})
	must(err)
	for _, i := range []core.Idea{
		{ID: withFile, Text: "with a file", Files: kept, Priority: core.PriorityHigh},
		{ID: started, Text: "was begun", SessionID: s.ID},
		{ID: done, Text: "is done", SessionID: s.ID, Done: core.IdeaDoneUser},
		{ID: held, Text: "for later", Hold: true, After: []string{withFile}},
	} {
		i.ProjectID, i.CreatedAt, i.Source = p.ID, now, "web"
		must(from.Store.PutIdea(ctx, i))
	}
	must(from.Store.PutQuestion(ctx, core.Question{ID: question, ProjectID: p.ID, SessionID: s.ID, Text: "Red or blue?", Options: []string{"Red", "Blue"}, Recommended: "Red", AskedAt: now, Images: images}))
	must(from.Store.PutQuestion(ctx, core.Question{ID: core.NewID(), ProjectID: p.ID, SessionID: s.ID, Text: "Answered", Answered: true, Answer: "x", AskedAt: now}))

	look, err := from.ExportLook(ctx, p.ID, true)
	must(err)
	if look.Ideas != 4 || look.Questions != 1 || look.Sessions != 1 || len(look.Unsaved) != 1 || look.Unsaved[0].Files != 1 || look.Unsaved[0].Title != "Songs" {
		t.Errorf("look: %+v", look)
	}
	file := exportOf(t, from, p.ID)
	noneMoving(t, from)
	if again, err := from.Projects.Get(ctx, p.ID); err != nil || again.Archived {
		t.Errorf("exporting changed the project: %+v %v", again, err)
	}

	got, err := to.ImportProject(ctx, bytes.NewReader(file), core.ImportProject{})
	must(err)
	noneMoving(t, to)
	n := got.Project
	if n.ID == p.ID || n.Name != "Bird Song" || n.Delivery != core.DeliveryPullRequest || got.Ideas != 4 || got.Questions != 1 {
		t.Errorf("imported: %+v", got)
	}
	if notes := strings.Join(got.Notes, "\n"); !strings.Contains(notes, "1 idea(s) are kept for later") || !strings.Contains(notes, `"Songs"`) || !strings.Contains(notes, "one certain account") {
		t.Errorf("notes: %s", notes)
	}
	// The session's commit is there, on a branch.
	tree, _, err = to.Projects.Checkout(ctx, n.ID, core.NewID())
	must(err)
	if on := git(tree, "branch", "-a", "--contains", commit); on == "" {
		t.Error("the session's commit is on no branch")
	}
	ideas, err := to.Store.ListIdeas(ctx, n.ID, false)
	must(err)
	byText := map[string]core.Idea{}
	for _, i := range ideas {
		byText[i.Text] = i
	}
	i := byText["with a file"]
	if !i.Hold || i.Priority != core.PriorityHigh || !i.CreatedAt.Equal(now) || i.SessionID != "" || len(i.Files) != 2 || i.Files[1].Size != int64(len(heavy)) {
		t.Errorf("idea: %+v", i)
	} else if f, err := to.Attachments.IdeaFile(i.ID, i.Files[0].Name); err != nil {
		t.Error(err)
	} else if r, err := f.Open(); err != nil {
		t.Error(err)
	} else if b, _ := io.ReadAll(r); string(b) != "a picture" {
		t.Errorf("its file has %q", b)
	}
	if i := byText["was begun"]; i.SessionID != importedSession+s.ID || i.Done != "" {
		t.Errorf("begun: %+v", i)
	}
	if i := byText["is done"]; i.Done == "" {
		t.Errorf("done: %+v", i)
	}
	if i := byText["for later"]; !i.Hold || i.SessionID != "" || len(i.After) != 1 || i.After[0] != byText["with a file"].ID {
		t.Errorf("held: %+v", i)
	}
	if _, err := to.pruneAttachments(ctx); err != nil {
		t.Error(err)
	}
	if _, err := to.Attachments.IdeaFile(i.ID, "look.png"); err != nil {
		t.Errorf("tidying up took the file: %v", err)
	}
	open, err := to.Inbox.Open(ctx, n.ID)
	must(err)
	if len(open) != 1 || open[0].SessionID != "" || open[0].Recommended != "Red" || len(open[0].Images) != 1 {
		t.Fatalf("questions: %+v", open)
	}
	must(to.Inbox.Answer(ctx, open[0].ID, "Blue"))
	if i, err := to.Store.GetIdea(ctx, open[0].ID); err != nil || i.ProjectID != n.ID || !strings.Contains(i.Text, "Red or blue?") || !strings.Contains(i.Text, "Blue") || len(i.Files) != 1 {
		t.Errorf("the answer became %+v %v", i, err)
	} else if _, err := to.Attachments.IdeaFile(i.ID, "choice.png"); err != nil {
		t.Error(err)
	}

	// What was imported can go on from there, and the ideas may start if the
	// user says so.
	got, err = to.ImportProject(ctx, bytes.NewReader(exportOf(t, to, n.ID)), core.ImportProject{Name: "Second", Start: true})
	must(err)
	if got.Project.Name != "Second" || got.Project.Slug == n.Slug {
		t.Errorf("second: %+v", got.Project)
	}
	got, err = to.ImportProject(ctx, bytes.NewReader(file), core.ImportProject{Name: "Third", Start: true})
	must(err)
	ideas, err = to.Store.ListIdeas(ctx, got.Project.ID, false)
	must(err)
	for _, i := range ideas {
		if want := i.Text == "for later"; i.Hold != want {
			t.Errorf("%q: hold %v", i.Text, i.Hold)
		}
	}
}

func TestImportSentAgain(t *testing.T) {
	a, _ := startApp(t, testConfig(t), nil)
	p, err := a.Projects.Create(context.Background(), core.CreateProject{Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	file := exportOf(t, a, p.ID)
	ctx := core.WithRequestKey(context.Background(), "k")
	first, err := a.ImportProject(ctx, bytes.NewReader(file), core.ImportProject{Name: "two"})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := a.ImportProject(ctx, bytes.NewReader(file), core.ImportProject{Name: "two"}); err != nil || again.Project.ID != first.Project.ID {
		t.Errorf("again: %+v %v", again, err)
	}
	if all, _ := a.Projects.List(context.Background()); len(all) != 2 {
		t.Errorf("%d projects", len(all))
	}
}

type entry struct {
	name string
	body []byte
	link string
}

func entriesOf(t *testing.T, file []byte) []entry {
	t.Helper()
	var out []entry
	for r := tar.NewReader(bytes.NewReader(file)); ; {
		h, err := r.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, entry{name: h.Name, body: b})
	}
}

func tarOf(t *testing.T, list []entry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range list {
		h := &tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body))}
		if e.link != "" {
			h.Typeflag, h.Linkname, h.Size, e.body = tar.TypeSymlink, e.link, 0, nil
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// sparse is an export whose code is 1 GiB of nothing in a few bytes.
func sparse(t *testing.T, list []entry) []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	add := func(h tar.Header, body []byte) {
		h.Mode, h.Size, h.Typeflag, h.Format = 0o600, int64(len(body)), tar.TypeReg, tar.FormatPAX
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(body)
	}
	add(tar.Header{Name: list[0].name}, list[0].body)
	parts := make([]byte, 512)
	copy(parts, "1\n1073741824\n0\n")
	// The writer refuses to write such records by their name.
	add(tar.Header{Name: "x", PAXRecords: map[string]string{"XNU.sparse.major": "1", "XNU.sparse.minor": "0", "XNU.sparse.name": list[1].name, "XNU.sparse.realsize": "1073741824"}}, parts)
	add(tar.Header{Name: list[2].name}, list[2].body)
	w.Close()
	return bytes.ReplaceAll(b.Bytes(), []byte("XNU.sparse."), []byte("GNU.sparse."))
}

func TestImportRefusesABadFile(t *testing.T) {
	ctx := context.Background()
	a, _ := startApp(t, testConfig(t), nil)
	p, err := a.Projects.Create(ctx, core.CreateProject{Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	id := core.NewID()
	kept, err := a.Attachments.KeepForIdea(id, []core.InFile{bytesFile("x", "content")})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.PutIdea(ctx, core.Idea{ID: id, ProjectID: p.ID, Text: "idea", CreatedAt: time.Now(), Files: kept}); err != nil {
		t.Fatal(err)
	}
	file := exportOf(t, a, p.ID)
	list := entriesOf(t, file)
	if len(list) != 3 {
		t.Fatalf("%d entries", len(list))
	}
	change := func(f func(m map[string]any)) []byte {
		m := map[string]any{}
		if err := json.Unmarshal(list[0].body, &m); err != nil {
			t.Fatal(err)
		}
		f(m)
		b, _ := json.Marshal(m)
		return tarOf(t, []entry{{name: list[0].name, body: b}, list[1], list[2]})
	}
	first := func(m map[string]any) map[string]any { return m["ideas"].([]any)[0].(map[string]any) }
	for name, c := range map[string][]byte{
		"empty":           nil,
		"no archive":      []byte(strings.Repeat("hello ", 500)),
		"cut off":         file[:len(file)/2],
		"no code":         tarOf(t, list[:1]),
		"no file":         tarOf(t, list[:2]),
		"more":            tarOf(t, append(slices.Clone(list), entry{name: "../../evil", body: []byte("x")})),
		"a way out":       tarOf(t, []entry{list[0], list[1], {name: "../files/0", body: []byte("x")}}),
		"a link":          tarOf(t, []entry{list[0], {name: list[1].name, link: "/etc/passwd"}, list[2]}),
		"holes":           sparse(t, list),
		"broken code":     tarOf(t, []entry{list[0], {name: list[1].name, body: []byte("# v2 git bundle\nrubbish")}, list[2]}),
		"newer":           change(func(m map[string]any) { m["format"] = 99 }),
		"no such file":    change(func(m map[string]any) { first(m)["files"].([]any)[0].(map[string]any)["n"] = 7 }),
		"below":           change(func(m map[string]any) { first(m)["files"].([]any)[0].(map[string]any)["n"] = -1 }),
		"no text":         change(func(m map[string]any) { first(m)["text"] = " " }),
		"a wild priority": change(func(m map[string]any) { first(m)["priority"] = "now!" }),
		"a wild agent":    change(func(m map[string]any) { m["project"].(map[string]any)["default_agent"] = "x" }),
		"a wild branch":   change(func(m map[string]any) { m["project"].(map[string]any)["default_branch"] = "--upload-pack=x" }),
		"isolated":        change(func(m map[string]any) { m["project"].(map[string]any)["isolated"] = true }),
	} {
		if got, err := a.ImportProject(ctx, bytes.NewReader(c), core.ImportProject{Name: "two"}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %+v %v", name, got.Project, err)
		}
	}
	if all, _ := a.Projects.List(ctx); len(all) != 1 {
		t.Errorf("projects were left: %+v", all)
	}
	if ideas, _ := a.Store.ListIdeas(ctx, "", false); len(ideas) != 1 {
		t.Errorf("ideas were left: %+v", ideas)
	}
	if half, _ := a.Store.KVList(ctx, nsImporting); len(half) > 0 {
		t.Errorf("notes were left: %v", half)
	}
	noneMoving(t, a)
}

func TestHalfImportIsDroppedAfterARestart(t *testing.T) {
	ctx := context.Background()
	a, _ := startApp(t, testConfig(t), nil)
	half, err := a.Projects.Create(ctx, core.CreateProject{Name: "half"})
	if err != nil {
		t.Fatal(err)
	}
	now, err := a.Projects.Create(ctx, core.CreateProject{Name: "going on"})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(a.Store.KVPut(ctx, nsImporting, half.ID, []byte("before")), a.Store.KVPut(ctx, nsImporting, now.ID, []byte(a.boot))); err != nil {
		t.Fatal(err)
	}
	if err := a.dropHalfImports(ctx); err != nil {
		t.Fatal(err)
	}
	if all, _ := a.Projects.List(ctx); len(all) != 1 || all[0].ID != now.ID {
		t.Errorf("left: %+v", all)
	}
}
