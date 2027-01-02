// Package session implements core.Sessions: it runs one agent CLI per
// session inside the sandbox, speaks the CLI's headless protocol through an
// agent.Adapter, records the event stream and keeps Session.State correct.
//
// Each active session has one goroutine (run.loop) that owns its turns: it
// takes user messages off the session's queue one at a time, so a message
// sent while the agent works waits for the turn to end. Everything a session
// needs to continue after a restart of galactusd is in the Store: the
// Session row (with the CLI's own conversation ID), the queue, and a small
// meta record.
//
// Beyond core.Sessions the Manager has methods the API exposes directly:
// SendNow, CancelQueued, Queued, AddFile, SetAutoResume, AutoResume, Pause and
// Resume.
//
// Read from the environment until config has fields for them:
//
//	GALACTUS_STALL_TIMEOUT         how long a turn may be silent before it is
//	                               reported as stalled (Go duration, default 30m)
//	GALACTUS_SANDBOX_EGRESS        the sessions' network: "open" (default; a
//	                               network namespace per session whose proxy
//	                               reaches public addresses only), "allowlist"
//	                               (the same, and only listed hosts), "shared"
//	                               (the host's network; development)
//	GALACTUS_SANDBOX_EGRESS_ALLOW  further hosts for "allowlist", comma-separated
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
	"github.com/megakuul/galactus/internal/storage"
)

// Deps are the other parts of galactusd the session manager works with.
type Deps struct {
	Store       core.Store
	Projects    core.Projects
	Accounts    core.Accounts
	Inbox       core.Inbox
	Bus         core.Bus
	AgentSocket core.AgentSocket
	// Logger is optional; slog.Default() is used if nil.
	Logger *slog.Logger
	// Access, when set, ties every session to the user who started it
	// (core.Actor of the context Start is called with; a handoff successor
	// and a delegate inherit it) and keeps it on the model accounts that
	// user may use. Nil: no session is restricted.
	Access core.Access
	// MayDrive, when set, says whether agents may work for the user without
	// a request of theirs; asked before a session continues after a restart.
	MayDrive func(ctx context.Context, userID string) error
	// Tests, when set, knows what tests ran; a check goes by their results.
	Tests core.TestLog
	// Guard, when set, has what users write judged before an agent sees it
	// (screen.go). Nil: nothing is checked.
	Guard core.Guard
	// AgentPolicy, when set, returns the project's settings that shape a
	// session's CLI (*project.Service.AgentPolicy, converted by
	// internal/app: this package does not import internal/project).
	AgentPolicy func(ctx context.Context, projectID string) (AgentPolicy, error)
	// OwnIdea says by which preset an idea of Galactus is built, and what its
	// session has to know of the user's wish. Nil: by none.
	OwnIdea func(ctx context.Context, projectID, ideaID string) (core.OwnPreset, string)
	// Identity, when set, supplies who commits asked for by a user are made
	// as ("" for nobody in particular), in place of the configuration's
	// git_name and git_email. An empty value falls back to those. It is
	// asked at every turn and by RefreshIdentity.
	Identity func(userID string) core.GitIdentity
	// CommitHook, when set, returns the script git runs on the message of
	// each commit of a project's sessions, "" for none
	// (*project.Service.CommitHook). It is asked when Identity is.
	CommitHook func(ctx context.Context, projectID string) (string, error)
	// Deployments, when set, returns the project's latest deployments for
	// the project chat, with the cluster's name as ClusterID, or nothing if
	// userID may not see them.
	Deployments func(ctx context.Context, userID, projectID string) ([]core.Deployment, error)
	// DiskFull, when set, returns why nothing new may start for want of disk
	// space, nil if it may.
	DiskFull func(ctx context.Context) error
	// IdeaFiles, when set, keeps the files of ideas (*attach.Store).
	IdeaFiles interface {
		AddToIdea(ideaID string, files []core.InFile) ([]core.Attachment, error)
		DropIdeaFiles(ideaID string, files []core.Attachment) error
		DropIdea(ideaID string) error
		ForIdea(idea core.Idea) (files []core.InFile, missing []string)
	}
	// Deploying, when set, reports whether a deployment one of the sessions
	// started is under way.
	Deploying func(ctx context.Context, projectID string, sessionIDs []string) (bool, error)
	// Approvals, when set, returns the working trees (Session.Checkout) whose
	// work waits for the owner of its project (internal/approval).
	Approvals func(ctx context.Context) (map[string]bool, error)
	// Foreign, when set, reports whether what a user asks for in a project
	// needs its owner's approval; "" is somebody nobody can name.
	Foreign func(ctx context.Context, projectID, userID string) (bool, error)
}

// AgentPolicy is what a project decides about its sessions' CLIs.
type AgentPolicy struct {
	// Skills are written into the CLI's user-level skills directory of the
	// session (agent.SkillsDir), never into the working tree.
	Skills []SkillFile
}

// SkillFile is one file of an Agent Skill, RelPath below the skills
// directory ("release/SKILL.md").
type SkillFile struct {
	RelPath string
	Content string
}

// Optional abilities of the dependencies, used when the implementation has
// them. They are not in core because not every implementation (or fake)
// needs them.
type (
	// instructionsProvider (Projects): the composed instructions as text,
	// for CLIs that take them from a per-session location outside the
	// working tree. Without it, or for other CLIs, WriteInstructions is used.
	instructionsProvider interface {
		Instructions(ctx context.Context, projectID string, agent core.AgentKind) (string, error)
	}
	// rulesProvider (Projects): the user's rules for all projects alone, for
	// conversations that have begun and agents that only look.
	rulesProvider interface {
		UserRules(ctx context.Context, agent core.AgentKind) (string, error)
	}
	// forceReleaser (Projects): remove a checkout although it holds work
	// that is not on GitHub. Used only for the explicit second Close.
	forceReleaser interface {
		ReleaseCheckoutForce(ctx context.Context, projectID, sessionID string) error
	}
	// mountProvider (Projects): host paths outside the checkout that git in
	// the checkout needs to read (shared objects). Mounted read-only.
	mountProvider interface {
		CheckoutMounts(ctx context.Context, projectID, sessionID string) (readOnly []string, err error)
	}
	// autoPusher (Projects): send what a session committed to GitHub after
	// a turn, where the project wants it.
	autoPusher interface {
		AutoPush(ctx context.Context, projectID, checkoutID string) (core.PushResult, error)
	}
	// activeCalls (AgentSocket): whether the session's agent is waiting on
	// galactus right now (a job, a blocking question). Such a turn is silent
	// for a reason and is not reported as stalled.
	activeCalls interface {
		Active(sessionID string) bool
	}
	// askingCalls (AgentSocket): whether the agent stands still until a
	// question is answered, unlike after `galactus ask --no-wait`.
	askingCalls interface {
		Asking(sessionID string) bool
	}
)

