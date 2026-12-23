package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// Limits for files attached to a session. Variables so tests can shrink them.
var (
	maxUploadSize  int64 = 32 << 20
	maxUploadTotal int64 = 256 << 20
	maxUploadFiles       = 200
)

const maxUploadName = 100

func (r *run) uploadsDir() string { return filepath.Join(r.base, "uploads") }

// AddFile stores a file the user attached (an image, a log, a spec) in the
// session's uploads directory and returns its path, which is the same inside
// the sandbox, so a message can refer to it. The directory is read-only for
// the agent. The name is reduced to a plain file name; a file of that name
// that exists already is kept and the new one gets a numbered name.
func (m *Manager) AddFile(ctx context.Context, sessionID, name string, src io.Reader) (string, error) {
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return "", err
	}
	clean, err := sanitizeFileName(name)
	if err != nil {
		return "", err
	}
	dir := r.uploadsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	var used int64
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
			used += fi.Size()
		}
	}
	if len(entries) >= maxUploadFiles {
		return "", fmt.Errorf("%w: session %s already has %d attached files", core.ErrInvalid, sessionID, maxUploadFiles)
	}
	room := maxUploadTotal - used
	if room <= 0 {
		return "", fmt.Errorf("%w: session %s already holds %d MiB of attached files", core.ErrInvalid, sessionID, maxUploadTotal>>20)
	}
	limit := maxUploadSize
	if room < limit {
		limit = room
	}

	// Written under a temporary name and renamed, so the agent never reads
	// half a file and a refused upload leaves nothing behind.
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(src, limit+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", fmt.Errorf("%w: %q is larger than the %d MiB allowed for an attached file", core.ErrInvalid, clean, limit>>20)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return "", err
	}
	path, err := linkUnique(tmp.Name(), dir, clean)
	if err != nil {
		return "", err
	}
	// Something happened in the session, though nothing was said yet: the
	// time after which it closes by itself starts again.
	r.update(func(*core.Session) {})
	r.note("file attached: "+path, map[string]any{"file": map[string]any{"path": path, "name": filepath.Base(path), "size": n}})
	return path, nil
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

// sanitizeFileName reduces an uploaded file's name to something that is
// safe as a single path element and harmless in a shell command the agent
// may build from it.
func sanitizeFileName(name string) (string, error) {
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
	if len(clean) > maxUploadName {
		ext := filepath.Ext(clean)
		if len(ext) > 16 {
			ext = ""
		}
		clean = clean[:maxUploadName-len(ext)] + ext
	}
	if strings.Trim(clean, "._") == "" {
		return "", fmt.Errorf("%w: %q is not a usable file name", core.ErrInvalid, name)
	}
	return clean, nil
}
