package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

// DropProject ends all work in an archived project that is being deleted and
// deletes the files of its sessions and chats, what its sessions shared, and
// the conversations that a CLI left in the directory of an account. dir is
// the project's directory. The records are the caller's to delete.
func (m *Manager) DropProject(ctx context.Context, projectID, dir string) error {
	if projectID == "" || strings.ContainsAny(projectID, "/*?[") {
		return core.ErrInvalid
	}
	sessions, err := m.deps.Store.ListSessions(ctx, projectID)
	if err != nil {
		return err
	}
	for _, s := range sessions {
		if s.State == core.SessionClosed && m.lookup(s.ID) == nil {
			continue
		}
		if err := m.close(ctx, s.ID, "the project is being deleted", false); err != nil && !errors.Is(err, core.ErrNotFound) {
			return fmt.Errorf("closing session %s: %w", s.ID, err)
		}
	}
	refs, err := m.stopChats(ctx, projectID)
	if err != nil {
		return err
	}

	var errs []error
	if err := m.deps.Store.KVDelete(ctx, kvNamespace, repoKey+projectID); err != nil && !errors.Is(err, core.ErrNotFound) {
		errs = append(errs, err)
	}
	errs = append(errs, m.forgetGone(ctx, projectID))
	marks := []string{filepath.Clean(dir) + "/", "chat-" + projectID + "-"}
	for _, s := range sessions {
		marks = append(marks, s.ID)
		if s.AgentRef != "" {
			refs = append(refs, s.AgentRef)
		}
		m.dropPack(ctx, s.ID)
		errs = append(errs, m.removeFiles(ctx, s.ID))
	}
	chats, _ := filepath.Glob(filepath.Join(m.cfg.SessionsDir(), "chat-"+projectID+"-*"))
	for _, c := range chats {
		_, err := m.removeDir(ctx, m.cfg.SessionsDir(), filepath.Base(c))
		errs = append(errs, err)
	}
	for _, name := range m.projectCaches(projectID) {
		if _, err := m.cleanProjectCache(ctx, m.cfg.CachesDir(), name); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		} else if _, err := os.Lstat(filepath.Join(m.cfg.CachesDir(), name)); err == nil {
			errs = append(errs, errors.New("the shared caches of the project are still in use"))
		}
	}
	accounts, err := m.deps.Accounts.List(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, a := range accounts {
		adapter, err := adapterFor(a.Provider)
		if err != nil || a.ConfigDir == "" {
			continue
		}
		if oc, ok := adapter.(agent.OldConversations); ok {
			errs = append(errs, agent.ForgetConversations(oc, a.ConfigDir, refs, marks))
		}
	}
	return errors.Join(errs...)
}

// stopChats ends the answers being written in the project's chats and
// returns the conversations of all of them.
func (m *Manager) stopChats(ctx context.Context, projectID string) (refs []string, err error) {
	prefix := chatKey(projectID, "")
	var open []*chatAnswer
	m.mu.Lock()
	for key, a := range m.chats {
		if a != nil && strings.HasPrefix(key, prefix) {
			open = append(open, a)
		}
	}
	m.mu.Unlock()
	for _, a := range open {
		a.cancel()
		select {
		case <-a.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	stored, err := m.deps.Store.KVList(ctx, chatNamespace)
	if err != nil {
		return nil, err
	}
	for key := range stored {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		if rec, err := m.loadChat(ctx, key); err == nil && rec.Ref != "" {
			refs = append(refs, rec.Ref)
		}
	}
	return refs, nil
}
