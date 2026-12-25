// Package agentapitest has in-memory fakes of the core services the agent API
// depends on, for tests of internal/agentapi and cmd/galactus.
package agentapitest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

var errNotImplemented = errors.New("not implemented in fake")

// ---------------------------------------------------------------- accounts

// Accounts is a fixed list of accounts, enough for agentapi.Deps.Accounts.
type Accounts []core.Account

func (Accounts) ReportUsage(context.Context, string, core.Usage) error { return nil }

func (f Accounts) List(ctx context.Context) ([]core.Account, error) {
	return slices.Clone(f), nil
}

// ---------------------------------------------------------------- nodes

// Script plays a job. It runs in its own goroutine; when it returns without
// having called Exit, the job exits 0.
type Script func(j *Job)

type Nodes struct {
	mu     sync.Mutex
	nodes  []core.Node
	jobs   []*Job
	Script Script
	// RunErr, if set, is returned by Run instead of starting a job.
	RunErr error
	// Block, if set, makes Run wait until it is closed or ctx ends (a
	// queued job).
	Block chan struct{}
	// LocalTunnels lets Dial reach the node's localhost without a job, like a
	// helper started with --allow-local-tunnels.
	LocalTunnels bool
	// Screens answers for proto.ScreenPort. Nil: nothing has a display.
	Screens func(jobID string) (io.ReadWriteCloser, error)
	// QueueDetail is the Detail of a job while Run holds it in the queue.
	QueueDetail string
	PNG         []byte
	// Listening is the set of ports Dial succeeds on.
	Listening map[int]bool
	Requests  []core.JobRequest
}

func NewNodes(nodes ...core.Node) *Nodes { return &Nodes{nodes: nodes} }

func (f *Nodes) List(ctx context.Context) ([]core.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.nodes), nil
}

func (f *Nodes) Get(ctx context.Context, idOrName string) (core.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.nodes {
		if n.ID == idOrName || n.Name == idOrName {
			return n, nil
		}
	}
	return core.Node{}, core.ErrNotFound
}

func (f *Nodes) Remove(ctx context.Context, id string) error { return errNotImplemented }
func (f *Nodes) SetLimits(ctx context.Context, id string, l proto.Limits) error {
	return errNotImplemented
}
func (f *Nodes) Rename(ctx context.Context, id, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.nodes {
		if f.nodes[i].ID == id {
			f.nodes[i].Name = name
			return nil
		}
	}
	return core.ErrNotFound
}
func (f *Nodes) NewEnrolToken(ctx context.Context, ttl time.Duration) (string, error) {
	return "", errNotImplemented
}

// Run mirrors the scheduler's order: a request no node can satisfy is
// refused before a record exists; otherwise the job is recorded as queued
// (with QueueDetail as its Detail) and Run blocks while Block is set. A wait
// that ctx ends leaves the record canceled, as the real one does.
func (f *Nodes) Run(ctx context.Context, req core.JobRequest) (core.JobHandle, error) {
	f.mu.Lock()
	f.Requests = append(f.Requests, req)
	runErr, block, script, detail := f.RunErr, f.Block, f.Script, f.QueueDetail
	var node core.Node
	for _, n := range f.nodes {
		if n.Online && (req.Needs.Node == "" || req.Needs.Node == n.Name || req.Needs.Node == n.ID) &&
			(req.Needs.OS == "" || strings.EqualFold(req.Needs.OS, n.Capabilities.OS)) &&
			(req.Needs.Arch == "" || strings.EqualFold(req.Needs.Arch, n.Capabilities.Arch)) {
			node = n
			break
		}
	}
	f.mu.Unlock()
	if runErr != nil {
		return nil, runErr
	}
	if node.ID == "" && block == nil {
		return nil, fmt.Errorf("%w: fake has no online node that fits", core.ErrNoCapacity)
	}
	j := newJob(core.Job{
		ID: core.NewID(), ProjectID: req.ProjectID, SessionID: req.SessionID,
		Argv: req.Argv, State: core.JobQueued, CreatedAt: time.Now(), Detach: req.Detach, Detail: detail,
	}, req)
	f.mu.Lock()
	f.jobs = append(f.jobs, j)
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			j.endQueued(core.JobCanceled, "canceled while waiting for a node: "+ctx.Err().Error())
			return nil, ctx.Err()
		}
	}
	if node.ID == "" {
		j.endQueued(core.JobFailed, "no node fits")
		return nil, fmt.Errorf("%w: fake has no online node that fits", core.ErrNoCapacity)
	}
	j.mu.Lock()
	j.job.NodeID = node.ID
	j.job.Detail = ""
	j.mu.Unlock()
	go j.play(script)
	return j, nil
}

