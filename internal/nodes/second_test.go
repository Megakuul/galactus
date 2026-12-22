package nodes

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func (b *recBus) jobDetails(id string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, m := range b.msgs {
		if j, ok := m.Payload.(core.Job); ok && m.Topic == core.TopicJob && j.ID == id {
			out = append(out, j.Detail)
		}
	}
	return out
}

// The helper pins the CA by the fingerprint in the enrol token and checks it
// against the chain the listener presents, so the chain must carry the CA
// certificate itself and the token must name exactly that certificate.
func TestHandshakeChainCarriesTheTokenCA(t *testing.T) {
	r := newRig(t, nil)
	token := r.token()
	_, fp, ok := strings.Cut(token, ".")
	if !ok || fp == "" {
		t.Fatalf("token %q has no fingerprint", token)
	}
	var chain [][]byte
	conn, err := tls.Dial("tcp", r.addr, &tls.Config{
		ServerName: "localhost",
		// The helper has no trust anchor before enrolment; it verifies the
		// chain itself, as done below.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			chain = raw
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if len(chain) != 2 {
		t.Fatalf("handshake chain has %d certificates, want leaf and CA", len(chain))
	}
	sum := sha256.Sum256(chain[1])
	if got := base64.RawURLEncoding.EncodeToString(sum[:]); got != fp {
		t.Fatalf("the CA in the chain has fingerprint %s, the token says %s", got, fp)
	}
	ca, err := x509.ParseCertificate(chain[1])
	if err != nil || !ca.IsCA {
		t.Fatalf("second certificate is not a CA: %v", err)
	}
	leaf, err := x509.ParseCertificate(chain[0])
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "localhost"}); err != nil {
		t.Fatalf("leaf does not verify against the CA of the chain: %v", err)
	}
	// It is also the CA the enrolment response hands out for pinning.
	if !strings.Contains(string(r.svc.CACertPEM()), base64.StdEncoding.EncodeToString(chain[1])[:60]) {
		t.Fatal("CACertPEM is a different certificate than the one in the chain")
	}
}

func TestTTYSizeReachesTheNode(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	req := basicReq()
	req.TTY, req.TTYCols, req.TTYRows = true, 200, 50
	r.run(req)
	if spec := n.expectStart(); !spec.TTY || spec.TTYCols != 200 || spec.TTYRows != 50 {
		t.Fatalf("spec %+v", spec)
	}
	// Without a TTY the size means nothing, and nonsense is the default.
	req.TTY = false
	req.SessionID = "s2"
	r.run(req)
	if spec := n.expectStart(); spec.TTYCols != 0 || spec.TTYRows != 0 {
		t.Fatalf("size without tty: %+v", spec)
	}
	req.TTY, req.TTYCols, req.TTYRows, req.SessionID = true, -1, 1<<20, "s3"
	r.run(req)
	if spec := n.expectStart(); spec.TTYCols != 0 || spec.TTYRows != 0 {
		t.Fatalf("impossible size: %+v", spec)
	}
}

// A queued job says what it waits for, the text follows the situation, and
// it is gone once the job is placed.
func TestQueuedJobDetail(t *testing.T) {
	r := newRig(t, func(s *Service) { s.DetailInterval = 0 })
	a := r.enrol("atlas")
	a.connect(testCaps())
	b := r.enrol("forge")
	b.connect(testCaps())
	c := r.enrol("mac")
	c.connect(testCaps())
	ctx := context.Background()
	if err := r.svc.SetLimits(ctx, a.id, proto.Limits{Cores: 1}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.SetLimits(ctx, b.id, proto.Limits{Cores: 1, Paused: true}); err != nil {
		t.Fatal(err)
	}
	c.drop()

	first := r.run(basicReq())
	a.expect(proto.MsgLimits)
	busy := a.expectStart().JobID

	req := basicReq()
	req.SessionID = "s2"
	res := r.runAsync(ctx, req)
	var id string
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(ctx, "s2")
		if len(jobs) == 1 {
			id = jobs[0].ID
		}
		return id != ""
	})
	want := "waiting for a node: atlas busy; forge paused; mac offline"
	if got, _ := r.svc.GetJob(ctx, id); got.Detail != want || got.State != core.JobQueued {
		t.Fatalf("detail %q, want %q", got.Detail, want)
	}
	// The situation changes: the text follows and is published.
	if err := r.svc.SetLimits(ctx, b.id, proto.Limits{Cores: 1, MemoryBytes: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	// forge is no longer paused, so the job goes there.
	h := (<-res).h
	if h == nil {
		t.Fatal("Run failed")
	}
	if got := h.Job(); got.Detail != "" || got.NodeID != b.id {
		t.Fatalf("placed job: %+v", got)
	}
	eventually(t, func() bool {
		d := r.bus.jobDetails(id)
		return len(d) >= 2 && d[0] == want && d[len(d)-1] == ""
	})
	a.send(proto.MsgJobExit, busy, proto.JobExit{})
	waitExit(t, first)
}

// Detail changes of a queued job are published at most once per interval,
// and the last one always arrives.
func TestDetailPublishingIsRateLimited(t *testing.T) {
	r := newRig(t, func(s *Service) { s.DetailInterval = time.Second })
	a := r.enrol("atlas")
	a.connect(testCaps())
	ctx := context.Background()
	if err := r.svc.SetLimits(ctx, a.id, proto.Limits{Cores: 1, Paused: true}); err != nil {
		t.Fatal(err)
	}
	res := r.runAsync(ctx, basicReq())
	var id string
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(ctx, "s1")
		if len(jobs) == 1 {
			id = jobs[0].ID
		}
		return id != ""
	})
	// The reason flips many times within one interval.
	b := r.enrol("forge")
	if err := r.svc.SetLimits(ctx, b.id, proto.Limits{Cores: 1, Paused: true}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		b.connect(testCaps())
		b.drop()
	}
	if n := len(r.bus.jobDetails(id)); n > 2 {
		t.Fatalf("job was published %d times within one interval: %q", n, r.bus.jobDetails(id))
	}
	want := "waiting for a node: atlas paused; forge offline"
	eventually(t, func() bool {
		d := r.bus.jobDetails(id)
		return d[len(d)-1] == want && r.store.job(id).Detail == want
	})
	r.svc.CancelJob(ctx, id)
	<-res
}

