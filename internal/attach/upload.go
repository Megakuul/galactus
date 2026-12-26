package attach

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// A large file arrives in pieces, over as many requests as the connection
// needs. What has arrived is on disk, also after a restart, and the browser
// asks how much that is and goes on from there. The size is said first, so
// what does not fit is refused before anything is sent.

const (
	partFile = ".part" // what has arrived
	metaFile = ".meta" // partMeta
	// abandonedAge is how long an unfinished upload is left alone when its
	// user needs the room for another one.
	abandonedAge = 10 * time.Minute
)

type partMeta struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Upload is the state of an upload that began.
type Upload struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"` // how much has arrived; Size when it is complete
}

// OffsetError: the piece does not begin where the last one ended.
type OffsetError struct{ Upload Upload }

func (e *OffsetError) Error() string {
	return fmt.Sprintf("the upload goes on at byte %d", e.Upload.Offset)
}
func (e *OffsetError) Unwrap() error { return core.ErrConflict }

// writer is the request that writes to an upload.
type writer struct {
	mu    sync.Mutex // held while writing
	users int
	stop  func() // ends the request that holds mu
}

// take makes the caller the only one who writes to the upload in dir. Whoever
// did is stopped: it is a request over a connection that broke, which this
// side has not noticed yet.
func (s *Store) take(dir string, stop ...func()) (release func()) {
	s.mu.Lock()
	w := s.writing[dir]
	if w == nil {
		w = &writer{}
		s.writing[dir] = w
	}
	w.users++
	if w.stop != nil {
		w.stop()
	}
	s.mu.Unlock()
	w.mu.Lock()
	s.mu.Lock()
	w.stop = nil
	if len(stop) > 0 {
		w.stop = stop[0]
	}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		w.stop = nil
		if w.users--; w.users == 0 {
			delete(s.writing, dir)
		}
		s.mu.Unlock()
		w.mu.Unlock()
	}
}

func (s *Store) room(n int64) error {
	if s.Room == nil {
		return nil
	}
	return s.Room(n)
}

func readMeta(dir string) (m partMeta, err error) {
	b, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	return m, err
}

// waiting is how much of the user's room is taken; an upload on its way counts
// with the size it will have. An error means that there cannot be more files.
func (s *Store) waiting(home string) (used int64, err error) {
	used, files := s.held(home)
	if files >= limits.Files || used >= limits.Total {
		return used, errTooMany()
	}
	return used, nil
}

func errTooMany() error {
	return fmt.Errorf("%w: too many files are uploaded and not used yet; send or remove some first", core.ErrInvalid)
}

// held is how much a user has uploaded or announced.
func (s *Store) held(home string) (used int64, files int) {
	dirs, _ := os.ReadDir(home)
	for _, d := range dirs {
		dir := filepath.Join(home, d.Name())
		if m, err := readMeta(dir); err == nil {
			used += m.Size
			continue
		}
		n, _ := usage(dir)
		used += n
	}
	return used, len(dirs)
}

// dropAbandoned deletes uploads of a user that stopped arriving.
func (s *Store) dropAbandoned(home string) {
	parts, _ := filepath.Glob(filepath.Join(home, "*", partFile))
	for _, p := range parts {
		if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > abandonedAge {
			_ = os.RemoveAll(filepath.Dir(p))
		}
	}
}

// arriving is what the uploads on their way still need on the disk.
func (s *Store) arriving() (n int64) {
	metas, _ := filepath.Glob(filepath.Join(s.dir, "staged", "*", "*", metaFile))
	for _, p := range metas {
		m, err := readMeta(filepath.Dir(p))
		fi, serr := os.Stat(filepath.Join(filepath.Dir(p), partFile))
		if err == nil && serr == nil {
			n += m.Size - fi.Size()
		}
	}
	return n
}

// CheckSize refuses a file that is too large wherever it is attached.
func CheckSize(name string, size int64) error {
	if size > limits.Size {
		return tooLarge(name, size, limits, limits.Total)
	}
	return nil
}