// Jobs lists the session's jobs newest first, like the store does.
func (f *Nodes) Jobs(ctx context.Context, sessionID string) ([]core.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Job
	for i := len(f.jobs) - 1; i >= 0; i-- {
		if j := f.jobs[i].Job(); j.SessionID == sessionID {
			out = append(out, j)
		}
	}
	return out, nil
}

func (f *Nodes) CancelJob(ctx context.Context, jobID string) error {
	if j := f.FindJob(jobID); j != nil {
		return j.Cancel()
	}
	return core.ErrNotFound
}

func (f *Nodes) GetJob(ctx context.Context, jobID string) (core.Job, error) {
	if j := f.FindJob(jobID); j != nil {
		return j.Job(), nil
	}
	return core.Job{}, fmt.Errorf("job %s: %w", jobID, core.ErrNotFound)
}

// Output replays what the job wrote so far, like the stored output of the
// real scheduler, and with follow continues until the job ends.
func (f *Nodes) Output(ctx context.Context, jobID string, follow bool) (<-chan core.JobMessage, error) {
	j := f.FindJob(jobID)
	if j == nil {
		return nil, fmt.Errorf("job %s: %w", jobID, core.ErrNotFound)
	}
	ch := make(chan core.JobMessage)
	go func() {
		defer close(ch)
		next := 0
		for {
			j.mu.Lock()
			msgs := slices.Clone(j.hist[next:])
			next = len(j.hist)
			ended := j.exited
			wait := j.histCh
			j.mu.Unlock()
			for _, m := range msgs {
				select {
				case ch <- m:
				case <-ctx.Done():
					return
				}
			}
			if ended && len(msgs) == 0 || !follow && len(msgs) == 0 {
				return
			}
			if len(msgs) > 0 {
				continue
			}
			select {
			case <-wait:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

// FindJob returns a started job by ID.
func (f *Nodes) FindJob(id string) *Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, j := range f.jobs {
		if j.job.ID == id {
			return j
		}
	}
	return nil
}

// AllJobs returns every job started so far.
func (f *Nodes) AllJobs() []*Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.jobs)
}

func (f *Nodes) Dial(ctx context.Context, nodeID, jobID string, port int) (io.ReadWriteCloser, error) {
	f.mu.Lock()
	ok, local, screens := f.Listening[port], f.LocalTunnels, f.Screens
	f.mu.Unlock()
	if port == proto.ScreenPort {
		if screens == nil {
			return nil, errors.New("no display of its own")
		}
		return screens(jobID)
	}
	if jobID == "" && !local {
		return nil, errors.New("tunnel refused: this node does not allow tunnels to its own localhost (start galactus-node with --allow-local-tunnels)")
	}
	if !ok {
		return nil, errors.New("connection refused")
	}
	a, b := pipeConn()
	b.Close()
	return a, nil
}

func (f *Nodes) Screenshot(ctx context.Context, nodeID string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.PNG == nil {
		return nil, errors.New("no display")
	}
	return f.PNG, nil
}

type rwc struct {
	io.Reader
	io.Writer
	io.Closer
}

func pipeConn() (io.ReadWriteCloser, io.ReadWriteCloser) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	return rwc{r1, w2, w2}, rwc{r2, w1, w1}
}

// ---------------------------------------------------------------- job

