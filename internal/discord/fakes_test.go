package discord

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	testGuild = "guild-1"
	testUser  = "user-1"
	botUser   = "bot-1"
)

// ------------------------------------------------------------- fake Discord

type sentMsg struct {
	ID        string
	ChannelID string
	Content   string
	Comps     []dg.MessageComponent
	Mentions  *dg.MessageAllowedMentions
	Reference *dg.MessageReference
	Flags     dg.MessageFlags
	Files     map[string]string // name -> content
}

type fakeAPI struct {
	down      atomic.Bool // refuses to send
	mu        sync.Mutex
	n         int
	channels  map[string]*dg.Channel
	msgs      map[string]*sentMsg
	order     []string // message IDs in send order
	edits     []*dg.MessageEdit
	reactions []string // "channel/message/emoji"
	responses []*dg.InteractionResponse
	webEdits  []*dg.WebhookEdit
	followups []*dg.WebhookParams
	commands  []*dg.ApplicationCommand
	opened    bool
	history   []*dg.Message // what the user wrote, as Discord keeps it
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{channels: map[string]*dg.Channel{}, msgs: map[string]*sentMsg{}}
}

func (f *fakeAPI) id(prefix string) string {
	f.n++
	return fmt.Sprintf("%s-%d", prefix, f.n)
}

func unknownChannelErr() error {
	return &dg.RESTError{
		Response: &http.Response{StatusCode: 404},
		Message:  &dg.APIErrorMessage{Code: dg.ErrCodeUnknownChannel, Message: "Unknown Channel"},
	}
}

func (f *fakeAPI) Open() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = true
	return nil
}
func (f *fakeAPI) Close() error      { return nil }
func (f *fakeAPI) BotUserID() string { return botUser }

func (f *fakeAPI) GuildChannels(guildID string) ([]*dg.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*dg.Channel
	for _, c := range f.channels {
		if c.Type != dg.ChannelTypeGuildPublicThread {
			cc := *c
			out = append(out, &cc)
		}
	}
	return out, nil
}

