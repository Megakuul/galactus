package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// Fakes for what the second wave added to the contracts.

func (s *fakeStore) call(format string, args ...any) error {
	if s.rec == nil {
		return nil
	}
	return s.rec.call(format, args...)
}

func (s *fakeStore) TailEvents(_ context.Context, sessionID string, before int64, limit int) ([]core.Event, error) {
	return []core.Event{{SessionID: sessionID, Seq: 41, Kind: core.EventAssistant, Data: []byte(`{"text":"tail"}`)}},
		s.call("Store.TailEvents %s %d %d", sessionID, before, limit)
}

func (s *fakeStore) DeleteSession(_ context.Context, id string) error {
	return s.call("Store.DeleteSession %s", id)
}

func (f *fakeProjects) PullRequests(_ context.Context, projectID string, limit int) ([]core.PullRequestOpened, error) {
	return []core.PullRequestOpened{{ProjectID: "p1", SessionID: "s1", PR: core.PullRequest{Number: 7, Title: "Add thing"}}},
		f.rec.call("Projects.PullRequests %s %d", projectID, limit)
}

// fakeSessionsPlus has the methods of *session.Manager beyond core.Sessions.
type fakeSessionsPlus struct {
	*fakeSessions
}

func (f *fakeSessionsPlus) CancelQueued(_ context.Context, sessionID, messageID string) error {
	return f.rec.call("Sessions.CancelQueued %s %s", sessionID, messageID)
}
func (f *fakeSessionsPlus) CheckAccount(_ context.Context, accountID string) (core.Account, error) {
	if err := f.rec.call("Sessions.CheckAccount %s", accountID); err != nil {
		return core.Account{}, err
	}
	return core.Account{ID: accountID, Provider: core.AgentClaude, Info: core.AgentInfo{LoggedIn: true, Plan: "Max"}}, nil
}
func (f *fakeSessionsPlus) Aside(_ context.Context, sessionID, asideID, question string, files []core.InFile, emit func(core.AsideEvent)) error {
	if err := f.rec.call("Sessions.Aside %s %q %s%s", sessionID, asideID, question, fileList(files)); err != nil {
		return err
	}
	emit(core.AsideEvent{Aside: "b1"})
	emit(core.AsideEvent{Delta: "It "})
	emit(core.AsideEvent{Text: "It builds."})
	emit(core.AsideEvent{Done: true})
	return nil
}
func (f *fakeSessionsPlus) CloseAside(_ context.Context, sessionID, asideID string) error {
	return f.rec.call("Sessions.CloseAside %s %s", sessionID, asideID)
}
func (f *fakeSessionsPlus) Chat(ctx context.Context, projectID string) (core.Chat, error) {
	return core.Chat{Messages: []core.ChatMessage{{Role: "user", Text: "how is it going?"}}}, f.rec.call("Sessions.Chat %s", projectID)
}
func (f *fakeSessionsPlus) AskChat(_ context.Context, projectID, _, question string, files []core.InFile, emit func(core.AsideEvent)) error {
	if err := f.rec.call("Sessions.AskChat %s %s%s", projectID, question, fileList(files)); err != nil {
		return err
	}
	emit(core.AsideEvent{Text: "Fine."})
	emit(core.AsideEvent{Done: true})
	return nil
}
func (f *fakeSessionsPlus) OpenChatFile(_ context.Context, projectID, name string) (core.InFile, error) {
	if name != "shot.png" {
		return core.InFile{}, core.ErrNotFound
	}
	return core.InFile{Name: name, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("<script>")), nil }}, nil
}

// fileList reads the files a call was given: " name=content" for each.
func fileList(files []core.InFile) (out string) {
	for _, f := range files {
		r, err := f.Open()
		if err != nil {
			return err.Error()
		}
		b, _ := io.ReadAll(r)
		r.Close()
		out += " " + f.Name + "=" + string(b)
	}
	return out
}
func (f *fakeSessionsPlus) FollowChat(_ context.Context, projectID string, emit func(core.AsideEvent)) error {
	emit(core.AsideEvent{Done: true})
	return f.rec.call("Sessions.FollowChat %s", projectID)
}
func (f *fakeSessionsPlus) StopChat(_ context.Context, projectID string) error {
	return f.rec.call("Sessions.StopChat %s", projectID)
}
func (f *fakeSessionsPlus) ClearChat(_ context.Context, projectID string) error {
	return f.rec.call("Sessions.ClearChat %s", projectID)
}
func (f *fakeSessionsPlus) SendNow(_ context.Context, sessionID, text string) error {
	return f.rec.call("Sessions.SendNow %s %s", sessionID, text)
}
func (f *fakeSessionsPlus) AddFile(_ context.Context, sessionID, name string, r io.Reader) (string, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return "", fmt.Errorf("storing upload: %v", err) // deliberately not wrapped
	}
	return "uploads/" + name, f.rec.call("Sessions.AddFile %s %s %q", sessionID, name, b)
}