// Job is a fake core.JobHandle driven by a Script. It follows internal/nodes
// where callers can tell: it is queued until placed, a non-notice Phase
// moves its State, Nodes.Output replays state messages along with the
// output, a cancel wins over an error in the exit, and Resize fails on a
// job without a terminal.
type Job struct {
	mu         sync.Mutex
	job        core.Job
	req        core.JobRequest
	out        chan core.JobMessage
	stdin      []byte
	stdinEOF   bool
	stdinCh    chan struct{} // closed and replaced on every stdin change
	canceled   chan struct{}
	cancelOnce sync.Once
	done       chan struct{}
	exit       proto.JobExit
	exited     bool
	hist       []core.JobMessage // states, output and exit, for Nodes.Output
	histCh     chan struct{}     // closed and replaced on every append
	sizes      [][2]int
}

func newJob(j core.Job, req core.JobRequest) *Job {
	return &Job{
		job: j, req: req, out: make(chan core.JobMessage),
		stdinCh: make(chan struct{}), histCh: make(chan struct{}), canceled: make(chan struct{}), done: make(chan struct{}),
	}
}

// Request is what Run was asked for.
func (j *Job) Request() core.JobRequest { return j.req }

// endQueued ends a job that never left the queue.
func (j *Job) endQueued(st core.JobState, msg string) {
	e := proto.JobExit{ExitCode: -1, Error: msg, Reason: "cancelled"}
	j.mu.Lock()
	j.exit, j.exited = e, true
	j.job.State, j.job.Exit, j.job.EndedAt = st, &e, time.Now()
	j.mu.Unlock()
	j.record(core.JobMessage{Exit: &e})
	close(j.done)
}

// SetDetail sets the job's Detail, as the scheduler does for a remark on
// its state.
func (j *Job) SetDetail(d string) {
	j.mu.Lock()
	j.job.Detail = d
	j.mu.Unlock()
}

func (j *Job) play(s Script) {
	defer func() {
		j.mu.Lock()
		exited := j.exited
		j.mu.Unlock()
		if !exited {
			j.Exit(0)
		}
		close(j.out)
		close(j.done)
	}()
	if s != nil {
		s(j)
	}
}

func (j *Job) Job() core.Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.job
}

func (j *Job) Output() <-chan core.JobMessage { return j.out }

func (j *Job) Stdin(data []byte, eof bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stdin = append(j.stdin, data...)
	if eof {
		j.stdinEOF = true
	}
	close(j.stdinCh)
	j.stdinCh = make(chan struct{})
	return nil
}

func (j *Job) Cancel() error {
	j.cancelOnce.Do(func() { close(j.canceled) })
	return nil
}

func (j *Job) Wait(ctx context.Context) (proto.JobExit, error) {
	select {
	case <-j.done:
		j.mu.Lock()
		defer j.mu.Unlock()
		return j.exit, nil
	case <-ctx.Done():
		return proto.JobExit{}, ctx.Err()
	}
}

// Canceled is closed when the job was canceled.
func (j *Job) Canceled() <-chan struct{} { return j.canceled }

func (j *Job) IsCanceled() bool {
	select {
	case <-j.canceled:
		return true
	default:
		return false
	}
}

// Done is closed after the job exited and its output was delivered.
func (j *Job) Done() <-chan struct{} { return j.done }

// record keeps a message for Nodes.Output.
func (j *Job) record(m core.JobMessage) {
	j.mu.Lock()
	j.hist = append(j.hist, m)
	close(j.histCh)
	j.histCh = make(chan struct{})
	j.mu.Unlock()
}

func (j *Job) Phase(p proto.JobPhase, detail string) {
	j.mu.Lock()
	switch p {
	case proto.PhaseQueued:
		j.job.State = core.JobQueued
	case proto.PhaseSyncing:
		j.job.State = core.JobSyncing
	case proto.PhasePreparing:
		j.job.State = core.JobPreparing
	case proto.PhaseRunning:
		j.job.State = core.JobRunning
	}
	j.mu.Unlock()
	m := core.JobMessage{State: &proto.JobStateUpdate{Phase: p, Detail: detail}}
	j.record(m)
	j.out <- m
}

