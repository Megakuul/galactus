package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

type options struct {
	demo  bool
	quiet bool
	// noReauth drops the fresh-confirmation requirement of destructive routes.
	noReauth bool
	big      int
	latency  time.Duration
	// as is who the demo answers as: admin (also ""), maintainer, member or guest.
	as string
	// speed divides every scripted delay. 1 is real time; the tests run the
	// same scripts hundreds of times faster instead of using other scripts.
	speed float64
}

// obj is a JSON object literal; the canned data is full of them.
type obj = map[string]any

type passkey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"` // null until used
	// User is whose way in it is.
	User string `json:"-"`
}

type queued struct {
	ID   string    `json:"id"`
	Text string    `json:"text"`
	Time time.Time `json:"time"`
	// Priority as in session.QueuedMessage.
	Priority core.Priority `json:"priority,omitempty"`
}

// place inserts a message as internal/session does.
func place(q []queued, msg queued) []queued {
	i := 0
	for i < len(q) && q[i].Priority.Rank() >= msg.Priority.Rank() {
		i++
	}
	return slices.Insert(slices.Clone(q), i, msg)
}

// artifact has the JSON shape of internal/agentapi/wire.Artifact.
type artifact struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
	SessionID string    `json:"session_id"`
	ProjectID string    `json:"project_id"`
	body      []byte
}

// logBuf is the output of a job or deployment. Followers poll it; done tells
// them to stop.
type logBuf struct {
	data []byte
	done bool
}

type backupSet struct {
	status    core.BackupStatus
	snapshots []core.BackupSnapshot
}

// runner is the goroutine playing a scripted turn in a session.
type runner struct {
	cancel context.CancelFunc
}

// subscriber is one reader of the event stream: the topics it asked for
// (none: all) and the user it is cut down for.
type subscriber struct {
	topics map[string]bool
	user   string
}

type sseMsg struct {
	topic string
	data  []byte
}

// server is the whole fake world behind one mutex. Methods whose comment says
// "locked" must be called with mu held.
type server struct {
	mu  sync.Mutex
	opt options
	rng *mrand.Rand
	gen int // makes tool IDs of successive live scripts differ

	// Side conversations: how many questions each has had.
	asides   map[string]int
	asideSeq int

	passkeys []passkey
	// logins maps a login session (cookie value; "demo" with -demo) to the
	// time until which it counts as confirmed by a fresh passkey assertion.
	logins     map[string]time.Time
	challenges map[string]challenge
	// who maps a login session to its user; a session that is not in it is
	// not logged in.
	who     map[string]string
	users   map[string]*user
	invites map[string]*invite // by token
	reports map[string]*core.GuardReport
	// approvals wait for the owner of a project, or were decided.
	approvals map[string]*core.Approval
	trusted   map[string][]string          // project ID -> user IDs
	shares    map[string]*share            // key: kind + "/" + ID
	seen      map[string]map[string]string // by user

	projects   map[string]*core.Project
	wentBack   map[string][]core.CodeState // by project, newest first
	memory     map[string]core.Memory
	sess       map[string]*core.Session
	events     map[string][]core.Event
	seq        map[string]int64
	queue      map[string][]queued
	runners    map[string]*runner
	pausedWork map[string]bool     // paused sessions whose turn was cut off
	noResume   map[string]bool     // sessions that do not continue by themselves after a limit
	turnJobs   map[string][]string // jobs started by the running turn, canceled on interrupt
	questions  map[string]*core.Question
	askTool    map[string]string // question ID -> tool_use ID of the blocked `galactus ask`
	ideas      map[string]*core.Idea
	onward     map[string]*core.Onward // by project
	ideaEdits  map[string]bool         // being changed: do not start by themselves
	accounts   map[string]*core.Account
	nodes      map[string]*core.Node
	nodeBase   map[string]float64 // resting CPU percent the load simulation returns to
	jobs       map[string]*core.Job
	chatty     map[string]func(n int) string // running jobs that keep printing
	chattyN    map[string]int
	machines   map[string]*core.MachineInstall
	clusters   map[string]*core.ClusterView
	logs       map[string]*logBuf // key: job ID or "dep:"+deployment ID
	previews   map[string]*core.Preview
	artifacts  map[string]*artifact // key: session ID + "/" + name
	files      map[string]demoFile  // see attachments.go
	uploads    map[string]bool      // attached files, same key
	prs        []core.PullRequestOpened
	deliveries []core.Delivered
	integ      integrations
	backupConf map[core.BackupKind]*core.BackupSetting

	atLimit      core.AtLimit
	cleanup      core.CleanupSettings
	followUp     core.FollowUpSettings
	checks       []core.DeliveryCheck
	disk         core.DiskSettings
	roomGone     map[string]bool // what room was made of in a session, by session/action
	diskCaches   uint64
	diskWork     []core.DiskWork
	diskMoved    map[string]bool // sessions on the second disk
	diskGone     map[string]bool // sessions whose files were removed
	autoIdeas    core.AutoIdeaSettings
	autoIdeasGen int // ends the starter of earlier settings

	keys        map[string]*core.SSHKey
	deployments map[string]*core.Deployment
	backups     map[string]*backupSet // key: project + "|" + cluster
	audit       []core.AuditEntry

	subs  map[chan sseMsg]subscriber
	push  map[string]json.RawMessage
	vapid string

	resume map[string][]step // the rest of turns that history left unfinished
	done   chan struct{}     // closed to stop the background activity
}

