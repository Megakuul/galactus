package attach

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// broken gives text and then fails, like a connection that is cut.
func broken(text string) io.Reader {
	return io.MultiReader(strings.NewReader(text), errReader{})
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestUploadInPieces(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	u, err := s.Begin("u", "Iron Golem.glb", 10)
	if err != nil || u.Offset != 0 || u.Name != "Iron_Golem.glb" {
		t.Fatalf("%+v %v", u, err)
	}
	if _, err := s.Staged("u", u.ID); err == nil {
		t.Error("an upload that is not complete can be used")
	}
	if _, err := s.Append("u", u.ID, 0, strings.NewReader("0123"), nil); err != nil {
		t.Fatal(err)
	}
	// Cut off in the middle of a piece: what arrived counts, also after a restart.
	if _, err := s.Append("u", u.ID, 4, broken("45"), nil); err == nil {
		t.Error("a cut connection was not reported")
	}
	s = New(dir)
	if at, err := s.Uploading("u", u.ID); err != nil || at.Offset != 6 || at.Size != 10 {
		t.Fatalf("%+v %v", at, err)
	}
	var off *OffsetError
	if _, err := s.Append("u", u.ID, 4, strings.NewReader("45"), nil); !errors.As(err, &off) || off.Upload.Offset != 6 {
		t.Errorf("a piece that was there already: %v", err)
	}
	for _, other := range []string{"v", ".."} {
		if _, err := s.Append(other, u.ID, 6, strings.NewReader("x"), nil); err == nil {
			t.Errorf("%s wrote to the upload of u", other)
		}
	}
	if at, err := s.Append("u", u.ID, 6, strings.NewReader("6789"), nil); err != nil || at.Offset != 10 {
		t.Fatalf("%+v %v", at, err)
	}
	f, err := s.Staged("u", u.ID)
	if err != nil || read(t, f) != "0123456789" {
		t.Fatalf("%+v %v", f, err)
	}
	if at, err := s.Uploading("u", u.ID); err != nil || at.Offset != 10 {
		t.Errorf("a complete one: %+v %v", at, err)
	}
	// More than was said is refused, not cut.
	u, _ = s.Begin("u", "x", 2)
	if _, err := s.Append("u", u.ID, 0, strings.NewReader("abc"), nil); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("too much: %v", err)
	}
	if _, err := s.Uploading("u", u.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("it is still there: %v", err)
	}
	if u, err = s.Begin("u", "empty", 0); err != nil {
		t.Fatal(err)
	}
	if f, err := s.Staged("u", u.ID); err != nil || read(t, f) != "" {
		t.Errorf("an empty file: %v", err)
	}
	// Galactus stopped between the last byte and the new name.
	u, _ = s.Begin("u", "late", 2)
	if err := os.WriteFile(filepath.Join(dir, "staged", "u", u.ID, partFile), []byte("ab"), 0o600); err != nil {
		t.Fatal(err)
	}
	if at, err := s.Uploading("u", u.ID); err != nil || at.Offset != 2 {
		t.Errorf("%+v %v", at, err)
	}
	if _, err := s.Staged("u", u.ID); err != nil {
		t.Error(err)
	}
}

// A connection can be dead without this side knowing. The next request ends it.
func TestUploadTakenOver(t *testing.T) {
	s := New(t.TempDir())
	u, _ := s.Begin("u", "f", 4)
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := s.Append("u", u.ID, 0, r, func() { r.CloseWithError(errors.New("taken over")) })
		done <- err
	}()
	w.Write([]byte("ab"))
	at, err := s.Uploading("u", u.ID)
	if err != nil || at.Offset != 2 {
		t.Fatalf("%+v %v", at, err)
	}
	if err := <-done; err == nil {
		t.Error("the dead request was not ended")
	}
	if _, err := s.Append("u", u.ID, 2, strings.NewReader("cd"), nil); err != nil {
		t.Error(err)
	}
	if len(s.writing) != 0 {
		t.Errorf("remembered for ever: %v", s.writing)
	}
	// Removed while it is on its way.
	u, _ = s.Begin("u", "g", 4)
	if err := s.Discard("u", u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append("u", u.ID, 0, strings.NewReader("abcd"), nil); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("%v", err)
	}
}

func TestBeginRefuses(t *testing.T) {
	old := limits
	limits = Limits{Size: 300 << 20, Total: 500 << 20, Files: 5}
	defer func() { limits = old }()
	s := New(t.TempDir())
	_, err := s.Begin("u", "Iron Golem.glb", 400<<20)
	if !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "400 MiB") || !strings.Contains(err.Error(), "300 MiB") {
		t.Errorf("size and limit are missing: %v", err)
	}
	// What is on its way counts with the size it will have.
	first, err := s.Begin("u", "a", 280<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Begin("u", "b", 280<<20); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("over the total: %v", err)
	}
	// One that stopped arriving makes room.
	past := time.Now().Add(-abandonedAge - time.Minute)
	if err := os.Chtimes(filepath.Join(s.dir, "staged", "u", first.ID, partFile), past, past); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Begin("u", "b", 280<<20); err != nil {
		t.Error(err)
	}
	var asked int64
	s.Room = func(n int64) error { asked = n; return core.ErrNoSpace }
	if _, err := s.Begin("v", "c", 100<<20); !errors.Is(err, core.ErrNoSpace) || asked != 380<<20 {
		t.Errorf("a full disk: %v, asked for %d MB", err, asked>>20)
	}
	if left, _ := os.ReadDir(filepath.Join(s.dir, "staged", "v")); len(left) != 0 {
		t.Error("a refused upload left something behind")
	}
}

// A model of 200 MB lies on the disk once, however often it is handed on.
func TestCopiesShareTheDisk(t *testing.T) {
	s := New(t.TempDir())
	id, _, err := s.Stage("u", "Dürer – Hase.glb", strings.NewReader("GLB"))
	if err != nil {
		t.Fatal(err)
	}
	f, _ := s.Staged("u", id)
	if f.Name != "Dürer___Hase.glb" {
		t.Errorf("name %q", f.Name)
	}
	kept, err := s.KeepForIdea("i", []core.InFile{f})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := os.Stat(filepath.Join(s.dir, "staged", "u", id, f.Name))
	b, err := os.Stat(filepath.Join(s.dir, "ideas", "i", kept[0].Name))
	if err != nil || !os.SameFile(a, b) {
		t.Errorf("it is there twice: %v", err)
	}
	if err := s.Discard("u", id); err != nil {
		t.Fatal(err)
	}
	if g, err := s.IdeaFile("i", kept[0].Name); err != nil || read(t, g) != "GLB" {
		t.Errorf("gone with the upload: %v", err)
	}
	if _, err := PutAll(t.TempDir(), []core.InFile{f}, Limits{Size: 2, Total: 9, Files: 1}); err == nil {
		t.Error("a file that is gone")
	}
	g, _ := s.IdeaFile("i", kept[0].Name)
	if _, err := PutAll(t.TempDir(), []core.InFile{g}, Limits{Size: 2, Total: 9, Files: 1}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("the limit does not hold for a link: %v", err)
	}
}