// Timing and size limits. Variables so tests can shorten them; they are read
// once in New.
var (
	// idleTimeout is how long a long-lived headless process is kept after
	// its last turn. An idle Claude Code process holds a few hundred MB;
	// stopping it costs nothing but its background shells, and the next
	// message resumes the conversation.
	idleTimeout = 10 * time.Minute
	// interruptGrace is how long an interrupted turn may take to stop
	// before its process is killed.
	interruptGrace = 10 * time.Second
	// exitGrace is how long a one-turn process may linger after reporting
	// the end of its turn.
	exitGrace = 30 * time.Second
	// hookTimeout bounds one run of the memory check.
	hookTimeout = 2 * time.Minute
	// handoffTimeout bounds the old agent's memory update during a handoff.
	handoffTimeout = 15 * time.Minute
	// pauseTimeout bounds the turn in which an agent writes down its status
	// for a pause.
	pauseTimeout = 5 * time.Minute
	// limitSteps are the waits after a usage limit when neither the CLI nor
	// the account's usage says when it lifts: the first for the first limit,
	// longer ones for every further limit without a finished turn between.
	limitSteps = []time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour}
	// proveTimeout is how long the sessions of an account wait for the one
	// that was continued first after a limit to show that the account works.
	proveTimeout = 5 * time.Minute
	// questionPoll is how often it is looked whether the agents at work stand
	// still for an answer. Questions are only read of those that do.
	questionPoll = 5 * time.Second
	// stallTimeout is how long a turn may produce no output at all (while
	// its agent is not waiting on galactus) before it is reported as
	// stalled. GALACTUS_STALL_TIMEOUT overrides it.
	stallTimeout = 30 * time.Minute
	// limitPoll is how often limited sessions are checked for a limit that
	// has lifted.
	limitPoll = 20 * time.Second
	// deltaInterval is the least time between two streaming events of one
	// session on the bus: at most 20 per second reach a phone on a slow link.
	deltaInterval = 50 * time.Millisecond
	// backgroundSettle is how long a session without a turn stays "running"
	// after its CLI reported the last background task gone: the CLI starts
	// its own turn about the result right after, and the state should not
	// flicker in between.
	backgroundSettle = 2 * time.Second
)

// The values of GALACTUS_SANDBOX_EGRESS.
const (
	egressOpen      = "open"
	egressAllowlist = "allowlist"
	egressShared    = "shared"
)

// adapterFor finds the adapter of an agent kind; a variable so tests can
// wrap adapters.
var adapterFor = agent.For

// maxQueue bounds the user messages waiting for one session.
const maxQueue = 64

// kvNamespace holds the manager's private per-session records in the Store.
const kvNamespace = "session"

type Manager struct {
	cfg  config.Config
	deps Deps
	log  *slog.Logger
	sb   *sandbox.Runner

	idleTimeout, interruptGrace, exitGrace, hookTimeout, handoffTimeout time.Duration
	pauseTimeout, proveTimeout                                          time.Duration
	limitSteps                                                          []time.Duration
	stallTimeout, deltaInterval, backgroundSettle                       time.Duration
	// egress: sessions get a network namespace of their own behind a proxy.
	// egressMode says what the proxy lets through (GALACTUS_SANDBOX_EGRESS).
	egress      bool
	egressMode  string
	egressExtra []string
	// egressResolve and egressDialAddr replace the proxies' resolver and
	// outbound dialer; tests only.
	egressResolve  func(ctx context.Context, host string) ([]netip.Addr, error)
	egressDialAddr func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error)

	mu     sync.Mutex
	runs   map[string]*run
	closed bool
	// continuing holds the sessions a restart cut off that are about to
	// continue, with the message of the turn (restart.go).
	continuing map[string]string
	// dontContinue are those of them the user has stopped meanwhile.
	dontContinue map[string]bool
	// orphans are the delegates a restart ended, by the session they worked
	// for (restart.go).
	orphans map[string][]core.Session
	// leftJobs are the jobs on machines a restart found, by session.
	leftJobs map[string][]core.Job
	// handoffs are those under way, and those a restart cut off, which are
	// made again (handoff.go).
	handoffs map[string]*pendingHandoff
	// unpushed are the sessions whose push a restart cut off (autopush.go).
	unpushed []string
	// moves holds the sessions of handoffs under way: the one being left
	// and, until its runtime exists, the one taking over.
	moves  map[string]moveSide
	rescue rescue // packed sessions (rescue.go)
	// resyncMu: one start of a resync at a time (resync.go).
	resyncMu sync.Mutex
	// starting holds the starts under way that a client may ask for again.
	starting map[string]chan struct{}
	// chats holds the project chat answers being written (chat.go).
	chats map[string]*chatAnswer
	// agentReports counts what the agent of a session reported (screen.go).
	agentReports map[string]int

	// autoChecks: accounts are asked for their models and usage without the
	// owner asking (probe.go; GALACTUS_ACCOUNT_CHECKS).
	autoChecks bool
	probes     probes
	logins     logins
	limits     limits
	cleanup    *cleanup
	follow     *followUps
	disks      *storage.Disks
	repoMu     sync.Mutex
	repoScans  map[string]*repoScan // by project, under repoMu
	reading    readers              // files being checked
	own        ownAddrs
	capacity   *capacity
	diskHolds  diskHolds

	stop chan struct{}
	wg   sync.WaitGroup
}

var _ core.Sessions = (*Manager)(nil)

