// Package attach keeps the files a user attaches where there is no session
// to put them in yet: to an idea, or to the first message of a session. (What
// is attached to a running session goes into its own directory at once, and a
// project chat has one too; both use Put.)
//
//	<dir>/staged/<user>/<id>/<name>  uploaded, not yet used for anything
//	<dir>/ideas/<idea>/<name>        attached to an idea
//	<dir>/questions/<question>/<name>  pictures an agent asks the user about
//
// A file is uploaded before the text it belongs to is sent. Whoever takes it
// gets a copy, so one upload can go to several sessions; the browser discards
// it afterwards, and Sweep what a closed tab left behind.
package attach

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	// MaxFiles is how many files one idea or message may have.
	MaxFiles = 20
	// MaxName bounds a file name.
	MaxName = 100
	// stagedAge is how long an upload waits to be used.
	stagedAge = 24 * time.Hour
)

// Limits bounds what one directory may hold.
type Limits struct {
	Size  int64 // of one file
	Total int64 // of all of them
	Files int
}

// limits of an idea's files, and of what one user has staged.
var limits = Limits{Size: 32 << 20, Total: 256 << 20, Files: 200}

// idRE is what may become a directory name.
var idRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Store is the directory of the attachments.
type Store struct{ dir string }

func New(dir string) *Store { return &Store{dir: dir} }

func (s *Store) staged(user string) (string, error) {
	if user == "" {
		user = "installation"
	}
	return s.sub("staged", user)
}

func (s *Store) sub(kind, id string) (string, error) {
	if !idRE.MatchString(id) {
		return "", fmt.Errorf("%w: attached file", core.ErrNotFound)
	}
	return filepath.Join(s.dir, kind, id), nil
}

// Stage stores an upload of the user and returns the ID to use it with.
func (s *Store) Stage(user, name string, src io.Reader) (id string, f core.Attachment, err error) {
	home, err := s.staged(user)
	if err != nil {
		return "", f, err
	}
	var used int64
	dirs, _ := os.ReadDir(home)
	for _, d := range dirs {
		n, _ := usage(filepath.Join(home, d.Name()))
		used += n
	}
	if len(dirs) >= limits.Files || used >= limits.Total {
		return "", f, fmt.Errorf("%w: too many files are uploaded and not used yet; send or remove some first", core.ErrInvalid)
	}
	id = core.NewID()
	dir := filepath.Join(home, id)
	path, size, err := Put(dir, name, src, Limits{Size: limits.Size, Total: limits.Total - used, Files: 1})
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", f, err
	}
	return id, core.Attachment{Name: filepath.Base(path), Size: size}, nil
}

// SessionUploader is the user to Stage as for what a session's agent uploads.
func SessionUploader(sessionID string) string { return "session-" + sessionID }

// DropUploads discards all a user has uploaded and not used.
func (s *Store) DropUploads(user string) error {
	home, err := s.staged(user)
	if err != nil {
		return err
	}
	return os.RemoveAll(home)
}

// Staged returns an upload of the user.
func (s *Store) Staged(user, id string) (core.InFile, error) {
	home, err := s.staged(user)
	if err != nil {
		return core.InFile{}, err
	}
	if idRE.MatchString(id) {
		dir := filepath.Join(home, id)
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.Type().IsRegular() && !strings.HasPrefix(e.Name(), ".") {
				return inFile(filepath.Join(dir, e.Name())), nil
			}
		}
	}
	return core.InFile{}, fmt.Errorf("%w: an attached file is no longer there; attach it again", core.ErrInvalid)
}

// Discard deletes an upload of the user, if it is still there.
func (s *Store) Discard(user, id string) error {
	home, err := s.staged(user)
	if err != nil {
		return err
	}
	if !idRE.MatchString(id) {
		return fmt.Errorf("%w: attached file", core.ErrNotFound)
	}
	return os.RemoveAll(filepath.Join(home, id))
}