// A node that drops after the job was placed on it but before it was told
// about the job: the job goes back to the queue and starts when a node is
// there, instead of failing.
func TestPlacedJobIsRequeuedWhenNodeDropsBeforeStart(t *testing.T) {
	store := newMemStore()
	r := newRigOn(t, store, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())

	// Run writes the job record between placing the job and starting it;
	// that is where the node goes away.
	var once sync.Once
	store.setPutJobHook(func(j core.Job) {
		if j.NodeID != "" && j.State == core.JobQueued {
			once.Do(n.drop)
		}
	})
	res := r.runAsync(context.Background(), basicReq())
	var id string
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(context.Background(), "s1")
		if len(jobs) == 1 && jobs[0].NodeID == "" && strings.Contains(jobs[0].Detail, "laptop offline") {
			id = jobs[0].ID
		}
		return id != ""
	})
	select {
	case got := <-res:
		t.Fatalf("Run returned while the job should wait in the queue: %v", got.err)
	default:
	}
	// The helper never heard of the job, so the same node may run it.
	n2 := n.reconnect()
	spec := n2.expectStart()
	if spec.JobID != id {
		t.Fatalf("started %s, want %s", spec.JobID, id)
	}
	h := (<-res).h
	if h == nil {
		t.Fatal("Run failed after the requeue")
	}
	n2.send(proto.MsgJobExit, id, proto.JobExit{})
	waitExit(t, h)
	got := strings.Join(collect(t, h.Output()), "|")
	if !strings.Contains(got, `notice:node "laptop" went offline before it was told about the job; the job is placed again (attempt 1 of 3 failed)`) || !strings.HasSuffix(got, "exit:0") {
		t.Fatalf("messages: %s", got)
	}
	st := r.svc.Stats()
	if st.Total.JobsRequeued != 1 || st.Total.JobsRun != 1 || st.Total.JobsFailed != 0 {
		t.Fatalf("stats %+v", st.Total)
	}
}

// With the attempts used up the job fails with start_failed, as it did
// before there were retries.
func TestRequeueGivesUpAfterStartAttempts(t *testing.T) {
	store := newMemStore()
	r := newRigOn(t, store, func(s *Service) { s.StartAttempts = 1 })
	n := r.enrol("laptop")
	n.connect(testCaps())
	var once sync.Once
	store.setPutJobHook(func(j core.Job) {
		if j.NodeID != "" && j.State == core.JobQueued {
			once.Do(n.drop)
		}
	})
	got := <-r.runAsync(context.Background(), basicReq())
	if got.err == nil || !strings.Contains(got.err.Error(), `job could not be started: node "laptop" went offline before it was told about the job`) {
		t.Fatalf("Run: %v", got.err)
	}
	jobs, _ := r.svc.Jobs(context.Background(), "s1")
	if len(jobs) != 1 || jobs[0].State != core.JobFailed || jobs[0].Exit == nil || jobs[0].Exit.Reason != "start_failed" {
		t.Fatalf("job record %+v", jobs)
	}
	if st := r.svc.Stats(); st.Total.JobsRequeued != 0 || st.Total.JobsRun != 0 || st.Total.JobsFailed != 1 {
		t.Fatalf("stats %+v", st.Total)
	}
}