func newServer(opt options) *server {
	if opt.speed <= 0 {
		opt.speed = 1
	}
	key := randBytes(65)
	key[0] = 0x04 // uncompressed P-256 point marker, which is what browsers check first
	return &server{
		opt: opt,
		// A fixed seed keeps the procedurally generated session identical
		// between runs, so a scroll position can be compared across restarts.
		rng:         mrand.New(mrand.NewPCG(7, 11)),
		logins:      map[string]time.Time{},
		challenges:  map[string]challenge{},
		who:         map[string]string{},
		users:       map[string]*user{},
		invites:     map[string]*invite{},
		shares:      map[string]*share{},
		seen:        map[string]map[string]string{},
		projects:    map[string]*core.Project{},
		memory:      map[string]core.Memory{},
		sess:        map[string]*core.Session{},
		events:      map[string][]core.Event{},
		seq:         map[string]int64{},
		queue:       map[string][]queued{},
		runners:     map[string]*runner{},
		turnJobs:    map[string][]string{},
		pausedWork:  map[string]bool{},
		noResume:    map[string]bool{},
		questions:   map[string]*core.Question{},
		askTool:     map[string]string{},
		ideas:       map[string]*core.Idea{},
		onward:      map[string]*core.Onward{},
		ideaEdits:   map[string]bool{},
		reports:     map[string]*core.GuardReport{},
		approvals:   map[string]*core.Approval{},
		trusted:     map[string][]string{},
		autoIdeas:   core.DefaultAutoIdeaSettings,
		atLimit:     core.DefaultAtLimit,
		cleanup:     core.DefaultCleanupSettings,
		followUp:    core.DefaultFollowUpSettings,
		checks:      demoChecks(),
		disk:        core.DefaultDiskSettings,
		diskCaches:  4 << 30,
		diskMoved:   map[string]bool{},
		diskGone:    map[string]bool{},
		accounts:    map[string]*core.Account{},
		nodes:       map[string]*core.Node{},
		nodeBase:    map[string]float64{},
		jobs:        map[string]*core.Job{},
		chatty:      map[string]func(int) string{},
		chattyN:     map[string]int{},
		machines:    map[string]*core.MachineInstall{},
		logs:        map[string]*logBuf{},
		previews:    map[string]*core.Preview{},
		artifacts:   map[string]*artifact{},
		files:       map[string]demoFile{},
		uploads:     map[string]bool{},
		keys:        map[string]*core.SSHKey{},
		clusters:    map[string]*core.ClusterView{},
		deployments: map[string]*core.Deployment{},
		backups:     map[string]*backupSet{},
		subs:        map[chan sseMsg]subscriber{},
		push:        map[string]json.RawMessage{},
		vapid:       b64(key),
		resume:      map[string][]step{},
		done:        make(chan struct{}),
	}
}

