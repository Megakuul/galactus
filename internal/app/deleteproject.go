package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/onward"
)

const (
	// nsDeleting: ID of a project -> when its deletion began. The record
	// goes with the project's rows, so what is still there was cut off.
	nsDeleting = "app.deleting"

	// keyRewrite in "app": the database still has to be rewritten.
	keyRewrite = "rewrite"

	deletionInterval = time.Hour
)

// projectNamespaces are the key-value namespaces with records of single
// projects, sessions and so on. DeleteProject of the store removes those that
// name something of the project; the services have dropped by then what they
// keep in memory.
var projectNamespaces = []string{
	nsDeleting,
	"project", "session", "chat", onward.Namespace, "session-users", "shares",
	"preview.previews", "preview.reserved",
	"discord.project_channel", "discord.archived", "discord.session_thread", "discord.thread_session",
	"discord.question", "discord.approval", "project-trusted", "discord.message_question", "discord.session_seq", "discord.deployment",
	"discord.confirm", "discord.idea_files", "discord.quiet_queue", "discord.reminder",
}

// DeleteProject deletes a project and all that this installation knows about
// it. The repository on GitHub stays. The database comes last: until then
// everything can be found again, so a deletion that was cut off or failed
// halfway is repeated from the start (resumeDeletions).
func (a *App) DeleteProject(ctx context.Context, id string) (core.ProjectDeletion, error) {
	out, err := a.deleteProject(ctx, id)
	if err != nil && a.ctx.Err() != nil {
		err = core.ErrRestarting // the next galactusd goes on
	}
	return out, err
}

func (a *App) deleteProject(ctx context.Context, id string) (core.ProjectDeletion, error) {
	var none core.ProjectDeletion
	a.mu.Lock()
	if a.closing.Load() {
		a.mu.Unlock()
		return none, core.ErrRestarting
	}
	a.bg.Add(1)
	a.mu.Unlock()
	defer a.bg.Done()
	// One after the other. After a restart the one that was cut off may be on
	// already when it is asked for again.
	a.deleting.Lock()
	defer a.deleting.Unlock()
	if a.ctx.Err() != nil {
		return none, core.ErrRestarting
	}
	// It goes on when whoever asked for it is gone.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(a.ctx, cancel)()

	p, err := a.Projects.Get(ctx, id)
	if err != nil {
		return none, err
	}
	id = p.ID
	if err := a.Deployments.MayDropProject(ctx, id); err != nil {
		return none, err
	}
	if err := a.Store.KVPut(ctx, nsDeleting, id, []byte(time.Now().UTC().Format(time.RFC3339))); err != nil {
		return none, err
	}
	// Nothing new starts in an archived project.
	if err := a.Projects.Archive(ctx, id); err != nil {
		return none, err
	}
	sessions, err := a.Store.ListSessions(ctx, id)
	if err != nil {
		return none, err
	}
	ideas, err := a.Store.ListIdeas(ctx, id, false)
	if err != nil {
		return none, err
	}
	questions, err := a.Store.ListQuestions(ctx, id, false)
	if err != nil {
		return none, err
	}
	sessionIDs := make([]string, len(sessions))
	for i, s := range sessions {
		sessionIDs[i] = s.ID
	}

	step := func(what string, do func() error) error {
		if err := do(); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}
	// The agents first: they could write something new.
	err = step("sessions", func() error { return a.Sessions.DropProject(ctx, id, a.Projects.Dir(p)) })
	if err == nil {
		err = errors.Join(
			step("machines", func() error { return a.Nodes.DropProject(ctx, id) }),
			step("previews", func() error { return a.Previews.DropProject(ctx, id, sessionIDs) }),
			step("artifacts", func() error {
				var errs []error
				for _, s := range sessionIDs {
					errs = append(errs, a.AgentAPI.DeleteArtifacts(s))
				}
				return errors.Join(errs...)
			}),
			step("attachments", func() error {
				var errs []error
				for _, i := range ideas {
					errs = append(errs, a.Attachments.DropIdea(i.ID))
				}
				for _, q := range questions {
					errs = append(errs, a.Attachments.DropQuestion(q.ID))
				}
				for _, s := range sessionIDs {
					errs = append(errs, a.Attachments.DropUploads(attach.SessionUploader(s)))
				}
				return errors.Join(errs...)
			}),
			step("deployments", func() error { return a.Deployments.DropProject(ctx, id) }),
			step("tests", func() error { return a.tests.Forget(ctx, id) }),
			step("security reports", func() error { return a.Guard.DropProject(ctx, id) }),
			step("approvals", func() error { return a.Approval.DropProject(ctx, id) }),
			step("Discord", func() error { return a.Discord.DropProject(ctx, id, sessionIDs) }),
			step("repository copy", func() error { return a.Projects.DropProject(ctx, id) }),
		)
	}
	if err != nil {
		a.log.Error("deleting a project did not finish", "project", id, "error", err)
		return none, fmt.Errorf("the project is archived but not deleted completely, which is tried again every hour: %w", err)
	}
	if err := a.Store.KVPut(ctx, "app", keyRewrite, []byte("1")); err != nil {
		return none, err
	}
	if err := a.Store.DeleteProject(ctx, id, projectNamespaces); err != nil {
		return none, err
	}
	for _, s := range sessionIDs {
		a.Access.ForgetSession(ctx, s)
	}
	if err := a.Access.Forget(ctx, access.Project, id); err != nil {
		a.log.Warn("forgetting the shares of a deleted project", "error", err)
	}
	a.Bus.Publish(core.TopicProjectRemoved, id)
	if err := a.rewriteStore(ctx); err != nil {
		a.log.Warn("rewriting the database after a deletion; it is tried again every hour", "error", err)
	}
	a.log.Info("project deleted", "project", id, "sessions", len(sessions))
	return core.ProjectDeletion{OfflineNodes: a.Nodes.OfflineRemovals()}, nil
}

// rewriteStore removes what is deleted from the database's file too.
func (a *App) rewriteStore(ctx context.Context) error {
	if err := a.Store.Rewrite(ctx); err != nil {
		return err
	}
	return a.Store.KVDelete(ctx, "app", keyRewrite)
}

// resumeDeletions finishes deletions that were cut off or failed.
func (a *App) resumeDeletions(ctx context.Context) ([]any, error) {
	a.Nodes.RetryRemovals()
	if err := a.dropHalfImports(ctx); err != nil {
		return nil, err
	}
	open, err := a.Store.KVList(ctx, nsDeleting)
	if err != nil {
		return nil, err
	}
	var errs []error
	for id := range open {
		_, err := a.DeleteProject(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			err = a.Store.KVDelete(ctx, nsDeleting, id)
		}
		errs = append(errs, err)
	}
	if _, err := a.Store.KVGet(ctx, "app", keyRewrite); err == nil {
		errs = append(errs, a.rewriteStore(ctx))
	}
	return []any{"projects", len(open)}, errors.Join(errs...)
}
