package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

// message is one prompt waiting for the agent.
type message struct {
	// ID is stable from the moment the message is accepted: it names the
	// message in the "queued" state event, in the user event when it is
	// delivered, and in CancelQueued.
	ID   string    `json:"id"`
	Text string    `json:"text"`
	Time time.Time `json:"time"`
	// Priority places the message among those waiting.
	Priority core.Priority `json:"priority,omitempty"`
	// By is the user who asked, "" for nobody in particular.
	By string `json:"by,omitempty"`
	// Author is the user who wrote Text, "" for the installation (Discord,
	// an agent that delegates). It is who answers for it (screen.go).
	Author string `json:"author,omitempty"`
	// From are all whose words it is, for the lock in front of deliveries
	// (askedby.go); "" is somebody nobody can name. Inner: an agent wrote it.
	From  []string `json:"from,omitempty"`
	Inner bool     `json:"inner,omitempty"`
	// Others are further users whose words are in it, such as answers.
	Others []string `json:"others,omitempty"`
	// Title is the title the author gave the session with this message.
	Title string `json:"title,omitempty"`
	// Checked: the message was judged and may reach the agent.
	Checked bool `json:"checked,omitempty"`
	// Auto marks a prompt Galactus wrote itself (memory reminder, handoff,
	// continuation after a terminal attach or a usage limit). It belongs to
	// the user turn before it: the memory check is not restarted for it.
	Auto bool `json:"auto,omitempty"`
	// own marks the first message of a session that Galactus wrote on a
	// user's click.
	own bool
	// NoMemory skips the memory check after the turn.
	NoMemory bool `json:"no_memory,omitempty"`
	// OwnWork marks an Auto prompt that starts work of its own: the memory
	// check measures from it like from a user's message.
	OwnWork bool `json:"own_work,omitempty"`
	// Continues is the message of the cut off turn this Auto prompt picks up.
	Continues string `json:"continues,omitempty"`
	// handoff marks the last turn of a session that is being handed off. It
	// is never stored: after a restart there is no handoff to finish.
	handoff bool
	// Pause marks the turn in which the agent writes down its status, the
	// only one that runs while the session is being paused.
	Pause bool `json:"pause,omitempty"`
	// FollowUp marks a check of a session at rest, Answer the delivery of
	// what the user answered (followup.go).
	FollowUp bool `json:"follow_up,omitempty"`
	Answer   bool `json:"answer,omitempty"`
	// Repo marks the warning of what the check of the repository found while
	// the agent was at work (repotext.go).
	Repo bool `json:"repo,omitempty"`
	// Now: the user wants it delivered whatever else the server is doing.
	Now bool `json:"now,omitempty"`
	// Noted: the conversation says that it is in the queue.
	Noted bool `json:"noted,omitempty"`
	// Shown: the message is in the conversation already. Its turn did not
	// take place because no account had a login (login.go).
	Shown bool `json:"shown,omitempty"`
	// done receives how the turn ended; only for callers in this process.
	done chan agent.TurnEnd
}

// turn is the turn in progress.
type turn struct {
	begun     time.Time
	interrupt chan struct{} // closed to ask the turn to stop
	once      sync.Once
	ended     chan struct{} // closed when the turn is over
	// forAttach: the turn is stopped to make room for a terminal and is
	// continued after the terminal is detached.
	forAttach atomic.Bool
	// forHeadroom: the turn is stopped because the account has only left
	// what its owner keeps free, and is continued after the reset.
	forHeadroom atomic.Bool
	// forDisk: the turn is stopped because a disk is about to fill up, and is
	// continued when there is room (diskhold.go).
	forDisk atomic.Bool
}

func (t *turn) stop() { t.once.Do(func() { close(t.interrupt) }) }

// stopForHeadroom is stop, unless somebody else has stopped the turn before.
func (t *turn) stopForHeadroom() {
	t.once.Do(func() {
		t.forHeadroom.Store(true)
		close(t.interrupt)
	})
}

// run is the runtime of one session in this process.
type run struct {
	m  *Manager
	id string
	// ready is closed when activate has finished; err is its result.
	ready chan struct{}
	err   error

	// Side conversations (aside.go).
	asides asides

	// Set by activate, constant afterwards.
	adapter agent.Adapter
	bin     string
	dir     string
	base    string // <data>/sessions/<id>
	// configDir is the CLI's config directory for this session: private to
	// it (config.go).
	configDir string
	// leave is the account the next turn moves to, away from a long usage
	// limit; under mu.
	leave core.Picked
	// left are the accounts it tried to leave, and when; under mu.
	left map[string]time.Time
	// repo is what the agent was told of the repository's check; under mu.
	repo        repoWatch
	socket      string
	closeSocket func() error
	extraRO     []string
	egress      *egress
	nix         *nixStore // the way to the project's store; nil without one
	deltas      *coalescer
	wake        chan struct{}
	trim        chan struct{} // end the process if it is at rest (capacity.go)
	stopped     chan struct{}
	loopDone    chan struct{}

	mu sync.Mutex
	// account changes when it loses its login (login.go); see acct.
	account core.Account
	s       core.Session
	meta    sessionMeta
	queue   []message
	// takenDirty: meta.Taken changed and is not stored yet (queue.go).
	takenDirty bool
	turn       *turn
	proc       *headless
	term       *terminal
	attached   bool
	typing     string // the user at the attached terminal
	// hold stops the queue after a usage limit or a failure until the user
	// acts again (or the limit lifts), so nothing retries in a loop.
	hold bool
	// moving: a handoff is under way. The session being left runs nothing
	// but the handoff's own turn, the one taking over nothing at all until
	// it has the queue; messages sent meanwhile are kept (handoff.go).
	moving bool
	// toMove: its files go to another disk as soon as it stands still
	// (diskmove.go).
	toMove bool
	// cache is the name of the directory with its project's shared caches that
	// its processes use (caches.go).
	cache string
	// waiting: the agent has an open question in the inbox.
	waiting bool
	// resumeAfterAttach: a turn was paused for the attached terminal.
	resumeAfterAttach bool
	// instructions is the text the adapter places for its CLI; empty when
	// the instructions were written into the working tree.
	instructions string
	// staleRules: the instructions changed since they were placed (mu).
	staleRules bool
	// rules are the user's rules for all projects, nil if unknown (mu).
	rules *sessionRules
	// tasks is the background work the CLI reports in flight; ownTurn says
	// a turn the CLI started by itself is running. Both belong to proc and
	// are cleared with it. While either is set the session is running even
	// though no user turn is.
	tasks    []agent.Task
	selfTurn bool
	settle   *time.Timer
	// openTools are the commands in progress, holdAsked is since when the
	// session is to stop for a disk; both under mu. holding: it is stopping.
	openTools map[string]bool
	holdAsked time.Time
	holding   atomic.Bool
	// pushing: an automatic push is under way; pushSaid is the obstacle the
	// last one met and told about (autopush.go).
	pushing   bool
	pushAgain bool // a turn ended meanwhile
	pushTries int  // failed in a row
	pushSaid  string
	closed    bool
	// worked: the CLI has said or done something in the current attempt at a
	// turn. trying: the attempt resumes the conversation on another account,
	// which may not work, so its errors are not shown.
	worked, trying atomic.Bool
	// deniedHosts are the hosts the egress allowlist refused, each reported
	// once.
	deniedHosts map[string]bool

	// gitMu keeps writes of the session's gitconfig apart.
	gitMu sync.Mutex
	// emitMu keeps events and session updates in one order in the Store and
	// on the Bus.
	emitMu sync.Mutex
	// stateMu makes "is a turn running" and the state change that depends
	// on it one step.
	stateMu sync.Mutex
}

