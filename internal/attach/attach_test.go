package attach

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func read(t *testing.T, f core.InFile) string {
	t.Helper()
	r, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

func TestStageAndIdea(t *testing.T) {
	s := New(t.TempDir())
	id, a, err := s.Stage("u1", "../my shot.png", strings.NewReader("PNG"))
	if err != nil || a != (core.Attachment{Name: "my_shot.png", Size: 3}) {
		t.Fatalf("%+v %v", a, err)
	}
	f, err := s.Staged("u1", id)
	if err != nil || read(t, f) != "PNG" || f.Name != "my_shot.png" {
		t.Fatalf("%+v %v", f, err)
	}
	// Nobody else's, and nothing outside.
	for _, x := range [][2]string{{"u2", id}, {"", id}, {"u1", "../" + id}, {"u1", ".."}, {"u1", ""}, {"..", id}} {
		if _, err := s.Staged(x[0], x[1]); err == nil {
			t.Errorf("Staged(%q, %q) gave a file", x[0], x[1])
		}
	}

	// Twice the same name: both are kept.
	kept, err := s.KeepForIdea("i1", []core.InFile{f, f})
	if err != nil || len(kept) != 2 || kept[0].Name == kept[1].Name {
		t.Fatalf("%+v %v", kept, err)
	}
	if err := s.Discard("u1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Staged("u1", id); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a discarded upload: %v", err)
	}
	if err := s.Discard("u1", ".."); err == nil {
		t.Error("discarded ..")
	}
	files, gone := s.ForIdea(core.Idea{ID: "i1", Files: append(kept, core.Attachment{Name: "lost.txt"})})
	if len(files) != 2 || read(t, files[1]) != "PNG" || len(gone) != 1 {
		t.Errorf("%+v %v", files, gone)
	}
	for _, name := range []string{"", ".", "..", "../i1/my_shot.png", "x/../my_shot.png"} {
		if _, err := s.IdeaFile("i1", name); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("IdeaFile(%q): %v", name, err)
		}
	}
}

func TestLimits(t *testing.T) {
	old := limits
	limits = Limits{Size: 10, Total: 15, Files: 3}
	defer func() { limits = old }()
	s := New(t.TempDir())
	stage := func(n int) error {
		_, _, err := s.Stage("u", "f", strings.NewReader(strings.Repeat("x", n)))
		return err
	}
	if err := stage(11); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("too large: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir, "staged", "u", "*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if err := stage(10); err != nil {
		t.Error(err)
	}
	if err := stage(6); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("over the total: %v", err)
	}
	if stage(1) != nil || stage(1) != nil || stage(1) == nil {
		t.Error("the number of uploads is not bounded")
	}
}

// The limits hold also when many files arrive at once.
func TestLimitsAtOnce(t *testing.T) {
	old := limits
	limits = Limits{Size: 10, Total: 25, Files: 5}
	defer func() { limits = old }()
	s := New(t.TempDir())
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() { _, _, _ = s.Stage("u", "f", strings.NewReader("1234567890")) })
		wg.Go(func() { _, _, _ = Put(dir, "f", strings.NewReader("1234567890"), limits) })
	}
	wg.Wait()
	if used, files := s.held(filepath.Join(s.dir, "staged", "u")); used > 25 || files > 5 {
		t.Errorf("staged: %d bytes in %d files", used, files)
	}
	if used, files := usage(dir); used > 25 || files > 5 {
		t.Errorf("put: %d bytes in %d files", used, files)
	}
}

func TestSweep(t *testing.T) {
	s := New(t.TempDir())
	id1, _, _ := s.Stage("u", "old", strings.NewReader("x"))
	id2, _, _ := s.Stage("u", "new", strings.NewReader("x"))
	f, _ := s.Staged("u", id2)
	for _, i := range []string{"fresh", "needed", "done", "unsure"} {
		if _, err := s.KeepForIdea(i, []core.InFile{f}); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-25 * time.Hour)
	for _, d := range []string{"staged/u/" + id1, "ideas/needed", "ideas/done", "ideas/unsure"} {
		if err := os.Chtimes(filepath.Join(s.dir, d), past, past); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"asked", "over"} {
		if _, err := s.KeepForQuestion(q, []core.InFile{f}); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(s.dir, "questions", q), past, past); err != nil {
			t.Fatal(err)
		}
	}
	err := s.Sweep(context.Background(), func(_ context.Context, id string) (bool, error) {
		if id == "unsure" {
			return false, errors.New("the store is away")
		}
		return id == "needed", nil
	}, func(_ context.Context, id string) (bool, error) { return id == "asked", nil })
	if _, err := s.QuestionImage("asked", "new"); err != nil {
		t.Error("the picture of an open question is gone")
	}
	if _, err := s.QuestionImage("over", "new"); err == nil {
		t.Error("the picture of an old question is still there")
	}
	if err == nil {
		t.Error("the error was swallowed")
	}
	if _, err := s.Staged("u", id1); err == nil {
		t.Error("the old upload is still there")
	}
	if _, err := s.Staged("u", id2); err != nil {
		t.Error("the new upload is gone")
	}
	for id, want := range map[string]bool{"fresh": true, "needed": true, "done": false, "unsure": true} {
		if _, err := s.IdeaFile(id, "new"); (err == nil) != want {
			t.Errorf("idea %s: %v", id, err)
		}
	}
}

func TestMention(t *testing.T) {
	if got := Mention("look\n", []string{"/a", "/b"}, []string{"c"}); got != "look\n\n(These attached files could not be passed on: c)\n\nAttached files: /a, /b" {
		t.Errorf("%q", got)
	}
	if Mention("look", nil, nil) != "look" || Mention("", []string{"/a"}, nil) != "Attached files: /a" {
		t.Error("the simple cases")
	}
}