// A node that may hold a copy of the job from an interrupted start is never
// given the job again; when it is the only one, the job fails with words the
// agent can read.
func TestBarredNodeIsNotUsedAgain(t *testing.T) {
	node := func(name string) core.Node {
		return core.Node{ID: "id-" + name, Name: name, Online: true, Capabilities: proto.Capabilities{
			OS: "linux", CPU: proto.CPU{Threads: 8}, MemoryBytes: 8 * gib}, Limits: proto.Limits{Cores: 4}}
	}
	s := schedService(t, node("a"), node("b"))
	s.mu.Lock()
	defer s.mu.Unlock()
	j := queueJob(s, "s", 0, core.JobNeeds{})
	j.barred = map[string]bool{"id-a": true}
	if ns, _ := s.pickLocked(j); ns == nil || ns.node.Name != "b" {
		t.Fatalf("picked %v, want b", ns)
	}
	s.nodes["id-b"].conn = nil
	if ns, why := s.pickLocked(j); ns != nil || why != "waiting for a node: b offline; a skipped after an interrupted start" {
		t.Fatalf("picked %v, %q", ns, why)
	}
	delete(s.nodes, "id-b")
	s.scheduleLocked()
	if !j.ended || j.exit.Reason != reasonStartFailed || !errors.Is(j.placeErr, core.ErrNoCapacity) ||
		!strings.Contains(j.exit.Error, "a: an earlier attempt to start this job there was interrupted") {
		t.Fatalf("job: ended=%v exit=%+v", j.ended, j.exit)
	}
}

// Input given while the node is away is delivered, in order, when the node is
// back with the job; beyond the bound it is refused with ErrNodeAway.
func TestInputHeldWhileNodeAway(t *testing.T) {
	r := newRig(t, func(s *Service) { s.StdinBufferBytes = 16 })
	n := r.enrol("laptop")
	n.connect(testCaps())
	req := basicReq()
	req.TTY = true
	h := r.run(req)
	id := n.expectStart().JobID
	n.drop()

	rs := h.(Resizer)
	for _, step := range []func() error{
		func() error { return h.Stdin([]byte("ls"), false) },
		func() error { return rs.Resize(80, 24) },
		func() error { return h.Stdin([]byte(" -l\n"), false) },
		func() error { return rs.Resize(100, 30) },
	} {
		if err := step(); err != nil {
			t.Fatalf("input while the node is away: %v", err)
		}
	}
	err := h.Stdin([]byte("this is more than the buffer takes"), false)
	if !errors.Is(err, ErrNodeAway) || !strings.Contains(err.Error(), `node "laptop" has not reconnected yet`) {
		t.Fatalf("overflow: %v", err)
	}

	n2 := n.reconnect(id)
	var size proto.JobResize
	if err := json.Unmarshal(n2.expect(proto.MsgJobResize).Payload, &size); err != nil || size.Cols != 100 || size.Rows != 30 {
		t.Fatalf("resize %+v, %v: want only the last size", size, err)
	}
	// What is typed after the reconnect comes after what was held back.
	eventually(t, func() bool { return h.Stdin([]byte("pwd\n"), true) == nil })
	var got string
	for i := 0; i < 3; i++ {
		var in proto.JobInput
		if err := json.Unmarshal(n2.expect(proto.MsgJobStdin).Payload, &in); err != nil {
			t.Fatal(err)
		}
		got += string(in.Data) + "|"
		if in.EOF != (i == 2) {
			t.Fatalf("message %d: eof=%v", i, in.EOF)
		}
	}
	if got != "ls| -l\n|pwd\n|" {
		t.Fatalf("stdin arrived as %q", got)
	}
	n2.send(proto.MsgJobExit, id, proto.JobExit{})
	waitExit(t, h)
	if err := h.Stdin([]byte("x"), false); err == nil {
		t.Fatal("Stdin after the end succeeded")
	}
}

// ------------------------------------------------------------- aging

func agingService(t *testing.T) (*Service, *time.Time) {
	n := core.Node{ID: "id-a", Name: "a", Online: true, Capabilities: proto.Capabilities{
		OS: "linux", CPU: proto.CPU{Threads: 8}, MemoryBytes: 8 * gib}, Limits: proto.Limits{Cores: 4}}
	s := schedService(t, n)
	now := time.Now()
	s.now = func() time.Time { return now }
	return s, &now
}