func (f *fakeAPI) Listened(string, string) ([]*dg.Channel, error) {
	if f.down.Load() {
		return nil, errors.New("discord is down")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []*dg.Channel{{ID: "dm-user", Type: dg.ChannelTypeDM}}
	for _, c := range f.channels {
		cc := *c
		out = append(out, &cc)
	}
	for _, c := range out {
		for _, m := range f.history {
			if m.ChannelID == c.ID {
				c.LastMessageID = m.ID
			}
		}
	}
	return out, nil
}

// MessagesAfter answers as Discord does: newest first, without the guild.
func (f *fakeAPI) MessagesAfter(channelID, after string, limit int) ([]*dg.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*dg.Message
	for _, m := range f.history {
		if m.ChannelID == channelID && idNumber(m.ID) > idNumber(after) && len(out) < limit {
			cc := *m
			cc.GuildID = ""
			out = append(out, &cc)
		}
	}
	slices.Reverse(out)
	return out, nil
}

func (f *fakeAPI) CreateChannel(guildID string, d dg.GuildChannelCreateData) (*dg.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d.ParentID != "" && f.channels[d.ParentID] == nil {
		return nil, fmt.Errorf("parent %s does not exist", d.ParentID)
	}
	c := &dg.Channel{ID: f.id("ch"), GuildID: guildID, Name: d.Name, Type: d.Type, Topic: d.Topic, ParentID: d.ParentID}
	f.channels[c.ID] = c
	cc := *c
	return &cc, nil
}

func (f *fakeAPI) EditChannel(id string, d *dg.ChannelEdit) (*dg.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.channels[id]
	if c == nil {
		return nil, unknownChannelErr()
	}
	if d.ParentID != "" {
		c.ParentID = d.ParentID
	}
	if d.Name != "" {
		c.Name = d.Name
	}
	if d.Topic != "" {
		c.Topic = d.Topic
	}
	cc := *c
	return &cc, nil
}

func (f *fakeAPI) DeleteChannel(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.channels[id] == nil {
		return unknownChannelErr()
	}
	delete(f.channels, id)
	return nil
}

func (f *fakeAPI) StartThread(channelID string, d *dg.ThreadStart) (*dg.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.channels[channelID] == nil {
		return nil, unknownChannelErr()
	}
	c := &dg.Channel{ID: f.id("th"), GuildID: testGuild, Name: d.Name, Type: dg.ChannelTypeGuildPublicThread, ParentID: channelID}
	f.channels[c.ID] = c
	cc := *c
	return &cc, nil
}

func (f *fakeAPI) Send(channelID string, m *dg.MessageSend) (*dg.Message, error) {
	if f.down.Load() {
		return nil, errors.New("discord is down")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.channels[channelID] == nil && !strings.HasPrefix(channelID, "dm") {
		return nil, unknownChannelErr()
	}
	if dlen(m.Content) > msgLimit {
		return nil, fmt.Errorf("message too long: %d", dlen(m.Content))
	}
	s := &sentMsg{ID: f.id("msg"), ChannelID: channelID, Content: m.Content, Comps: m.Components, Mentions: m.AllowedMentions, Reference: m.Reference, Flags: m.Flags}
	for _, file := range m.Files {
		data, err := io.ReadAll(file.Reader)
		if err != nil {
			return nil, err
		}
		if s.Files == nil {
			s.Files = map[string]string{}
		}
		s.Files[file.Name] = string(data)
	}
	f.msgs[s.ID] = s
	f.order = append(f.order, s.ID)
	return &dg.Message{ID: s.ID, ChannelID: channelID, Content: m.Content}, nil
}

func (f *fakeAPI) Edit(m *dg.MessageEdit) (*dg.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.msgs[m.ID]
	if s == nil || s.ChannelID != m.Channel {
		return nil, &dg.RESTError{Message: &dg.APIErrorMessage{Code: dg.ErrCodeUnknownMessage}}
	}
	f.edits = append(f.edits, m)
	if m.Content != nil {
		s.Content = *m.Content
	}
	if m.Components != nil {
		s.Comps = *m.Components
	}
	return &dg.Message{ID: s.ID, ChannelID: s.ChannelID, Content: s.Content}, nil
}

func (f *fakeAPI) React(channelID, messageID, emoji string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions = append(f.reactions, channelID+"/"+messageID+"/"+emoji)
	return nil
}

func (f *fakeAPI) SetCommands(guildID string, cmds []*dg.ApplicationCommand) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = cmds
	return nil
}

func (f *fakeAPI) Respond(i *dg.Interaction, r *dg.InteractionResponse) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses = append(f.responses, r)
	// An update response edits the message carrying the component.
	if r.Type == dg.InteractionResponseUpdateMessage && i.Message != nil && r.Data != nil {
		if s := f.msgs[i.Message.ID]; s != nil {
			s.Content = r.Data.Content
			s.Comps = r.Data.Components
		}
	}
	return nil
}

func (f *fakeAPI) EditResponse(i *dg.Interaction, e *dg.WebhookEdit) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.webEdits = append(f.webEdits, e)
	if i.Message != nil {
		if s := f.msgs[i.Message.ID]; s != nil {
			if e.Content != nil {
				s.Content = *e.Content
			}
			if e.Components != nil {
				s.Comps = *e.Components
			}
		}
	}
	return nil
}

func (f *fakeAPI) Followup(i *dg.Interaction, p *dg.WebhookParams) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.followups = append(f.followups, p)
	return nil
}

// calls counts every call that reaches Discord with an effect.
func (f *fakeAPI) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.order) + len(f.edits) + len(f.reactions) + len(f.responses) + len(f.webEdits) + len(f.followups)
}

