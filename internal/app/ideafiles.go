package app

import (
	"context"
	"errors"
	"fmt"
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
			return false, nil
		}
		if err != nil || idea.SessionID == "" {
			return true, err
		}
		return a.sessionNeedsFiles(ctx, idea.SessionID)
	}, func(ctx context.Context, questionID string) (bool, error) {
		q, err := a.Store.GetQuestion(ctx, questionID)
		if errors.Is(err, core.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return true, err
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

// passOnPick tells a session what the user picked when its agent asked with
// pictures and did not wait: the answer comes hours later, usually after the
// turn has ended, and the work that follows depends on it.
func (a *App) passOnPick(ctx context.Context, q core.Question) {
	if len(q.Images) == 0 || q.SessionID == "" {
		return
	}
	// The answer was checked when it was given, and the rest of the message is
	// the agent's: nobody is to be blocked for that.
	ctx = core.WithAuthor(ctx, "")
	if err := a.Sessions.Send(ctx, q.SessionID, pickMessage(q)); err != nil {
		a.log.Warn("the answer to a question with pictures could not be passed on", "question", q.ID, "session", q.SessionID, "err", err)
	}
}

func pickMessage(q core.Question) string {
	text := "The user answered your question " + q.ID + " (\"" + strings.Join(strings.Fields(q.Text), " ") + "\"):\n\n" + q.Answer
	if i := slices.Index(q.Options, q.Answer); i >= 0 && i < len(q.Images) {
		text += fmt.Sprintf("\n\nThat is picture %d of the question (%s).", i+1, q.Images[i].Name)
	}
	return text + "\n\nContinue with that. If you have acted on this answer already, there is nothing to do."
}