// New creates the session manager and recovers from a previous run of
// galactusd: sessions that were cut off at work continue, and messages that
// were still queued are delivered.
func New(cfg config.Config, deps Deps) (*Manager, error) {
	if deps.Store == nil || deps.Projects == nil || deps.Accounts == nil || deps.Inbox == nil || deps.Bus == nil || deps.AgentSocket == nil {
		return nil, errors.New("session: all of Store, Projects, Accounts, Inbox, Bus and AgentSocket are required")
	}
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	sb, err := sandbox.New(cfg.Sandbox, log)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	m := &Manager{
		cfg: cfg, deps: deps, log: log, sb: sb,
		idleTimeout: idleTimeout, interruptGrace: interruptGrace, exitGrace: exitGrace,
		hookTimeout: hookTimeout, handoffTimeout: handoffTimeout,
		pauseTimeout: pauseTimeout, proveTimeout: proveTimeout, limitSteps: limitSteps,
		stallTimeout: stallTimeout, deltaInterval: deltaInterval, backgroundSettle: backgroundSettle,
		runs:         map[string]*run{},
		moves:        map[string]moveSide{},
		continuing:   map[string]string{},
		dontContinue: map[string]bool{},
		orphans:      map[string][]core.Session{},
		leftJobs:     map[string][]core.Job{},
		handoffs:     map[string]*pendingHandoff{},
		chats:        map[string]*chatAnswer{},
		starting:     map[string]chan struct{}{},
		agentReports: map[string]int{},
		stop:         make(chan struct{}),
		cleanup:      newCleanup(cfg.SessionsDir()),
		follow:       newFollowUps(),
		disks:        storage.New(cfg.DataDir, cfg.DisksDir),
		capacity:     newCapacity(),
		probes:       probes{attempts: map[string]time.Time{}, infoAttempts: map[string]time.Time{}, busy: map[string]chan struct{}{}},
		logins:       logins{locks: map[string]chan struct{}{}, unsure: map[string]time.Time{}, renewing: map[string]bool{}},
		limits:       limits{proving: map[string]proof{}, lifted: map[string]time.Time{}},
	}
	if v := os.Getenv("GALACTUS_STALL_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("session: GALACTUS_STALL_TIMEOUT=%q is not a positive duration: %w", v, core.ErrInvalid)
		}
		m.stallTimeout = d
	}
	mode := os.Getenv("GALACTUS_SANDBOX_EGRESS")
	if mode == "" {
		mode = egressOpen
	}
	switch mode {
	case egressOpen:
		if !sb.Enabled() {
			// Development only, and the sandbox has said so itself.
			log.Warn("session: the sandbox is disabled, so sessions use the host's network")
		}
	case egressAllowlist:
		if !sb.Enabled() {
			return nil, fmt.Errorf("session: GALACTUS_SANDBOX_EGRESS=allowlist needs the sandbox, which is disabled: %w", core.ErrInvalid)
		}
		log.Info("session: network egress of sessions is filtered by an allowlist")
	case egressShared:
		log.Warn("session: GALACTUS_SANDBOX_EGRESS=shared: sessions use the host's network and can reach every service on the control plane's loopback. Use it for development only.")
	default:
		return nil, fmt.Errorf("session: GALACTUS_SANDBOX_EGRESS=%q: want \"open\", \"allowlist\" or \"shared\": %w", mode, core.ErrInvalid)
	}
	switch v := os.Getenv("GALACTUS_ACCOUNT_CHECKS"); v {
	case "", "auto":
		m.autoChecks = true
	case "manual":
	default:
		return nil, fmt.Errorf("session: GALACTUS_ACCOUNT_CHECKS=%q: want \"auto\" or \"manual\": %w", v, core.ErrInvalid)
	}
	m.egressMode = mode
	m.egress = mode != egressShared && sb.Enabled()
	for _, h := range strings.Split(os.Getenv("GALACTUS_SANDBOX_EGRESS_ALLOW"), ",") {
		if h = strings.TrimSpace(h); h != "" {
			m.egressExtra = append(m.egressExtra, h)
		}
	}
	if l := sb.Limits(); l != "" {
		log.Info("session: sandbox " + l)
	}
	if sb.Enabled() {
		if missing := sb.MissingTools(); len(missing) > 0 {
			log.Warn("session: tools agents expect are not on the PATH inside the sandbox; add them to galactusd's PATH or set GALACTUS_SANDBOX_PATH",
				"missing", strings.Join(missing, " "), "path", sb.Path())
		}
	}
	if serverPoll > 0 {
		m.wg.Add(1)
		go m.watchServer(serverPoll)
	}
	pending, err := m.recover(context.Background())
	if err != nil {
		return nil, fmt.Errorf("session: recovery: %w", err)
	}
	if cleanupPoll > 0 {
		m.wg.Add(1)
		go m.watchCleanup(cleanupStart, cleanupPoll)
	}
	if _, err := m.followSince(context.Background()); err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	if err := m.withdrawObsolete(context.Background()); err != nil {
		// Tried again at the next start; nothing else depends on it.
		m.log.Error("session: withdrawing questions about pictures and 3D services", "err", err)
	}
	if followPoll > 0 {
		m.wg.Add(1)
		go m.watchFollowUps(followStart, followPoll)
	}
	m.wg.Add(3)
	go m.watchLogins(credSync)
	go m.watchQuestions(questionPoll)
	go m.watchLimits(limitPoll)
	if m.autoChecks {
		m.wg.Add(1)
		go m.watchAccounts(probePoll, probeStartDelay)
	}
	m.resumePacks()
	for _, id := range pending {
		m.wg.Add(1)
		go m.resume(id)
	}
	for id, p := range m.handoffs {
		m.wg.Add(1)
		go m.redoHandoff(id, p)
	}
	for _, id := range m.unpushed {
		m.wg.Add(1)
		go m.pushAfterRestart(id)
	}
	if err := m.recoverChats(context.Background()); err != nil {
		m.log.Error("session: the project chats a restart cut off cannot be read", "err", err)
	}
	return m, nil
}

// recover repairs session states left by a galactusd that did not shut down
// cleanly, and returns the sessions with something to do: a turn that was
// cut off (noted in m.continuing) or undelivered messages.
func (m *Manager) recover(ctx context.Context) ([]string, error) {
	sessions, err := m.deps.Store.ListSessions(ctx, "")
	if err != nil {
		return nil, err
	}
	sessions, err = m.recoverHandoffs(ctx, sessions)
	if err != nil {
		return nil, err
	}
	var pending []string
	for _, s := range sessions {
		if s.State == core.SessionClosed {
			continue
		}
		if meta, err := m.loadMeta(ctx, s.ID); err == nil {
			if meta.Pack != nil {
				m.rescue.set(s.ID, meta.Pack)
				continue // paused, and nothing can run in it
			}
			if meta.IdeaID != "" && time.Since(s.CreatedAt) < unrecordedMaxAge {
				m.assignIdea(ctx, s, meta)
			}
			if meta.DelegateOf != "" && (s.State == core.SessionRunning || s.State == core.SessionWaiting || meta.Turn != "" || len(m.loadQueue(ctx, s.ID)) > 0) {
				if err := m.dropDelegate(ctx, s, meta.DelegateOf); err != nil {
					return nil, err
				}
				continue
			}
			if meta.Unpushed && meta.PushStarts < maxPushStarts {
				m.unpushed = append(m.unpushed, s.ID)
			} else if meta.Unpushed {
				m.giveUpPush(ctx, s, meta)
			}
		}
		if s.State == core.SessionRunning || s.State == core.SessionWaiting {
			detail := crashDetail + " The turn was cut off; the conversation is kept."
			s.State = core.SessionIdle
			if meta, err := m.loadMeta(ctx, s.ID); err == nil && meta.Pause != nil {
				// It died while the agent wrote its status for a pause.
				s.State, detail = core.SessionPaused, pauseCutOff
				meta.Pause.Settled, meta.Pause.NoStatus = true, "galactusd was restarted"
				if err := m.saveMeta(ctx, s.ID, meta); err != nil {
					return nil, err
				}
			}
			s.UpdatedAt = time.Now()
			if err := m.deps.Store.PutSession(ctx, s); err != nil {
				return nil, err
			}
			m.record(ctx, s.ID, core.EventState, map[string]any{"state": s.State, "detail": detail, core.StateRestart: true})
			m.deps.Bus.Publish(core.TopicSessionState, s)
		}
		meta, err := m.loadMeta(ctx, s.ID)
		if err != nil {
			m.log.Error("session: cannot tell whether the session was cut off", "session", s.ID, "err", err)
		}
		if m.handoffs[s.ID] != nil {
			continue // it goes on in the session that takes over
		}
		turn, wasCut := m.cutOff(ctx, s, meta)
		if wasCut {
			if err := m.mayContinue(ctx, s); err != nil {
				m.log.Info("session: not continued after the restart", "session", s.ID, "why", err)
				wasCut = false
			}
		}
		if wasCut {
			m.continuing[s.ID] = turn
			m.cutJobs(ctx, s)
		}
		if wasCut || len(m.loadQueue(ctx, s.ID)) > 0 {
			pending = append(pending, s.ID)
		}
	}
	return pending, nil
}