func (f *fakeAPI) msgsIn(channelID string) []*sentMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*sentMsg
	for _, id := range f.order {
		if m := f.msgs[id]; m.ChannelID == channelID {
			out = append(out, m)
		}
	}
	return out
}

func (f *fakeAPI) msg(id string) sentMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.msgs[id]
}

func (f *fakeAPI) lastResponse() *dg.InteractionResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.responses) == 0 {
		return nil
	}
	return f.responses[len(f.responses)-1]
}

func (f *fakeAPI) deleteChannel(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.channels, id)
}

// customIDs lists the custom IDs of buttons and selects in components.
func customIDs(comps []dg.MessageComponent) []string {
	var out []string
	for _, c := range comps {
		var row []dg.MessageComponent
		switch r := c.(type) {
		case dg.ActionsRow:
			row = r.Components
		case *dg.ActionsRow:
			row = r.Components
		}
		for _, x := range row {
			switch v := x.(type) {
			case dg.Button:
				out = append(out, v.CustomID)
			case dg.SelectMenu:
				out = append(out, v.CustomID)
			}
		}
	}
	return out
}

// -------------------------------------------------------------- fake core

type fakeStore struct {
	core.Store
	mu       sync.Mutex
	kv       map[string]map[string][]byte
	inbox    *fakeInbox
	sessions *fakeSessions
}

func (s *fakeStore) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.kv[ns][key]
	if !ok {
		return nil, core.ErrNotFound
	}
	return append([]byte(nil), v...), nil
}

func (s *fakeStore) KVPut(_ context.Context, ns, key string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kv[ns] == nil {
		s.kv[ns] = map[string][]byte{}
	}
	s.kv[ns][key] = append([]byte(nil), v...)
	return nil
}

func (s *fakeStore) KVDelete(_ context.Context, ns, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.kv[ns], key)
	return nil
}

func (s *fakeStore) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string][]byte{}
	for k, v := range s.kv[ns] {
		out[k] = v
	}
	return out, nil
}

// The bot must not write ideas through the store any more (Inbox.MoveIdea
// does that); a call fails the test.
func (s *fakeStore) PutIdea(context.Context, core.Idea) error {
	panic("bot wrote an idea through Store.PutIdea")
}

func (s *fakeStore) ListQuestions(_ context.Context, pid string, openOnly bool) ([]core.Question, error) {
	open, err := s.inbox.Open(context.Background(), pid)
	if openOnly || err != nil {
		return open, err
	}
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	var out []core.Question
	for _, q := range s.inbox.questions {
		if pid == "" || q.ProjectID == pid {
			out = append(out, q)
		}
	}
	return out, nil
}

func (s *fakeStore) TailEvents(_ context.Context, sid string, before int64, limit int) ([]core.Event, error) {
	s.sessions.mu.Lock()
	defer s.sessions.mu.Unlock()
	evs := s.sessions.events[sid]
	if len(evs) > limit {
		evs = evs[len(evs)-limit:]
	}
	return append([]core.Event(nil), evs...), nil
}

type fakeInbox struct {
	core.Inbox
	mu        sync.Mutex
	questions map[string]core.Question
	ideas     []core.Idea
	answers   []string // "qid=answer" for each accepted Answer
	assigned  map[string]string
	moved     []string // "ideaID=projectID"
}

func (f *fakeInbox) GetIdea(_ context.Context, id string) (core.Idea, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, i := range f.ideas {
		if i.ID == id {
			return i, nil
		}
	}
	return core.Idea{}, core.ErrNotFound
}

func (f *fakeInbox) PrioritizeIdea(context.Context, string, core.Priority) error { return nil }

// MoveIdea does not publish here, so a test can tell that the bot does not
// publish TopicIdea itself.
func (f *fakeInbox) MoveIdea(_ context.Context, id, pid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.ideas {
		if f.ideas[k].ID == id {
			f.ideas[k].ProjectID = pid
			f.moved = append(f.moved, id+"="+pid)
			return nil
		}
	}
	return core.ErrNotFound
}