// fakeSessionsDeleter additionally deletes sessions itself.
type fakeSessionsDeleter struct {
	*fakeSessions
}

func (f *fakeSessionsDeleter) Delete(_ context.Context, id string) error {
	return f.rec.call("Sessions.Delete %s", id)
}

func (f *fakeInbox) GetIdea(_ context.Context, id string) (core.Idea, error) {
	if err := f.rec.call("Inbox.GetIdea %s", id); err != nil {
		return core.Idea{}, err
	}
	ideas, _ := f.Ideas(context.Background(), "", false)
	for _, i := range ideas {
		if i.ID == id {
			f.mu.Lock()
			if p, ok := f.moved[id]; ok {
				i.ProjectID = p
			}
			f.mu.Unlock()
			return i, nil
		}
	}
	return core.Idea{}, fmt.Errorf("idea %s: %w", id, core.ErrNotFound)
}

func (f *fakeInbox) MoveIdea(_ context.Context, id, projectID string) error {
	f.mu.Lock()
	if f.moved == nil {
		f.moved = map[string]string{}
	}
	f.moved[id] = projectID
	f.mu.Unlock()
	return f.rec.call("Inbox.MoveIdea %s %s", id, projectID)
}

func (f *fakeInbox) PrioritizeIdea(_ context.Context, id string, p core.Priority) error {
	return f.rec.call("Inbox.PrioritizeIdea %s %s", id, p)
}

func (f *fakeNodes) GetJob(_ context.Context, id string) (core.Job, error) {
	return core.Job{ID: id, NodeID: "n1", SessionID: "s1", ProjectID: "p1", State: core.JobRunning}, f.rec.call("Nodes.GetJob %s", id)
}