// Shutdown stops every agent process and waits for the session goroutines.
// Sessions that were working are left idle, resumable like after a restart.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	close(m.stop)
	runs := make([]*run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()

	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, r := range runs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-r.ready
				if r.err == nil {
					r.shutdown(shutdownDetail + " The conversation is kept, and the session continues when galactusd is back.")
				}
			}()
		}
		wg.Wait()
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		// Whatever is still alive dies with galactusd: the processes are
		// started with a parent-death signal.
		return ctx.Err()
	}
}

// ------------------------------------------------------------ core.Sessions

func (m *Manager) Get(ctx context.Context, id string) (core.Session, error) {
	if r := m.lookup(id); r != nil {
		return r.session(), nil
	}
	s, err := m.deps.Store.GetSession(ctx, id)
	s.Packed = err == nil && m.packed(id) != nil
	return s, err
}

func (m *Manager) List(ctx context.Context, projectID string) ([]core.Session, error) {
	all, err := m.deps.Store.ListSessions(ctx, projectID)
	m.capacity.mark(all)
	m.diskHolds.mark(all)
	m.rescue.mark(all)
	return all, err
}

func (m *Manager) Events(ctx context.Context, sessionID string, after int64, limit int) ([]core.Event, error) {
	return m.deps.Store.ListEvents(ctx, sessionID, after, limit)
}

func (m *Manager) Start(ctx context.Context, in core.StartSession) (core.Session, error) {
	id := core.RequestID(ctx, "session")
	if id == "" {
		return m.start(ctx, in, startAs{})
	}
	// The same request may still be under way: its caller lost the connection.
	m.mu.Lock()
	for m.starting[id] != nil {
		wait := m.starting[id]
		m.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return core.Session{}, ctx.Err()
		}
		m.mu.Lock()
	}
	done := make(chan struct{})
	m.starting[id] = done
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.starting, id)
		m.mu.Unlock()
		close(done)
	}()
	if s, err := m.Get(ctx, id); !errors.Is(err, core.ErrNotFound) {
		return s, err
	}
	return m.start(context.WithoutCancel(ctx), in, startAs{id: id})
}

// Requested returns the session that the request of ctx has started already,
// if it is sent again.
func (m *Manager) Requested(ctx context.Context) (core.Session, bool) {
	id := core.RequestID(ctx, "session")
	if id == "" {
		return core.Session{}, false
	}
	s, err := m.Get(ctx, id)
	return s, err == nil
}

// startAs says what a new session is besides one a user started.
type startAs struct {
	// from is the session it takes over from in a handoff, sharing its
	// working tree; with delegate it is the session the new one does a task
	// for (StartDelegate).
	from     *run
	delegate bool
	// resync: Galactus wrote the message and its file (resync.go), so nobody
	// is judged by them.
	resync bool
	// memory: likewise, for the missing memory files (memory.go).
	memory bool
	// cleared: the owner of the project let the message through (purpose.go).
	cleared bool
	// id is the session's ID, "" for a new one.
	id string
}

