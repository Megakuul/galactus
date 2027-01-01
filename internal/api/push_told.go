package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// What the devices were told outlives a restart, and at a start the present is
// held against it: what happened while nobody listened is told then, and
// nothing twice.

const (
	nsPushTold = "push_told" // tag of a notification -> toldRecord
	// keyTold in nsPush: the record is kept. Without it Galactus has just
	// learnt to keep one, and nobody is to be told of everything there is.
	keyTold = "told"

	// toldFor is how long an end of a deployment is remembered, and how far
	// back catchUp looks for one.
	toldFor = 7 * 24 * time.Hour
)

// pushRetries are the waits before a push that a push service did not take is
// sent again.
var pushRetries = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 20 * time.Minute, time.Hour}

type toldRecord struct {
	State string    `json:"state,omitempty"`
	At    time.Time `json:"at"`
	Onto  string    `json:"onto,omitempty"` // of a deployment, see failedOnto
	// For is who was told (Server.concerns), "" when that was not recorded.
	For string `json:"for,omitempty"`
}

// record is what is remembered of a notification about m.
func (p *pusher) record(m core.Message) toldRecord {
	ctx, cancel := context.WithTimeout(p.s.ctx, 3*time.Second)
	defer cancel()
	rec := toldRecord{At: p.s.now(), For: p.s.concerns(ctx, m.Payload)}
	switch v := deref(m.Payload).(type) {
	case core.Session:
		rec.State = string(v.State)
	case core.Deployment:
		rec.State, rec.Onto = string(v.State), v.ProjectID+"/"+v.ClusterID
	}
	return rec
}

// keep stores that the devices were told, once they were. A restart before
// that tells them again, under the same tag, which replaces the first.
func (p *pusher) keep(tag string, rec toldRecord) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.s.ctx), 5*time.Second)
	defer cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.news[tag] != rec {
		return // settled, or replaced by something newer meanwhile
	}
	b, _ := json.Marshal(rec)
	if err := p.s.deps.Store.KVPut(ctx, nsPushTold, tag, b); err != nil {
		p.s.log.Warn("api: storing what was announced", "tag", tag, "err", err)
	}
}

// forget drops what is settled.
func (p *pusher) forget(tags []string) {
	ctx, cancel := context.WithTimeout(p.s.ctx, 5*time.Second)
	defer cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, tag := range tags {
		if _, ok := p.news[tag]; ok {
			delete(p.news, tag)
			_ = p.s.deps.Store.KVDelete(ctx, nsPushTold, tag)
		}
	}
}

// stillNews reports whether a notification is worth another attempt.
func (p *pusher) stillNews(tag string, rec toldRecord) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.news[tag] == rec
}

// loadTold brings back what the devices were told before the restart.
func (p *pusher) loadTold(ctx context.Context) error {
	all, err := p.s.deps.Store.KVList(ctx, nsPushTold)
	if err != nil {
		return err
	}
	for tag, raw := range all {
		var rec toldRecord
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		kind, id, _ := strings.Cut(tag, "-")
		if kind == "deployment" && p.s.now().Sub(rec.At) > toldFor {
			_ = p.s.deps.Store.KVDelete(ctx, nsPushTold, tag)
			continue
		}
		p.news[tag] = rec
		switch kind {
		case "question":
			p.seenQ[id] = rec.For
			p.seenOrder = append(p.seenOrder, id)
		case "session":
			p.lastState[id] = core.SessionState(rec.State)
		case "deployment":
			p.seenDeploy[id] = core.DeploymentState(rec.State)
			p.seenDeployOrder = append(p.seenDeployOrder, id)
			p.failedOnto[rec.Onto] = newest(append(p.failedOnto[rec.Onto], tag))
		case "login":
			p.lostLogins[id] = true
		}
	}
	return nil
}

// present is what a device can be told of, as it is now.
type present struct {
	questions   []core.Question // the open ones
	sessions    []core.Session
	deployments []core.Deployment // the newest first
	accounts    []core.Account
}

// loadPresent is replaced in tests.
var loadPresent = (*Server).present

func (s *Server) present(ctx context.Context) (now present, err error) {
	if now.questions, err = s.deps.Inbox.Open(ctx, ""); err != nil {
		return now, fmt.Errorf("questions: %w", err)
	}
	if now.sessions, err = s.deps.Store.ListSessions(ctx, ""); err != nil {
		return now, fmt.Errorf("sessions: %w", err)
	}
	if s.deps.Deployments != nil {
		if now.deployments, err = s.deps.Deployments.List(ctx, "", "", 200); err != nil {
			return now, fmt.Errorf("deployments: %w", err)
		}
	}
	if now.accounts, err = s.deps.Accounts.List(ctx); err != nil {
		return now, fmt.Errorf("accounts: %w", err)
	}
	return now, nil
}

// catchUp hears the present as if it had just been announced. Handling a
// message drops what was told already.
func (p *pusher) catchUp() {
	ctx, cancel := context.WithTimeout(p.s.ctx, time.Minute)
	defer cancel()
	now, err := loadPresent(p.s, ctx)
	if err != nil {
		p.s.log.Warn("api: cannot tell what happened before the start", "err", err)
		return
	}
	_, err = p.s.deps.Store.KVGet(ctx, nsPush, keyTold)
	first := err != nil
	hear := func(topic string, payload any) {
		m := core.Message{Topic: topic, Payload: payload}
		if !first {
			p.handle(m)
			return
		}
		p.settled(m)
		if n := p.notification(m); n != nil {
			rec := p.record(m)
			p.mu.Lock()
			p.news[n.Tag] = rec
			p.mu.Unlock()
			p.keep(n.Tag, rec)
		}
	}

	open := map[string]bool{}
	for _, q := range now.questions {
		open["question-"+q.ID] = true
		hear(core.TopicQuestion, q)
	}
	was := map[string]bool{}
	var gone []string // questions answered, or closed with their session
	p.mu.Lock()
	for tag := range p.news {
		was[tag] = true
		if strings.HasPrefix(tag, "question-") && !open[tag] {
			gone = append(gone, tag)
		}
	}
	p.mu.Unlock()
	p.forget(gone)
	for _, s := range now.sessions {
		if was["session-"+s.ID] || told(s.State) {
			hear(core.TopicSessionState, s)
		}
	}
	// A failure that a later deployment made good is no news any more.
	good := map[string]bool{}
	var ended []core.Deployment
	for _, d := range now.deployments {
		if d.EndedAt.IsZero() || p.s.now().Sub(d.EndedAt) > toldFor {
			continue
		}
		onto := d.ProjectID + "/" + d.ClusterID
		if !good[onto] || d.State != core.DeployFailed && d.State != core.DeployRolledBack {
			ended = append(ended, d)
		}
		good[onto] = good[onto] || d.State == core.DeployLive || d.State == core.DeployRolledBack
	}
	for _, d := range slices.Backward(ended) {
		hear(core.TopicDeployment, d)
	}
	for _, a := range now.accounts {
		switch {
		case !a.NeedsLogin:
			hear(core.TopicAccount, a)
		case !p.lostLogins[a.ID]:
			hear(core.TopicAccountLogin, a)
		}
	}
	if first {
		if err := p.s.deps.Store.KVPut(ctx, nsPush, keyTold, []byte("1")); err != nil {
			p.s.log.Warn("api: storing what was announced", "err", err)
		}
	}
}