func (r *run) acct() core.Account {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.account
}

func (r *run) config() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.configDir
}

func (r *run) session() core.Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.s
}

// agentSession is the adapter's view of the session as of now.
func (r *run) agentSession() agent.Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return agent.Session{
		Bin:          r.bin,
		WorkDir:      r.dir,
		ConfigDir:    r.configDir,
		Home:         filepath.Join(r.base, "home"),
		InstallDir:   filepath.Join(r.base, "ro"),
		StateDir:     filepath.Join(r.base, "state"),
		Ref:          r.s.AgentRef,
		RefAssigned:  r.s.AgentRef != "" && !r.meta.RefCreated,
		Model:        r.s.Model,
		Effort:       r.s.Effort,
		Instructions: r.instructions,
		Sandboxed:    !r.m.cfg.Sandbox.Disabled,
	}
}

// activate prepares everything the session's processes need. It starts no
// agent process; that happens with the first message.
func (r *run) activate(ctx context.Context) error {
	m := r.m
	s, err := m.deps.Store.GetSession(ctx, r.id)
	if err != nil {
		return err
	}
	if s.State == core.SessionClosed {
		return fmt.Errorf("session %s is closed: %w", r.id, core.ErrConflict)
	}
	r.s = s
	if r.meta, err = m.loadMeta(ctx, r.id); err != nil {
		return err
	}
	if r.adapter, err = adapterFor(s.Agent); err != nil {
		return err
	}
	if r.account, err = m.deps.Accounts.Get(ctx, s.AccountID); err != nil {
		return fmt.Errorf("account %q: %w", s.AccountID, err)
	}
	project, err := m.deps.Projects.Get(ctx, s.ProjectID)
	if err != nil {
		return fmt.Errorf("project %q: %w", s.ProjectID, err)
	}
	if err := refuseAccount(project, r.account); err != nil {
		return err
	}
	if r.account.ConfigDir == "" {
		return fmt.Errorf("account %q has no config directory", s.AccountID)
	}
	if r.bin, err = resolveBin(m.cfg.Agents[string(s.Agent)]); err != nil {
		return fmt.Errorf("the %s CLI (config agents.%s = %q) cannot be found: %w", s.Agent, s.Agent, m.cfg.Agents[string(s.Agent)], err)
	}
	galactus, err := resolveBin(m.cfg.GalactusBin)
	if err != nil {
		return fmt.Errorf("the galactus CLI (config galactus_bin = %q) cannot be found: %w", m.cfg.GalactusBin, err)
	}

	dir, branch, err := m.deps.Projects.Checkout(ctx, s.ProjectID, s.Checkout())
	if err != nil {
		return fmt.Errorf("checkout: %w", err)
	}
	r.dir = dir
	if branch != "" && branch != r.s.Branch {
		r.s.Branch = branch
	}
	if err := r.placeInstructions(ctx); err != nil {
		return err
	}
	if mp, ok := m.deps.Projects.(mountProvider); ok {
		ro, err := mp.CheckoutMounts(ctx, s.ProjectID, s.Checkout())
		if err != nil {
			return fmt.Errorf("checkout mounts: %w", err)
		}
		r.extraRO = append(r.extraRO, ro...)
	}

	// Session-private directories, next to but outside the project:
	//   ro/       hook script, CLI settings, instructions, bin/galactus  (read-only inside)
	//   uploads/  files the user attached                                 (read-only inside)
	//   state/    hook markers                                            (writable inside)
	//   home/     the agent's $HOME, kept between turns                   (writable inside)
	//   config/   the CLI's config directory of this session                (writable inside)
	r.base = filepath.Join(m.cfg.SessionsDir(), r.id)
	if err := m.disks.Mkdir(r.base); err != nil {
		return err
	}
	if err := r.prepareConfig(s.AgentRef); err != nil {
		return fmt.Errorf("the session's %s config directory: %w", s.Agent, err)
	}
	r.syncCredentials()
	if err := r.applyPolicy(ctx); err != nil {
		return err
	}
	as := r.agentSession()
	for _, d := range []string{filepath.Join(as.InstallDir, "bin"), as.StateDir, filepath.Join(r.base, "home"), r.uploadsDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	link := filepath.Join(as.InstallDir, "bin", "galactus")
	_ = os.Remove(link)
	if err := os.Symlink(galactus, link); err != nil {
		return err
	}
	if r.meta.Prompter == "" {
		r.meta.Prompter = m.askedBy(core.WithActor(ctx, ""), r.id)
	}
	if err := r.placeGitConfig(); err != nil {
		return fmt.Errorf("the session's git identity: %w", err)
	}
	if err := r.adapter.Install(as); err != nil {
		return fmt.Errorf("install %s hook and settings: %w", s.Agent, err)
	}
	if err := agent.LinkHome(r.adapter, as, filepath.Join(r.base, "home")); err != nil {
		return err
	}
	// Programs that are not in a directory the sandbox shows anyway.
	for _, p := range []string{r.bin, galactus} {
		for _, cand := range []string{p, evalSymlinks(p)} {
			if !m.sb.Visible(cand) {
				r.extraRO = append(r.extraRO, cand)
			}
		}
	}

	r.socket, r.closeSocket, err = m.deps.AgentSocket.Open(ctx, r.s, dir)
	if err != nil {
		return fmt.Errorf("agent socket: %w", err)
	}
	if m.egress {
		if r.egress, err = m.newEgress(r.base, r.adapter, r.egressDenied); err != nil {
			_ = r.closeSocket()
			return fmt.Errorf("egress proxy: %w", err)
		}
	}
	r.deltas = newCoalescer(m.deltaInterval, r.publishDeltas)
	r.loadAsides(ctx)
	r.queue = m.loadQueue(ctx, r.id)
	// A limit or failure that stopped the session before a restart of
	// galactusd still holds its queue.
	if p := r.meta.Pause; p != nil {
		r.hold = p.Limited || p.Failed
		// A status turn that did not get to run before a restart.
		r.queue = slices.DeleteFunc(r.queue, func(q message) bool { return q.Pause })
	}
	r.hold = r.hold || s.State == core.SessionLimited || (len(r.queue) > 0 && s.State == core.SessionFailed)
	r.wake = make(chan struct{}, 1)
	r.trim = make(chan struct{}, 1)
	r.stopped = make(chan struct{})
	r.loopDone = make(chan struct{})
	r.takeCache()
	r.touchCache()
	if r.nix, err = r.newNixStore(); err != nil {
		// Then nix makes a private store, which the cleanup deletes.
		m.log.Warn("session: the project's nix store cannot be used", "session", r.id, "err", err)
	}
	go r.loop()
	return nil
}

// placeInstructions gives the agent the composed instructions (Galactus
// rules and the user's global defaults): as text for the adapter to put in a
// per-session location of its CLI where both sides can do that, otherwise
// written into the working tree by Projects.
func (r *run) placeInstructions(ctx context.Context) error {
	m := r.m
	if rules, partly, err := m.userRules(ctx, r.s.Agent); err == nil {
		r.mu.Lock()
		// The rest follows once the repository can be read.
		r.rules, r.staleRules = &sessionRules{rules, partly}, r.staleRules || partly
		r.mu.Unlock()
	}
	ip, _ := m.deps.Projects.(instructionsProvider)
	ui, _ := r.adapter.(agent.UserInstructions)
	if ip != nil && ui != nil && ui.UserInstructions() {
		text, err := ip.Instructions(ctx, r.s.ProjectID, r.s.Agent)
		if err != nil {
			return fmt.Errorf("instructions: %w", err)
		}
		if strings.TrimSpace(text) != "" {
			r.mu.Lock()
			r.instructions = text
			r.mu.Unlock()
			return nil
		}
	}
	if err := m.deps.Projects.WriteInstructions(ctx, r.s.ProjectID, r.dir, r.s.Agent); err != nil {
		return fmt.Errorf("write instructions: %w", err)
	}
	return nil
}

func evalSymlinks(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

// ------------------------------------------------------------------ events

func (r *run) emit(kind core.EventKind, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	r.emitEvent(core.Event{Kind: kind, Data: b})
}

// maxEventData bounds what one event stores. A CLI line can be 16 MiB (a
// tool result carrying an image), and it would be stored twice, raw and
// interpreted, and pushed to every connected browser.
var maxEventData = 1 << 20

// boundEvent replaces the data of an oversized event with its beginning.
func boundEvent(e core.Event) core.Event {
	if len(e.Data) <= maxEventData {
		return e
	}
	head := e.Data[:min(64<<10, len(e.Data))]
	for len(head) > 0 && !utf8.Valid(head) {
		head = head[:len(head)-1]
	}
	b, _ := json.Marshal(map[string]any{"truncated": true, "bytes": len(e.Data), "head": string(head),
		"text": fmt.Sprintf("(this %s event carried %d bytes and was cut to its beginning)", e.Kind, len(e.Data))})
	e.Data = b
	return e
}

func (r *run) emitEvent(e core.Event) {
	e = boundEvent(e)
	e.SessionID = r.id
	e.Time = time.Now()
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	stored, err := r.m.deps.Store.AppendEvent(context.Background(), e)
	if err != nil {
		r.m.log.Error("session: cannot store event", "session", r.id, "kind", e.Kind, "err", err)
		return
	}
	r.m.deps.Bus.Publish(core.TopicSessionEvent, stored)
}

// update changes the session record, stores and publishes it.
func (r *run) update(change func(s *core.Session)) {
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	r.mu.Lock()
	change(&r.s)
	r.s.UpdatedAt = time.Now()
	s := r.s
	r.mu.Unlock()
	if err := r.m.deps.Store.PutSession(context.Background(), s); err != nil {
		r.m.log.Error("session: cannot store session", "session", r.id, "err", err)
	}
	r.m.deps.Bus.Publish(core.TopicSessionState, s)
}

// setState records a state change. The event is written even if the state
// stays the same when there is a detail worth telling.
func (r *run) setState(state core.SessionState, detail string) {
	r.setStateWith(state, detail, nil)
}

func (r *run) setStateWith(state core.SessionState, detail string, extra map[string]any) {
	r.mu.Lock()
	changed := r.s.State != state
	r.mu.Unlock()
	if !changed && detail == "" {
		return
	}
	if changed {
		r.update(func(s *core.Session) {
			s.State = state
			if state != core.SessionLimited {
				s.LimitedUntil = time.Time{}
			}
		})
	}
	r.note(detail, extra)
}

// note records a state event that tells something without changing the
// state.
func (r *run) note(detail string, extra map[string]any) {
	r.mu.Lock()
	state, until := r.s.State, r.s.LimitedUntil
	r.mu.Unlock()
	r.emit(core.EventState, stateEvent(state, detail, until, extra))
}

func (r *run) saveMeta() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.saveMetaLocked()
}

func (r *run) saveMetaLocked() {
	if err := r.m.saveMeta(context.Background(), r.id, r.meta); err != nil {
		r.m.log.Error("session: cannot store session meta", "session", r.id, "err", err)
	}
}

// -------------------------------------------------------------------- loop

func (r *run) kick() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// loop is the session's goroutine: it runs one turn after the other.
func (r *run) loop() {
	defer close(r.loopDone)
	idle := time.NewTimer(time.Hour)
	idle.Stop()
	for {
		select {
		case <-r.stopped:
			r.stopProc(false)
			return
		case <-idle.C:
			r.mu.Lock()
			busy := len(r.tasks) > 0 || r.selfTurn
			r.mu.Unlock()
			if busy {
				// Background shells and sub-agents live in the process.
				idle.Reset(r.m.idleTimeout)
				continue
			}
			// Nobody is using the long-lived process; free its memory.
			r.stopProc(true)
			continue
		case <-r.trim:
			r.mu.Lock()
			busy := len(r.tasks) > 0 || r.selfTurn || len(r.queue) > 0
			r.mu.Unlock()
			if !busy {
				r.stopProc(true)
			}
			continue
		case <-r.wake:
		}
		idle.Stop()
		for {
			r.gateHeadroom()
			r.gateGuard()
			if !r.room() {
				break
			}
			msg, t, ok := r.next()
			r.m.capacity.entered(r)
			if !ok {
				break
			}
			r.syncQueued()
			r.runTurn(t, msg)
			r.m.capacity.turnMeasured(r)
			select {
			case <-r.stopped:
				r.stopProc(false)
				return
			default:
			}
		}
		r.mu.Lock()
		alive := r.proc != nil
		r.mu.Unlock()
		if alive {
			select {
			case <-idle.C:
			default:
			}
			idle.Reset(r.m.idleTimeout)
		}
	}
}

// -------------------------------------------------------------------- turn

// interruptedDetail is the state event of a turn the user stopped.
const interruptedDetail = "turn interrupted"

// redo says what to do about a process that ended instead of finishing the
// turn.
type redo int

const (
	redoNone    redo = iota
	redoFixed        // the cause is repaired; deliver the same prompt again
	redoCrashed      // it died unexpectedly; worth one restart
)

const crashContinuePrompt = "The agent process ended unexpectedly in the middle of your last turn and was restarted on the same conversation. " +
	"Whatever the turn had not finished is lost; files it already changed are as it left them. Check the state of the working tree, " +
	"then continue. The message you were working on was:\n\n"

func (r *run) runTurn(t *turn, msg message) {
	if err := r.placeGitConfig(); err != nil {
		// The commits would carry the name of whoever asked before.
		r.m.log.Error("session: the git identity of the turn could not be set", "session", r.id, "err", err)
		r.emit(core.EventError, map[string]any{"message": "the commit identity of who asked could not be set: " + err.Error(), "warning": true})
	}
	if !msg.Auto || msg.OwnWork {
		// The reference point of the memory check for this user turn.
		mode := []string{"base"}
		if r.asksForWork(msg) {
			mode = append(mode, "due")
		}
		if _, err := r.hook(mode...); err != nil {
			r.m.log.Warn("session: memory check could not record the turn start", "session", r.id, "err", err)
		}
	}
	user := map[string]any{"text": msg.Text, "id": msg.ID}
	if msg.Auto {
		user["auto"] = true
	} else if msg.Author != "" {
		user["by"] = msg.Author
	} else if len(msg.From) > 0 {
		user["from"] = msg.From // the person of the Discord bot
	}
	if msg.FollowUp || msg.Answer {
		user["follow_up"] = true
	}
	if !msg.Shown {
		r.emit(core.EventUser, user)
	}
	r.stateMu.Lock()
	r.setState(core.SessionRunning, "")
	r.stateMu.Unlock()

	end, retry := r.withLogin(t, msg)
	select {
	case <-t.interrupt:
		// However the CLI worded it, a turn that ended after it was asked
		// to stop was interrupted, unless it ran into the limit first.
		if end.Limit == nil {
			end.Interrupted, end.Failed, end.NotLoggedIn = true, false, false
		}
	default:
	}

	// Usage the CLI only leaves on disk, or tells when asked.
	if end.NotLoggedIn {
		// There is nothing to ask.
	} else if u, ok := r.adapter.Usage(r.agentSession()); ok {
		r.reportUsage(u)
	} else if u, ok := r.usageByCommand(); ok {
		r.reportUsage(u)
	}

	var follow *message
	if !end.Failed && !end.Interrupted && !msg.NoMemory {
		follow = r.memoryFollowUp()
	}
	r.deltas.flush()

	keepUntil, kept := r.stoppedForHeadroom(t, end.Interrupted && end.Limit == nil)
	if kept {
		// The process only holds memory until the reset. Before stateMu is
		// taken: what it still says may need it.
		r.stopProc(true)
	}

	var goOn *message
	if t.forDisk.Load() && end.Interrupted && end.Limit == nil {
		// Its shells and sub-agents could write on.
		r.mu.Lock()
		work := firstNonEmpty(r.meta.Turn, msg.Text)
		r.mu.Unlock()
		m := r.afterHold(work)
		goOn = &m
		r.stopProc(true)
	}

	// From here to the final state nothing else may set the state: the
	// question watcher would otherwise put a finished turn back to waiting.
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	r.turn = nil
	kept = kept && r.meta.Pause == nil && !r.moving
	if end.Limit != nil || end.Failed || kept {
		r.hold = true
	}
	finished := end.Limit == nil && !end.Failed && !end.Interrupted
	recovered := finished && r.meta.Limits > 0
	if recovered {
		r.meta.Limits = 0
	}
	if end.Interrupted && t.forAttach.Load() {
		r.resumeAfterAttach = true
	}
	if follow != nil && len(r.queue) < maxQueue {
		r.queue = append([]message{*follow}, r.queue...)
		r.saveQueueLocked()
	}
	held := goOn != nil && r.meta.Pause == nil && !r.moving
	if held {
		r.queue = append([]message{*goOn}, r.queue...)
		r.saveQueueLocked()
		r.meta.OnlyWaited = true // saved below, with the end of the turn
	}
	pausing := r.meta.Pause != nil
	more := len(r.queue) > 0 && !r.hold
	attaching := r.attached
	background := len(r.tasks) > 0 || r.selfTurn
	nTasks := len(r.tasks)
	moving := r.moving
	if recovered {
		r.saveMetaLocked()
	}
	stopping := false
	select {
	case <-r.stopped:
		stopping = true
	default:
	}
	waits := retry != nil && end.NotLoggedIn && !stopping && r.meta.Pause == nil && !r.moving
	if waits {
		// Before the record of the turn goes: a crash must not lose it.
		r.queue = append([]message{*retry}, r.queue...)
		r.saveQueueLocked()
		r.meta.AwaitLogin = true
		r.saveMetaLocked()
	}
	if r.workOver(t, msg, end, stopping, background) {
		r.turnOverLocked()
	}
	r.mu.Unlock()
	r.m.proved(r.id, finished)
	if finished {
		r.m.accountWorked(r.acct().ID, r.session().Model, t.begun)
	}
	r.autoPush()
	if !msg.Auto {
		r.m.suspect(judged{source: core.GuardSession, projectID: r.session().ProjectID, sessionID: r.id, author: msg.Author, text: msg.Text}, end.Refusal)
	}

	switch {
	case stopping:
		// shutdown records the state with its own explanation.
	case pausing:
		// The pause records the state when everything has ended.
		if end.Limit != nil {
			r.pausedLimit(end)
		}
	case end.Limit != nil:
		r.limited(end)
	case end.NotLoggedIn:
		r.setState(core.SessionFailed, r.noLoginText(waits))
	case kept:
		r.keepHeadroom(keepUntil, true)
	case end.Failed:
		r.setState(core.SessionFailed, firstNonEmpty(end.Message, "the turn failed")+" (send a message to try again)")
	case end.Interrupted && t.forAttach.Load():
		r.setState(core.SessionIdle, "the turn was paused for a terminal")
	case end.Interrupted && moving && !msg.handoff:
		r.note("the turn was stopped for the handoff; the next session continues it", nil)
	case held:
		r.note("the turn was stopped, because a disk of the server is about to fill up", nil)
	case end.Interrupted:
		if more {
			r.note("turn interrupted; continuing with the queued message", nil)
		} else {
			r.setState(core.SessionIdle, interruptedDetail)
		}
	case more && !attaching:
		// The next turn follows at once.
	case background && !attaching:
		// The turn is over, the work is not: shells or sub-agents the
		// agent left running will bring it back on their own.
		r.note(fmt.Sprintf("the turn ended; background work is still in flight (%d task(s)). The session stays running until it is done.", nTasks),
			map[string]any{"background": true})
	default:
		r.setState(core.SessionIdle, "")
	}
	if msg.done != nil {
		msg.done <- end
	}
	close(t.ended)
}

// attempt delivers the prompt of a message on the account the session has now,
// and once more if the process died of something a restart may help.
func (r *run) attempt(t *turn, msg message, prompt string) agent.TurnEnd {
	r.worked.Store(false)
	end, again := r.execute(t, prompt)
	if again == redoFixed {
		end, again = r.execute(t, prompt)
	}
	if again == redoCrashed && !stopRequested(t, r) {
		// Once: a process killed for memory or by a bug of the CLI usually
		// works when started again, and the conversation is on disk.
		r.note("the agent process ended unexpectedly ("+firstNonEmpty(end.Message, "no reason given")+"). Restarting it once on the same conversation.",
			map[string]any{"restarted": true})
		next := prompt
		r.mu.Lock()
		resumable := r.s.AgentRef != "" && r.meta.RefCreated
		r.mu.Unlock()
		if resumable {
			next = crashContinuePrompt + msg.Text
		}
		end, again = r.execute(t, next)
		if again == redoCrashed {
			end.Message = "the agent process failed again after a restart: " + firstNonEmpty(end.Message, "no reason given")
		}
	}
	return end
}

func stopRequested(t *turn, r *run) bool {
	select {
	case <-t.interrupt:
		return true
	case <-r.stopped:
		return true
	default:
		return false
	}
}

// execute delivers the prompt to the CLI and waits for the turn to end.
func (r *run) execute(t *turn, prompt string) (agent.TurnEnd, redo) {
	r.freshInstructions()
	prompt, has := r.withRules(prompt)
	end, again := r.deliver(t, prompt)
	if again == redoNone && !end.Failed && !end.NotLoggedIn && end.Limit == nil {
		has()
	}
	return end, again
}

func (r *run) deliver(t *turn, prompt string) (agent.TurnEnd, redo) {
	h, _, err := r.ensureProc(prompt)
	if err != nil {
		r.emit(core.EventError, map[string]string{"message": err.Error()})
		return agent.TurnEnd{Failed: true, Message: err.Error()}, redoNone
	}
	if r.adapter.LongLived() {
		// From here the next result that is not the CLI's own business
		// ends this turn. A result of a turn the CLI started by itself
		// (background work) is recorded and does not.
		select {
		case <-h.turnEnd:
		default:
		}
		h.interrupted.Store(false)
		h.awaiting.Store(true)
		in, err := r.adapter.Input(prompt)
		if err == nil {
			_, err = h.p.Stdin().Write(in)
		}
		if err != nil {
			// Usually the process is gone; its exit explains more below.
			r.m.log.Debug("session: writing to the agent failed", "session", r.id, "err", err)
			h.p.Kill()
		}
	}
	defer h.awaiting.Store(false)
	h.touch()

	interrupt := t.interrupt
	var grace <-chan time.Time
	check := r.m.stallTimeout / 4
	if check > time.Minute {
		check = time.Minute
	}
	stall := time.NewTicker(check)
	defer stall.Stop()
	var stalledAt time.Time
	// A token refreshed in the middle of a long turn must not wait for the
	// turn's end to reach the account's other sessions, nor theirs to
	// reach this one.
	for {
		select {
		case end := <-h.turnEnd:
			if !r.adapter.LongLived() {
				select {
				case <-h.exited:
				case <-time.After(r.m.exitGrace):
					h.p.Kill()
					<-h.exited
				}
				r.clearProc(h)
			}
			return end, redoNone
		case <-h.exited:
			r.clearProc(h)
			select {
			case end := <-h.turnEnd: // reported right before exiting
				return end, redoNone
			default:
			}
			end := agent.TurnEnd{Failed: true, Message: "the agent process ended (" + h.exit.String() + ") before the turn did"}
			if h.exitTurn != nil {
				end = *h.exitTurn
			}
			return end, r.afterExit(h, end)
		case <-interrupt:
			interrupt = nil
			h.interrupted.Store(true)
			if err := r.sendInterrupt(h); err != nil {
				r.m.log.Debug("session: interrupt failed, killing the turn", "session", r.id, "err", err)
				h.p.Kill()
			} else {
				grace = time.After(r.m.interruptGrace)
			}
		case <-grace:
			grace = nil
			r.emit(core.EventError, map[string]any{"message": "the agent did not stop when interrupted; its process was ended. The conversation is kept.", "warning": true})
			h.p.Kill()
		case <-stall.C:
			stalledAt = r.checkStall(h, stalledAt)
		case <-r.stopped:
			h.interrupted.Store(true)
			h.p.Kill()
			<-h.exited
			r.clearProc(h)
			return agent.TurnEnd{Interrupted: true, Message: "galactusd is shutting down"}, redoNone
		}
	}
}

// checkStall reports a turn that has been silent for too long, once, and
// reports when it speaks again. Nothing is stopped: a long compile through
// `galactus run` or a model that thinks for an hour are legitimate, and only
// the owner can tell. stalledAt is when the current silence was reported.
func (r *run) checkStall(h *headless, stalledAt time.Time) time.Time {
	last := h.lastOutput()
	if !stalledAt.IsZero() {
		if last.After(stalledAt) {
			r.note("the agent is producing output again", map[string]any{"stalled": false})
			return time.Time{}
		}
		return stalledAt
	}
	silent := time.Since(last)
	if silent < r.m.stallTimeout {
		return stalledAt
	}
	r.mu.Lock()
	waiting := r.waiting
	r.mu.Unlock()
	if waiting {
		return stalledAt // blocked on an inbox question: silent for a reason
	}
	if ac, ok := r.m.deps.AgentSocket.(activeCalls); ok && ac.Active(r.id) {
		return stalledAt // a job or a blocking galactus call is in flight
	}
	r.note(fmt.Sprintf("stalled: the agent has produced no output for %s and is not waiting on a job or a question. It was not stopped; "+
		"interrupt the turn, send a message with SendNow, or attach a terminal to look.", silent.Round(time.Second)),
		map[string]any{"stalled": true, "silent_seconds": int(silent.Seconds())})
	return time.Now()
}

// afterExit handles a process that died instead of finishing a turn.
func (r *run) afterExit(h *headless, end agent.TurnEnd) redo {
	if !end.Failed {
		return redoNone
	}
	if end.NotLoggedIn {
		return redoNone // the session says so in its own words
	}
	if r.trying.Load() && !r.worked.Load() {
		return redoNone // withLogin has another way
	}
	r.emit(core.EventError, map[string]any{"message": end.Message, "exit": h.exit.String(), "stderr": h.stderr()})
	// A CLI that already knows the conversation ID we assigned refuses to
	// create it again; from now on it has to be resumed.
	r.mu.Lock()
	fix := !r.meta.RefCreated && r.s.AgentRef != "" && strings.Contains(strings.ToLower(end.Message), "already")
	if fix {
		r.meta.RefCreated = true
	}
	r.mu.Unlock()
	if fix {
		r.saveMeta()
		return redoFixed
	}
	if end.Limit != nil || end.NoRetry || h.interrupted.Load() {
		return redoNone
	}
	return redoCrashed
}

func (r *run) sendInterrupt(h *headless) error {
	if in := r.adapter.InterruptInput(); in != nil && r.adapter.LongLived() {
		_, err := h.p.Stdin().Write(in)
		return err
	}
	return h.p.Interrupt()
}

// interrupt asks the running turn to stop and waits until it has.
func (r *run) interrupt(ctx context.Context, forAttach bool) error {
	<-r.ready
	if r.err != nil {
		return r.err
	}
	r.mu.Lock()
	t := r.turn
	h, self := r.proc, r.selfTurn
	r.mu.Unlock()
	if t == nil {
		if self && h != nil && !forAttach {
			// No user turn, but the CLI is in a turn of its own about
			// background work: that is what the user wants stopped.
			h.interrupted.Store(true)
			if err := r.sendInterrupt(h); err != nil {
				return err
			}
			r.note("the agent's own turn about background work was interrupted", nil)
		}
		return nil
	}
	if forAttach {
		t.forAttach.Store(true)
	}
	t.stop()
	select {
	case <-t.ended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *run) reportUsage(u core.Usage) {
	if u.UpdatedAt.IsZero() {
		u.UpdatedAt = time.Now()
	}
	if err := r.m.deps.Accounts.ReportUsage(context.Background(), r.acct().ID, u); err != nil {
		r.m.log.Warn("session: cannot report usage", "account", r.acct().ID, "err", err)
	}
}

// ----------------------------------------------------------------- process

// headless is one headless CLI process and the goroutines reading it.
type headless struct {
	p      *sandbox.Process
	parser agent.Parser
	// turnEnd receives the end of the turn execute waits for. Capacity one.
	turnEnd chan agent.TurnEnd
	// awaiting: execute has delivered a prompt and waits for its result.
	awaiting    atomic.Bool
	interrupted atomic.Bool
	// last is when the process last wrote anything (unix nanoseconds).
	last atomic.Int64
	// exited is closed when the process has ended and all output is
	// handled; exit and exitTurn are valid from then on.
	exited   chan struct{}
	exit     sandbox.Exit
	exitTurn *agent.TurnEnd

	stderrMu   sync.Mutex
	stderrTail []string
	stderrN    int
}

func (h *headless) touch()                { h.last.Store(time.Now().UnixNano()) }
func (h *headless) lastOutput() time.Time { return time.Unix(0, h.last.Load()) }

func (h *headless) stderr() string {
	h.stderrMu.Lock()
	defer h.stderrMu.Unlock()
	return strings.Join(h.stderrTail, "\n")
}

// maxStderrEvents bounds the stderr lines recorded per process; the CLIs log
// freely there and none of it is conversation.
const maxStderrEvents = 200

// ensureProc returns the process for the next turn, starting one if needed.
// fresh tells whether it was just started.
func (r *run) ensureProc(prompt string) (h *headless, fresh bool, err error) {
	// Before every turn: the login may have been renewed, or have to be.
	r.freshLogin()
	r.mu.Lock()
	h = r.proc
	r.mu.Unlock()
	if h != nil {
		select {
		case <-h.exited:
			r.clearProc(h)
			h = nil
		default:
		}
	}
	if h != nil && r.adapter.LongLived() && !r.cacheLeft() {
		return h, false, nil
	}
	if h != nil && r.adapter.LongLived() {
		r.stopProc(true) // so that its files are used no longer
	}
	as := r.agentSession()
	as.Images = imagesIn(prompt, r.uploadsDir())
	r.mu.Lock()
	if r.meta.Pictures { // it starts from pictures of the working tree
		as.Images = append(as.Images, picturesInTree(prompt, r.dir)...)
	}
	r.mu.Unlock()
	cmd, err := r.adapter.Headless(as, prompt)
	if err != nil {
		return nil, false, err
	}
	p, err := r.startProcess(r.spec(cmd.Argv, cmd.Env, nil))
	if err != nil {
		return nil, false, err
	}
	h = &headless{p: p, parser: r.adapter.NewParser(), turnEnd: make(chan agent.TurnEnd, 1), exited: make(chan struct{})}
	h.touch()
	// A process per turn exists for this turn only.
	h.awaiting.Store(!r.adapter.LongLived())
	r.mu.Lock()
	r.proc = h
	r.mu.Unlock()
	go h.read(r)
	if len(cmd.Stdin) > 0 || cmd.CloseStdin {
		// Not on this goroutine: a prompt larger than the pipe buffer
		// blocks until the CLI reads it.
		go func() {
			if len(cmd.Stdin) > 0 {
				_, _ = p.Stdin().Write(cmd.Stdin)
			}
			if cmd.CloseStdin {
				p.Stdin().Close()
			}
		}()
	}
	return h, true, nil
}

// clearProc forgets a process that has ended, and with it the background
// work it reported.
func (r *run) clearProc(h *headless) {
	r.mu.Lock()
	if r.proc == h {
		r.proc = nil
		r.tasks, r.selfTurn, r.openTools = nil, false, nil
	}
	r.mu.Unlock()
}

// stopProc ends the headless process. graceful lets a long-lived CLI finish
// on end of input first.
func (r *run) stopProc(graceful bool) {
	r.mu.Lock()
	h := r.proc
	r.proc = nil
	r.tasks, r.selfTurn, r.openTools = nil, false, nil
	r.mu.Unlock()
	if h == nil {
		return
	}
	if graceful {
		h.interrupted.Store(true)
		h.p.Stdin().Close()
		select {
		case <-h.exited:
			return
		case <-time.After(5 * time.Second):
		}
	}
	h.interrupted.Store(true)
	h.p.Kill()
	<-h.exited
}

func (h *headless) read(r *run) {
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_ = agent.ReadLines(h.p.Stderr(), 64<<10, func(line []byte, _ bool) {
			if len(line) == 0 {
				return
			}
			h.touch()
			h.stderrMu.Lock()
			h.stderrN++
			n := h.stderrN
			h.stderrTail = append(h.stderrTail, string(line))
			if len(h.stderrTail) > 20 {
				h.stderrTail = h.stderrTail[1:]
			}
			h.stderrMu.Unlock()
			switch {
			case n <= maxStderrEvents:
				r.emitEvent(agent.StderrEvent(line))
			case n == maxStderrEvents+1:
				r.emitEvent(agent.StderrEvent([]byte("(further stderr output of this process is not recorded)")))
			}
		})
	}()
	_ = agent.ReadLines(h.p.Stdout(), agent.MaxLine, func(line []byte, truncated bool) {
		if len(line) == 0 {
			return
		}
		h.touch()
		if truncated {
			r.emitEvent(agent.RawEvent(line, truncated))
			r.emit(core.EventError, map[string]any{"message": fmt.Sprintf("one line of agent output was longer than %d MiB and was cut", agent.MaxLine>>20), "warning": true})
			return
		}
		out := h.parser.Line(line)
		if !out.Transient {
			// Streaming pieces are shown live and not stored: there is one
			// line per token, and the complete message follows.
			r.emitEvent(agent.RawEvent(line, false))
		}
		r.handle(h, out)
	})
	<-stderrDone
	exit, _ := h.p.Wait()
	out := h.parser.Exit(exit.Code, h.stderr(), h.interrupted.Load())
	turn := out.Turn
	out.Turn = nil
	r.handle(h, out)
	r.deltas.flush()
	h.exit, h.exitTurn = exit, turn
	close(h.exited)
	r.processGone(h)
}

// handle applies what one piece of CLI output means.
func (r *run) handle(h *headless, out agent.Output) {
	for _, d := range out.Deltas {
		r.deltas.add(d)
	}
	if len(out.Events) > 0 {
		// The complete message must not overtake its last pieces.
		r.deltas.flush()
	}
	for _, e := range out.Events {
		if e.Kind == core.EventError && out.Turn != nil && out.Turn.NotLoggedIn {
			continue // "Please run /login" is not for the user; the raw line has it
		}
		switch e.Kind {
		case core.EventToolUse, core.EventThinking, core.EventAssistant:
			r.worked.Store(true)
		case core.EventError:
			if r.trying.Load() && !r.worked.Load() {
				continue
			}
		}
		r.emitEvent(e)
		if e.Kind == core.EventToolUse || e.Kind == core.EventToolResult {
			r.toolSeen(e)
		}
		if e.Kind == core.EventToolUse || e.Kind == core.EventThinking {
			// Not on assistant messages: a CLI words the limit as one.
			r.m.proved(r.id, true)
		}
	}
	for _, n := range out.Notices {
		r.note(n.Detail, n.Data)
	}
	if out.Ref != "" {
		r.mu.Lock()
		changed := r.s.AgentRef != out.Ref
		created := !r.meta.RefCreated
		r.meta.RefCreated = true
		r.mu.Unlock()
		if changed {
			r.update(func(s *core.Session) { s.AgentRef = out.Ref })
		}
		if created {
			r.saveMeta()
		}
	}
	if out.Usage != nil {
		r.reportUsage(*out.Usage)
	}
	if out.TurnStart && !h.awaiting.Load() {
		// Nobody sent a message: the CLI is acting on background work.
		r.mu.Lock()
		if r.proc == h {
			r.selfTurn = true
		}
		r.mu.Unlock()
		r.background()
	}
	if out.Tasks != nil {
		r.mu.Lock()
		if r.proc == h {
			r.tasks = *out.Tasks
		}
		r.mu.Unlock()
		r.background()
	}
	if out.Turn != nil {
		if h.awaiting.Load() && (!out.Turn.Spontaneous || out.Turn.Answered) {
			h.awaiting.Store(false)
			if out.Turn.Spontaneous {
				// The CLI's own turn took the message in; both are over.
				r.mu.Lock()
				if r.proc == h {
					r.selfTurn = false
				}
				r.mu.Unlock()
			}
			select {
			case h.turnEnd <- *out.Turn:
			default:
			}
		} else {
			r.selfTurnEnded(h, *out.Turn)
		}
	}
}

// ------------------------------------------------------------- background

// selfTurnEnded handles the end of a turn the CLI started by itself (a
// background task reported back). Its messages are in the event stream like
// any other; what is left is its outcome.
func (r *run) selfTurnEnded(h *headless, end agent.TurnEnd) {
	r.mu.Lock()
	if r.proc == h {
		r.selfTurn = false
	}
	own := r.turn != nil
	r.mu.Unlock()
	if end.NotLoggedIn && !own {
		go r.selfTurnLostLogin()
		return
	}
	if end.Limit != nil && !own {
		// The account ran dry while the agent worked on its own. Not on
		// this goroutine: it reads the process that limited() stops.
		go func() {
			r.stateMu.Lock()
			defer r.stateMu.Unlock()
			r.mu.Lock()
			still := r.turn == nil && !r.closed
			if still {
				r.hold = true
			}
			pausing := r.meta.Pause != nil
			r.mu.Unlock()
			switch {
			case still && pausing:
				r.pausedLimit(end)
			case still:
				r.limited(end)
			}
		}()
		return
	}
	if !own {
		r.autoPush()
	}
	r.background()
}

// background brings the state in line with the work the CLI reports while no
// user turn is running: running as long as tasks are in flight or the CLI is
// in a turn of its own, idle a moment after the last of it ended.
func (r *run) background() {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	busy := len(r.tasks) > 0 || r.selfTurn
	quiet := r.turn != nil || r.closed || r.attached || r.hold || r.meta.Pause != nil
	state := r.s.State
	if r.settle != nil {
		r.settle.Stop()
		r.settle = nil
	}
	if !busy && !quiet && state == core.SessionRunning && len(r.queue) == 0 {
		r.settle = time.AfterFunc(r.m.backgroundSettle, r.settleIdle)
	}
	r.mu.Unlock()
	if busy && !quiet && state == core.SessionIdle {
		r.setStateWith(core.SessionRunning, "the agent is working on background tasks it started earlier", map[string]any{"background": true})
	}
}

func (r *run) settleIdle() {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	done := r.meta.Pause == nil && len(r.tasks) == 0 && !r.selfTurn && r.turn == nil && len(r.queue) == 0 && !r.closed && r.s.State == core.SessionRunning
	if done {
		r.turnOverLocked()
	}
	r.mu.Unlock()
	select {
	case <-r.stopped:
		return
	default:
	}
	if done {
		r.setState(core.SessionIdle, "")
	}
}

// processGone runs when a headless process has ended, for whatever reason.
// A turn in progress is execute's business; this is about what the process
// was doing besides.
func (r *run) processGone(h *headless) {
	r.mu.Lock()
	lost := r.proc == h && (len(r.tasks) > 0 || r.selfTurn)
	n := len(r.tasks)
	own := r.turn != nil
	r.mu.Unlock()
	if own {
		return
	}
	r.clearProc(h)
	if lost && !h.interrupted.Load() {
		r.emit(core.EventError, map[string]any{
			"message": fmt.Sprintf("the agent process ended (%s) while background work was in flight (%d task(s)); that work is lost. The conversation is kept.", h.exit.String(), n),
			"stderr":  h.stderr(), "warning": true})
		if r.redoBackground() {
			return
		}
	}
	r.background()
}

const lostBackgroundPrompt = "The agent process ended unexpectedly while background work of yours was running, which ended with it. It was started again on the same conversation. " +
	"Check what that work had got done, start again what you still need, and continue. The message you were working on was:\n\n"

// redoBackground has the agent start again the background work its process
// took with it, and reports whether it does.
func (r *run) redoBackground() bool {
	r.mu.Lock()
	turn := r.meta.Turn
	ok := turn != "" && r.meta.Continued < maxContinued && !r.closed && !r.attached && !r.moving && !r.hold && r.meta.Pause == nil && len(r.queue) == 0
	if ok {
		r.meta.Continued++
		r.saveMetaLocked()
	}
	r.mu.Unlock()
	if !ok {
		return false
	}
	text := lostBackgroundPrompt + turn
	if lost := r.lostAgents(); lost != "" {
		text += "\n" + lost
	}
	_, err := r.enqueue(message{Text: text, Continues: turn, Auto: true}, true)
	return err == nil
}

// ---------------------------------------------------------------- shutdown

// shutdown stops the session's processes and goroutine and releases its
// socket. With a detail, a session that was working is left idle with that
// explanation.
func (r *run) shutdown(detail string) { r.shutdownIf(detail, nil) }

// shutdownIf is shutdown if may, called with mu held, agrees; nil always
// does. It reports whether this call shut the session down.
func (r *run) shutdownIf(detail string, may func() bool) bool {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		<-r.loopDone
		return false
	}
	if may != nil && !may() {
		r.mu.Unlock()
		return false
	}
	r.closed = true
	working := r.turn != nil || r.s.State == core.SessionRunning || r.s.State == core.SessionWaiting
	term := r.term
	if r.settle != nil {
		r.settle.Stop()
	}
	r.mu.Unlock()

	close(r.stopped)
	if detail == "" && !r.toMove {
		r.closeAsides() // the session ends, not galactusd
	}
	if term != nil {
		term.Close()
	}
	<-r.loopDone
	r.deltas.stop()
	if r.closeSocket != nil {
		if err := r.closeSocket(); err != nil {
			r.m.log.Warn("session: closing the agent socket", "session", r.id, "err", err)
		}
	}
	r.nix.close()
	if r.egress != nil {
		r.egress.close()
	}
	r.touchCache()
	r.mu.Lock()
	pausing := r.meta.Pause != nil && !r.meta.Pause.Settled
	if pausing && detail != "" {
		r.meta.Pause.NoStatus = "galactusd was restarted"
	}
	if working && detail != "" && r.meta.Continued > 0 {
		r.meta.Continued = 0 // an orderly end: the turn did not bring galactusd down
		r.saveMetaLocked()
	}
	r.mu.Unlock()
	if pausing && detail != "" {
		r.stateMu.Lock()
		r.settlePauseLocked(pauseCutOff)
		r.stateMu.Unlock()
	} else if detail != "" && working {
		r.setStateWith(core.SessionIdle, detail, map[string]any{core.StateRestart: true})
	}
	r.m.forget(r)
	return true
}

func firstNonEmpty(candidates ...string) string {
	for _, c := range candidates {
		if strings.TrimSpace(c) != "" {
			return c
		}
	}
	return ""
}