func (m *Manager) start(ctx context.Context, in core.StartSession, as startAs) (core.Session, error) {
	from, delegate := as.from, as.delegate
	if m.isClosed() {
		return core.Session{}, errClosing
	}
	project, err := m.deps.Projects.Get(ctx, in.ProjectID)
	if err != nil {
		return core.Session{}, fmt.Errorf("project %q: %w", in.ProjectID, err)
	}
	if m.deps.DiskFull != nil {
		if err := m.deps.DiskFull(ctx); err != nil {
			return core.Session{}, err
		}
	}
	kind := in.Agent
	prefer := in.AccountID
	if prefer == "" {
		prefer = project.AccountID
	}
	if kind == "" && in.AccountID != "" {
		// An explicitly chosen account decides the provider.
		acc, err := m.deps.Accounts.Get(ctx, in.AccountID)
		if err != nil {
			return core.Session{}, fmt.Errorf("account %q: %w", in.AccountID, err)
		}
		kind = acc.Provider
	}
	if kind == "" {
		kind = project.DefaultAgent
	}
	if kind == "" {
		kind = core.AgentClaude
	}
	adapter, err := adapterFor(kind)
	if err != nil {
		return core.Session{}, fmt.Errorf("%w: %w", core.ErrInvalid, err)
	}
	author := core.Author(ctx)
	if strings.TrimSpace(in.Prompt) == "" && in.Title != "" {
		// Agents of the project read titles. With a prompt the two are
		// judged together, when the prompt's turn comes.
		if err := m.Screen(ctx, core.GuardSession, project.ID, "", in.Title); errors.Is(err, core.ErrRefused) {
			return core.Session{}, err
		}
	}
	// ours: Galactus wrote the message and its files.
	ours := as.resync || as.memory || in.Own != ""
	if !ours {
		if err := m.screenFiles(ctx, project.ID, in.Files); err != nil {
			return core.Session{}, err
		}
	}
	// The user the session works for: whoever asks, or for a successor or
	// delegate started by the installation itself, the user of the session
	// it comes from.
	actor := core.Actor(ctx)
	if acc := m.deps.Access; acc != nil {
		if actor == "" && from != nil {
			actor = acc.SessionActor(ctx, from.id)
		}
		if actor != "" {
			if !acc.MayUse(ctx, actor, core.KindProject, project.ID) {
				return core.Session{}, fmt.Errorf("%w: this project is not shared with you for work", core.ErrForbidden)
			}
			if in.AccountID != "" && !acc.MayUse(ctx, actor, core.KindAccount, in.AccountID) {
				return core.Session{}, fmt.Errorf("%w: account %q is not yours and not shared with you", core.ErrForbidden, in.AccountID)
			}
			user := actor
			ctx = core.NarrowAccounts(ctx, func(id string) bool { return acc.MayUse(ctx, user, core.KindAccount, id) })
		}
	}
	ctx = core.NarrowAccounts(ctx, project.AllowsAccount)
	if in.AccountID != "" && !project.AllowsAccount(in.AccountID) {
		// Not silently another one of the pool.
		acc, err := m.deps.Accounts.Get(ctx, in.AccountID)
		if err != nil {
			return core.Session{}, fmt.Errorf("account %q: %w", in.AccountID, err)
		}
		return core.Session{}, refuseAccount(project, acc)
	}
	var account core.Account
	var why string
	model := firstNonEmpty(strings.TrimSpace(in.Model), m.cfg.DefaultModels[string(kind)])
	if from != nil && !delegate {
		// A handoff target is the user's explicit choice; the pool must not
		// substitute another account.
		account, err = m.deps.Accounts.Get(ctx, in.AccountID)
		why = firstNonEmpty(in.AccountWhy, "chosen when the session was handed over")
		if prev := from.session(); prev.AccountID == in.AccountID {
			why = firstNonEmpty(prev.AccountWhy, "kept from the session before")
		}
	} else {
		if prefer == "" {
			m.freshUsage(ctx, kind)
		}
		pick := core.WithModel(ctx, model)
		if in.Pictures {
			all, err := m.deps.Accounts.List(ctx)
			if err != nil {
				return core.Session{}, err
			}
			pick = core.NarrowAccounts(pick, func(id string) bool {
				return slices.ContainsFunc(all, func(a core.Account) bool { return a.ID == id && a.MakesPictures() })
			})
		}
		var got core.Picked
		got, err = m.deps.Accounts.Pick(pick, kind, prefer)
		account, why = got.Account, accountWhy(in, prefer, got)
	}
	if err != nil {
		var none *core.NoAccountError
		if errors.As(err, &none) {
			// Unchanged: the caller shows when an account frees up.
			return core.Session{}, err
		}
		return core.Session{}, fmt.Errorf("no %s account for the session: %w", kind, err)
	}
	if account.Provider != kind {
		return core.Session{}, fmt.Errorf("%w: account %q is a %s account, the session needs %s", core.ErrInvalid, account.ID, account.Provider, kind)
	}

	now := time.Now()
	s := core.Session{
		ID:         firstNonEmpty(as.id, core.NewID()),
		ProjectID:  project.ID,
		AccountID:  account.ID,
		AccountWhy: why,
		Agent:      kind,
		Title:      in.Title,
		State:      core.SessionIdle,
		AgentRef:   adapter.NewRef(),
		CreatedAt:  now,
		UpdatedAt:  now,
		Model:      model,
		Effort:     strings.TrimSpace(in.Effort),
		Own:        in.Own,
	}
	if from != nil && !delegate {
		s.Own = from.session().Own
	}
	if s.Title == "" {
		s.Title = titleFrom(in.Prompt)
	}
	preset, wish := m.presetWork(ctx, in)
	meta := sessionMeta{Preset: preset, Prompter: actor, Pictures: in.Pictures, Resync: as.resync, Memory: as.memory, IdeaID: in.IdeaID, IdeaAuto: in.IdeaAuto, AskedKnown: true}
	// An agent, or Galactus for it, wrote what a delegate or a successor starts
	// with. What people said to the session it comes from counts for it.
	inner := from != nil && len(core.Askers(ctx)) == 0
	if from == nil {
		meta.addAsked(core.AskedStart, askers(ctx)...)
		if in.IdeaID != "" {
			// Also when it starts with other words than the idea has.
			idea, err := m.deps.Inbox.GetIdea(ctx, in.IdeaID)
			if err != nil {
				return core.Session{}, fmt.Errorf("the idea of the session: %w", err)
			}
			meta.Asked = append(meta.Asked, idea.Earlier...)
			meta.Asked = append(meta.Asked, core.Asked{UserID: idea.UserID, How: core.AskedMessage, Text: idea.Text, At: idea.CreatedAt})
		}
	}
	if from != nil {
		if delegate {
			// A delegate is no successor: HandoffFrom stays empty.
			meta.DelegateOf = from.id
		} else {
			s.HandoffFrom = from.id
			meta.Arriving = true
		}
		from.mu.Lock()
		if !delegate {
			meta.Work = from.meta.Work.clone()
		}
		meta.Resync = !delegate && from.meta.Resync
		meta.Memory = from.meta.Memory
		if !delegate {
			meta.Preset = from.meta.Preset
		}
		// The successor works in the same tree, registered under the ID of
		// the session it was first checked out for.
		s.CheckoutID = from.s.Checkout()
		meta.GitDir, meta.AutoResume = from.meta.GitDir, from.meta.AutoResume
		meta.AnswersRead = slices.Clone(from.meta.AnswersRead)
		// It carries on what somebody asked for, whoever moved it.
		meta.Prompter, meta.Others = from.meta.Prompter, slices.Clone(from.meta.Others)
		meta.Asked, meta.AskedKnown = slices.Clone(from.meta.Asked), from.meta.AskedKnown
		from.mu.Unlock()
	}
	dir, branch, err := m.deps.Projects.Checkout(ctx, project.ID, s.Checkout())
	if err != nil {
		return core.Session{}, fmt.Errorf("checkout: %w", err)
	}
	s.Branch = branch
	if from == nil {
		// Recorded now, while the working tree is as Projects made it: an
		// agent could later point .git somewhere else, and this path is
		// mounted writable into the sandbox.
		meta.GitDir = gitCommonDir(dir)
	}
	if err := m.saveMeta(ctx, s.ID, meta); err != nil {
		return core.Session{}, err
	}
	if m.deps.Access != nil {
		// Before the session exists for anyone: one without a user would
		// not be restricted.
		if err := m.deps.Access.BindSession(ctx, s.ID, actor); err != nil {
			return core.Session{}, fmt.Errorf("recording the session's user: %w", err)
		}
	}
	if from != nil && !delegate {
		// From its first moment on it waits for what it takes over.
		m.setMove(s.ID, moveArriving)
		defer m.setMove(s.ID, moveNone)
	}
	// After Accounts.Pick: the pool settles its reservation for the account
	// when the session appears in the store.
	if err := m.deps.Store.PutSession(ctx, s); err != nil {
		return core.Session{}, err
	}
	m.deps.Bus.Publish(core.TopicSessionState, s)
	if meta.DelegateOf != "" {
		m.record(ctx, s.ID, core.EventState, stateData{State: core.SessionIdle, Detail: "delegate of session " + meta.DelegateOf + ": one isolated task in that session's working tree"})
	}

	// Before it runs, so that the message is complete however the start ends.
	if from == nil && strings.TrimSpace(in.Prompt) != "" {
		note, file := skillNote(preset, s.Own, wish)
		in.Prompt, in.Files = in.Prompt+note, append(slices.Clone(in.Files), file...)
	}
	in.Prompt = m.placeFiles(s.ID, in.Prompt, in.Files)
	first := message{Text: in.Prompt, By: meta.Prompter, Others: meta.Others, Author: author, Title: in.Title, Checked: ours || as.cleared, own: ours, Inner: inner}
	if !inner {
		first.From = askers(ctx)
	}
	r, err := m.active(ctx, s.ID)
	if err != nil && from == nil && m.isClosed() {
		return s, m.keepPrompt(ctx, s.ID, first)
	}
	if err != nil {
		// The session exists but cannot run; leave a trace of why.
		s.State = core.SessionFailed
		s.UpdatedAt = time.Now()
		if from == nil && strings.TrimSpace(in.Prompt) != "" {
			// So that what was asked for is not lost (followup.go).
			if err := m.keepPrompt(ctx, s.ID, first); err != nil {
				m.log.Error("session: the first message is lost", "session", s.ID, "err", err)
			} else {
				s.QueuedMessages = 1
			}
		}
		_ = m.deps.Store.PutSession(ctx, s)
		m.record(ctx, s.ID, core.EventState, stateData{State: core.SessionFailed, Detail: err.Error()})
		m.deps.Bus.Publish(core.TopicSessionState, s)
		return s, err
	}
	if strings.TrimSpace(in.Prompt) != "" {
		if _, err := r.enqueue(first, false); err != nil {
			if from == nil && m.isClosed() {
				return r.session(), m.keepPrompt(ctx, s.ID, first)
			}
			return r.session(), err
		}
	}
	return r.session(), nil
}