func (f *fakeInbox) Answer(_ context.Context, id, ans string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, ok := f.questions[id]
	if !ok {
		return core.ErrNotFound
	}
	if q.Answered {
		return core.ErrConflict
	}
	q.Answered, q.Answer, q.AnsweredAt = true, ans, time.Now()
	f.questions[id] = q
	f.answers = append(f.answers, id+"="+ans)
	return nil
}

func (f *fakeInbox) Get(_ context.Context, id string) (core.Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, ok := f.questions[id]
	if !ok {
		return q, core.ErrNotFound
	}
	return q, nil
}

func (f *fakeInbox) Open(_ context.Context, pid string) ([]core.Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Question
	for _, q := range f.questions {
		if !q.Answered && (pid == "" || q.ProjectID == pid) {
			out = append(out, q)
		}
	}
	return out, nil
}

func (f *fakeInbox) AddIdea(_ context.Context, i core.Idea) (core.Idea, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i.ID = fmt.Sprintf("idea%d", len(f.ideas)+1)
	i.CreatedAt = time.Now()
	f.ideas = append(f.ideas, i)
	return i, nil
}

func (f *fakeInbox) Ideas(_ context.Context, pid string, unassigned bool) ([]core.Idea, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Idea
	for _, i := range f.ideas {
		if (pid == "" || i.ProjectID == pid) && (!unassigned || i.SessionID == "") {
			out = append(out, i)
		}
	}
	return out, nil
}

func (f *fakeInbox) ClaimIdea(ctx context.Context, id string) (core.Idea, func(), error) {
	i, err := f.GetIdea(ctx, id)
	if err == nil && i.SessionID != "" {
		return core.Idea{}, nil, core.ErrConflict
	}
	return i, func() {}, err
}

func (f *fakeInbox) AssignIdea(_ context.Context, ideaID, sid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.ideas {
		if f.ideas[k].ID == ideaID {
			f.ideas[k].SessionID = sid
			return nil
		}
	}
	return core.ErrNotFound
}

func (f *fakeInbox) idea(id string) core.Idea {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, i := range f.ideas {
		if i.ID == id {
			return i
		}
	}
	return core.Idea{}
}

func (f *fakeInbox) answered() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.answers...)
}

type fakeProjects struct {
	core.Projects
	mu       sync.Mutex
	projects []core.Project
	prs      []string
	opened   []core.PullRequestOpened // what PullRequests returns
}

func (f *fakeProjects) Get(_ context.Context, id string) (core.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.projects {
		if p.ID == id {
			return p, nil
		}
	}
	return core.Project{}, core.ErrNotFound
}

func (f *fakeProjects) List(context.Context) ([]core.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]core.Project(nil), f.projects...), nil
}

func (f *fakeProjects) PullRequests(_ context.Context, pid string, limit int) ([]core.PullRequestOpened, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.PullRequestOpened
	for _, p := range f.opened {
		if pid == "" || p.ProjectID == pid {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *fakeProjects) OpenPR(_ context.Context, pid, sid, title, body string) (core.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prs = append(f.prs, sid+":"+title)
	return core.PullRequest{Number: 7, URL: "https://github.com/o/r/pull/7", Title: title}, nil
}

type fakeSessions struct {
	core.Sessions
	mu          sync.Mutex
	sessions    map[string]core.Session
	sent        []string // "sid=text"
	started     []core.StartSession
	interrupted []string
	events      map[string][]core.Event
	startErr    error
	handoffs    []string // "sid>account"
}

func (f *fakeSessions) Start(_ context.Context, in core.StartSession) (core.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return core.Session{}, f.startErr
	}
	agent := in.Agent
	if agent == "" {
		agent = core.AgentClaude
	}
	s := core.Session{ID: fmt.Sprintf("sess%d", len(f.sessions)+1), ProjectID: in.ProjectID, Title: in.Title, State: core.SessionRunning, Agent: agent}
	f.sessions[s.ID] = s
	f.started = append(f.started, in)
	return s, nil
}

func (f *fakeSessions) Get(_ context.Context, id string) (core.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return s, core.ErrNotFound
	}
	return s, nil
}

