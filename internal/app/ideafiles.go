package app

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/discord"
	"github.com/megakuul/galactus/internal/inbox"
	"github.com/megakuul/galactus/internal/session"
)

// attachmentsPruneInterval is how often files nobody needs are looked for.
const attachmentsPruneInterval = 6 * time.Hour

// ideaFiles hands over what was attached to an idea, on Discord (where the
// bot fetches it only now) or in the console.
type ideaFiles struct {
	discord  *discord.Bot
	store    *attach.Store
	ideas    *inbox.Inbox
	sessions *session.Manager
	log      *slog.Logger
}

func (f ideaFiles) IdeaHasFiles(ctx context.Context, ideaID string) bool {
	idea, err := f.ideas.GetIdea(ctx, ideaID)
	return err == nil && len(idea.Files) > 0 || f.discord.IdeaHasFiles(ctx, ideaID)
}

func (f ideaFiles) AddIdeaFiles(ctx context.Context, sessionID, ideaID, text string) string {
	text = f.discord.AddIdeaFiles(ctx, sessionID, ideaID, text)
	idea, err := f.ideas.GetIdea(ctx, ideaID)
	if err != nil {
		f.log.Error("an idea's files could not be handed over", "idea", ideaID, "err", err)
		return text
	}
	files, missing := f.store.ForIdea(idea)
	var paths []string
	for _, file := range files {
		path, err := f.add(ctx, sessionID, file)
		if err != nil {
			f.log.Error("an idea's file could not be handed over", "idea", ideaID, "name", file.Name, "err", err)
			missing = append(missing, file.Name)
			continue
		}
		paths = append(paths, path)
	}
	return attach.Mention(text, paths, missing)
}

func (f ideaFiles) add(ctx context.Context, sessionID string, file core.InFile) (string, error) {
	src, err := file.Open()
	if err != nil {
		return "", err
	}
	defer src.Close()
	return f.sessions.AddFile(ctx, sessionID, file.Name, src)
}

// pruneAttachments deletes uploads that were never used, and the files of
// ideas and questions whose session was closed a week ago or deleted.
func (a *App) pruneAttachments(ctx context.Context) ([]any, error) {
	return nil, a.Attachments.Sweep(ctx, func(ctx context.Context, ideaID string) (bool, error) {
		idea, err := a.Store.GetIdea(ctx, ideaID)
		if errors.Is(err, core.ErrNotFound) {
			return a.ideaHeld(ctx, ideaID)
		}
		if err != nil || idea.SessionID == "" {
			return true, err
		}
		if strings.HasPrefix(idea.SessionID, importedSession) {
			return idea.Done == "", nil // it can be started again
		}
		return a.sessionNeedsFiles(ctx, idea.SessionID)
	}, func(ctx context.Context, questionID string) (bool, error) {
		q, err := a.Store.GetQuestion(ctx, questionID)
		if errors.Is(err, core.ErrNotFound) {
			// The pictures of a request to the owner of a project are kept like
			// those of a question.
			ap, err := a.Approval.Get(ctx, questionID)
			if errors.Is(err, core.ErrNotFound) {
				return false, nil
			}
			return err != nil || ap.Open() || time.Since(ap.DecidedAt) < 7*24*time.Hour, err
		}
		if err != nil {
			return true, err
		}
		if q.SessionID == "" { // imported
			return !q.Answered, nil
		}
		return a.sessionNeedsFiles(ctx, q.SessionID)
	})
}

func (a *App) sessionNeedsFiles(ctx context.Context, sessionID string) (bool, error) {
	s, err := a.Store.GetSession(ctx, sessionID)
	if errors.Is(err, core.ErrNotFound) {
		return false, nil
	}
	if err != nil || s.State != core.SessionClosed {
		return true, err
	}
	return time.Since(s.UpdatedAt) < 7*24*time.Hour, nil
}

// ideaHeld reports whether an idea waits for the owner of its project.
func (a *App) ideaHeld(ctx context.Context, ideaID string) (bool, error) {
	all, err := a.Guard.Reports(ctx)
	return err != nil || slices.ContainsFunc(all, func(r core.GuardReport) bool {
		return r.Closed.IsZero() && r.Then != nil && r.Then.Idea != nil && r.Then.Idea.ID == ideaID
	}), err
}