// Output replays two chunks. With follow it then passes on what the test
// feeds into f.output until the context ends.
func (f *fakeNodes) Output(ctx context.Context, id string, follow bool) (<-chan core.JobMessage, error) {
	if err := f.rec.call("Nodes.Output %s %v", id, follow); err != nil {
		return nil, err
	}
	f.mu.Lock()
	if f.output == nil {
		f.output = make(chan []byte, 16)
		f.outputDone = make(chan struct{})
	}
	feed, done := f.output, f.outputDone
	f.mu.Unlock()
	ch := make(chan core.JobMessage, 4)
	go func() {
		defer close(ch)
		ch <- core.JobMessage{State: &proto.JobStateUpdate{}}
		ch <- core.JobMessage{Output: &proto.JobOutput{Stream: "stdout", Seq: 1, Data: []byte("out 1\n")}}
		ch <- core.JobMessage{Output: &proto.JobOutput{Stream: "stderr", Seq: 2, Data: []byte("err 2\n")}}
		if !follow {
			return
		}
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case b := <-feed:
				select {
				case ch <- core.JobMessage{Output: &proto.JobOutput{Data: b}}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return ch, nil
}

// ---------------------------------------------------------------- machines

type fakeMachines struct{ rec *recorder }

func (f fakeMachines) MachinesReady(core.MachineRole) error { return errors.New("no installer") }
func (f fakeMachines) LookAtMachine(_ context.Context, l core.MachineLogin) (core.MachineFacts, error) {
	return core.MachineFacts{Name: "rescue", HostKey: "SHA256:x"}, f.rec.call("Machines.Look %s %s", l.Host, l.KeyID)
}
func (f fakeMachines) InstallMachine(_ context.Context, r core.MachineInstallRequest) (core.MachineInstall, error) {
	return core.MachineInstall{ID: "m1", State: core.MachineInstalling}, f.rec.call("Machines.Install %s %s %s %s", r.Host, r.Name, r.Disk, r.EnrolToken)
}
func (f fakeMachines) RemoveMachineInstall(_ context.Context, id string) error {
	return f.rec.call("Machines.Remove %s", id)
}
func (f fakeMachines) MachineInstalls(context.Context) ([]core.MachineInstall, error) {
	return nil, nil
}
func (f fakeMachines) MachineLog(_ context.Context, id string, w io.Writer, _ bool) error {
	if id != "m1" {
		return core.ErrNotFound
	}
	_, err := io.WriteString(w, "installing\n")
	return err
}

// ----------------------------------------------------------------- cluster

type fakeClusters struct{ rec *recorder }

var fakeClusterViews = []core.ClusterView{{
	Cluster:  core.Cluster{ID: "c1", Name: "main"},
	Machines: []core.ClusterMachine{{ID: "cm1", ClusterID: "c1", Name: "one"}},
}}

func (f fakeClusters) Clusters(context.Context) ([]core.ClusterView, error) {
	return slices.Clone(fakeClusterViews), f.rec.call("Cluster.List")
}
func (f fakeClusters) ClusterDNS(_ context.Context, id string) (core.ClusterDNS, error) {
	return core.ClusterDNS{Domains: []core.ClusterDomain{{Domain: "app.example.org", State: core.DomainMissing}}}, f.rec.call("Cluster.DNS %s", id)
}
func (f fakeClusters) CreateCluster(_ context.Context, name string) (core.Cluster, error) {
	return core.Cluster{ID: "c-new", Name: name}, f.rec.call("Cluster.Create %q", name)
}
func (f fakeClusters) RenameCluster(_ context.Context, id, name string) (core.Cluster, error) {
	return core.Cluster{ID: id, Name: name}, f.rec.call("Cluster.Rename %s %q", id, name)
}
func (f fakeClusters) SetClusterDomain(_ context.Context, id, domain string) (core.Cluster, error) {
	return core.Cluster{ID: id, Domain: domain}, f.rec.call("Cluster.SetDomain %s %q", id, domain)
}
func (f fakeClusters) DeleteCluster(_ context.Context, id string) error {
	return f.rec.call("Cluster.Delete %s", id)
}
func (f fakeClusters) JoinCluster(_ context.Context, r core.ClusterJoin) (core.ClusterMachine, error) {
	return core.ClusterMachine{ID: "cm2", Name: r.Name}, f.rec.call("Cluster.Join %s %s %s %s", r.ClusterID, r.Name, r.Host, r.KeyID)
}
func (f fakeClusters) DrainMachine(_ context.Context, id string, drain bool) error {
	return f.rec.call("Cluster.Drain %s %t", id, drain)
}
func (f fakeClusters) SetUpUpdates(_ context.Context, id string) error {
	return f.rec.call("Cluster.SetUpUpdates %s", id)
}
func (f fakeClusters) RemoveMachine(_ context.Context, id string) error {
	return f.rec.call("Cluster.RemoveMachine %s", id)
}
func (f fakeClusters) MoveService(_ context.Context, id string, r core.MoveRequest) error {
	return f.rec.call("Cluster.Move %s %s %t", id, r.MachineID, r.FromBackup)
}
func (f fakeClusters) SetFailover(_ context.Context, id string, v core.Failover) error {
	return f.rec.call("Cluster.Failover %s %d %d", id, v.Minutes, v.LossMinutes)
}
func (f fakeClusters) SetClusterDNS(_ context.Context, id, provider, _ string) error {
	return f.rec.call("Cluster.SetDNS %s %q", id, provider)
}

func (f fakeClusters) SetSecrets(_ context.Context, cluster, project string, values map[string]string) error {
	return f.rec.call("Cluster.SetSecrets %s %s %v", cluster, project, values)
}
func (f fakeClusters) DeleteSecret(_ context.Context, cluster, project, name string) error {
	return f.rec.call("Cluster.DeleteSecret %s %s %s", cluster, project, name)
}

func (f fakeClusters) PublishService(_ context.Context, id string, public bool) error {
	return f.rec.call("Cluster.Publish %s %t", id, public)
}
func (f fakeClusters) CheckDomain(_ context.Context, id, domain string) (core.DomainCheck, error) {
	return core.DomainCheck{Domain: domain}, f.rec.call("Cluster.Check %s %s", id, domain)
}
func (f fakeClusters) ReissueCertificate(_ context.Context, id, domain string) error {
	return f.rec.call("Cluster.Reissue %s %q", id, domain)
}
func (f fakeClusters) RemoveService(_ context.Context, id string) error {
	return f.rec.call("Cluster.RemoveService %s", id)
}
func (f fakeClusters) DeleteLeftover(_ context.Context, id string) error {
	return f.rec.call("Cluster.DeleteLeftover %s", id)
}
func (f fakeClusters) ServiceLogs(_ context.Context, id string, lines int, w io.Writer) error {
	io.WriteString(w, "it said this\n")
	return f.rec.call("Cluster.Logs %s %d", id, lines)
}
func (f fakeClusters) ServiceSnapshots(_ context.Context, id string) ([]core.BackupSnapshot, error) {
	return []core.BackupSnapshot{{ID: "snap1"}}, f.rec.call("Cluster.Snapshots %s", id)
}
func (f fakeClusters) RestoreService(_ context.Context, id, snapshot string) error {
	return f.rec.call("Cluster.Restore %s %s", id, snapshot)
}

// ------------------------------------------------------------- deployments

type fakeDeployments struct {
	rec *recorder

	mu       sync.Mutex
	logFeed  chan string   // lines for a followed log
	logDone  chan struct{} // closed when a followed Logs call returns
	logErr   error         // returned by Logs after the replay
	logWrite error         // what the writer answered last
}

func newFakeDeployments(rec *recorder) *fakeDeployments {
	return &fakeDeployments{rec: rec, logFeed: make(chan string, 16), logDone: make(chan struct{})}
}

var _ core.Deployments = (*fakeDeployments)(nil)

func (f *fakeDeployments) GenerateKey(_ context.Context, name string) (core.SSHKey, error) {
	return core.SSHKey{ID: "k-new", Name: name, PublicKey: "ssh-ed25519 AAAA"}, f.rec.call("Deploy.GenerateKey %s", name)
}
func (f *fakeDeployments) ImportKey(_ context.Context, name string, private []byte) (core.SSHKey, error) {
	return core.SSHKey{ID: "k-imp", Name: name, PublicKey: "ssh-ed25519 BBBB"}, f.rec.call("Deploy.ImportKey %s %d", name, len(private))
}
func (f *fakeDeployments) ListKeys(context.Context) ([]core.SSHKey, error) {
	return []core.SSHKey{{ID: "k1", Name: "main"}}, f.rec.call("Deploy.ListKeys")
}
func (f *fakeDeployments) DeleteKey(_ context.Context, id string) error {
	return f.rec.call("Deploy.DeleteKey %s", id)
}
func (f *fakeDeployments) Clusters(context.Context) ([]core.ClusterView, error) {
	return slices.Clone(fakeClusterViews), f.rec.call("Deploy.Clusters")
}
func (f *fakeDeployments) Cluster(_ context.Context, idOrName string) (core.ClusterView, error) {
	if err := f.rec.call("Deploy.Cluster %s", idOrName); err != nil {
		return core.ClusterView{}, err
	}
	if v := fakeClusterViews[0]; idOrName == v.ID || idOrName == v.Name {
		return v, nil
	}
	return core.ClusterView{}, fmt.Errorf("cluster %s: %w", idOrName, core.ErrNotFound)
}
func (f *fakeDeployments) Deploy(_ context.Context, req core.DeployRequest) (core.Deployment, error) {
	if req.ProjectID == "undeclared" {
		return core.Deployment{}, &core.UndeclaredError{Cluster: core.Cluster{ID: "c1", Name: "main"}, Err: errors.New("there is no galactus.json")}
	}
	if req.ProjectID == "keyless" {
		return core.Deployment{}, &core.MissingSecretsError{Cluster: "main", Project: "Shop", Names: []string{"STRIPE_KEY"}}
	}
	return core.Deployment{ID: "d-new", ProjectID: req.ProjectID, ClusterID: "c1", State: core.DeployPending},
		f.rec.call("Deploy.Deploy %s %s %q", req.ProjectID, req.Cluster, req.Ref)
}
func (f *fakeDeployments) Get(_ context.Context, id string) (core.Deployment, error) {
	if err := f.rec.call("Deploy.Get %s", id); err != nil {
		return core.Deployment{}, err
	}
	if id == "nope" {
		return core.Deployment{}, fmt.Errorf("deployment %s: %w", id, core.ErrNotFound)
	}
	return core.Deployment{ID: id, ProjectID: "p1", ClusterID: "c1", State: core.DeployBuilding}, nil
}
func (f *fakeDeployments) List(_ context.Context, projectID, clusterID string, limit int) ([]core.Deployment, error) {
	return []core.Deployment{
		{ID: "d2", ProjectID: "p1", ClusterID: "c1", State: core.DeployBuilding},
		{ID: "d1", ProjectID: "p1", ClusterID: "c1", State: core.DeployLive},
	}, f.rec.call("Deploy.List %q %q %d", projectID, clusterID, limit)
}

// Logs replays two lines. With follow it then writes what the test feeds
// into logFeed until the context ends or a write fails.
func (f *fakeDeployments) Logs(ctx context.Context, id string, w io.Writer, follow bool) error {
	if err := f.rec.call("Deploy.Logs %s %v", id, follow); err != nil {
		return err
	}
	f.mu.Lock()
	logErr := f.logErr
	f.mu.Unlock()
	if id == "silent" {
		return logErr
	}
	if _, err := io.WriteString(w, "building\n"); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "activating\n"); err != nil {
		return err
	}
	if !follow {
		return logErr
	}
	defer close(f.logDone)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line := <-f.logFeed:
			if _, err := io.WriteString(w, line); err != nil {
				f.mu.Lock()
				f.logWrite = err
				f.mu.Unlock()
				return err
			}
		}
	}
}
func (f *fakeDeployments) Cancel(_ context.Context, id string) (core.Deployment, error) {
	return core.Deployment{ID: id, State: core.DeployBuilding, Canceling: true}, f.rec.call("Deploy.Cancel %s", id)
}
func (f *fakeDeployments) Updates(context.Context, string) ([]core.UpdatedPlace, error) {
	return nil, nil
}