// A job that needs the whole node is passed by small jobs for as long as
// they keep coming; after StarvationAfter the node is kept free for it and it
// runs as soon as the jobs already there have ended.
func TestAgingEndsStarvation(t *testing.T) {
	for _, aging := range []bool{false, true} {
		t.Run(fmt.Sprint("aging=", aging), func(t *testing.T) {
			s, now := agingService(t)
			if !aging {
				s.StarvationAfter = 0
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			var running []*job
			small := func() {
				j := queueJob(s, fmt.Sprint("small", s.jobSeq%3), 0, core.JobNeeds{Cores: 1})
				running = append(running, j)
			}
			for i := 0; i < 4; i++ {
				small()
			}
			s.scheduleLocked()
			big := queueJob(s, "big", 0, core.JobNeeds{Cores: 4})
			// A steady stream: every 30 s the oldest small job ends and a
			// new one arrives. The node is never empty.
			placedAt := time.Duration(-1)
			for step := 1; step <= 40 && placedAt < 0; step++ {
				*now = now.Add(30 * time.Second)
				small()
				for i, j := range running {
					if j.ns != nil && !j.ended {
						s.finishLocked(j, core.JobDone, proto.JobExit{})
						running = append(running[:i], running[i+1:]...)
						break
					}
				}
				s.scheduleLocked()
				if big.ns != nil {
					placedAt = time.Duration(step) * 30 * time.Second
				}
			}
			if !aging {
				if placedAt >= 0 {
					t.Fatalf("without aging the big job ran after %s; the test does not show starvation", placedAt)
				}
				return
			}
			// Reserved at 5 min; the four jobs running then end one per
			// 30 s, so the node is empty two minutes later.
			if placedAt < 5*time.Minute || placedAt > 7*time.Minute+30*time.Second {
				t.Fatalf("big job placed after %s, want shortly after the 5 minute bound", placedAt)
			}
			// The small jobs that had to wait run again once the big one is done.
			s.finishLocked(big, core.JobDone, proto.JobExit{})
			if placed := s.scheduleLocked(); len(placed) != 4 {
				t.Fatalf("%d small jobs placed after the big one ended, want 4", len(placed))
			}
			if s.nodes["id-a"].reservedFor != nil {
				t.Fatal("node is still kept free")
			}
		})
	}
}

func TestAgingReservationRules(t *testing.T) {
	s, now := agingService(t)
	b := core.Node{ID: "id-b", Name: "b", Online: true, Capabilities: proto.Capabilities{
		OS: "linux", CPU: proto.CPU{Threads: 8}, MemoryBytes: 8 * gib}, Limits: proto.Limits{Cores: 4}}
	s.nodes["id-b"] = newNodeState(b, "")
	s.nodes["id-b"].conn = &conn{s: s, nodeID: "id-b"}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, nb := s.nodes["id-a"], s.nodes["id-b"]

	// a holds a detached dev server, which may never end: keeping a free
	// would not help a job that needs all four cores. b is busy with
	// ordinary jobs.
	dev := queueJob(s, "dev", 0, core.JobNeeds{Cores: 1, Node: "a"})
	dev.rec.Detach = true
	w1 := queueJob(s, "w", 0, core.JobNeeds{Cores: 2, Node: "b"})
	w2 := queueJob(s, "x", 0, core.JobNeeds{Cores: 2, Node: "b"})
	s.scheduleLocked()
	big := queueJob(s, "big", 6*time.Minute, core.JobNeeds{Cores: 4})
	s.scheduleLocked()
	if big.reservedOn != nb || a.reservedFor != nil {
		t.Fatalf("reserved on %v, want b (a is blocked by a detached job)", big.reservedOn)
	}
	s.refreshDetailsLocked()
	if want := "waiting for a node: a, b busy; b is kept free for this job until it fits"; big.rec.Detail != want {
		t.Fatalf("detail %q", big.rec.Detail)
	}
	// Nothing else is admitted to b, detached or not; a still takes jobs.
	s.finishLocked(w1, core.JobDone, proto.JobExit{})
	small := queueJob(s, "small", 0, core.JobNeeds{Cores: 1, Node: "b"})
	other := queueJob(s, "other", 0, core.JobNeeds{Cores: 1})
	s.scheduleLocked()
	if small.ns != nil || other.ns != a {
		t.Fatalf("small on %v, other on %v", small.ns, other.ns)
	}
	s.refreshDetailsLocked()
	if want := "waiting for a node: b kept free for an older job"; small.rec.Detail != want {
		t.Fatalf("detail of the job that has to wait: %q", small.rec.Detail)
	}
	// The detached job on a is still there: nothing was evicted.
	if dev.ended || dev.ns != a {
		t.Fatal("the detached job was touched")
	}
	// A paused node cannot be kept free; the reservation is given up and
	// comes back with the node.
	nb.node.Limits.Paused = true
	s.scheduleLocked()
	if big.reservedOn != nil || nb.reservedFor != nil {
		t.Fatal("reservation survived the node being paused")
	}
	nb.node.Limits.Paused = false
	s.finishLocked(w2, core.JobDone, proto.JobExit{})
	*now = now.Add(time.Second)
	s.scheduleLocked()
	if big.ns != nb || nb.reservedFor != nil || small.ns != nil {
		t.Fatalf("big on %v, small on %v", big.ns, small.ns)
	}
}

// ------------------------------------------------- synced workspaces

func TestSyncedWorkspacesSurviveRestart(t *testing.T) {
	store := newMemStore()
	r := newRigOn(t, store, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	spec := n.expectStart()
	n.send(proto.MsgJobState, spec.JobID, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)
	eventually(t, func() bool {
		raw, err := store.KVGet(context.Background(), nsSynced, n.id)
		return err == nil && strings.Contains(string(raw), spec.WorkspaceID)
	})
	r.svc.Close()

	r2 := newRigOn(t, store, nil)
	r2.svc.mu.Lock()
	ok := r2.svc.nodes[n.id].hasSynced(spec.WorkspaceID)
	r2.svc.mu.Unlock()
	if !ok {
		t.Fatal("the restarted service does not know the node holds the workspace")
	}
	// Removing the node removes the record.
	if err := r2.svc.Remove(context.Background(), n.id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.KVGet(context.Background(), nsSynced, n.id); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("synced record after Remove: %v", err)
	}
}

func TestSyncedWorkspacesAreCapped(t *testing.T) {
	store := newMemStore()
	r := newRigOn(t, store, func(s *Service) { s.SyncedWorkspaces = 3 })
	n := r.enrol("laptop")
	r.svc.mu.Lock()
	ns := r.svc.nodes[n.id]
	for _, ws := range []string{"w1", "w2", "w3", "w1", "w4", "w5"} {
		r.svc.markSyncedLocked(ns, ws)
	}
	got := strings.Join(ns.synced, " ")
	r.svc.mu.Unlock()
	// w1 was used again after w2 and w3, so those went first.
	if got != "w1 w4 w5" {
		t.Fatalf("kept %q", got)
	}
	eventually(t, func() bool {
		raw, _ := store.KVGet(context.Background(), nsSynced, n.id)
		return string(raw) == `["w1","w4","w5"]`
	})
}

// --------------------------------------------------------------- stats

func TestStats(t *testing.T) {
	r := newRig(t, func(s *Service) { s.ReconnectGrace = 100 * time.Millisecond })
	r.svc.buildManifest = func(context.Context, string, string) (proto.Manifest, error) {
		return proto.Manifest{Files: []proto.ManifestEntry{{Path: "a", SHA256: strings.Repeat("a", 64), Size: 5}}}, nil
	}
	r.svc.openBlob = func(string, proto.Manifest, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("hello")), nil
	}
	n := r.enrol("laptop")
	n.connect(testCaps())
	idle := r.enrol("idle")
	_ = idle

	h := r.run(basicReq())
	spec := n.expectStart()
	n.out(spec.JobID, 1, "12345")
	n.out(spec.JobID, 1, "again") // a resend does not count
	n.out(spec.JobID, 2, "678")
	if code, _ := n.get(proto.PathWorkspaces + spec.WorkspaceID + "/manifest?job=" + spec.JobID); code != 200 {
		t.Fatalf("manifest: %d", code)
	}
	if code, _ := n.get(proto.PathWorkspaces + spec.WorkspaceID + "/blob/" + strings.Repeat("a", 64)); code != 200 {
		t.Fatalf("blob: %d", code)
	}
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)

	// A second job is lost with its node; a third waits in the queue.
	h2 := r.run(basicReq())
	n.expectStart()
	before := r.svc.Stats()
	n.drop()
	waitExit(t, h2)
	res := r.runAsync(context.Background(), basicReq())
	eventually(t, func() bool { return r.svc.Stats().QueueLength == 1 })
	time.Sleep(20 * time.Millisecond)
	n2 := n.reconnect()
	n2.expectStart()
	<-res

	st := r.svc.Stats()
	var ln, in NodeStats
	for _, x := range st.Nodes {
		switch x.Name {
		case "laptop":
			ln = x
		case "idle":
			in = x
		}
	}
	if len(st.Nodes) != 2 || st.Nodes[0].Name != "idle" {
		t.Fatalf("nodes %+v", st.Nodes)
	}
	if in.Online || in.ConnectedSince != nil || in.JobsRun != 0 {
		t.Fatalf("idle node %+v", in)
	}
	if !ln.Online || ln.ConnectedSince == nil || ln.Reconnects != 1 || ln.OpenJobs != 1 ||
		ln.JobsRun != 3 || ln.JobsFailed != 1 || ln.JobsLost != 1 || ln.OutputBytes != 8 ||
		ln.ManifestsServed != 1 || ln.BlobsServed != 1 || ln.BlobBytesServed != 5 {
		t.Fatalf("laptop %+v", ln)
	}
	if st.Total != ln.Counters || st.QueueLength != 0 || st.OpenJobs != 1 {
		t.Fatalf("total %+v, queue %d, open %d", st.Total, st.QueueLength, st.OpenJobs)
	}
	if before.Nodes[1].ConnectedSince == nil || !ln.ConnectedSince.After(*before.Nodes[1].ConnectedSince) {
		t.Fatal("connected_since did not move with the reconnect")
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"queue_length"`, `"oldest_wait_seconds"`, `"connected_since"`, `"reconnects"`, `"jobs_run"`,
		`"jobs_failed"`, `"jobs_lost"`, `"output_bytes"`, `"tunnels"`, `"tunnel_bytes_in"`, `"manifests_served"`, `"blob_bytes_served"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("JSON lacks %s: %s", key, raw)
		}
	}
}