// Notice sends a state message that does not change the state, like the
// scheduler's remarks ("node lost, waiting to reconnect").
func (j *Job) Notice(detail string) {
	j.mu.Lock()
	phase := proto.PhaseQueued
	switch j.job.State {
	case core.JobSyncing:
		phase = proto.PhaseSyncing
	case core.JobPreparing:
		phase = proto.PhasePreparing
	case core.JobRunning:
		phase = proto.PhaseRunning
	}
	j.mu.Unlock()
	m := core.JobMessage{State: &proto.JobStateUpdate{Phase: phase, Detail: detail, Notice: true}}
	j.record(m)
	j.out <- m
}

func (j *Job) Stdout(s string) { j.Write("stdout", []byte(s)) }
func (j *Job) Stderr(s string) { j.Write("stderr", []byte(s)) }

func (j *Job) Write(stream string, b []byte) {
	m := core.JobMessage{Output: &proto.JobOutput{Stream: stream, Data: b}}
	j.record(m)
	j.out <- m
}

func (j *Job) Exit(code int) { j.ExitWith(proto.JobExit{ExitCode: code}) }

func (j *Job) ExitWith(e proto.JobExit) {
	j.mu.Lock()
	j.exit = e
	j.exited = true
	switch {
	case j.IsCanceled():
		j.job.State = core.JobCanceled
	case e.Error != "":
		j.job.State = core.JobFailed
	default:
		j.job.State = core.JobDone
	}
	j.job.Exit = &e
	j.job.EndedAt = time.Now()
	j.mu.Unlock()
	m := core.JobMessage{Exit: &e}
	j.record(m)
	j.out <- m
}

// Resize makes the fake a TTY-capable handle; Sizes returns what it was
// told. Like the real handle it refuses a job without a terminal and sizes
// below 1x1.
func (j *Job) Resize(cols, rows int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.req.TTY {
		return fmt.Errorf("%w: job %s has no terminal to resize", core.ErrInvalid, j.job.ID)
	}
	if cols < 1 || rows < 1 || cols > 0xffff || rows > 0xffff {
		return fmt.Errorf("%w: terminal size %dx%d", core.ErrInvalid, cols, rows)
	}
	j.sizes = append(j.sizes, [2]int{cols, rows})
	return nil
}

func (j *Job) Sizes() [][2]int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.sizes)
}

// ReadAllStdin blocks until stdin reached EOF or the job was canceled.
func (j *Job) ReadAllStdin() []byte {
	for {
		j.mu.Lock()
		if j.stdinEOF {
			b := slices.Clone(j.stdin)
			j.mu.Unlock()
			return b
		}
		ch := j.stdinCh
		j.mu.Unlock()
		select {
		case <-ch:
		case <-j.canceled:
			return nil
		}
	}
}

// StdinEOF reports whether stdin was closed.
func (j *Job) StdinEOF() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.stdinEOF
}

// ---------------------------------------------------------------- inbox

type Inbox struct {
	mu        sync.Mutex
	questions map[string]*core.Question
	changed   chan struct{}
}

func NewInbox() *Inbox {
	return &Inbox{questions: map[string]*core.Question{}, changed: make(chan struct{})}
}

func (f *Inbox) Ask(ctx context.Context, q core.Question) (core.Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if q.ID == "" {
		q.ID = core.NewID()
	}
	if q.AskedAt.IsZero() {
		q.AskedAt = time.Now()
	}
	f.questions[q.ID] = &q
	f.notify()
	return q, nil
}

func (f *Inbox) notify() {
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *Inbox) Wait(ctx context.Context, id string) (core.Question, error) {
	for {
		f.mu.Lock()
		q, ok := f.questions[id]
		if !ok {
			f.mu.Unlock()
			return core.Question{}, core.ErrNotFound
		}
		if q.Answered {
			c := *q
			f.mu.Unlock()
			return c, nil
		}
		ch := f.changed
		f.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return core.Question{}, ctx.Err()
		}
	}
}

func (f *Inbox) Answer(ctx context.Context, id, answer string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, ok := f.questions[id]
	if !ok {
		return core.ErrNotFound
	}
	q.Answer, q.Answered, q.AnsweredAt = answer, true, time.Now()
	f.notify()
	return nil
}