func (f *fakeDeployments) Rollback(_ context.Context, projectID, clusterID, sessionID string) (core.Deployment, error) {
	return core.Deployment{ID: "d-rb", State: core.DeployPending}, f.rec.call("Deploy.Rollback %s %s %q", projectID, clusterID, sessionID)
}
func (f *fakeDeployments) Backup(_ context.Context, projectID, clusterID, sessionID string) (core.BackupSnapshot, error) {
	return core.BackupSnapshot{ID: "snap-new"}, f.rec.call("Deploy.Backup %s %s %q", projectID, clusterID, sessionID)
}
func (f *fakeDeployments) Snapshots(_ context.Context, projectID, clusterID string) ([]core.BackupSnapshot, error) {
	return []core.BackupSnapshot{{ID: "snap1"}}, f.rec.call("Deploy.Snapshots %s %s", projectID, clusterID)
}
func (f *fakeDeployments) BackupStatus(_ context.Context, projectID, clusterID string) (core.BackupStatus, error) {
	return core.BackupStatus{ProjectID: projectID, ClusterID: clusterID, Configured: true}, f.rec.call("Deploy.BackupStatus %s %s", projectID, clusterID)
}
func (f *fakeDeployments) Audit(_ context.Context, clusterID string, limit int) ([]core.AuditEntry, error) {
	return []core.AuditEntry{{ClusterID: clusterID, Action: "deploy"}}, f.rec.call("Deploy.Audit %s %d", clusterID, limit)
}

