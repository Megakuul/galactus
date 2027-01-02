package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// A question in a project chat is answered, whatever happens to galactusd
// meanwhile. The question is stored with a mark (chatRecord.Pending) that goes
// only in the same write that stores the answer, so a galactusd that finds
// one writes the answer. Ideas are filed after that write, under IDs it
// contains: an answer that is written again has filed nothing before, and a
// filing that is repeated adds only what is missing. Changes of ideas are such
// that doing them again does no harm.

// chatPending is the question at the end of a chat that has no answer yet.
type chatPending struct {
	// Author is who wrote it, for the guard.
	Author string `json:"author,omitempty"`
	// Tries counts how often in a row galactusd died while answering.
	Tries int `json:"tries,omitempty"`
}

const (
	// maxChatTries bounds the attempts at an answer that never gets to its
	// end: it may be what brings galactusd down. Orderly restarts do not count.
	maxChatTries = 5
	// maxQuestionID bounds the ID a client gives a question.
	maxQuestionID = 64
	// chatCutError is what a galactusd without the mark told the user; the
	// question is still open then.
	chatCutError = "Raincall was restarted while this was being answered. Ask again."
	// unansweredMaxAge: questions such a galactusd left are answered when
	// they are not older.
	unansweredMaxAge = 3 * 24 * time.Hour
)

var (
	errClosing = fmt.Errorf("session: galactusd is shutting down: %w", core.ErrRestarting)
	// errChatCut ends the reporting of an answer the next galactusd writes.
	errChatCut = fmt.Errorf("the answer follows when Raincall is back: %w", core.ErrRestarting)
)

// finish writes the answer and stores it. ctx names the user and does not end.
func (c *chatRun) finish(ctx context.Context, end func()) {
	m, a := c.m, c.answer
	run, cancel := context.WithTimeout(ctx, chatTimeout)
	defer cancel()
	go func() {
		select {
		case <-m.stop:
		case <-a.ctx.Done():
		case <-run.Done():
		}
		cancel()
	}()
	problem, cut := c.run(run)
	if cut {
		if c.rec.Pending != nil && c.rec.Pending.Tries > 0 {
			c.rec.Pending.Tries = 0 // an orderly end
		}
		if _, err := m.saveChat(ctx, c.project.ID, c.user, c.rec); err != nil {
			m.log.Error("session: cannot store a project chat", "chat", c.key, "err", err)
		}
		end()
		close(a.cut)
		return
	}
	var ideas []ideaOrder
	switch {
	case len(c.ideas) == 0:
	case run.Err() == nil:
		// Also of an answer that broke off: a complete idea was asked for.
		var left string
		ideas, left = c.planIdeas(ctx)
		problem = strings.TrimSpace(problem + "\n" + left)
	default:
		problem += " Nothing was done with the ideas."
	}
	msg := core.ChatMessage{Role: "assistant", Text: a.said(), Time: time.Now(), Error: problem, Agent: c.agent, Commit: c.commit}
	for _, i := range ideas {
		if !i.Change {
			msg.Ideas = append(msg.Ideas, core.ChatIdea{ID: i.ID, Text: i.Text, Priority: i.Priority})
		}
	}
	c.rec.Messages = append(c.rec.Messages, msg)
	c.rec.Pending, c.rec.Filing = nil, ideas
	rec, err := m.saveChat(ctx, c.project.ID, c.user, c.rec)
	if err != nil {
		m.log.Error("session: cannot store a project chat", "chat", c.key, "err", err)
	} else if len(ideas) > 0 {
		problem = m.fileChatIdeas(ctx, c.project.ID, c.user, rec)
	}
	if err == nil {
		for _, i := range rec.Messages[len(rec.Messages)-1].Ideas {
			a.emit(AsideEvent{Idea: &i})
		}
	}
	// Not busy any more before the last event: who sees it may ask again.
	end()
	if problem != "" {
		a.emit(AsideEvent{Error: problem})
	} else {
		a.emit(AsideEvent{Done: true})
	}
}

// fileChatIdeas does with the ideas what the chat's last answer says and
// records what was done. It returns the answer's problem.
func (m *Manager) fileChatIdeas(ctx context.Context, projectID, user string, rec chatRecord) string {
	last := &rec.Messages[len(rec.Messages)-1]
	var failed string
	last.Ideas, failed = m.fileIdeas(ctx, projectID, user, rec.Filing)
	last.Error = strings.TrimSpace(last.Error + "\n" + failed)
	rec.Filing = nil
	if _, err := m.saveChat(ctx, projectID, user, rec); err != nil {
		m.log.Error("session: cannot store a project chat", "chat", chatKey(projectID, user), "err", err)
	}
	return last.Error
}