// accountWhy says why a new session got its account. prefer is the account
// that was asked for or that the project is set to.
func accountWhy(in core.StartSession, prefer string, got core.Picked) string {
	switch {
	case prefer == "":
		return got.Why
	case got.ID == prefer && in.AccountID == "":
		return "set for this project"
	case got.ID == prefer:
		return firstNonEmpty(in.AccountWhy, "chosen for this session")
	case in.AccountID == "":
		return got.Why + "; the project's account cannot work now"
	}
	return got.Why + "; the account chosen first cannot work now"
}

func titleFrom(prompt string) string {
	t := strings.Join(strings.Fields(prompt), " ")
	if t == "" {
		return "New session"
	}
	if r := []rune(t); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return t
}

func (m *Manager) Send(ctx context.Context, sessionID, text string) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("%w: empty message", core.ErrInvalid)
	}
	msg := message{ID: core.RequestID(ctx, "message"), Text: text, By: m.askedBy(ctx, sessionID), Author: core.Author(ctx), From: askers(ctx)}
	return m.send(ctx, sessionID, func(r *run) error {
		_, err := r.enqueue(msg, false)
		return err
	})
}

func (m *Manager) Interrupt(ctx context.Context, sessionID string) error {
	m.mu.Lock()
	if m.closed {
		// What is stopped now would go on after the restart.
		m.mu.Unlock()
		return errClosing
	}
	if _, ok := m.continuing[sessionID]; ok {
		m.dontContinue[sessionID] = true // resume sees to it
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	r := m.lookup(sessionID)
	if r == nil {
		// Not active in this process: nothing is running. Still report
		// unknown sessions.
		_, err := m.deps.Store.GetSession(ctx, sessionID)
		return err
	}
	if <-r.ready; r.err == nil && (r.dropContinuing(false) || r.stopWaiting()) {
		return nil
	}
	return r.interrupt(ctx, false)
}

// Close ends the session: its processes stop, queued messages are dropped and
// its caches are deleted. Its other files and the working tree follow some
// days later (cleanup.go), a tree with uncommitted changes or commits that
// are not on GitHub never by itself; the closing event says so. Closing a
// session that is already closed is the explicit request to discard such a
// tree.
func (m *Manager) Close(ctx context.Context, sessionID string) error {
	if m.isClosed() {
		// Also what waits for a delegate closes it here: the next galactusd
		// does, and tells the session it worked for.
		return errClosing
	}
	if m.packed(sessionID) != nil {
		return fmt.Errorf("this session is packed, so whether its work is saved cannot be told; resume it first: %w", core.ErrConflict)
	}
	return m.close(ctx, sessionID, "session closed", true)
}

// close ends a session. release is false when a successor takes over the
// working tree (handoff).
func (m *Manager) close(ctx context.Context, sessionID, detail string, release bool) error {
	return m.closeWith(ctx, sessionID, detail, release, map[string]any{})
}

// closeWith is close with more to say in the closing event.
func (m *Manager) closeWith(ctx context.Context, sessionID, detail string, release bool, extra map[string]any) error {
	if r := m.lookup(sessionID); r != nil {
		<-r.ready
		if r.err == nil {
			r.shutdown("")
		}
	}
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if s.State == core.SessionClosed {
		if !release {
			return nil
		}
		return m.discardCheckout(ctx, s)
	}
	s.State = core.SessionClosed
	s.UpdatedAt = time.Now()
	s.QueuedMessages = 0
	s.LimitedUntil = time.Time{}
	if err := m.deps.Store.PutSession(ctx, s); err != nil {
		return err
	}
	_ = m.deps.Store.KVDelete(ctx, kvNamespace, "queue/"+sessionID)
	if release {
		if kept := m.unsaved(ctx, s); kept != "" {
			detail += ". The working tree is kept: " + kept + ". Close the session again to discard the tree with everything in it."
			extra["checkout_kept"] = true
		}
	}
	m.recordState(ctx, sessionID, core.SessionClosed, detail, extra)
	m.deps.Bus.Publish(core.TopicSessionState, s)
	m.tidyLater(s)
	return nil
}

// unsaved says what is only in the working tree of a session that is being
// closed and records it, "" for nothing or when another session goes on
// with the tree.
func (m *Manager) unsaved(ctx context.Context, s core.Session) string {
	f, ok := m.deps.Projects.(finisher)
	if !ok || m.shared(ctx, s) {
		return ""
	}
	left, err := f.Unsaved(ctx, s.ProjectID, s.Checkout())
	if err != nil {
		left = "whether it holds unsaved work cannot be told (" + err.Error() + ")"
	}
	if meta, err := m.loadMeta(ctx, s.ID); err == nil && meta.CheckoutKept != left {
		meta.CheckoutKept = left
		_ = m.saveMeta(ctx, s.ID, meta)
	}
	return left
}

// releaseCheckout gives the session's working tree back to Projects unless
// another open session works in it. It returns why the tree was kept ("" if
// it is gone or still in use by a successor) and records that in the meta.
func (m *Manager) releaseCheckout(ctx context.Context, s core.Session, force bool) (kept string, err error) {
	others, err := m.deps.Store.ListSessions(ctx, s.ProjectID)
	if err != nil {
		return "the other sessions of the project could not be listed (" + err.Error() + ")", err
	}
	for _, o := range others {
		if o.ID != s.ID && o.State != core.SessionClosed && o.Checkout() == s.Checkout() {
			return "", nil // the successor releases it when it is closed
		}
	}
	if force {
		fr, ok := m.deps.Projects.(forceReleaser)
		if !ok {
			return "", errors.New("the project store cannot discard a working tree that holds unsaved work")
		}
		err = fr.ReleaseCheckoutForce(ctx, s.ProjectID, s.Checkout())
	} else {
		err = m.deps.Projects.ReleaseCheckout(ctx, s.ProjectID, s.Checkout())
	}
	meta, merr := m.loadMeta(ctx, s.ID)
	switch {
	case err == nil || errors.Is(err, core.ErrNotFound):
		kept, err = "", nil
	case errors.Is(err, core.ErrConflict):
		// Not an error of closing: the owner's work is safe, and they are told.
		kept, err = err.Error(), nil
	default:
		kept = "it could not be released (" + err.Error() + ")"
	}
	if merr == nil && meta.CheckoutKept != kept {
		meta.CheckoutKept = kept
		_ = m.saveMeta(ctx, s.ID, meta)
	}
	return kept, err
}

// discardCheckout is the second Close: the session is closed and its tree
// was kept because it holds work that is nowhere else.
func (m *Manager) discardCheckout(ctx context.Context, s core.Session) error {
	meta, err := m.loadMeta(ctx, s.ID)
	if err != nil {
		return err
	}
	if meta.CheckoutKept == "" {
		return nil // nothing was kept; closing twice is harmless
	}
	why := meta.CheckoutKept
	kept, err := m.releaseCheckout(ctx, s, true)
	if err != nil {
		return fmt.Errorf("discard the working tree of session %s: %w", s.ID, err)
	}
	if kept != "" {
		return fmt.Errorf("the working tree of session %s is still kept: %s: %w", s.ID, kept, core.ErrConflict)
	}
	m.recordState(ctx, s.ID, core.SessionClosed, "the working tree was discarded on request. It had been kept because: "+why, map[string]any{"checkout_discarded": true})
	return nil
}

// ---------------------------------------------------------------- registry

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// lookup returns the session's runtime if it is active in this process.
func (m *Manager) lookup(id string) *run {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runs[id]
}

// active returns the session's runtime, setting it up if this process has
// not touched the session yet (a new session, or the first use after a
// restart).
func (m *Manager) active(ctx context.Context, id string) (*run, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errClosing
	}
	r := m.runs[id]
	if r == nil && m.packed(id) != nil {
		m.mu.Unlock()
		return nil, errPacked
	}
	if r == nil {
		r = &run{m: m, id: id, ready: make(chan struct{})}
		side := m.moves[id]
		if side == moveClosing {
			m.mu.Unlock()
			return nil, fmt.Errorf("session %s is being closed: %w", id, core.ErrConflict)
		}
		if side == moveLeaving {
			// Its runtime is gone and its queue is on the way to the
			// successor: nothing may start or be queued here any more.
			m.mu.Unlock()
			return nil, fmt.Errorf("session %s is being handed off: %w", id, core.ErrConflict)
		}
		r.moving = side == moveArriving
		m.runs[id] = r
		m.mu.Unlock()
		// Not the caller's context: the runtime outlives the request.
		r.err = r.activate(context.WithoutCancel(ctx))
		if r.err != nil {
			m.mu.Lock()
			delete(m.runs, id)
			m.mu.Unlock()
		}
		close(r.ready)
	} else {
		m.mu.Unlock()
	}
	select {
	case <-r.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if r.err != nil {
		return nil, r.err
	}
	return r, nil
}

func (m *Manager) forget(r *run) {
	m.mu.Lock()
	if m.runs[r.id] == r {
		delete(m.runs, r.id)
	}
	m.mu.Unlock()
	m.capacity.forget(r)
}

// ------------------------------------------------------------- persistence

type stateData struct {
	State  core.SessionState `json:"state"`
	Detail string            `json:"detail"`
}

// stateEvent is the data of a state event: state, detail, "until" while
// limited, and whatever else the event is about (a queued message, a
// compaction, a stall).
func stateEvent(state core.SessionState, detail string, until time.Time, extra map[string]any) map[string]any {
	data := map[string]any{}
	for k, v := range extra {
		data[k] = v
	}
	data["state"], data["detail"] = state, detail
	if state == core.SessionLimited && !until.IsZero() {
		data["until"] = until.UTC().Format(time.RFC3339)
	}
	return data
}

func (m *Manager) recordState(ctx context.Context, sessionID string, state core.SessionState, detail string, extra map[string]any) {
	m.record(ctx, sessionID, core.EventState, stateEvent(state, detail, time.Time{}, extra))
}

// record appends an event outside any runtime (recovery, closing).
func (m *Manager) record(ctx context.Context, sessionID string, kind core.EventKind, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	e, err := m.deps.Store.AppendEvent(ctx, core.Event{SessionID: sessionID, Time: time.Now(), Kind: kind, Data: b})
	if err != nil {
		m.log.Error("session: cannot store event", "session", sessionID, "err", err)
		return
	}
	m.deps.Bus.Publish(core.TopicSessionEvent, e)
}

// sessionMeta is what the manager must remember about a session beyond
// core.Session.
type sessionMeta struct {
	// Preset is by which preset of "Go on your own" a round or the session of
	// an idea works, until a user writes to the latter (round.go).
	Preset core.OwnPreset `json:"preset,omitempty"`
	// Pack: its files are in an archive (rescue.go).
	Pack *packRecord `json:"pack,omitempty"`
	// Prompter is the user who asked for what the session is doing, "" for
	// nobody in particular: commits are made as them (gitident.go).
	Prompter string `json:"prompter,omitempty"`
	// Others are further users whose words it is working on: who wrote the
	// idea somebody else started, or answered a question meanwhile.
	Others []string `json:"others,omitempty"`
	// Asked is who had a part in what the session works on, from its first
	// moment on, and AskedKnown that it is complete (askedby.go).
	Asked      []core.Asked `json:"asked_by,omitempty"`
	AskedKnown bool         `json:"asked_known,omitempty"`
	// Owner is the user the session worked for when Prompter was recorded.
	Owner string `json:"owner,omitempty"`
	// GitDir is the repository directory a linked worktree points to, or
	// empty. It lies outside the working tree and git needs it writable.
	GitDir string `json:"git_dir,omitempty"`
	// RefCreated is true once the CLI has reported the conversation ID, so
	// the next process resumes it instead of creating it.
	RefCreated bool `json:"ref_created,omitempty"`
	// Rules says which of the user's rules for all projects the conversation
	// has (rules.go).
	Rules rulesGiven `json:"rules,omitzero"`
	// AutoResume: continue on the same account when a usage limit that
	// stopped a turn has lifted. Nil means on.
	AutoResume *bool `json:"auto_resume,omitempty"`
	// LimitedMidTurn: the limit cut a turn off, so there is work to pick up
	// when it lifts.
	LimitedMidTurn bool `json:"limited_mid_turn,omitempty"`
	// Turn is the message of the turn in progress. It is cleared when the
	// work of the turn is over, however it ended, so one that a new
	// galactusd finds was cut off (restart.go).
	Turn string `json:"turn,omitempty"`
	// OnlyWaited: the session counts as running because its message waits for
	// room (capacity.go). Nothing of it is cut off by a restart.
	OnlyWaited bool `json:"only_waited,omitempty"`
	// Continued counts how often Turn was continued after a restart.
	Continued int `json:"continued,omitempty"`
	// Pictures: the session makes pictures and stays on its
	// account: OpenAI does not allow changing it to get past a limit.
	Pictures bool `json:"pictures,omitempty"`
	// AwaitLogin: the message at the head of the queue waits for an account
	// with a login (login.go).
	AwaitLogin bool `json:"await_login,omitempty"`
	// LimitMessage: the user wrote something for after the limit, so the
	// session continues when it lifts even with AutoResume off.
	LimitMessage bool `json:"limit_message,omitempty"`
	// HeadroomHeld: the session waits because only what the account's owner
	// keeps free is left, not because the provider refused (headroom.go).
	HeadroomHeld bool `json:"headroom_held,omitempty"`
	// HeadroomUsed are the resets of the limits whose headroom the user let
	// this session use.
	HeadroomUsed []time.Time `json:"headroom_used,omitempty"`
	// Limits counts the usage limits since the last finished turn.
	Limits int `json:"limits,omitempty"`
	// DelegateOf is the ID of the session this one does one isolated task
	// for, in that session's working tree (StartDelegate).
	DelegateOf string `json:"delegate_of,omitempty"`
	// CheckoutKept is why the working tree survived the session's Close;
	// empty when it was released or is used by a successor.
	CheckoutKept string `json:"checkout_kept,omitempty"`
	// Pause is set from the moment the user pauses the session until they
	// resume it (pause.go).
	Pause *pauseRecord `json:"pause,omitempty"`
	// Follow is what was done about the session at rest since the user's last
	// word, AnswersRead the questions whose answers its agent has
	// (followup.go).
	Follow      *followRecord `json:"follow,omitempty"`
	AnswersRead []string      `json:"answers_read,omitempty"`
	// Work is how the session understood what it was asked for, and what was
	// checked of it (work.go).
	Work workRecord `json:"work,omitzero"`
	// IdeaID and IdeaAuto: see core.StartSession.
	IdeaID   string `json:"idea_id,omitempty"`
	IdeaAuto bool   `json:"idea_auto,omitempty"`
	// Handoff is where the session is being handed to, from the request
	// until its successor has taken over or it was given up. Arriving marks
	// that successor until it has (handoff.go).
	Handoff  *core.HandoffTarget `json:"handoff,omitempty"`
	Arriving bool                `json:"arriving,omitempty"`
	// Unpushed: an automatic push has not got through and is not given up
	// (autopush.go).
	Unpushed bool `json:"unpushed,omitempty"`
	// PushStarts counts the automatic pushes begun since one last returned.
	PushStarts int `json:"push_starts,omitempty"`
	// Reopened: the session was closed and the user wrote to it. Whether its
	// conversation can still be opened shows at the next turn (reopen.go).
	Reopened bool `json:"reopened,omitempty"`
	// Taken are the IDs of the latest messages that clients may send again.
	Taken []string `json:"taken,omitempty"`
	// Resync: the session checks all requirements of its project (resync.go).
	Resync bool `json:"resync,omitempty"`
	// Memory: the session writes the missing memory files of its project and
	// may deliver nothing else, until a user writes to it (memory.go).
	Memory bool `json:"memory,omitempty"`
}

func (meta sessionMeta) autoResume() bool { return meta.AutoResume == nil || *meta.AutoResume }

func (m *Manager) loadMeta(ctx context.Context, id string) (sessionMeta, error) {
	var meta sessionMeta
	b, err := m.deps.Store.KVGet(ctx, kvNamespace, "meta/"+id)
	if errors.Is(err, core.ErrNotFound) {
		return meta, nil
	}
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return meta, fmt.Errorf("session %s: corrupt meta record: %w", id, err)
	}
	return meta, nil
}