func TestStatsQueueAndTunnels(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.auto = tunnelEcho(n)
	n.connect(testCaps())
	conn, err := r.svc.Dial(context.Background(), n.id, "", 8080)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping!")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := conn.Read(buf); err != nil || string(buf) != "ping!" {
		t.Fatalf("echo: %q %v", buf, err)
	}
	st := r.svc.Stats()
	if st.Nodes[0].OpenTunnels != 1 || st.Total.Tunnels != 1 || st.Total.TunnelBytesIn != 5 || st.Total.TunnelBytesOut != 5 {
		t.Fatalf("tunnel stats %+v", st.Nodes[0])
	}
	conn.Close()
	if st := r.svc.Stats(); st.Nodes[0].OpenTunnels != 0 {
		t.Fatalf("open tunnels after close: %d", st.Nodes[0].OpenTunnels)
	}

	// Queue length and the oldest wait.
	if err := r.svc.SetLimits(context.Background(), n.id, proto.Limits{Paused: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	res := r.runAsync(ctx, basicReq())
	eventually(t, func() bool { return r.svc.Stats().QueueLength == 1 })
	time.Sleep(30 * time.Millisecond)
	if st := r.svc.Stats(); st.OldestWaitSeconds < 0.03 || st.OldestWaitSeconds > 5 {
		t.Fatalf("oldest wait %v", st.OldestWaitSeconds)
	}
	cancel()
	<-res
	if st := r.svc.Stats(); st.QueueLength != 0 || st.OldestWaitSeconds != 0 {
		t.Fatalf("queue after cancel: %+v", st)
	}
}

// tunnelEcho makes a fake node answer tunnels like a helper in front of an
// echo server, granting window as it consumes.
func tunnelEcho(n *fakeNode) func(proto.Envelope) bool {
	return func(env proto.Envelope) bool {
		switch env.Type {
		case proto.MsgTunnelOpen:
			go n.send(proto.MsgTunnelOpened, env.ID, nil)
		case proto.MsgTunnelData:
			var d proto.TunnelData
			if json.Unmarshal(env.Payload, &d) != nil {
				return true
			}
			go func() {
				n.send(proto.MsgTunnelWindow, env.ID, proto.TunnelWindow{Bytes: len(d.Data)})
				n.send(proto.MsgTunnelData, env.ID, d)
			}()
		case proto.MsgTunnelWindow, proto.MsgTunnelClose:
		default:
			return false
		}
		return true
	}
}

// ------------------------------------------- resent and late messages

// The helper resends what it could not prove delivered and keeps sending
// the rest of a job's output after a cancel. None of that may disturb a job
// that has ended here, create anything, or be answered with noise.
func TestResentAndLateJobMessagesAreIgnored(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	n.out(id, 1, "a")
	n.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 3})
	if exit := waitExit(t, h); exit.ExitCode != 3 {
		t.Fatalf("exit %+v", exit)
	}
	// The same exit again, with another code for good measure, a resent
	// state and late output.
	n.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 0})
	n.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 0})
	n.noMessage(100 * time.Millisecond) // a second exit is not answered with a cancel
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseSyncing})
	n.out(id, 2, "late")
	// Late output of a job that ended here could mean it still runs there:
	// that is answered, once, with a cancel.
	if env := n.expect(proto.MsgJobCancel); env.ID != id {
		t.Fatalf("cancel for %q", env.ID)
	}
	n.out(id, 3, "later")
	n.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 9, Reason: "cancelled"})
	n.noMessage(100 * time.Millisecond)

	if got := h.Job(); got.State != core.JobDone || got.Exit.ExitCode != 3 {
		t.Fatalf("job changed after its end: %+v", got)
	}
	if got := r.store.job(id); got.State != core.JobDone || got.Exit.ExitCode != 3 {
		t.Fatalf("stored job changed after its end: %+v", got)
	}
	if got := strings.Join(collect(t, r.output(id, false)), "|"); got != "state:running|stdout:a|exit:3" {
		t.Fatalf("stored output: %s", got)
	}
	if jobs, _ := r.svc.Jobs(context.Background(), ""); len(jobs) != 1 {
		t.Fatalf("%d job records", len(jobs))
	}

	// A job from before a restart of galactusd that the helper still runs:
	// it is cancelled as unknown, and what it still sends afterwards
	// (output, exit) is ignored without another cancel.
	n2 := n.reconnect("01ARZ3NDEKTSV4RRFFQ69G5FAV")
	if env := n2.expect(proto.MsgJobCancel); env.ID != "01ARZ3NDEKTSV4RRFFQ69G5FAV" {
		t.Fatalf("cancel for %q", env.ID)
	}
	n2.out("01ARZ3NDEKTSV4RRFFQ69G5FAV", 7, "still going")
	n2.send(proto.MsgJobExit, "01ARZ3NDEKTSV4RRFFQ69G5FAV", proto.JobExit{Reason: "cancelled"})
	n2.noMessage(100 * time.Millisecond)
	if jobs, _ := r.svc.Jobs(context.Background(), ""); len(jobs) != 1 {
		t.Fatalf("%d job records after messages for an unknown job", len(jobs))
	}
	// The node is still in good standing.
	h2 := r.run(basicReq())
	n2.expectStart()
	_ = h2
}