// recoverChats goes on with the answers a restart cut off. They count as
// being written before it returns.
func (m *Manager) recoverChats(ctx context.Context) error {
	all, err := m.deps.Store.KVList(ctx, chatNamespace)
	if err != nil {
		return err
	}
	for key := range all {
		projectID, user, ok := strings.Cut(key, "/")
		if !ok {
			continue
		}
		rec, err := m.loadChat(ctx, key)
		if err != nil {
			m.log.Error("session: a project chat cannot be read", "chat", key, "err", err)
			continue
		}
		adoptUnanswered(&rec)
		as := ctx
		if user != "installation" {
			as = core.WithActor(ctx, user)
		}
		if len(rec.Filing) > 0 && len(rec.Messages) > 0 {
			m.fileChatIdeas(as, projectID, user, rec)
			continue
		}
		if rec.Pending == nil || len(rec.Messages) == 0 {
			continue
		}
		a, end, err := m.beginChat(key)
		if err != nil {
			return err
		}
		go m.resumeChat(as, projectID, user, rec, a, end)
	}
	return nil
}

// adoptUnanswered marks a recent question that a galactusd before the mark
// left without an answer.
func adoptUnanswered(rec *chatRecord) {
	n := len(rec.Messages)
	if rec.Pending == nil && n > 1 && rec.Messages[n-1].Error == chatCutError {
		n--
	}
	if rec.Pending != nil || n == 0 || rec.Messages[n-1].Role != "user" || time.Since(rec.Messages[n-1].Time) > unansweredMaxAge {
		return
	}
	rec.Messages = slices.Clone(rec.Messages[:n])
	rec.Pending = &chatPending{}
}

// resumeChat writes the answer to the question at the end of rec.
func (m *Manager) resumeChat(ctx context.Context, projectID, user string, rec chatRecord, a *chatAnswer, end func()) {
	question := rec.Messages[len(rec.Messages)-1]
	author := firstNonEmpty(rec.Pending.Author, core.Actor(ctx))
	ctx = core.WithAuthor(ctx, author)
	give := func(why string) {
		rec.Messages = append(rec.Messages, core.ChatMessage{Role: "assistant", Time: time.Now(), Error: why})
		rec.Pending = nil
		if _, err := m.saveChat(ctx, projectID, user, rec); err != nil {
			m.log.Error("session: cannot store a project chat", "chat", chatKey(projectID, user), "err", err)
		}
		end()
		a.emit(AsideEvent{Error: why})
	}
	project, err := m.deps.Projects.Get(ctx, projectID)
	switch copier, ok := m.deps.Projects.(lookCopier); {
	case errors.Is(err, core.ErrNotFound):
		end() // deleted with its chat
		a.emit(AsideEvent{Done: true})
	case err != nil:
		give("The project cannot be read: " + err.Error())
	case project.Archived:
		give("The project was archived before this was answered.")
	case !ok:
		give("The project store cannot give the chat a copy to read.")
	case !m.mayAsk(ctx, projectID):
		give("You may not use this project any more.")
	case rec.Pending.Tries >= maxChatTries:
		give("Raincall crashed each time it worked on this answer, so it does not try again by itself. An administrator finds the cause in the log of the galactus service. Then ask again.")
	default:
		rec.Pending.Tries++
		if rec, err = m.saveChat(ctx, projectID, user, rec); err != nil {
			m.log.Error("session: cannot store a project chat", "chat", chatKey(projectID, user), "err", err)
		}
		m.log.Info("session: answering a question a restart cut off", "project", project.Slug)
		c := &chatRun{m: m, project: project, copier: copier, user: user, author: author, key: chatKey(projectID, user), rec: rec, question: question.Text, answer: a}
		c.finish(ctx, end)
	}
}

// mayAsk reports whether ctx's user may still have a question answered.
func (m *Manager) mayAsk(ctx context.Context, projectID string) bool {
	user := core.Actor(ctx)
	if user == "" {
		return true
	}
	if g := m.deps.Guard; g != nil && g.Barred(ctx, user) {
		return false
	}
	if acc := m.deps.Access; acc != nil && !acc.MayUse(ctx, user, core.KindProject, projectID) {
		return false
	}
	return m.deps.MayDrive == nil || m.deps.MayDrive(ctx, user) == nil
}