// ------------------------------------------------------------------ timing

func (s *server) scaled(d time.Duration) time.Duration {
	return time.Duration(float64(d) / s.opt.speed)
}

// sleep waits for the scaled duration and reports false when ctx ended first.
func (s *server) sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(s.scaled(d))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// after runs f with the lock held once the scaled duration has passed.
func (s *server) after(d time.Duration, f func()) {
	time.AfterFunc(s.scaled(d), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		f()
	})
}

// --------------------------------------------------------------------- bus

const (
	topicSessionDelta   = "session.delta"
	topicPreviewRemoved = "preview.removed"
)

var allTopics = map[string]bool{
	core.TopicSessionEvent: true, core.TopicSessionState: true, topicSessionDelta: true,
	core.TopicQuestion: true, core.TopicIdea: true, core.TopicNode: true, core.TopicJob: true,
	core.TopicAccount: true, core.TopicPullRequest: true, core.TopicDelivery: true, core.TopicProject: true,
	core.TopicDeployment: true, core.TopicPreview: true, core.TopicClusters: true, core.TopicMachines: true, core.TopicDisk: true, core.TopicTrouble: true, core.TopicSeen: true, core.TopicApproval: true,
	topicPreviewRemoved: true, core.TopicNodeRemoved: true, core.TopicAccountRemoved: true, core.TopicProjectRemoved: true, core.TopicIdeaRemoved: true,
}

// publish: locked.
func (s *server) publish(topic string, payload any) {
	if a, ok := payload.(*core.Account); ok {
		a.Size = a.KnownSize()
	}
	if len(s.subs) == 0 {
		return
	}
	b, err := json.Marshal(payload)
	if err != nil {
		panic(fmt.Sprintf("devserver: unmarshalable %s payload: %v", topic, err))
	}
	for ch, sub := range s.subs {
		if len(sub.topics) > 0 && !sub.topics[topic] {
			continue
		}
		if !s.visible(s.users[sub.user], topic, payload) {
			continue
		}
		select {
		case ch <- sseMsg{topic, b}:
		default: // a slow subscriber drops, like on the real bus
		}
	}
}

// ---------------------------------------------------------------- sessions

// liveEventCap bounds the sessions that produce events forever.
const liveEventCap = 600

// appendEventAt stores an event without publishing it: locked.
func (s *server) appendEventAt(sid string, kind core.EventKind, data any, at time.Time) core.Event {
	b, err := json.Marshal(data)
	if err != nil {
		panic(fmt.Sprintf("devserver: unmarshalable %s event: %v", kind, err))
	}
	s.seq[sid]++
	e := core.Event{SessionID: sid, Seq: s.seq[sid], Time: at.UTC(), Kind: kind, Data: b}
	s.events[sid] = append(s.events[sid], e)
	return e
}

// appendEvent stores and publishes an event happening now: locked.
func (s *server) appendEvent(sid string, kind core.EventKind, data any) core.Event {
	e := s.appendEventAt(sid, kind, data, time.Now())
	if _, loops := loopSessions[sid]; loops {
		if evs := s.events[sid]; len(evs) > liveEventCap {
			// Copy so the dropped events can be collected.
			s.events[sid] = append([]core.Event(nil), evs[len(evs)-liveEventCap:]...)
		}
	}
	if ss := s.sess[sid]; ss != nil {
		ss.UpdatedAt = e.Time
	}
	s.publish(core.TopicSessionEvent, e)
	return e
}

// setState changes the state, records it as an event and announces the
// session: locked.
func (s *server) setState(sid string, st core.SessionState, detail string) {
	ss := s.sess[sid]
	if ss == nil {
		return
	}
	ss.State = st
	data := obj{"state": string(st), "detail": detail}
	if st == core.SessionLimited && !ss.LimitedUntil.IsZero() {
		data["until"] = ss.LimitedUntil.UTC().Format(time.RFC3339)
	}
	s.appendEvent(sid, core.EventState, data)
	s.publish(core.TopicSessionState, ss)
}

