package discord

import (
	"context"
	"slices"

	"github.com/megakuul/galactus/internal/core"
)

// DropProject deletes the channel of a project that is being deleted, with
// its threads, and the project's part of the history. The rest of what the
// store has about it is the caller's to delete.
func (b *Bot) DropProject(ctx context.Context, projectID string, sessionIDs []string) error {
	if projectID == "" {
		return core.ErrInvalid
	}
	b.chMu.Lock()
	defer b.chMu.Unlock()
	ch, err := b.kvGet(ctx, nsProjectChan, projectID)
	if err != nil {
		return err
	}
	if api := b.getAPI(); ch != "" && api != nil {
		if err := api.DeleteChannel(ch); err != nil && !isUnknown(err) {
			return err
		}
		b.forgetChannelLocked(ctx, ch)
	}
	b.histMu.Lock()
	defer b.histMu.Unlock()
	var h []histEntry
	if ok, err := b.kvGetJSON(ctx, nsMeta, metaHistory, &h); err != nil || !ok {
		return err
	}
	return b.kvPutJSON(ctx, nsMeta, metaHistory, slices.DeleteFunc(h, func(e histEntry) bool {
		return e.ProjectID == projectID || e.SessionID != "" && slices.Contains(sessionIDs, e.SessionID)
	}))
}
