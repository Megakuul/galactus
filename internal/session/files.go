package session

import (
	"context"
	"io"
	"path/filepath"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
)

// uploadLimits are for the files attached to one session. A variable so tests
// can shrink them.
var uploadLimits = attach.DefaultLimits

func (r *run) uploadsDir() string { return filepath.Join(r.base, "uploads") }

// AddFile stores a file the user attached (an image, a log, a spec) in the
// session's uploads directory and returns its path, which is the same inside
// the sandbox, so a message can refer to it. The directory is read-only for
// the agent. The name is reduced to a plain file name; a file of that name
// that exists already is kept and the new one gets a numbered name.
func (m *Manager) AddFile(ctx context.Context, sessionID, name string, src io.Reader) (string, error) {
	r, err := m.awake(ctx, sessionID)
	if err != nil {
		return "", err
	}
	path, n, err := r.addScreened(ctx, name, src)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	if r.meta.addAsked(core.AskedFile, askers(ctx)...) {
		r.saveMetaLocked()
	}
	r.mu.Unlock()
	// Something happened in the session, though nothing was said yet: the
	// time after which it closes by itself starts again.
	r.update(func(*core.Session) {})
	r.note("file attached: "+path, map[string]any{"file": map[string]any{"path": path, "name": filepath.Base(path), "size": n}})
	return path, nil
}

// CheckFile refuses a file of size bytes that the session has no room for,
// before it is sent.
func (m *Manager) CheckFile(ctx context.Context, sessionID, name string, size int64) error {
	if _, err := m.deps.Store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	dir := (&run{base: filepath.Join(m.cfg.SessionsDir(), sessionID)}).uploadsDir()
	return attach.Check(dir, name, size, uploadLimits)
}

// CheckChatFile is CheckFile for the project chat of ctx's user.
func (m *Manager) CheckChatFile(ctx context.Context, projectID, name string, size int64) error {
	p, err := m.deps.Projects.Get(ctx, projectID)
	if err != nil {
		return err
	}
	return chatFull(attach.Check(m.chatFilesDir(p.ID, chatUser(ctx)), name, size, uploadLimits))
}

// placeFiles puts what came with the first message where the session will
// find it, before the session runs, and returns the message that names it. A
// file that cannot be copied does not keep the session from starting.
func (m *Manager) placeFiles(sessionID, prompt string, files []core.InFile) string {
	if len(files) == 0 {
		return prompt
	}
	base := filepath.Join(m.cfg.SessionsDir(), sessionID)
	dir := (&run{base: base}).uploadsDir()
	var paths, missing []string
	err := m.disks.Mkdir(base)
	for _, f := range files {
		var kept []core.Attachment
		ferr := err
		if ferr == nil {
			kept, ferr = attach.PutAll(dir, []core.InFile{f}, uploadLimits)
		}
		if ferr != nil {
			m.log.Error("session: an attached file could not be copied", "session", sessionID, "name", f.Name, "err", ferr)
			missing = append(missing, f.Name)
			continue
		}
		paths = append(paths, filepath.Join(dir, kept[0].Name))
	}
	return attach.Mention(prompt, paths, missing)
}