func (f *fakeSessions) List(_ context.Context, pid string) ([]core.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Session
	for _, s := range f.sessions {
		if pid == "" || s.ProjectID == pid {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeSessions) Send(_ context.Context, sid, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sessions[sid]; !ok {
		return core.ErrNotFound
	}
	f.sent = append(f.sent, sid+"="+text)
	return nil
}

func (f *fakeSessions) Interrupt(_ context.Context, sid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupted = append(f.interrupted, sid)
	return nil
}

func (f *fakeSessions) Events(_ context.Context, sid string, after int64, limit int) ([]core.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Event
	for _, e := range f.events[sid] {
		if e.Seq > after && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeSessions) Handoff(_ context.Context, sid string, to core.HandoffTarget) (core.Session, error) {
	acc := to.AccountID
	f.mu.Lock()
	defer f.mu.Unlock()
	old, ok := f.sessions[sid]
	if !ok {
		return core.Session{}, core.ErrNotFound
	}
	f.handoffs = append(f.handoffs, strings.TrimSuffix(sid+">"+acc+">"+to.Model, ">"))
	s := core.Session{ID: fmt.Sprintf("sess%d", len(f.sessions)+1), ProjectID: old.ProjectID, Title: old.Title,
		State: core.SessionRunning, Agent: core.AgentCodex, AccountID: acc, HandoffFrom: sid, CheckoutID: old.Checkout()}
	f.sessions[s.ID] = s
	return s, nil
}

// fileSessions is Sessions with the optional AddFile.
type fileSessions struct {
	*fakeSessions
	files map[string]string // path -> content
}

func (f *fileSessions) AddFile(_ context.Context, sid, name string, r io.Reader) (string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := "/work/" + sid + "/.galactus/files/" + name
	f.files[p] = string(data)
	return p, nil
}

type fakeAccounts struct {
	core.Accounts
	accounts []core.Account
}

func (f *fakeAccounts) List(context.Context) ([]core.Account, error) {
	return append([]core.Account(nil), f.accounts...), nil
}

func (f *fakeAccounts) Get(_ context.Context, id string) (core.Account, error) {
	for _, a := range f.accounts {
		if a.ID == id {
			return a, nil
		}
	}
	return core.Account{}, core.ErrNotFound
}

type fakeDeployments struct {
	core.Deployments
	mu        sync.Mutex
	clusters  []core.ClusterView
	deps      []core.Deployment // newest first
	requests  []core.DeployRequest
	rollbacks []string // "project/cluster"
}

func (f *fakeDeployments) Cluster(_ context.Context, idOrName string) (core.ClusterView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.clusters {
		if c.ID == idOrName || c.Name == idOrName {
			return c, nil
		}
	}
	return core.ClusterView{}, core.ErrNotFound
}

func (f *fakeDeployments) Clusters(context.Context) ([]core.ClusterView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]core.ClusterView(nil), f.clusters...), nil
}

func (f *fakeDeployments) List(_ context.Context, pid, cid string, limit int) ([]core.Deployment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Deployment
	for _, d := range f.deps {
		if (pid == "" || d.ProjectID == pid) && (cid == "" || d.ClusterID == cid) && (limit <= 0 || len(out) < limit) {
			out = append(out, d)
		}
	}
	return out, nil
}

func (f *fakeDeployments) Deploy(_ context.Context, req core.DeployRequest) (core.Deployment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	var cid string
	for _, c := range f.clusters {
		if c.ID == req.Cluster || c.Name == req.Cluster {
			cid = c.ID
		}
	}
	d := core.Deployment{ID: fmt.Sprintf("dep%d", len(f.requests)), ProjectID: req.ProjectID, ClusterID: cid, SessionID: req.SessionID,
		Commit: "0123456789abcdef", State: core.DeployPending, StartedAt: time.Now()}
	f.deps = append([]core.Deployment{d}, f.deps...)
	return d, nil
}

func (f *fakeDeployments) Rollback(_ context.Context, pid, cid, sid string) (core.Deployment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rollbacks = append(f.rollbacks, pid+"/"+cid)
	return core.Deployment{ID: "rb1", ProjectID: pid, ClusterID: cid, State: core.DeployPending}, nil
}

type fakeNodes struct {
	core.Nodes
	mu     sync.Mutex
	nodes  []core.Node
	limits map[string]proto.Limits
}

func (f *fakeNodes) List(context.Context) ([]core.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]core.Node(nil), f.nodes...), nil
}