// KeepForIdea copies files to an idea that is about to be stored.
func (s *Store) KeepForIdea(ideaID string, files []core.InFile) ([]core.Attachment, error) {
	return s.keep("ideas", ideaID, files)
}

// KeepForQuestion copies pictures to a question that is about to be asked.
func (s *Store) KeepForQuestion(questionID string, files []core.InFile) ([]core.Attachment, error) {
	return s.keep("questions", questionID, files)
}

func (s *Store) keep(kind, id string, files []core.InFile) ([]core.Attachment, error) {
	dir, err := s.sub(kind, id)
	if err != nil {
		return nil, err
	}
	kept, err := PutAll(dir, files, limits)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return kept, nil
}

// AddToIdea copies further files to an idea; those it has stay.
func (s *Store) AddToIdea(ideaID string, files []core.InFile) ([]core.Attachment, error) {
	if len(files) == 0 {
		return nil, nil
	}
	dir, err := s.sub("ideas", ideaID)
	if err != nil {
		return nil, err
	}
	added, err := PutAll(dir, files, limits)
	if err != nil {
		return nil, errors.Join(err, s.DropIdeaFiles(ideaID, added))
	}
	return added, nil
}

// DropIdeaFiles deletes some files of an idea.
func (s *Store) DropIdeaFiles(ideaID string, files []core.Attachment) error {
	var errs []error
	for _, a := range files {
		f, err := s.IdeaFile(ideaID, a.Name)
		if err != nil {
			continue // gone already
		}
		errs = append(errs, os.Remove(filepath.Join(s.dir, "ideas", ideaID, f.Name)))
	}
	return errors.Join(errs...)
}

// DropIdea deletes the files of an idea.
func (s *Store) DropIdea(ideaID string) error { return s.drop("ideas", ideaID) }

// DropQuestion deletes the pictures of a question.
func (s *Store) DropQuestion(questionID string) error { return s.drop("questions", questionID) }