func (f *Inbox) Open(ctx context.Context, projectID string) ([]core.Question, error) {
	all, err := f.Asked(ctx, projectID)
	return slices.DeleteFunc(all, func(q core.Question) bool { return q.Answered }), err
}

func (f *Inbox) Asked(ctx context.Context, projectID string) ([]core.Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Question
	for _, q := range f.questions {
		if projectID == "" || q.ProjectID == projectID {
			out = append(out, *q)
		}
	}
	slices.SortFunc(out, func(a, b core.Question) int { return a.AskedAt.Compare(b.AskedAt) })
	return out, nil
}

func (f *Inbox) Get(ctx context.Context, id string) (core.Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, ok := f.questions[id]
	if !ok {
		return core.Question{}, core.ErrNotFound
	}
	return *q, nil
}

// WaitAsked blocks until a question with the given text exists.
func (f *Inbox) WaitAsked(ctx context.Context, text string) (core.Question, error) {
	for {
		f.mu.Lock()
		for _, q := range f.questions {
			if q.Text == text {
				c := *q
				f.mu.Unlock()
				return c, nil
			}
		}
		ch := f.changed
		f.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return core.Question{}, ctx.Err()
		}
	}
}

func (f *Inbox) AddIdea(ctx context.Context, idea core.Idea) (core.Idea, error) {
	return core.Idea{}, errNotImplemented
}
func (f *Inbox) Ideas(ctx context.Context, projectID string, unassignedOnly bool) ([]core.Idea, error) {
	return nil, errNotImplemented
}
func (f *Inbox) GetIdea(ctx context.Context, ideaID string) (core.Idea, error) {
	return core.Idea{}, errNotImplemented
}
func (f *Inbox) MoveIdea(ctx context.Context, ideaID, projectID string) error {
	return errNotImplemented
}
func (f *Inbox) HoldIdea(ctx context.Context, ideaID string, hold bool) error {
	return errNotImplemented
}
func (f *Inbox) ClaimIdea(ctx context.Context, ideaID string) (core.Idea, func(), error) {
	return core.Idea{}, nil, errNotImplemented
}
func (f *Inbox) PrioritizeIdea(ctx context.Context, ideaID string, p core.Priority) error {
	return errNotImplemented
}
func (f *Inbox) AssignIdea(ctx context.Context, ideaID, sessionID string) error {
	return errNotImplemented
}

// ---------------------------------------------------------------- projects

type Projects struct {
	mu       sync.Mutex
	Projects map[string]core.Project
	PRs      []core.PullRequest
	PRCalls  [][2]string // projectID, sessionID (the checkout ID)
	// Delivered are the pushes Deliver made: projectID, checkout ID, acting
	// session. DeliverErr, if set, is what Deliver returns.
	Delivered  [][3]string
	DeliverErr error
	// Bus, if set, gets TopicPullRequest from OpenPR like the real service.
	Bus core.Bus
}

func NewProjects(ps ...core.Project) *Projects {
	f := &Projects{Projects: map[string]core.Project{}}
	for _, p := range ps {
		f.Projects[p.ID] = p
	}
	return f
}

func (f *Projects) Create(ctx context.Context, in core.CreateProject) (core.Project, error) {
	return core.Project{}, errNotImplemented
}

func (f *Projects) Get(ctx context.Context, id string) (core.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.Projects[id]
	if !ok {
		return core.Project{}, core.ErrNotFound
	}
	return p, nil
}

func (f *Projects) List(ctx context.Context) ([]core.Project, error) { return nil, errNotImplemented }
func (f *Projects) Archive(ctx context.Context, id string) error     { return errNotImplemented }
func (f *Projects) Checkout(ctx context.Context, projectID, sessionID string) (string, string, error) {
	return "", "", errNotImplemented
}
func (f *Projects) ReleaseCheckout(ctx context.Context, projectID, sessionID string) error {
	return errNotImplemented
}
func (f *Projects) WriteInstructions(ctx context.Context, projectID, dir string, agent core.AgentKind) error {
	return errNotImplemented
}
func (f *Projects) Memory(ctx context.Context, projectID string) (core.Memory, error) {
	return core.Memory{}, errNotImplemented
}
func (f *Projects) Push(ctx context.Context, projectID, sessionID string) error {
	return errNotImplemented
}