func (f *fakeNodes) Get(_ context.Context, idOrName string) (core.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.nodes {
		if n.ID == idOrName || n.Name == idOrName {
			return n, nil
		}
	}
	return core.Node{}, core.ErrNotFound
}

func (f *fakeNodes) SetLimits(_ context.Context, id string, l proto.Limits) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits[id] = l
	for k := range f.nodes {
		if f.nodes[k].ID == id {
			f.nodes[k].Limits = l
		}
	}
	return nil
}

type fakeBus struct {
	mu   sync.Mutex
	pub  []core.Message
	subs []chan core.Message
}

func (f *fakeBus) Publish(topic string, p any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := core.Message{Topic: topic, Payload: p}
	f.pub = append(f.pub, m)
	for _, c := range f.subs {
		select {
		case c <- m:
		default:
		}
	}
}

func (f *fakeBus) Subscribe(topics ...string) (<-chan core.Message, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := make(chan core.Message, 64)
	f.subs = append(f.subs, c)
	return c, func() {}
}

// ------------------------------------------------------------------ harness

// testNow is a fixed noon in UTC, so quiet hours and expiry are predictable.
var testNow = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

type harness struct {
	t        *testing.T
	bot      *Bot
	api      *fakeAPI
	store    *fakeStore
	inbox    *fakeInbox
	projects *fakeProjects
	sessions *fakeSessions
	nodes    *fakeNodes
	bus      *fakeBus
	accounts *fakeAccounts
	deploys  *fakeDeployments
	// sessionsDep is what the bot gets as Sessions: h.sessions, or a
	// wrapper with AddFile.
	sessionsDep core.Sessions
	noDeploy    bool

	clockMu sync.Mutex
	clock   time.Time
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, api: newFakeAPI(), clock: testNow}
	h.inbox = &fakeInbox{questions: map[string]core.Question{}, assigned: map[string]string{}}
	h.projects = &fakeProjects{projects: []core.Project{
		{ID: "proj1", Slug: "rocket", Name: "Rocket", DefaultBranch: "main"},
		{ID: "proj2", Slug: "garden", Name: "Garden"},
		{ID: "proj3", Slug: "old", Name: "Old", Archived: true},
	}}
	h.sessions = &fakeSessions{sessions: map[string]core.Session{
		"s1": {ID: "s1", ProjectID: "proj1", Title: "Build the rocket", State: core.SessionRunning, Agent: core.AgentClaude},
	}, events: map[string][]core.Event{}}
	h.sessionsDep = h.sessions
	h.store = &fakeStore{kv: map[string]map[string][]byte{}, inbox: h.inbox, sessions: h.sessions}
	h.nodes = &fakeNodes{limits: map[string]proto.Limits{}, nodes: []core.Node{
		{ID: "n1", Name: "workstation", Online: true, Limits: proto.Limits{Cores: 8, MemoryBytes: 16 << 30}},
	}}
	h.bus = &fakeBus{}
	h.accounts = &fakeAccounts{accounts: []core.Account{
		{ID: "acc1", Provider: core.AgentClaude, Label: "personal", Usage: core.Usage{WindowPercent: 42, WeeklyPercent: -1}},
		{ID: "acc2", Provider: core.AgentAntigravity, Label: "google", Usage: core.Usage{WindowPercent: 5, WeeklyPercent: 10, LimitedUntil: testNow.Add(time.Hour)}},
	}}
	h.deploys = &fakeDeployments{clusters: []core.ClusterView{
		{Cluster: core.Cluster{ID: "c1", Name: "staging"}, Machines: []core.ClusterMachine{{ID: "m1", Name: "alpha", Reachable: true}}},
		{Cluster: core.Cluster{ID: "c2", Name: "prod"}, Machines: []core.ClusterMachine{{ID: "m2", Name: "beta"}}},
	}}
	h.bot = h.newBot()
	return h
}