// stopRunner cancels the scripted turn of a session, and the jobs that turn
// started: locked. The runner appends nothing after this returns, because it
// checks its context under the lock.
func (s *server) stopRunner(sid string) {
	if r := s.runners[sid]; r != nil {
		r.cancel()
		delete(s.runners, sid)
	}
	for _, id := range s.turnJobs[sid] {
		if j := s.jobs[id]; j != nil && !jobEnded(j.State) && !j.Detach {
			s.endJob(id, core.JobCanceled, &proto.JobExit{ExitCode: -1, Reason: "cancelled"}, time.Now())
		}
	}
	delete(s.turnJobs, sid)
}

// startTurn plays a script in the session in real time: locked. When the
// script ran to its end the queue is delivered or the session turns idle.
func (s *server) startTurn(sid string, sc *script) {
	s.stopRunner(sid)
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{cancel: cancel}
	s.runners[sid] = r
	go func() {
		if !s.play(ctx, sid, sc.steps) {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.runners[sid] != r {
			return
		}
		delete(s.runners, sid)
		delete(s.turnJobs, sid)
		s.turnEnded(sid)
	}()
}

// note appends a state event that says something about the session without
// changing its state, as internal/session does (queued messages, attached
// files, terminals): locked.
func (s *server) note(sid, detail string, extra obj) {
	ss := s.sess[sid]
	if ss == nil {
		return
	}
	s.appendEvent(sid, core.EventState, stateData(ss.State, detail, ss.LimitedUntil, extra))
}

func stateData(st core.SessionState, detail string, until time.Time, extra obj) obj {
	data := obj{}
	for k, v := range extra {
		data[k] = v
	}
	data["state"], data["detail"] = string(st), detail
	if st == core.SessionLimited && !until.IsZero() {
		data["until"] = until.UTC().Format(time.RFC3339)
	}
	return data
}

// turnEnded delivers the next queued message and answers it, or turns the
// session idle: locked. One message per turn, like the real session manager.
func (s *server) turnEnded(sid string) {
	ss := s.sess[sid]
	if ss == nil || ss.State == core.SessionClosed {
		return
	}
	q := s.queue[sid]
	if len(q) == 0 {
		s.setState(sid, core.SessionIdle, "")
		return
	}
	s.queue[sid] = append([]queued(nil), q[1:]...)
	ss.QueuedMessages = len(s.queue[sid])
	// A delivered message keeps the ID it had in the queue, so the UI can
	// turn its "queued" bubble into the real one.
	s.appendEvent(sid, core.EventUser, obj{"text": q[0].Text, "id": q[0].ID})
	if ss.State != core.SessionRunning {
		s.setState(sid, core.SessionRunning, "")
	} else {
		s.publish(core.TopicSessionState, ss)
	}
	s.startTurn(sid, s.replyScript(ss.Agent, q[0].Text))
}

// interrupt ends the running turn: locked.
func (s *server) interrupt(sid string) {
	s.stopRunner(sid)
	s.appendEvent(sid, core.EventUser, obj{"synthetic": true, "text": "[Request interrupted by user]"})
	s.appendEvent(sid, core.EventUsage, obj{"duration_ms": 2100, "num_turns": 1, "total_cost_usd": 0.0002,
		"usage": obj{"input_tokens": 12, "output_tokens": 4}})
	if len(s.queue[sid]) > 0 {
		s.note(sid, "turn interrupted; continuing with the queued message", nil)
		s.turnEnded(sid)
		return
	}
	s.setState(sid, core.SessionIdle, "turn interrupted")
}

// pauseSession stops a session at once with a made-up status note; the real one
// takes the agent a turn to write: locked.
func (s *server) pauseSession(ss *core.Session) error {
	switch ss.State {
	case core.SessionClosed:
		return conflict("the session is closed")
	case core.SessionPaused:
		return nil
	case core.SessionRunning, core.SessionWaiting:
		s.stopRunner(ss.ID)
		s.appendEvent(ss.ID, core.EventUser, obj{"synthetic": true, "text": "[Request interrupted by user]"})
		s.note(ss.ID, "pausing: the agent is stopped and writes down where it is, then its processes and sub-agents end", obj{"pausing": true})
		s.appendEvent(ss.ID, core.EventAssistant, obj{"text": "**Status at the pause**\n\n1. The change is written, its tests are not run yet.\n2. Next: run the tests, then commit."})
		s.pausedWork[ss.ID] = true
	}
	ss.State = core.SessionPaused
	s.note(ss.ID, "Every process of the session has ended; resume it to continue. Messages sent until then are kept.", obj{"paused": true})
	s.publish(core.TopicSessionState, ss)
	return nil
}

// resumeSession continues a paused session: locked.
func (s *server) resumeSession(ss *core.Session) error {
	if ss.State == core.SessionLimited {
		s.note(ss.ID, "trying the account again at the user's request", obj{"resumed": true})
		s.turnEnded(ss.ID)
		return nil
	}
	if ss.State != core.SessionPaused {
		return conflict("the session is not paused")
	}
	if !s.pausedWork[ss.ID] {
		s.turnEnded(ss.ID)
		return nil
	}
	delete(s.pausedWork, ss.ID)
	const prompt = "The user has resumed this session. Continue exactly where you stopped."
	s.setState(ss.ID, core.SessionRunning, "resumed")
	s.appendEvent(ss.ID, core.EventUser, obj{"text": prompt, "auto": true})
	s.startTurn(ss.ID, s.replyScript(ss.Agent, prompt))
	return nil
}

// userMessage is a message from the user. While a turn runs it is queued,
// or with now it interrupts the turn and goes first; otherwise it is
// answered at once: locked.
func (s *server) userMessage(sid, text string, now bool) error {
	ss := s.sess[sid]
	msg := queued{ID: core.NewID(), Text: text, Time: time.Now().UTC()}
	paused := ss.State == core.SessionPaused
	limited := ss.State == core.SessionLimited && ss.LimitedUntil.After(time.Now())
	if ss.State == core.SessionClosed {
		for _, o := range s.sess {
			if o.HandoffFrom == sid {
				return conflict("session %s was handed over; its work goes on in session %s", sid, o.ID)
			}
		}
		s.setState(sid, core.SessionIdle, "opened again: the user wrote to it")
	}
	busy := ss.State == core.SessionRunning || ss.State == core.SessionWaiting || paused || limited && !now
	switch {
	case busy && now && !paused:
		s.queue[sid] = append([]queued{msg}, s.queue[sid]...)
		s.interrupt(sid)
		return nil
	case busy:
		if len(s.queue[sid]) >= 50 {
			return fmt.Errorf("session %s already has 50 messages waiting: %w", sid, core.ErrConflict)
		}
		s.queue[sid] = place(s.queue[sid], msg)
		n := len(s.queue[sid])
		ss.QueuedMessages = n
		detail := "message queued; it is delivered when the current turn ends"
		if n > 1 {
			detail = fmt.Sprintf("message queued behind %d others; it is delivered when the current turn ends", n-1)
		}
		if limited {
			detail = "message queued; it is delivered when the usage limit has lifted, at " + ss.LimitedUntil.Format(time.RFC3339)
		}
		if paused {
			detail = "message queued; it is delivered when the session is resumed"
		}
		s.note(sid, detail, obj{"queued": msg})
		s.publish(core.TopicSessionState, ss)
		return nil
	}
	s.appendEvent(sid, core.EventUser, obj{"text": text, "id": msg.ID})
	s.setState(sid, core.SessionRunning, "")
	s.startTurn(sid, s.replyScript(ss.Agent, text))
	return nil
}

// addArtifact stores a file an agent handed to the user. A second file of
// the same name replaces the first: locked.
func (s *server) addArtifact(sid, name string, body []byte, at time.Time) *artifact {
	sum := sha256.Sum256(body)
	a := &artifact{Name: name, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), CreatedAt: at.UTC(), SessionID: sid, body: body}
	if ss := s.sess[sid]; ss != nil {
		a.ProjectID = ss.ProjectID
	}
	s.artifacts[sid+"/"+name] = a
	return a
}