func (f *Projects) OpenPR(ctx context.Context, projectID, sessionID, title, body string) (core.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.Projects[projectID]
	if !ok {
		return core.PullRequest{}, core.ErrNotFound
	}
	pr := core.PullRequest{Number: len(f.PRs) + 1, URL: fmt.Sprintf("https://github.com/%s/pull/%d", p.GitHubRepo, len(f.PRs)+1), Branch: "galactus/" + sessionID, Title: title}
	f.PRs = append(f.PRs, pr)
	f.PRCalls = append(f.PRCalls, [2]string{projectID, sessionID})
	if f.Bus != nil {
		f.Bus.Publish(core.TopicPullRequest, core.PullRequestOpened{ProjectID: projectID, SessionID: sessionID, PR: pr, OpenedAt: time.Now()})
	}
	return pr, nil
}

// ---------------------------------------------------------------- bus

// Bus records every message and delivers it to subscribers. Unlike the real
// bus it never drops: Publish blocks until each subscriber took the message
// or cancelled.
type Bus struct {
	mu   sync.Mutex
	Msgs []core.Message
	subs map[*busSub]struct{}
}

type busSub struct {
	topics []string
	ch     chan core.Message
	done   chan struct{}
}

func (b *Bus) Publish(topic string, payload any) {
	m := core.Message{Topic: topic, Payload: payload}
	b.mu.Lock()
	b.Msgs = append(b.Msgs, m)
	var subs []*busSub
	for s := range b.subs {
		if len(s.topics) == 0 || slices.Contains(s.topics, topic) {
			subs = append(subs, s)
		}
	}
	b.mu.Unlock()
	for _, s := range subs {
		select {
		case s.ch <- m:
		case <-s.done:
		}
	}
}

func (b *Bus) Subscribe(topics ...string) (<-chan core.Message, func()) {
	s := &busSub{topics: topics, ch: make(chan core.Message, 16), done: make(chan struct{})}
	b.mu.Lock()
	if b.subs == nil {
		b.subs = map[*busSub]struct{}{}
	}
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s.ch, sync.OnceFunc(func() {
		b.mu.Lock()
		delete(b.subs, s)
		b.mu.Unlock()
		close(s.done)
	})
}

func (b *Bus) Messages() []core.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.Msgs)
}

// Topic returns the recorded messages of one topic.
func (b *Bus) Topic(topic string) []core.Message {
	var out []core.Message
	for _, m := range b.Messages() {
		if m.Topic == topic {
			out = append(out, m)
		}
	}
	return out
}

var (
	_ core.Nodes       = (*Nodes)(nil)
	_ core.JobHandle   = (*Job)(nil)
	_ core.Inbox       = (*Inbox)(nil)
	_ core.Projects    = (*Projects)(nil)
	_ core.Bus         = (*Bus)(nil)
	_ core.Previews    = (*Previews)(nil)
	_ core.Deployments = (*Deployments)(nil)
)

// Reqs returns the job requests Run received.
func (f *Nodes) Reqs() []core.JobRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.Requests)
}

// SetScript replaces the script for jobs started from now on.
func (f *Nodes) SetScript(s Script) {
	f.mu.Lock()
	f.Script = s
	f.mu.Unlock()
}

// SetRunErr makes Run fail with err from now on; nil lets it work again.
func (f *Nodes) SetRunErr(err error) {
	f.mu.Lock()
	f.RunErr = err
	f.mu.Unlock()
}

// Placed returns the jobs that were placed on a node; AllJobs also has the
// ones that ended in the queue.
func (f *Nodes) Placed() []*Job {
	var out []*Job
	for _, j := range f.AllJobs() {
		if j.Job().NodeID != "" {
			out = append(out, j)
		}
	}
	return out
}

// SetNode replaces the node with n's ID, or adds n.
func (f *Nodes) SetNode(n core.Node) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.nodes {
		if f.nodes[i].ID == n.ID {
			f.nodes[i] = n
			return
		}
	}
	f.nodes = append(f.nodes, n)
}