func (h *harness) now() time.Time {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	return h.clock
}

func (h *harness) advance(d time.Duration) {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	h.clock = h.clock.Add(d)
}

// newBot builds a bot on the same store and services, as after a restart.
func (h *harness) newBot() *Bot {
	h.t.Helper()
	cfg := config.Default()
	cfg.Discord = config.Discord{TokenFile: "unused", GuildID: testGuild, UserID: testUser}
	deps := Deps{
		Store: h.store, Projects: h.projects, Sessions: h.sessionsDep, Inbox: h.inbox,
		Nodes: h.nodes, Bus: h.bus, Accounts: h.accounts,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if !h.noDeploy {
		deps.Deployments = h.deploys
	}
	b, err := New(cfg, deps)
	if err != nil {
		h.t.Fatal(err)
	}
	b.now = h.now
	b.setAPI(h.api)
	return b
}

func (h *harness) sync() {
	h.t.Helper()
	h.bot.sync(context.Background())
}

func (h *harness) kv(ns, key string) string {
	v, _ := h.store.KVGet(context.Background(), ns, key)
	return string(v)
}

func (h *harness) userMsg(channelID, content string) *dg.Message {
	return &dg.Message{
		ID: h.api.id("in"), ChannelID: channelID, GuildID: testGuild, Content: content,
		Author: &dg.User{ID: testUser},
	}
}

func (h *harness) componentClick(msgID, channelID, customID string, values ...string) *dg.Interaction {
	return &dg.Interaction{
		ID: h.api.id("ia"), Type: dg.InteractionMessageComponent, GuildID: testGuild, ChannelID: channelID,
		Member:  &dg.Member{User: &dg.User{ID: testUser}},
		Message: &dg.Message{ID: msgID, ChannelID: channelID},
		Data:    dg.MessageComponentInteractionData{CustomID: customID, Values: values},
	}
}

func (h *harness) command(channelID, name string, opts ...*dg.ApplicationCommandInteractionDataOption) *dg.Interaction {
	return &dg.Interaction{
		ID: h.api.id("ia"), Type: dg.InteractionApplicationCommand, GuildID: testGuild, ChannelID: channelID,
		Member: &dg.Member{User: &dg.User{ID: testUser}},
		Data:   dg.ApplicationCommandInteractionData{Name: name, Options: opts},
	}
}

func opt(name string, v any) *dg.ApplicationCommandInteractionDataOption {
	return &dg.ApplicationCommandInteractionDataOption{Name: name, Value: v}
}

// deliveringProjects adds *project.Service's Deliver to a core.Projects: a
// push onto the default branch.
type deliveringProjects struct {
	core.Projects
	calls []string
}

func (f *deliveringProjects) Deliver(_ context.Context, pid, checkout, acting, title, body string) (core.Delivery, error) {
	f.calls = append(f.calls, pid+":"+checkout+":"+acting+":"+title)
	return core.Delivery{Mode: core.DeliveryPush, Commit: "0123456789abcdef0123", Branch: "main"}, nil
}