// pickAccount mirrors Accounts.Pick among the accounts u may use, with the
// same rule: locked.
func (s *server) pickAccount(u *user, provider core.AgentKind, model, prefer string) (*core.Account, string, error) {
	now := time.Now()
	usable := func(a *core.Account) bool {
		blocked, _ := a.For(model).Spendable(now).Blocked(now)
		return a.Provider == provider && !a.Disabled && !a.NeedsLogin && !blocked && s.levelOf(u, kindAccount, a.ID) >= levelUse
	}
	if a := s.accounts[prefer]; a != nil && usable(a) {
		return a, "", nil
	}
	var can []core.Account
	var until time.Time
	var logins []string
	for _, a := range sorted(s.accounts, func(a, b *core.Account) bool { return a.ID < b.ID }) {
		if usable(a) {
			c := a.For(model)
			c.Usage.WorkingSessions = 0
			for _, x := range s.sess {
				if x.AccountID == a.ID && x.Working(now) {
					c.Usage.WorkingSessions++
				}
			}
			can = append(can, c)
		} else if a.Provider == provider && !a.Disabled && a.NeedsLogin && s.levelOf(u, kindAccount, a.ID) >= levelUse {
			logins = append(logins, a.Label)
		} else if a.Provider == provider && !a.Disabled && s.levelOf(u, kindAccount, a.ID) >= levelUse {
			if _, t := a.For(model).Spendable(now).Blocked(now); until.IsZero() || t.Before(until) {
				until = t
			}
		}
	}
	if len(can) == 0 {
		return nil, "", &core.NoAccountError{Provider: provider, Until: until, NeedLogin: logins}
	}
	i, why := core.ChooseAccount(can, now)
	return s.accounts[can[i].ID], why, nil
}