// ---------------------------------------------------------------- previews

// fakePreviews is core.Previews plus the gate methods of *preview.Service,
// for the tests of this package's own routes. The flow through the real
// service is in e2e_test.go.
type fakePreviews struct {
	rec *recorder

	mu      sync.Mutex
	revoked []string
}

const fakePreviewID = "pabcdefgh1234567"

func (f *fakePreviews) Create(_ context.Context, p core.Preview) (core.Preview, error) {
	p.ID, p.URL = fakePreviewID, "https://"+fakePreviewID+".preview.test"
	return p, f.rec.call("Previews.Create %s %s %d", p.NodeID, p.JobID, p.Port)
}
func (f *fakePreviews) Get(_ context.Context, id string) (core.Preview, error) {
	return core.Preview{ID: id}, f.rec.call("Previews.Get %s", id)
}
func (f *fakePreviews) List(_ context.Context, sessionID string) ([]core.Preview, error) {
	return []core.Preview{{ID: fakePreviewID, SessionID: "s1"}}, f.rec.call("Previews.List %s", sessionID)
}
func (f *fakePreviews) Delete(_ context.Context, id string) error {
	return f.rec.call("Previews.Delete %s", id)
}
func (f *fakePreviews) OpenURL(_ context.Context, id, login string) (string, error) {
	if err := f.rec.call("Previews.OpenURL %s", id); err != nil {
		return "", err
	}
	if id != fakePreviewID {
		return "", fmt.Errorf("preview %s: %w", id, core.ErrNotFound)
	}
	if login == "" {
		return "", fmt.Errorf("%w: no login", core.ErrInvalid)
	}
	return "https://" + id + ".preview.test/__galactus/auth?t=tok-for-" + login[:8], nil
}
func (f *fakePreviews) RevokeLogin(login string) {
	f.mu.Lock()
	f.revoked = append(f.revoked, login)
	f.mu.Unlock()
}
func (f *fakePreviews) Withdraw(func(string, core.Preview) bool) {}
func (f *fakePreviews) HostAllowed(host string) bool {
	return strings.ToLower(host) == fakePreviewID+".preview.test"
}
func (f *fakePreviews) revocations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.revoked...)
}

