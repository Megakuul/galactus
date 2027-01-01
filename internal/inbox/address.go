package inbox

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/core"
)

// maxPassNote bounds the word that goes along with a question, in characters.
const maxPassNote = 500

// addressed fills in whom an open question is for where that is not known yet
// or is somebody who cannot answer any more, so that none waits for nobody.
func (b *Inbox) addressed(ctx context.Context, q core.Question) core.Question {
	if q.Answered || q.For == core.Everyone {
		return q
	}
	if b.Concerns == nil || b.MayAnswer == nil {
		if q.For == "" {
			q.For = core.Everyone
		}
		return q
	}
	if q.For != "" && b.MayAnswer(ctx, q.For, q.ProjectID) {
		return q
	}
	q.For, q.PassedBy, q.PassNote = b.Concerns(ctx, q.SessionID, q.ProjectID), "", ""
	return q
}

// Pass hands an open question to another user, or to Everyone, with a word
// about why. Anybody who could answer it may do that; passing it to oneself
// takes it over.
func (b *Inbox) Pass(ctx context.Context, questionID, to, note string) (core.Question, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > maxPassNote {
		return core.Question{}, fmt.Errorf("%w: the note is longer than %d characters", core.ErrInvalid, maxPassNote)
	}
	b.mu.Lock()
	q, err := b.store.GetQuestion(ctx, questionID)
	if err != nil {
		b.mu.Unlock()
		return q, err
	}
	if q.Answered {
		b.mu.Unlock()
		return q, fmt.Errorf("%w: question %s is already answered", core.ErrConflict, questionID)
	}
	if to == "" || to != core.Everyone && b.MayAnswer != nil && !b.MayAnswer(ctx, to, q.ProjectID) {
		b.mu.Unlock()
		return q, fmt.Errorf("%w: that person cannot answer questions of this project", core.ErrInvalid)
	}
	if now := b.addressed(ctx, q); now.For == to {
		b.mu.Unlock()
		return now, nil // sent again, or somebody was faster
	}
	q.For, q.PassedBy, q.PassNote = to, core.Actor(ctx), note
	if err := b.store.PutQuestion(ctx, q); err != nil {
		b.mu.Unlock()
		return q, fmt.Errorf("store question: %w", err)
	}
	b.mu.Unlock()
	b.bus.Publish(core.TopicQuestion, q)
	return q, nil
}

// Readdress announces the open questions that are for somebody else now that
// people or what they may do changed.
func (b *Inbox) Readdress(ctx context.Context) error {
	open, err := b.Open(ctx, "")
	if err != nil {
		return err
	}
	for _, o := range open {
		b.mu.Lock()
		q, err := b.store.GetQuestion(ctx, o.ID)
		now := q
		if err == nil {
			now = b.addressed(ctx, q)
		}
		changed := err == nil && now.For != q.For
		if changed {
			err = b.store.PutQuestion(ctx, now)
		}
		b.mu.Unlock()
		if err != nil {
			return err
		}
		if changed {
			b.bus.Publish(core.TopicQuestion, now)
		}
	}
	return nil
}