// startSession starts a session for u, who needs to work in the project
// and to use the account it names: locked.
func (s *server) startSession(u *user, in core.StartSession) (*core.Session, error) {
	pr := s.projects[in.ProjectID]
	if pr == nil {
		return nil, fmt.Errorf("%w: project", core.ErrNotFound)
	}
	if err := s.allow(u, kindProject, pr.ID, levelUse); err != nil {
		return nil, err
	}
	agent := in.Agent
	if agent == "" {
		agent = pr.DefaultAgent
	}
	switch agent {
	case core.AgentClaude, core.AgentCodex, core.AgentGemini, core.AgentAntigravity:
	default:
		return nil, fmt.Errorf("%w: unknown agent %q", core.ErrInvalid, agent)
	}
	if in.AccountID != "" {
		a := s.accounts[in.AccountID]
		if a == nil {
			return nil, fmt.Errorf("%w: account", core.ErrNotFound)
		}
		if err := s.allow(u, kindAccount, a.ID, levelUse); err != nil {
			return nil, err
		}
		if a.Provider != agent {
			return nil, fmt.Errorf("%w: account %q is a %s account, not %s", core.ErrInvalid, a.Label, a.Provider, agent)
		}
	}
	for name, v := range map[string]string{"model": in.Model, "effort": in.Effort} {
		// They become arguments of the agent CLI.
		if len(v) > 100 || strings.ContainsAny(v, "\r\n") || strings.HasPrefix(v, "-") {
			return nil, fmt.Errorf("%w: %s must be one line of at most 100 characters that does not start with -", core.ErrInvalid, name)
		}
	}
	prefer := in.AccountID
	if prefer == "" {
		prefer = pr.AccountID
	}
	acct, why, err := s.pickAccount(u, agent, in.Model, prefer)
	if err != nil {
		return nil, err
	}
	if why == "" {
		why = "set for this project"
		if in.AccountID != "" {
			why = "chosen for this session"
		}
	}
	now := time.Now().UTC()
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = firstLine(in.Prompt)
	}
	if title == "" {
		title = "New session"
	}
	ss := &core.Session{ID: core.NewID(), ProjectID: pr.ID, AccountID: acct.ID, AccountWhy: why, Agent: agent, Title: title,
		State: core.SessionIdle, Branch: "galactus/" + slug(title), AgentRef: fakeRef(s.rng),
		CreatedAt: now, UpdatedAt: now, Model: in.Model, Effort: in.Effort}
	s.sess[ss.ID] = ss
	acct.Usage.ActiveSessions++
	s.publish(core.TopicAccount, acct)
	s.publish(core.TopicSessionState, ss)
	if strings.TrimSpace(in.Prompt) != "" {
		s.appendEvent(ss.ID, core.EventUser, obj{"text": in.Prompt})
		s.setState(ss.ID, core.SessionRunning, "")
		s.startTurn(ss.ID, s.replyScript(agent, in.Prompt))
	}
	return ss, nil
}