// ------------------------------------------------- slow parts under load

// A store that takes long for every job record must not slow the hub down:
// the read loop of the node never waits for it.
func TestSlowStoreDoesNotBlockTheHub(t *testing.T) {
	store := newMemStore()
	r := newRigOn(t, store, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	m := r.enrol("other")
	m.connect(testCaps())

	const delay = 300 * time.Millisecond
	var puts atomic.Int64
	slow := func(core.Job) {
		puts.Add(1)
		time.Sleep(delay)
	}
	req := basicReq()
	req.Needs.Node = "laptop"
	h1 := r.run(req)
	id1 := n.expectStart().JobID
	h2 := r.run(req)
	id2 := n.expectStart().JobID
	req.Needs.Node = "other"
	h3 := r.run(req)
	id3 := m.expectStart().JobID
	store.setPutJobHook(slow)

	start := time.Now()
	// Job 1 changes state forty times (each change is a store write of
	// 300 ms if done inline: 12 s), interleaved with output of job 2 on the
	// same connection; job 3 on another node ends.
	for i := 0; i < 20; i++ {
		n.send(proto.MsgJobState, id1, proto.JobStateUpdate{Phase: proto.PhaseSyncing})
		n.send(proto.MsgJobState, id1, proto.JobStateUpdate{Phase: proto.PhaseRunning})
		n.out(id2, uint64(i+1), "x")
	}
	m.send(proto.MsgJobExit, id3, proto.JobExit{})
	n.send(proto.MsgJobExit, id2, proto.JobExit{ExitCode: 2})

	// Job 2's handle sees all its output and the exit long before the store
	// could have taken forty writes.
	got := collect(t, h2.Output())
	if len(got) != 21 || got[20] != "exit:2" {
		t.Fatalf("job 2 delivered %d messages: %q", len(got), got)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("output of a job took %s to pass while the store was slow", took)
	}
	// New work is accepted meanwhile; Run itself waits for one write.
	h4 := r.run(req)
	id4 := m.expectStart().JobID
	// The final states do arrive in the store, and Wait only returns then.
	waitExit(t, h2)
	waitExit(t, h3)
	if got := store.job(id2); got.State != core.JobDone || got.Exit.ExitCode != 2 {
		t.Fatalf("stored job 2: %+v", got)
	}
	n.send(proto.MsgJobExit, id1, proto.JobExit{})
	m.send(proto.MsgJobExit, id4, proto.JobExit{})
	waitExit(t, h1)
	waitExit(t, h4)
	if got := store.job(id1); got.State != core.JobDone {
		t.Fatalf("stored job 1: %+v", got)
	}
	// Forty state changes were not forty writes: a backlog is skipped.
	if n := puts.Load(); n > 30 {
		t.Fatalf("%d store writes", n)
	}
}

// A job whose handle nobody reads and a follower that reads slowly do not
// hold back another job of the same node.
func TestSlowConsumersDoNotBlockOtherJobs(t *testing.T) {
	r := newRig(t, func(s *Service) {
		s.outputBufferBytes = 64 << 10
		s.stallWait = 20 * time.Millisecond
	})
	n := r.enrol("laptop")
	n.connect(testCaps())
	req := basicReq()
	unread := r.run(req)
	idUnread := n.expectStart().JobID
	followed := r.run(req)
	idFollowed := n.expectStart().JobID
	fast := r.run(req)
	idFast := n.expectStart().JobID

	// The follower takes one message and then stops for a while.
	follow := r.output(idFollowed, true)
	chunk := strings.Repeat("x", 8<<10)
	const chunks = 200 // 1.6 MiB per job, 25 times the buffers
	done := make(chan []string, 1)
	go func() { done <- collect(t, fast.Output()) }()
	go func() {
		for range followed.Output() {
		}
	}()
	start := time.Now()
	for i := 1; i <= chunks; i++ {
		n.out(idUnread, uint64(i), chunk)
		n.out(idFollowed, uint64(i), chunk)
		n.out(idFast, uint64(i), chunk)
	}
	n.send(proto.MsgJobExit, idFast, proto.JobExit{})
	got := <-done
	if len(got) != chunks+1 {
		t.Fatalf("the fast job got %d messages, want %d", len(got), chunks+1)
	}
	// stallWait is paid once per blocked queue, not per chunk.
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the fast job took %s behind the slow consumers", took)
	}
	n.send(proto.MsgJobExit, idUnread, proto.JobExit{})
	n.send(proto.MsgJobExit, idFollowed, proto.JobExit{})
	waitExit(t, unread)
	waitExit(t, followed)
	// The slow follower was not waited for and is told what it missed.
	rest := collect(t, follow)
	if last := rest[len(rest)-1]; last != "exit:0" {
		t.Fatalf("follower ended with %q", last)
	}
	if len(rest) >= chunks || !strings.Contains(strings.Join(rest, ""), "dropped here because the output was not read fast enough") {
		t.Fatalf("follower got %d messages without a marker", len(rest))
	}
	// Nothing is lost for good: the stored output is complete.
	if stored := collect(t, r.output(idUnread, false)); len(stored) != chunks+1 {
		t.Fatalf("stored output of the unread job has %d messages", len(stored))
	}
}