// ----------------------------------------------------------------- adapters

type fakeArtifact struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type readSeekNopCloser struct{ io.ReadSeeker }

func (readSeekNopCloser) Close() error { return nil }

const artifactBody = "<html><script>alert(document.domain)</script></html>"

func fakeAdapters(rec *recorder, d *Deps) {
	profiles := []core.AudienceProfile{{ID: "balanced", Name: "Balanced", Description: "The default."}, {ID: "agents", Name: "For AI agents", Description: "Agents maintain it."}}
	d.DeleteProject = func(_ context.Context, id string) (core.ProjectDeletion, error) {
		return core.ProjectDeletion{OfflineNodes: []string{"laptop"}}, rec.call("DeleteProject %s", id)
	}
	d.UpdateProject = func(_ context.Context, id string, in core.UpdateProject) (core.Project, error) {
		p := core.Project{ID: id, Name: "Proj " + id, AITraces: core.AITracesHidden, Audience: "balanced"}
		if in.AITraces != nil {
			if p.AITraces = *in.AITraces; p.AITraces != core.AITracesHidden && p.AITraces != core.AITracesVisible {
				return p, fmt.Errorf("%w: ai_traces must be \"hidden\" or \"visible\"", core.ErrInvalid)
			}
		}
		if in.AutoPush != nil {
			p.AutoPush = *in.AutoPush
		}
		if in.Audience != nil {
			p.Audience = *in.Audience
		}
		if id == "nope" {
			return p, core.ErrNotFound
		}
		return p, rec.call("Projects.Update %s name=%v", id, in.Name != nil)
	}
	d.SetRepository = func(_ context.Context, id, repo string) (core.Project, error) {
		if repo == "o/other" {
			return core.Project{}, fmt.Errorf("%w: another history", core.ErrConflict)
		}
		return core.Project{ID: id, GitHubRepo: repo}, rec.call("Projects.SetRepository %s %s", id, repo)
	}
	d.CreateRepository = func(_ context.Context, id, repo string) (core.Project, error) {
		return core.Project{ID: id, GitHubRepo: repo}, rec.call("Projects.CreateRepository %s %s", id, repo)
	}
	d.CodeStates = func(_ context.Context, id, before string, limit int) ([]core.CodeState, error) {
		return []core.CodeState{{Commit: "abcdef0", Subject: "feat: one"}}, rec.call("Projects.CodeStates %s %q %d", id, before, limit)
	}
	d.ExportLook = func(_ context.Context, id string, infra bool) (core.ProjectExport, error) {
		return core.ProjectExport{Ideas: 2}, rec.call("ExportLook %s %v", id, infra)
	}
	d.ExportProject = func(_ context.Context, id string, infra bool) (string, func(io.Writer) error, func(), error) {
		return "p.galactus.tar", func(w io.Writer) error { _, err := io.WriteString(w, "content"); return err }, func() { rec.call("exported %s", id) }, rec.call("ExportProject %s %v", id, infra)
	}
	d.ImportProject = func(_ context.Context, src io.Reader, in core.ImportProject) (core.ProjectImported, error) {
		b, err := io.ReadAll(src)
		if err != nil {
			return core.ProjectImported{}, err
		}
		return core.ProjectImported{Project: core.Project{ID: "p-imported", Name: in.Name}, Ideas: 2, Notes: []string{}}, rec.call("ImportProject %+v %s", in, b)
	}
	d.LookBack = func(_ context.Context, id, commit string) (core.GoingBack, error) {
		return core.GoingBack{To: core.CodeState{Commit: commit}, Count: 3}, rec.call("Projects.LookBack %s %s", id, commit)
	}
	d.GoBack = func(_ context.Context, id, commit, tip string) (core.Delivery, error) {
		if tip == "old" {
			return core.Delivery{}, fmt.Errorf("%w: main has moved since you looked", core.ErrConflict)
		}
		return core.Delivery{Mode: core.DeliveryPush, Commit: "new", Branch: "main"}, rec.call("Projects.GoBack %s %s %s", id, commit, tip)
	}
	d.Audiences = func(context.Context) ([]core.AudienceProfile, error) { return profiles, nil }
	d.AudienceInstructions = func(_ context.Context, projectID string) (core.AudienceProfile, string, error) {
		return profiles[1], "Tests are the specification.", rec.call("Projects.AudienceInstructions %s", projectID)
	}
	d.Audience = func(_ context.Context, id string) (core.AudienceProfile, string, error) {
		if id != "agents" {
			return core.AudienceProfile{}, "", core.ErrNotFound
		}
		return profiles[1], "Tests are the specification.", nil
	}
	d.OpenPR = func(_ context.Context, projectID, checkoutID, acting, title, body string) (core.PullRequest, error) {
		return core.PullRequest{Number: 7, Title: title}, rec.call("Projects.OpenPRAs %s %s %s %s %s", projectID, checkoutID, acting, title, body)
	}
	// Like the service: a project set to pull requests (here: a call with a
	// title) opens one, otherwise the commit lands on the default branch.
	d.Deliver = func(_ context.Context, projectID, checkoutID, acting, title, body string) (core.Delivery, error) {
		err := rec.call("Projects.Deliver %s %s %s %s %s", projectID, checkoutID, acting, title, body)
		if title == "" {
			return core.Delivery{Mode: core.DeliveryPush, Commit: "c0ffee", Branch: "main"}, err
		}
		return core.Delivery{Mode: core.DeliveryPullRequest, Branch: "work/x", PR: &core.PullRequest{Number: 7, Title: title}}, err
	}
	d.Deliveries = func(_ context.Context, projectID string, limit int) ([]core.Delivered, error) {
		return []core.Delivered{{ProjectID: "p1", SessionID: "s1", Mode: core.DeliveryPush, Commit: "c0ffee", Branch: "main"}},
			rec.call("Projects.Deliveries %s %d", projectID, limit)
	}
	d.CheckoutStatus = func(_ context.Context, projectID, checkoutID string) (any, error) {
		return map[string]any{"branch": "galactus/" + checkoutID, "ahead": 2}, rec.call("Projects.CheckoutStatus %s %s", projectID, checkoutID)
	}
	d.SyncCheckout = func(_ context.Context, projectID, checkoutID string) (any, error) {
		return nil, rec.call("Projects.SyncCheckout %s %s", projectID, checkoutID)
	}
	d.Artifacts = func(sessionID string) (any, error) {
		return []fakeArtifact{{Name: "app.bin", Size: int64(len(artifactBody))}}, rec.call("Agent.Artifacts %s", sessionID)
	}
	d.OpenArtifact = func(sessionID, name string) (io.ReadSeekCloser, error) {
		if err := rec.call("Agent.OpenArtifact %s %s", sessionID, name); err != nil {
			return nil, err
		}
		if name == "missing.bin" {
			return nil, fmt.Errorf("artifact %s: %w", name, core.ErrNotFound)
		}
		return readSeekNopCloser{strings.NewReader(artifactBody)}, nil
	}
}

// confirmAgo rewrites when the current login session last presented its
// passkey, as if that had been d ago (0 clears the confirmation).
func (e *env) confirmAgo(d time.Duration) {
	e.t.Helper()
	hash := hashCookie(e.cookie.Value)
	raw, err := e.store.KVGet(context.Background(), nsSessions, hash)
	if err != nil {
		e.t.Fatal(err)
	}
	rec := decodeSession(e.t, raw)
	rec.Confirmed = time.Time{}
	if d != 0 {
		rec.Confirmed = e.srv.now().Add(-d)
	}
	e.store.KVPut(context.Background(), nsSessions, hash, encodeSession(e.t, rec))
}

type cookieOpt http.Cookie

func (c cookieOpt) asOpt() reqOpt {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value}) }
}

// socketClosed reports whether the peer ended the connection. Running into
// the timeout does not count: that is a socket that is still open.
func socketClosed(conn *websocket.Conn) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, err := conn.Read(ctx)
	return err != nil && ctx.Err() == nil
}