// -------------------------------------------------------------------- jobs

func jobEnded(st core.JobState) bool {
	return st == core.JobDone || st == core.JobFailed || st == core.JobCanceled
}

// putJob: locked.
func (s *server) putJob(j *core.Job) {
	s.jobs[j.ID] = j
	if s.logs[j.ID] == nil {
		s.logs[j.ID] = &logBuf{done: jobEnded(j.State)}
	}
	s.publish(core.TopicJob, j)
}

// jobPhase: locked.
func (s *server) jobPhase(id string, st core.JobState) {
	if j := s.jobs[id]; j != nil && !jobEnded(j.State) {
		j.State = st
		s.publish(core.TopicJob, j)
	}
}

// endJob: locked.
func (s *server) endJob(id string, st core.JobState, exit *proto.JobExit, at time.Time) {
	j := s.jobs[id]
	if j == nil || jobEnded(j.State) {
		return
	}
	j.State, j.Exit, j.EndedAt = st, exit, at.UTC()
	if exit != nil && exit.WallSeconds == 0 {
		exit.WallSeconds = math.Round(at.Sub(j.CreatedAt).Seconds()*10) / 10
	}
	if l := s.logs[id]; l != nil {
		l.done = true
	}
	delete(s.chatty, id)
	s.publish(core.TopicJob, j)
}

// logAppend: locked.
func (s *server) logAppend(key, text string) {
	l := s.logs[key]
	if l == nil {
		l = &logBuf{}
		s.logs[key] = l
	}
	l.data = append(l.data, text...)
}

// ----------------------------------------------------------------- helpers

func sorted[K comparable, V any](m map[K]V, less func(a, b V) bool) []V {
	out := make([]V, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return less(out[i], out[j]) })
	return out
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func hostOnly(h string) string {
	if i := strings.LastIndex(h, ":"); i > 0 && !strings.HasSuffix(h, "]") {
		return h[:i]
	}
	return h
}

func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
		if b.Len() > 40 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if r := []rune(s); len(r) > 80 {
		s = strings.TrimSpace(string(r[:80]))
	}
	return s
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

const idAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// randID returns n characters that start with a letter, which makes it a
// valid DNS label for preview hosts as well.
func randID(n int) string {
	b := randBytes(n)
	for i := range b {
		if i == 0 {
			b[i] = idAlphabet[int(b[i])%26]
		} else {
			b[i] = idAlphabet[int(b[i])%len(idAlphabet)]
		}
	}
	return string(b)
}

// fakeRef looks like the UUID the CLIs use for their own conversations.
func fakeRef(r *mrand.Rand) string {
	return fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", r.Uint32(), r.Uint32()&0xffff, r.Uint32()&0xfff, r.Uint32()&0xfff, r.Uint64()&0xffffffffffff)
}

// storePath is a plausible /nix/store system path derived from a name.
func storePath(name string) string {
	const nixChars = "0123456789abcdfghijklmnpqrsvwxyz"
	h := uint64(1469598103934665603)
	var b [32]byte
	for i := range b {
		for _, c := range []byte(name) {
			h = (h ^ uint64(c) ^ uint64(i)) * 1099511628211
		}
		b[i] = nixChars[h>>59]
	}
	return "/nix/store/" + string(b[:]) + "-nixos-system-" + name
}
