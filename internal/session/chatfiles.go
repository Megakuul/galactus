package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
)

// Files attached to questions of a project chat. They are kept as long as
// their message is, beside the CLI's directory of the chat, which goes
// whenever its conversation starts anew. The chat's sandbox sees them
// read-only at the same path.

func (m *Manager) chatFilesDir(projectID, user string) string {
	return m.chatDir(projectID, user) + "-files"
}

// OpenChatFile returns a file attached in the chat of ctx's user.
func (m *Manager) OpenChatFile(ctx context.Context, projectID, name string) (core.InFile, error) {
	// The ID becomes part of a path.
	p, err := m.deps.Projects.Get(ctx, projectID)
	if err != nil {
		return core.InFile{}, err
	}
	return attach.Find(m.chatFilesDir(p.ID, chatUser(ctx)), name)
}

// keepChatFiles copies files to the chat.
func (m *Manager) keepChatFiles(projectID, user string, files []core.InFile) ([]core.Attachment, error) {
	if len(files) == 0 {
		return nil, nil
	}
	dir := m.chatFilesDir(projectID, user)
	kept, err := attach.PutAll(dir, files, uploadLimits)
	if err != nil {
		m.dropChatFiles(dir, kept)
		return nil, chatFull(err)
	}
	return kept, nil
}

func chatFull(err error) error {
	if errors.Is(err, core.ErrInvalid) {
		err = fmt.Errorf("%w (forgetting the chat removes its files)", err)
	}
	return err
}

func (m *Manager) dropChatFiles(dir string, files []core.Attachment) {
	for _, f := range files {
		if err := os.Remove(filepath.Join(dir, f.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			m.log.Warn("session: a file of a project chat could not be deleted", "err", err)
		}
	}
}

func chatFilePaths(dir string, files []core.Attachment) []string {
	var out []string
	for _, f := range files {
		out = append(out, filepath.Join(dir, f.Name))
	}
	return out
}