// job.start can be written into a connection that is already dead: the write
// succeeds and the helper never sees it. When the node then reconnects
// without the job and without a word about it, the job is started again
// instead of being reported lost.
func TestUnconfirmedJobIsStartedAgain(t *testing.T) {
	r := newRig(t, func(s *Service) {
		s.ReconnectGrace = 30 * time.Second
		s.ReattachSettle = 100 * time.Millisecond
	})
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID // the "helper" forgets it at once
	n.drop()
	if got := h.Job(); got.State != core.JobQueued || got.Detail != detailLost {
		t.Fatalf("job while the node is away: %+v", got)
	}
	back := n.reconnect()
	// After the settle window the same job is handed out again.
	if spec := back.expectStart(); spec.JobID != id {
		t.Fatalf("started %s again, want %s", spec.JobID, id)
	}
	if err := h.Stdin([]byte("x"), false); err != nil {
		t.Fatalf("Stdin after the second start: %v", err)
	}
	back.expect(proto.MsgJobStdin)
	back.out(id, 1, "hello")
	back.send(proto.MsgJobExit, id, proto.JobExit{})
	if exit := waitExit(t, h); exit.ExitCode != 0 || exit.Reason != "" {
		t.Fatalf("exit %+v", exit)
	}
	got := strings.Join(collect(t, h.Output()), "|")
	want := `notice:node lost, waiting for it to reconnect|notice:node "laptop" reconnected without the job and never confirmed that it got it; the job is placed again (attempt 1 of 3 failed)|stdout:hello|exit:0`
	if got != want {
		t.Fatalf("messages\n got %s\nwant %s", got, want)
	}
	if st := r.svc.Stats(); st.Total.JobsRequeued != 1 || st.Total.JobsRun != 2 || st.Total.JobsLost != 0 {
		t.Fatalf("stats %+v", st.Total)
	}

	// A canceled job is not started again: it ends.
	h2 := r.run(basicReq())
	back.expectStart()
	back.drop()
	if err := h2.Cancel(); err != nil {
		t.Fatal(err)
	}
	n3 := back.reconnect()
	if exit := waitExit(t, h2); h2.Job().State == core.JobDone {
		t.Fatalf("canceled job ended as done: %+v", exit)
	}
	n3.noMessage(150 * time.Millisecond)
}