func (m *Manager) saveMeta(ctx context.Context, id string, meta sessionMeta) error {
	b, _ := json.Marshal(meta)
	return m.deps.Store.KVPut(ctx, kvNamespace, "meta/"+id, b)
}

// ideaAssigner (Inbox) records which session was started for an idea.
type ideaAssigner interface {
	AssignIdea(ctx context.Context, ideaID, sessionID string) error
	AssignIdeaAuto(ctx context.Context, ideaID, sessionID string) error
}

// assignIdea gives the idea a session was started for to it, if galactusd
// died in between: the idea would be started a second time.
func (m *Manager) assignIdea(ctx context.Context, s core.Session, meta sessionMeta) {
	in, ok := m.deps.Inbox.(ideaAssigner)
	if !ok {
		return
	}
	i, err := m.deps.Inbox.GetIdea(ctx, meta.IdeaID)
	if err != nil || i.SessionID != "" {
		return
	}
	if meta.IdeaAuto {
		err = in.AssignIdeaAuto(ctx, meta.IdeaID, s.ID)
	} else {
		err = in.AssignIdea(ctx, meta.IdeaID, s.ID)
	}
	if err != nil {
		m.log.Error("session: the idea of a session does not know it", "session", s.ID, "idea", meta.IdeaID, "err", err)
	}
}