func (s *Store) drop(kind, id string) error {
	dir, err := s.sub(kind, id)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// IdeaFile returns a file attached to an idea.
func (s *Store) IdeaFile(ideaID, name string) (core.InFile, error) {
	return s.find("ideas", ideaID, name)
}

// QuestionImage returns a picture of a question.
func (s *Store) QuestionImage(questionID, name string) (core.InFile, error) {
	return s.find("questions", questionID, name)
}

func (s *Store) find(kind, id, name string) (core.InFile, error) {
	dir, err := s.sub(kind, id)
	if err != nil {
		return core.InFile{}, err
	}
	return Find(dir, name)
}

// ForIdea returns the files a session started from the idea gets, and the
// names of those that are gone.
func (s *Store) ForIdea(idea core.Idea) (files []core.InFile, missing []string) {
	for _, a := range idea.Files {
		f, err := s.IdeaFile(idea.ID, a.Name)
		if err != nil {
			missing = append(missing, a.Name)
			continue
		}
		files = append(files, f)
	}
	return files, missing
}

// Needed says whether the files of an idea or a question are still wanted.
type Needed func(ctx context.Context, id string) (bool, error)

// Sweep deletes uploads nobody used for a day, and the files of the ideas
// and questions that do not need theirs any more.
func (s *Store) Sweep(ctx context.Context, ideas, questions Needed) error {
	var errs []error
	old := func(path string) bool {
		fi, err := os.Stat(path)
		return err == nil && time.Since(fi.ModTime()) > stagedAge
	}
	uploads, _ := filepath.Glob(filepath.Join(s.dir, "staged", "*", "*"))
	for _, dir := range uploads {
		if old(dir) {
			errs = append(errs, os.RemoveAll(dir))
		}
	}
	for kind, needed := range map[string]Needed{"ideas": ideas, "questions": questions} {
		dirs, _ := filepath.Glob(filepath.Join(s.dir, kind, "*"))
		for _, dir := range dirs {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// The files are there before what they belong to is.
			if !old(dir) {
				continue
			}
			keep, err := needed(ctx, filepath.Base(dir))
			if err == nil && !keep {
				err = os.RemoveAll(dir)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Mention adds the line to text that names attached files, as the console
// writes and reads it (lib/timeline.js). It has to stay the last one.
func Mention(text string, paths, missing []string) string {
	text = strings.TrimSpace(text)
	add := func(line string) {
		if text != "" {
			text += "\n\n"
		}
		text += line
	}
	if len(missing) > 0 {
		add("(These attached files could not be passed on: " + strings.Join(missing, ", ") + ")")
	}
	if len(paths) > 0 {
		add("Attached files: " + strings.Join(paths, ", "))
	}
	return text
}

func inFile(path string) core.InFile {
	return core.InFile{Name: filepath.Base(path), Open: func() (io.ReadCloser, error) { return os.Open(path) }}
}

// Find returns the file name in dir, which only Put wrote to.
func Find(dir, name string) (core.InFile, error) {
	path := filepath.Join(dir, name)
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return core.InFile{}, fmt.Errorf("%w: attached file", core.ErrNotFound)
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return core.InFile{}, fmt.Errorf("%w: the file %s is no longer kept", core.ErrNotFound, name)
	}
	return inFile(path), nil
}

// PutAll puts files into dir. After an error those already there stay.
func PutAll(dir string, files []core.InFile, lim Limits) ([]core.Attachment, error) {
	var out []core.Attachment
	for _, f := range files {
		src, err := f.Open()
		if err != nil {
			return out, fmt.Errorf("attached file %s: %w", f.Name, err)
		}
		path, size, err := Put(dir, f.Name, src, lim)
		src.Close()
		if err != nil {
			return out, err
		}
		out = append(out, core.Attachment{Name: filepath.Base(path), Size: size})
	}
	return out, nil
}

func usage(dir string) (used int64, files int) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
			used += fi.Size()
		}
	}
	return used, len(entries)
}

// Put stores src in dir. The name is reduced to a plain file name; a file of
// that name that exists already is kept and the new one gets a numbered name.
func Put(dir, name string, src io.Reader, lim Limits) (path string, size int64, err error) {
	clean, err := CleanName(name)
	if err != nil {
		return "", 0, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", 0, err
	}
	used, files := usage(dir)
	if files >= lim.Files {
		return "", 0, fmt.Errorf("%w: there are already %d attached files", core.ErrInvalid, files)
	}
	room := lim.Total - used
	if room <= 0 {
		return "", 0, fmt.Errorf("%w: there are already %d MiB of attached files", core.ErrInvalid, lim.Total>>20)
	}
	limit := min(lim.Size, room)

	// Written under a temporary name and renamed, so nobody reads half a
	// file and a refused upload leaves nothing behind.
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(src, limit+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, err
	}
	if n > limit {
		return "", 0, fmt.Errorf("%w: %q is larger than the %d MiB allowed for an attached file", core.ErrInvalid, clean, limit>>20)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return "", 0, err
	}
	path, err = linkUnique(tmp.Name(), dir, clean)
	return path, n, err
}

// linkUnique gives the uploaded file its final name without replacing an
// existing one: os.Link fails if the name is taken.
func linkUnique(tmp, dir, name string) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d%s", stem, i, ext)
		}
		path := filepath.Join(dir, candidate)
		err := os.Link(tmp, path)
		if err == nil {
			return path, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("%w: too many attached files named %q", core.ErrInvalid, name)
}

// CleanName reduces an uploaded file's name to something that is
// safe as a single path element and harmless in a shell command the agent
// may build from it.
func CleanName(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	var b strings.Builder
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			b.WriteRune(c)
		default:
			b.WriteByte('_')
		}
	}
	clean := strings.TrimLeft(b.String(), ".-")
	if len(clean) > MaxName {
		ext := filepath.Ext(clean)
		if len(ext) > 16 {
			ext = ""
		}
		clean = clean[:MaxName-len(ext)] + ext
	}
	if strings.Trim(clean, "._") == "" {
		return "", fmt.Errorf("%w: %q is not a usable file name", core.ErrInvalid, name)
	}
	return clean, nil
}