// Begin starts an upload of size bytes, or says why it cannot be taken.
func (s *Store) Begin(user, name string, size int64) (u Upload, err error) {
	home, err := s.staged(user)
	if err != nil {
		return u, err
	}
	clean, err := CleanName(name)
	if err != nil {
		return u, err
	}
	if size < 0 {
		return u, fmt.Errorf("%w: a file has no negative size", core.ErrInvalid)
	}
	if err := CheckSize(name, size); err != nil {
		return u, err
	}
	s.sizes.Lock()
	defer s.sizes.Unlock()
	used, err := s.waiting(home)
	if err != nil || used+size > limits.Total {
		s.dropAbandoned(home)
		if used, err = s.waiting(home); err != nil {
			return u, err
		}
	}
	if used+size > limits.Total {
		return u, fmt.Errorf("%w: files of %s are uploaded and not used yet, and with %s (%s) it would be more than %s; send or remove some first",
			core.ErrInvalid, MB(used), name, MB(size), MB(limits.Total))
	}
	if err := s.room(size + s.arriving()); err != nil {
		return u, err
	}
	u = Upload{ID: core.NewID(), Name: clean, Size: size}
	dir := filepath.Join(home, u.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return u, err
	}
	meta, err := json.Marshal(partMeta{Name: clean, Size: size})
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, partFile), nil, 0o600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, metaFile), meta, 0o600)
	}
	if err == nil && size == 0 {
		err = finish(dir, clean)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
	}
	return u, err
}

// Uploading returns how far an upload of the user is. A request that still
// writes to it is ended: who asks has lost its connection.
func (s *Store) Uploading(user, id string) (Upload, error) {
	dir, err := s.uploadDir(user, id)
	if err != nil {
		return Upload{}, err
	}
	defer s.take(dir)()
	return state(dir, id)
}

func (s *Store) uploadDir(user, id string) (string, error) {
	home, err := s.staged(user)
	if err != nil {
		return "", err
	}
	if !idRE.MatchString(id) {
		return "", fmt.Errorf("%w: upload", core.ErrNotFound)
	}
	return filepath.Join(home, id), nil
}

// state is called by who took dir.
func state(dir, id string) (Upload, error) {
	if m, err := readMeta(dir); err == nil {
		if fi, err := os.Stat(filepath.Join(dir, partFile)); err == nil {
			u := Upload{ID: id, Name: m.Name, Size: m.Size, Offset: fi.Size()}
			if u.Offset < u.Size {
				return u, nil
			}
			// Complete, but Galactus stopped before it said so.
			return u, finish(dir, m.Name)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && e.Name()[0] != '.' {
			return Upload{ID: id, Name: e.Name(), Size: fi.Size(), Offset: fi.Size()}, nil
		}
	}
	return Upload{}, fmt.Errorf("%w: the upload is not there any more", core.ErrNotFound)
}

// Append adds a piece that begins at offset. What arrives before src fails
// counts. stop ends the reading of src: another request took over.
func (s *Store) Append(user, id string, offset int64, src io.Reader, stop func()) (u Upload, err error) {
	dir, err := s.uploadDir(user, id)
	if err != nil {
		return u, err
	}
	defer s.take(dir, stop)()
	if u, err = state(dir, id); err != nil {
		return u, err
	}
	if offset != u.Offset {
		return u, &OffsetError{u}
	}
	if u.Offset == u.Size {
		return u, nil
	}
	// The others on their way count too, but only when one begins.
	if err := s.room(u.Size - u.Offset); err != nil {
		return u, err
	}
	f, err := os.OpenFile(filepath.Join(dir, partFile), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return u, err
	}
	n, err := io.Copy(f, io.LimitReader(src, u.Size-u.Offset))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	u.Offset += n
	if u.Offset < u.Size {
		return u, err
	}
	if extra, _ := io.ReadFull(src, make([]byte, 1)); extra > 0 {
		_ = os.RemoveAll(dir)
		return u, fmt.Errorf("%w: %s is larger than was said; attach it again", core.ErrInvalid, u.Name)
	}
	return u, finish(dir, u.Name)
}

// finish makes a complete upload one that can be used.
func finish(dir, name string) error {
	part := filepath.Join(dir, partFile)
	if err := os.Chmod(part, 0o644); err != nil {
		return err
	}
	if err := os.Rename(part, filepath.Join(dir, name)); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, metaFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