func (m *Manager) loadQueue(ctx context.Context, id string) []message {
	b, err := m.deps.Store.KVGet(ctx, kvNamespace, "queue/"+id)
	if err != nil {
		return nil
	}
	var q []message
	if json.Unmarshal(b, &q) != nil {
		return nil
	}
	return q
}

// -------------------------------------------------------------------- misc

// gitCommonDir returns the repository directory a linked git worktree at dir
// depends on, or "" if dir is a plain repository or no repository. It only
// reads files; git itself is never run outside the sandbox on a tree an
// agent can write, because git executes what the repository's config names.
func gitCommonDir(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		return "" // a directory (plain repository) or absent
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return ""
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(dir, gitdir)
	}
	gitdir = filepath.Clean(gitdir)
	common := gitdir
	if c, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
		rel := strings.TrimSpace(string(c))
		if filepath.IsAbs(rel) {
			common = filepath.Clean(rel)
		} else {
			common = filepath.Join(gitdir, rel)
		}
	}
	if fi, err := os.Stat(common); err != nil || !fi.IsDir() {
		return ""
	}
	return common
}

// resolveBin turns a configured program (a path or a name on PATH) into an
// absolute path.
func resolveBin(name string) (string, error) {
	if name == "" {
		return "", errors.New("not configured")
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	return filepath.Abs(p)
}

// DelegateParent returns the session that a delegate works for, "" for others.
func (m *Manager) DelegateParent(ctx context.Context, sessionID string) string {
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil {
		return ""
	}
	return meta.DelegateOf
}

// StartDelegate starts a session that does one isolated task for the session
// parentID (`galactus delegate`): in the same project and in the SAME
// working tree, so it sees and may edit what the parent works on. It is not
// a handoff successor (HandoffFrom stays empty); the session meta and its
// first state event name the parent. A delegate cannot delegate. Closing it
// leaves the working tree to the parent.
func (m *Manager) StartDelegate(ctx context.Context, parentID string, in core.StartSession) (core.Session, error) {
	parent, err := m.active(ctx, parentID)
	if err != nil {
		return core.Session{}, err
	}
	parent.mu.Lock()
	nested := parent.meta.DelegateOf != ""
	in.ProjectID = parent.s.ProjectID
	parent.mu.Unlock()
	if nested {
		return core.Session{}, fmt.Errorf("%w: a delegate cannot delegate", core.ErrForbidden)
	}
	if !strings.HasPrefix(in.Title, "delegate:") {
		in.Title = "delegate: " + titleFrom(in.Title)
	}
	return m.start(ctx, in, startAs{from: parent, delegate: true})
}
