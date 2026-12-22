package agentapi_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// call sends a request and returns the status, the decoded error body for
// non-2xx answers, and the raw body.
func (c cl) call(t *testing.T, method, path string, body io.Reader, out any) (int, wire.Error, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, "http://x"+path, body)
	resp, err := c.http().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var we wire.Error
	if resp.StatusCode/100 != 2 {
		json.Unmarshal(b, &we)
	} else if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s %s: %v in %q", method, path, err, b)
		}
	}
	return resp.StatusCode, we, b
}

func jsonBody(v any) io.Reader {
	b, _ := json.Marshal(v)
	return bytes.NewReader(b)
}

func (c cl) stream(t *testing.T, path string, body any) *runStream {
	t.Helper()
	conn, err := net.Dial("unix", c.sock)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(body)
	hreq, _ := http.NewRequest("POST", "http://x"+path, bytes.NewReader(b))
	hreq.Header.Set("Connection", "Upgrade")
	hreq.Header.Set("Upgrade", wire.RunUpgrade)
	if err := hreq.Write(conn); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, hreq)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s: %s %s", path, resp.Status, b)
	}
	t.Cleanup(func() { conn.Close() })
	return &runStream{conn: conn, br: br}
}

// ---------------------------------------------------------------- session

func TestActive(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
	}
	path, _ := f.open(t, "s1", "p1")
	c := cl{path}
	if f.srv.Active("s1") || f.srv.Active("nobody") {
		t.Fatal("active without any request")
	}
	// A plain request does not count: only waiting on galactus does.
	c.do(t, "GET", wire.PathNodes, nil, nil)
	if f.srv.Active("s1") {
		t.Fatal("active after a listing")
	}

	s := c.run(t, wire.RunRequest{Argv: []string{"sleep"}, Cwd: f.dir})
	s.next(t)
	if !f.srv.Active("s1") {
		t.Fatal("not active while a run stream is attached")
	}
	wire.WriteFrame(s.conn, wire.FrameCancel, nil)
	s.collect(t)
	waitFor(t, "inactive after the run", func() bool { return !f.srv.Active("s1") })

	var q core.Question
	c.do(t, "POST", wire.PathQuestions, wire.AskRequest{Text: "ok?"}, &q)
	if q.ID == "" || q.AskedAt.IsZero() {
		t.Fatalf("the inbox did not assign ID and time: %+v", q)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.do(t, "GET", "/v1/questions/"+q.ID+"?wait=1", nil, nil)
	}()
	waitFor(t, "active while waiting for an answer", func() bool { return f.srv.Active("s1") })
	f.inbox.Answer(context.Background(), q.ID, "yes")
	<-done
	waitFor(t, "inactive after the answer", func() bool { return !f.srv.Active("s1") })
}

func TestStatusIsLive(t *testing.T) {
	f := newFixture(t, workstation())
	path, _ := f.open(t, "s1", "p1")
	f.open(t, "s2", "p1")
	c := cl{path}
	var st wire.Status
	c.do(t, "GET", wire.PathStatus, nil, &st)
	if st.Session.State != core.SessionRunning || st.Project.Name != "Demo" || st.Branch != "galactus/s1" {
		t.Fatalf("status %+v", st)
	}
	if st.Jobs == nil || st.Previews == nil || st.OpenQuestions == nil {
		t.Fatalf("empty lists must be [] in JSON, not null: %+v", st)
	}

	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	f.bus.Publish(core.TopicSessionState, core.Session{ID: "s2", ProjectID: "p1", State: core.SessionFailed})
	f.bus.Publish(core.TopicSessionState, core.Session{ID: "s1", ProjectID: "p1", Branch: "galactus/s1", State: core.SessionLimited, LimitedUntil: until, QueuedMessages: 2, Model: "opus"})
	// A session with this ID in another project is not this session.
	f.bus.Publish(core.TopicSessionState, core.Session{ID: "s1", ProjectID: "p2", State: core.SessionClosed})
	waitFor(t, "live state", func() bool {
		c.do(t, "GET", wire.PathStatus, nil, &st)
		return st.Session.State == core.SessionLimited
	})
	if st.Session.QueuedMessages != 2 || !st.Session.LimitedUntil.Equal(until) || st.Session.Model != "opus" {
		t.Fatalf("live session %+v", st.Session)
	}
}

func TestPRUsesCheckoutAndLeavesPublishingToProjects(t *testing.T) {
	f := newFixture(t, workstation())
	// After a handoff the session works in its predecessor's checkout.
	path, _ := f.openSession(t, core.Session{ID: "s2", ProjectID: "p1", CheckoutID: "s1", Branch: "galactus/s1"})
	c := cl{path}
	var pr core.PullRequest
	if code := c.do(t, "POST", wire.PathPR, wire.PRRequest{Title: "Add x", Body: "b"}, &pr); code != 200 {
		t.Fatal(code)
	}
	if calls := f.projects.Calls(); len(calls) != 1 || calls[0] != [2]string{"p1", "s1"} {
		t.Fatalf("OpenPR calls %v, want the checkout ID s1", calls)
	}
	if msgs := f.bus.Topic(core.TopicPullRequest); len(msgs) != 1 {
		t.Fatalf("%d pull_request messages, want the one Projects publishes", len(msgs))
	}
	if code := c.do(t, "POST", wire.PathPR, wire.PRRequest{}, nil); code != 400 {
		t.Fatalf("pr without title: %d", code)
	}

	// A project that pushes: no title needed, no pull request, the acting
	// session is passed on, and a moved default branch is a conflict.
	f.projects.SetDelivery("p1", core.DeliveryPush, nil)
	var res wire.ShipResult
	if code := c.do(t, "POST", wire.PathShip, wire.PRRequest{}, &res); code != 200 || res.Mode != core.DeliveryPush || res.Branch != "main" || res.Commit == "" || res.Number != 0 {
		t.Fatalf("ship in push mode: %d %+v", code, res)
	}
	if d := f.projects.Delivered; len(d) != 1 || d[0] != [3]string{"p1", "s1", "s2"} {
		t.Fatalf("Deliver calls %v, want checkout s1 and acting session s2", d)
	}
	if len(f.projects.Calls()) != 1 || len(f.bus.Topic(core.TopicDelivery)) != 1 {
		t.Fatal("push mode opened a pull request or published no delivery")
	}
	f.projects.SetDelivery("p1", core.DeliveryPush, fmt.Errorf("%w: main has moved", core.ErrConflict))
	if code := c.do(t, "POST", wire.PathShip, wire.PRRequest{}, nil); code != 409 {
		t.Fatalf("ship onto a moved default branch: %d", code)
	}
	f.projects.SetDelivery("p1", core.DeliveryPullRequest, nil)

	// Screenshots: only with the owner's consent on the machine, and only
	// of machines this session ran a job on.
	f.nodes.PNG = []byte("\x89PNG fake")
	shot := func(node string) (int, string, http.Header) {
		resp, err := c.http().Get("http://x" + wire.PathScreenshot + "?node=" + node)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(body), resp.Header
	}
	if code, body, _ := shot("workstation"); code != 403 || !strings.Contains(body, "not enabled screen capture") || !strings.Contains(body, "galactus ask") {
		t.Fatalf("screenshot without consent: %d %s", code, body)
	}
	ws := workstation()
	ws.Capabilities.Screenshots = "on"
	f.nodes.SetNode(ws)
	if code, body, _ := shot("workstation"); code != 403 || !strings.Contains(body, "has not run a job there") {
		t.Fatalf("screenshot of a machine the session did not use: %d %s", code, body)
	}
	if code, body, _ := shot(""); code != 400 || !strings.Contains(body, "has not run a job there") {
		t.Fatalf("screenshot without --node, no job: %d %s", code, body)
	}
	(cl{path}).run(t, wire.RunRequest{Argv: []string{"true"}, Cwd: f.dir}).collect(t)
	if code, body, hdr := shot(""); code != 200 || body != "\x89PNG fake" || hdr.Get(wire.HeaderNode) != "workstation" {
		t.Fatalf("screenshot %d %q %v", code, body, hdr)
	}
}

// ---------------------------------------------------------------- jobs

func TestNoCapacityErrorIsPassedOn(t *testing.T) {
	f := newFixture(t, workstation(), laptop())
	f.nodes.RunErr = fmt.Errorf("run: %w", &core.NoCapacityError{
		Needs:    "os=windows",
		Excluded: map[string][]string{"workstation": {"os is linux"}, "laptop": {"os is darwin", "offline"}},
	})
	path, _ := f.open(t, "s1", "p1")
	r := (cl{path}).run(t, wire.RunRequest{Argv: []string{"x"}, Cwd: f.dir, Needs: core.JobNeeds{OS: "windows"}}).collect(t)
	if r.err == nil || r.err.Code != wire.CodeNoCapacity || !strings.Contains(r.err.Message, "job needs os=windows") {
		t.Fatalf("error %+v", r.err)
	}
	want := []wire.Exclusion{{Node: "laptop", Reasons: []string{"os is darwin", "offline"}}, {Node: "workstation", Reasons: []string{"os is linux"}}}
	if fmt.Sprint(r.err.Excluded) != fmt.Sprint(want) {
		t.Fatalf("excluded %v, want the scheduler's own %v", r.err.Excluded, want)
	}
}

func TestQueueSaysWhatItWaitsFor(t *testing.T) {
	busy := workstation()
	busy.Load.JobCores, busy.Load.RunningJobs = 16, 2
	win := core.Node{ID: "n3", Name: "winvm", Online: true, Capabilities: proto.Capabilities{OS: "windows", Arch: "amd64"}}
	linuxLaptop := laptop()
	linuxLaptop.Capabilities.OS = "linux"
	f := newFixture(t, busy, linuxLaptop, win)
	f.srv.SetQueueTimings(10*time.Millisecond, 10*time.Millisecond, 60*time.Millisecond)
	f.nodes.Block = make(chan struct{})
	path, _ := f.open(t, "s1", "p1")

	s := (cl{path}).run(t, wire.RunRequest{Argv: []string{"make"}, Cwd: f.dir, Needs: core.JobNeeds{OS: "linux"}, QueueTimeoutMS: 400})
	typ, p := s.next(t)
	var st proto.JobStateUpdate
	json.Unmarshal(p, &st)
	if typ != wire.FrameState || st.Phase != wire.PhaseQueued {
		t.Fatalf("first frame %c %s", typ, p)
	}
	for _, want := range []string{"workstation is busy (0 of 16 cores", "2 jobs running", "laptop is offline, last seen 3h ago", "1 other machine(s) do not fit"} {
		if !strings.Contains(st.Detail, want) {
			t.Errorf("queue detail lacks %q: %s", want, st.Detail)
		}
	}
	if strings.Contains(st.Detail, "winvm") {
		t.Errorf("a machine that does not fit is named: %s", st.Detail)
	}
	// Unchanged, it is repeated at the low rate, saying for how long.
	typ, p = s.next(t)
	json.Unmarshal(p, &st)
	if typ != wire.FrameState || !strings.HasPrefix(st.Detail, "still queued after ") {
		t.Fatalf("second frame %c %s", typ, p)
	}
	r := s.collect(t)
	if r.err == nil || r.err.Code != wire.CodeNoCapacity || !r.err.QueueTimeout || !strings.Contains(r.err.Message, "workstation is busy") {
		t.Fatalf("after the queue timeout: %+v", r.err)
	}
	if len(f.nodes.Placed()) != 0 {
		t.Fatal("a job started after the queue timeout")
	}

	// Only machines the user has to bring back: say that waiting is futile.
	f2 := newFixture(t, laptop())
	f2.srv.SetQueueTimings(time.Millisecond, time.Hour, time.Hour)
	f2.nodes.Block = make(chan struct{})
	path2, _ := f2.open(t, "s1", "p1")
	s = (cl{path2}).run(t, wire.RunRequest{Argv: []string{"make"}, Cwd: f2.dir})
	_, p = s.next(t)
	if !strings.Contains(string(p), "Nothing will start until the user brings one of them back") {
		t.Fatalf("queue detail %s", p)
	}
	s.conn.Close()

	// The scheduler's own remark on the queued job wins.
	f3 := newFixture(t, busy)
	f3.srv.SetQueueTimings(time.Millisecond, time.Hour, time.Hour)
	f3.nodes.Block = make(chan struct{})
	f3.nodes.QueueDetail = "waiting for workstation: 16 of 16 cores reserved by 2 jobs"
	path3, _ := f3.open(t, "s1", "p1")
	s = (cl{path3}).run(t, wire.RunRequest{Argv: []string{"make"}, Cwd: f3.dir})
	_, p = s.next(t)
	json.Unmarshal(p, &st)
	if st.Detail != f3.nodes.QueueDetail {
		t.Fatalf("queue detail %q, want the scheduler's", st.Detail)
	}
	s.conn.Close()
}

// plainHandle hides the fake's Resize, like a scheduler without TTY support.
type plainHandle struct{ core.JobHandle }

type plainNodes struct{ *agentapitest.Nodes }

func (n plainNodes) Run(ctx context.Context, req core.JobRequest) (core.JobHandle, error) {
	h, err := n.Nodes.Run(ctx, req)
	if err != nil {
		return nil, err
	}
	return plainHandle{h}, nil
}

func TestTTYAndResize(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		j.Stdout("$ ")
		<-j.Canceled()
	}
	path, _ := f.open(t, "s1", "p1")
	c := cl{path}
	s := c.run(t, wire.RunRequest{Argv: []string{"bash"}, Cwd: f.dir, TTY: true, Cols: 100, Rows: 30})
	s.next(t) // job
	if r := f.nodes.Reqs()[0]; !r.TTY || r.TTYCols != 100 || r.TTYRows != 30 {
		t.Fatalf("the job request does not ask for a 100x30 TTY: %+v", r)
	}
	job := f.nodes.AllJobs()[0]
	waitFor(t, "initial size", func() bool { return len(job.Sizes()) == 1 })
	b, _ := json.Marshal(wire.Resize{Cols: 120, Rows: 40})
	wire.WriteFrame(s.conn, wire.FrameResize, b)
	waitFor(t, "resize", func() bool { return len(job.Sizes()) == 2 })
	if got := job.Sizes(); got[0] != [2]int{100, 30} || got[1] != [2]int{120, 40} {
		t.Fatalf("sizes %v", got)
	}
	wire.WriteFrame(s.conn, wire.FrameCancel, nil)
	s.collect(t)

	// -t without a size (no local terminal) asks for the TTY and leaves the
	// size to the helper.
	s = c.run(t, wire.RunRequest{Argv: []string{"bash"}, Cwd: f.dir, TTY: true})
	s.next(t)
	s.next(t)
	if got := f.nodes.AllJobs()[1].Sizes(); len(got) != 0 {
		t.Fatalf("resized without a size: %v", got)
	}
	wire.WriteFrame(s.conn, wire.FrameCancel, nil)
	s.collect(t)

	if code := c.do(t, "POST", wire.PathRun, wire.RunRequest{Argv: []string{"x"}, Cwd: f.dir, TTY: true, Detach: true}, nil); code != 400 {
		t.Fatalf("tty with detach: %d", code)
	}

	// A handle that cannot be resized still runs the job; the client is told.
	deps := f.deps()
	deps.Nodes = plainNodes{f.nodes}
	deps.SocketDir = filepath.Join(f.sockDir, "b")
	srv := agentapi.New(deps)
	defer srv.Close()
	path2, closeFn, err := srv.Open(context.Background(), core.Session{ID: "s9", ProjectID: "p1"}, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	s = (cl{path2}).run(t, wire.RunRequest{Argv: []string{"bash"}, Cwd: f.dir, TTY: true, Cols: 80, Rows: 24})
	s.next(t)
	typ, p := s.next(t)
	var st proto.JobStateUpdate
	json.Unmarshal(p, &st)
	if typ != wire.FrameState || !st.Notice || !strings.Contains(st.Detail, "cannot resize") {
		t.Fatalf("frame %c %s, want a notice", typ, p)
	}
	wire.WriteFrame(s.conn, wire.FrameCancel, nil)
	if r := s.collect(t); r.exit == nil || r.stdout.String() != "$ " {
		t.Fatalf("job without resize: %+v", r)
	}
}

func readLogs(t *testing.T, c cl, id string, follow bool) (out, errOut string, exit *proto.JobExit, status int) {
	t.Helper()
	u := "http://x/v1/jobs/" + url.PathEscape(id) + "/logs"
	if follow {
		u += "?follow=1"
	}
	resp, err := c.http().Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var o, e bytes.Buffer
	for {
		typ, p, err := wire.ReadFrame(resp.Body)
		if err != nil {
			break
		}
		switch typ {
		case wire.FrameStdout:
			o.Write(p)
		case wire.FrameStderr:
			e.Write(p)
		case wire.FrameExit:
			exit = &proto.JobExit{}
			json.Unmarshal(p, exit)
		}
	}
	return o.String(), e.String(), exit, resp.StatusCode
}

// The output is the scheduler's: a server that never saw the job run (the
// control plane restarted) serves it all the same.
func TestLogsComeFromTheScheduler(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Stdout("built\n")
		j.Stderr("1 warning\n")
		j.Exit(2)
	}
	path, closeFn := f.open(t, "s1", "p1")
	r := (cl{path}).run(t, wire.RunRequest{Argv: []string{"make"}, Cwd: f.dir}).collect(t)
	closeFn()

	deps := f.deps()
	srv := agentapi.New(deps)
	defer srv.Close()
	path, closeFn2, err := srv.Open(context.Background(), core.Session{ID: "s1", ProjectID: "p1"}, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn2()
	c := cl{path}
	out, errOut, exit, _ := readLogs(t, c, r.job.ID, false)
	if out != "built\n" || errOut != "1 warning\n" || exit == nil || exit.ExitCode != 2 {
		t.Fatalf("logs %q %q %+v", out, errOut, exit)
	}
	var jobs []wire.JobInfo
	c.do(t, "GET", wire.PathJobs, nil, &jobs)
	if len(jobs) != 1 || jobs[0].State != core.JobDone || jobs[0].NodeName != "workstation" {
		t.Fatalf("jobs after restart %+v", jobs)
	}
	if _, _, _, status := readLogs(t, c, "nope", false); status != 404 {
		t.Fatalf("logs of an unknown job: %d", status)
	}
}

// ---------------------------------------------------------------- previews

func TestPreviews(t *testing.T) {
	f := newFixture(t, workstation(), laptop())
	f.nodes.Listening = map[int]bool{3000: true}
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
	}
	pathA, _ := f.open(t, "sA", "p1")
	pathB, _ := f.open(t, "sB", "p1")
	a, b := cl{pathA}, cl{pathB}

	s := a.run(t, wire.RunRequest{Argv: []string{"serve"}, Cwd: f.dir, Detach: true})
	s.next(t)
	s.next(t)
	s.conn.Close()
	jobID := f.nodes.AllJobs()[0].Job().ID
	defer f.nodes.AllJobs()[0].Cancel()

	var pv wire.PreviewView
	if code, we, _ := a.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 3000}), &pv); code != 200 {
		t.Fatalf("create: %d %+v", code, we)
	}
	if pv.URL != "https://"+pv.ID+".preview.example.com/" || pv.JobID != jobID || pv.NodeName != "workstation" || pv.SessionID != "sA" || pv.ProjectID != "p1" || pv.Warning != "" {
		t.Fatalf("preview %+v", pv)
	}
	var again wire.PreviewView
	a.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 3000, Job: jobID}), &again)
	if again.ID != pv.ID {
		t.Fatalf("same job and port gave another preview: %s and %s", pv.ID, again.ID)
	}
	var closed wire.PreviewView
	// --node alone means this session's job running there.
	a.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 4000, Node: "workstation"}), &closed)
	if closed.Warning == "" || closed.JobID != jobID {
		t.Fatalf("no warning for a port nobody listens on: %+v", closed)
	}
	// A machine's own localhost needs --local, and the machine's consent.
	if code, we, _ := a.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 3000, Node: "laptop"}), nil); code != 400 || !strings.Contains(we.Message, "--local") {
		t.Fatalf("job-less preview without --local: %d %+v", code, we)
	}
	code, we, _ := a.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 3000, Node: "workstation", Local: true}), nil)
	if code != http.StatusForbidden || we.Code != wire.CodeForbidden || !strings.Contains(we.Message, "--allow-local-tunnels") {
		t.Fatalf("local preview the node refuses: %d %+v", code, we)
	}
	f.nodes.LocalTunnels = true
	var local wire.PreviewView
	if code, we, _ := a.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 3000, Node: "workstation", Local: true}), &local); code != 200 || local.JobID != "" {
		t.Fatalf("local preview: %d %+v %+v", code, we, local)
	}
	a.call(t, "DELETE", "/v1/previews/"+local.ID, nil, nil)
	if code, _, _ := a.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 3000, Job: jobID, Local: true, Node: "workstation"}), nil); code != 400 {
		t.Fatalf("--local with --job: %d", code)
	}
	if code, _, _ := a.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 0}), nil); code != 400 {
		t.Fatalf("port 0: %d", code)
	}

	var list []wire.PreviewView
	a.call(t, "GET", wire.PathPreviews, nil, &list)
	if len(list) != 2 {
		t.Fatalf("A lists %d previews", len(list))
	}
	_, _, raw := b.call(t, "GET", wire.PathPreviews, nil, &list)
	if len(list) != 0 || strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("B sees A's previews: %s", raw)
	}
	if code, _, _ := b.call(t, "DELETE", "/v1/previews/"+pv.ID, nil, nil); code != 404 {
		t.Fatalf("B closing A's preview: %d", code)
	}
	if code, _, _ := b.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 3000, Job: jobID}), nil); code != 404 {
		t.Fatalf("B previewing A's job: %d", code)
	}
	if code, _, _ := a.call(t, "DELETE", "/v1/previews/"+pv.ID, nil, nil); code != 200 {
		t.Fatalf("A closing its preview: %d", code)
	}
	a.call(t, "GET", wire.PathPreviews, nil, &list)
	if len(list) != 1 || list[0].ID != closed.ID {
		t.Fatalf("after close: %+v", list)
	}

	// Without a preview domain the agent is told what to do instead.
	f.previews.Domain = ""
	code, we, _ = a.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 5000, Node: "workstation"}), nil)
	if code != http.StatusNotImplemented || we.Code != wire.CodeUnavailable || !strings.Contains(we.Message, "no preview domain") || !strings.Contains(we.Message, "galactus screenshot") || !strings.Contains(we.Message, "test target") {
		t.Fatalf("no domain: %d %+v", code, we)
	}
}

// ---------------------------------------------------------------- deploy

func deployScript(lines []string, hold <-chan struct{}, err error) agentapitest.DeployScript {
	return func(d *agentapitest.Deploy) error {
		d.State(core.DeployBuilding)
		for _, l := range lines {
			d.Log(l)
		}
		if hold != nil {
			<-hold
		}
		d.State(core.DeployActivating)
		return err
	}
}

func TestDeployFlowAndScoping(t *testing.T) {
	f := newFixture(t, workstation())
	hold := make(chan struct{})
	f.deploys.Script = deployScript([]string{"building web", "activating"}, hold, nil)
	path1, _ := f.open(t, "s1", "p1")
	path2, _ := f.open(t, "s2", "p2")
	c1, c2 := cl{path1}, cl{path2}

	var d wire.DeploymentView
	if code, we, _ := c1.call(t, "POST", wire.PathDeployments, jsonBody(wire.DeployRequest{Target: "staging", Ref: "abc123", FlakeAttr: "web"}), &d); code != 200 {
		t.Fatalf("deploy: %d %+v", code, we)
	}
	if d.TargetName != "staging" || d.TargetKind != core.TargetTest || d.Outcome != wire.OutcomeRunning || !d.ByThisSession || d.Commit != "abc123" {
		t.Fatalf("deployment %+v", d)
	}
	// It goes through core.Deployments as this session, for this project,
	// and never without the backup.
	req := f.deploys.Requests()[0]
	if req.SessionID != "s1" || req.ProjectID != "p1" || req.SkipBackup || req.Ref != "abc123" || req.FlakeAttr != "web" {
		t.Fatalf("core request %+v", req)
	}
	// A body cannot smuggle the fields the socket does not offer.
	c2.call(t, "POST", wire.PathDeployments, strings.NewReader(`{"target":"prod","skip_backup":true,"project_id":"p1","session_id":"x"}`), nil)
	if req := f.deploys.Requests()[1]; req.SkipBackup || req.ProjectID != "p2" || req.SessionID != "s2" {
		t.Fatalf("smuggled request %+v", req)
	}

	// One operation per target.
	code, we, _ := c1.call(t, "POST", wire.PathDeployments, jsonBody(wire.DeployRequest{Target: "staging"}), nil)
	if code != http.StatusConflict || we.Code != wire.CodeConflict || !strings.Contains(we.Message, "busy") {
		t.Fatalf("second deploy: %d %+v", code, we)
	}
	if code, we, _ := c1.call(t, "POST", wire.PathDeployments, jsonBody(wire.DeployRequest{Target: "nowhere"}), nil); code != 404 || !strings.Contains(we.Message, "galactus targets") {
		t.Fatalf("unknown target: %d %+v", code, we)
	}

	// The log is followed live, to the end.
	resp, err := c1.http().Get("http://x/v1/deployments/" + d.ID + "/logs?follow=1")
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(resp.Body)
	if line, _ := br.ReadString('\n'); line != "building web\n" {
		t.Fatalf("first log line %q", line)
	}
	if !f.srv.Active("s1") {
		t.Fatal("not active while following a deployment")
	}
	close(hold)
	rest, _ := io.ReadAll(br)
	resp.Body.Close()
	if string(rest) != "activating\n" {
		t.Fatalf("rest of the log %q", rest)
	}
	waitFor(t, "live", func() bool {
		c1.call(t, "GET", "/v1/deployments/"+d.ID, nil, &d)
		return d.Outcome == wire.OutcomeLive
	})

	// Another project's session sees none of it.
	for _, p := range []string{"/v1/deployments/" + d.ID, "/v1/deployments/" + d.ID + "/logs"} {
		if code, _, _ := c2.call(t, "GET", p, nil, nil); code != 404 {
			t.Errorf("project p2 reading %s: %d", p, code)
		}
	}
	var list []wire.DeploymentView
	c2.call(t, "GET", wire.PathDeployments+"?target=staging", nil, &list)
	if len(list) != 0 {
		t.Fatalf("project p2 lists p1's deployments: %+v", list)
	}
	if code, _, _ := c2.call(t, "POST", "/v1/targets/staging/rollback", nil, nil); code != 404 {
		t.Fatalf("project p2 rolling back p1's deployment: %d", code)
	}
	var latest wire.DeploymentView
	c1.call(t, "GET", "/v1/deployments/latest?target=staging", nil, &latest)
	if latest.ID != d.ID {
		t.Fatalf("latest %+v", latest)
	}

	// Rollback ends rolled_back.
	f.deploys.Script = nil
	var rb wire.DeploymentView
	if code, we, _ := c1.call(t, "POST", "/v1/targets/staging/rollback", nil, &rb); code != 200 {
		t.Fatalf("rollback: %d %+v", code, we)
	}
	waitFor(t, "rolled back", func() bool {
		c1.call(t, "GET", "/v1/deployments/"+rb.ID, nil, &rb)
		return rb.Outcome == wire.OutcomeRolledBack
	})

	// Failures are told apart by what became of the target: from
	// core.Deployment.Outcome, and from the wording only for records that
	// have none.
	for _, tc := range []struct{ target, err, outcome string }{
		{"unchanged", "nixos-rebuild build failed: error: attribute 'web' missing", wire.OutcomeFailed},
		{"reverted", "the health check failed", wire.OutcomeReverted},
		{"unknown", "activation failed; REVERT FAILED (exit 1)", wire.OutcomeAttention},
		// The field wins over words that would say otherwise.
		{"unchanged", "the target runs the previous system; needs attention", wire.OutcomeFailed},
		{"something-new", "a failure", wire.OutcomeAttention},
		{"", "nixos-rebuild build failed: error: attribute 'web' missing", wire.OutcomeFailed},
		{"", "the health check failed; the target runs the previous system /nix/store/x again", wire.OutcomeReverted},
		{"", "activation failed; REVERT FAILED (exit 1): the target runs /nix/store/y, not the previous system /nix/store/x. It needs attention", wire.OutcomeAttention},
		{"", "ssh: timeout; the target could not be reached to verify the revert (timeout). Its own timer was set to return it to /nix/store/x at 12:00; check the target", wire.OutcomeAttention},
	} {
		inner := deployScript(nil, nil, errors.New(tc.err))
		f.deploys.Script = func(d *agentapitest.Deploy) error {
			if tc.target != "" {
				d.Outcome(tc.target)
			}
			return inner(d)
		}
		var fd wire.DeploymentView
		c1.call(t, "POST", wire.PathDeployments, jsonBody(wire.DeployRequest{Target: "staging"}), &fd)
		waitFor(t, tc.outcome, func() bool {
			c1.call(t, "GET", "/v1/deployments/"+fd.ID, nil, &fd)
			return fd.Outcome != wire.OutcomeRunning
		})
		if fd.Outcome != tc.outcome || fd.Error != tc.err || fd.TargetOutcome != tc.target {
			t.Errorf("outcome %q (target %q) for %q/%q, want %q", fd.Outcome, fd.TargetOutcome, tc.target, tc.err, tc.outcome)
		}
	}
	if !rb.Rollback {
		t.Errorf("the rollback is not marked as one: %+v", rb)
	}
	c1.call(t, "GET", wire.PathDeployments+"?limit=3", nil, &list)
	if len(list) != 3 || list[0].Outcome != wire.OutcomeAttention {
		t.Fatalf("list %+v", list)
	}

	// A changed host key has its own code and says who can fix it.
	f.deploys.DeployErr = fmt.Errorf("deploy: target staging: %w: got ssh-ed25519 CCCC", core.ErrHostKeyChanged)
	code, we, _ = c1.call(t, "POST", wire.PathDeployments, jsonBody(wire.DeployRequest{Target: "staging"}), nil)
	if code != http.StatusBadGateway || we.Code != wire.CodeHostKeyChanged || !strings.Contains(we.Message, "Only the user") || !strings.Contains(we.Message, "galactus ask") {
		t.Fatalf("host key changed: %d %+v", code, we)
	}

	// An immediate rejection is passed on as it is.
	f.deploys.DeployErr = fmt.Errorf("%w: galactus.json: targets.staging.state.directories[0]: must be an absolute path", core.ErrInvalid)
	code, we, _ = c1.call(t, "POST", wire.PathDeployments, jsonBody(wire.DeployRequest{Target: "staging"}), nil)
	if code != 400 || !strings.Contains(we.Message, "targets.staging.state.directories[0]") {
		t.Fatalf("rejection: %d %+v", code, we)
	}

	// Everything was recorded under the acting session.
	audit, _ := f.deploys.Audit(context.Background(), "t1", 0)
	if len(audit) < 6 {
		t.Fatalf("audit %+v", audit)
	}
	for _, e := range audit {
		if e.SessionID != "s1" {
			t.Errorf("audit entry without the session: %+v", e)
		}
	}
}

func TestTargets(t *testing.T) {
	f := newFixture(t, workstation())
	f.deploys.AddTarget(core.DeployTarget{ID: "t3", Name: "fresh", Kind: core.TargetTest, Host: "10.0.0.9"})
	f.deploys.Info = map[string]core.TargetInfo{"t2": {Reachable: false, Error: "ssh: connect to host example.com port 2222: timed out"}}
	f.deploys.Backups = map[string]core.BackupStatus{"t1": {Configured: true, LastSuccess: time.Now().Add(-2 * time.Hour)}}
	path, _ := f.open(t, "s1", "p1")
	c := cl{path}
	var d wire.DeploymentView
	c.call(t, "POST", wire.PathDeployments, jsonBody(wire.DeployRequest{Target: "staging", Ref: "abc"}), &d)
	waitFor(t, "live", func() bool {
		c.call(t, "GET", "/v1/deployments/"+d.ID, nil, &d)
		return d.Outcome == wire.OutcomeLive
	})

	var ts []wire.TargetView
	_, _, raw := c.call(t, "GET", wire.PathTargets, nil, &ts)
	if len(ts) != 3 || ts[0].Name != "fresh" || ts[1].Name != "prod" || ts[2].Name != "staging" {
		t.Fatalf("targets %+v", ts)
	}
	fresh, pr, st := ts[0], ts[1], ts[2]
	if fresh.Ready || fresh.Checked {
		t.Fatalf("a target the user never checked was contacted: %+v", fresh)
	}
	for _, id := range f.deploys.Checked() {
		if id == "t3" {
			t.Fatal("CheckTarget was called for an unpinned target; that would pin its host key")
		}
	}
	if !pr.Ready || !pr.Checked || pr.Reachable || !strings.Contains(pr.Error, "timed out") || pr.AllowExec || pr.Kind != core.TargetProduction || pr.Host != "example.com:2222" || pr.Current != nil {
		t.Fatalf("prod %+v", pr)
	}
	if !st.Reachable || st.System != "x86_64-linux" || st.NixOSVersion != "26.11" || !st.AllowExec || st.Current == nil || st.Current.ID != d.ID || st.Last != nil || st.Backup == nil || !st.Backup.Configured {
		t.Fatalf("staging %+v", st)
	}
	for _, secret := range []string{"host_key", "key_id", "AAAA", `"user"`} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the target listing carries %q", secret)
		}
	}

	n := len(f.deploys.Checked())
	c.call(t, "GET", wire.PathTargets+"?check=0", nil, &ts)
	if len(f.deploys.Checked()) != n || ts[2].Checked || ts[2].Current == nil {
		t.Fatalf("check=0 contacted targets or lost the deployment: %+v", ts[2])
	}
}

func TestExec(t *testing.T) {
	f := newFixture(t, workstation())
	f.deploys.ExecFn = func(tg core.DeployTarget, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		in, _ := io.ReadAll(stdin)
		fmt.Fprintf(stdout, "%s on %s: %s", strings.Join(argv, " "), tg.Name, strings.ToUpper(string(in)))
		fmt.Fprint(stderr, "warn\n")
		return 7, nil
	}
	path, _ := f.open(t, "s1", "p1")
	c := cl{path}
	s := c.stream(t, "/v1/targets/staging/exec", wire.ExecRequest{Argv: []string{"tr", "a-z", "A-Z"}})
	wire.WriteFrame(s.conn, wire.FrameStdin, []byte("hello"))
	wire.WriteFrame(s.conn, wire.FrameStdinEOF, nil)
	r := s.collect(t)
	if r.exit == nil || r.exit.ExitCode != 7 || r.stdout.String() != "tr a-z A-Z on staging: HELLO" || r.stderr.String() != "warn\n" {
		t.Fatalf("exec: %+v out %q err %q", r.exit, r.stdout.String(), r.stderr.String())
	}

	r = c.stream(t, "/v1/targets/prod/exec", wire.ExecRequest{Argv: []string{"id"}}).collect(t)
	if r.err == nil || r.err.Code != wire.CodeForbidden || !strings.Contains(r.err.Message, "does not allow remote commands for agents") || !strings.Contains(r.err.Message, "galactus deploy-logs") {
		t.Fatalf("exec on production: %+v", r)
	}
	if code, _, _ := c.call(t, "POST", "/v1/targets/nowhere/exec", jsonBody(wire.ExecRequest{Argv: []string{"id"}}), nil); code != 404 {
		t.Fatalf("exec on an unknown target: %d", code)
	}
	if code, _, _ := c.call(t, "POST", "/v1/targets/staging/exec", jsonBody(wire.ExecRequest{}), nil); code != 400 {
		t.Fatalf("exec without a command: %d", code)
	}
	// Both the allowed and the refused command are on record with the session.
	for _, id := range []string{"t1", "t2"} {
		audit, _ := f.deploys.Audit(context.Background(), id, 0)
		if len(audit) != 1 || audit[0].Action != "exec" || audit[0].SessionID != "s1" {
			t.Fatalf("audit of %s: %+v", id, audit)
		}
	}

	// A command that never ends is ended by the client going away.
	started, ended := make(chan struct{}), make(chan struct{})
	f.deploys.ExecFn = func(tg core.DeployTarget, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		close(started)
		io.Copy(io.Discard, stdin)
		close(ended)
		return 0, nil
	}
	s = c.stream(t, "/v1/targets/staging/exec", wire.ExecRequest{Argv: []string{"tail", "-f"}})
	<-started
	s.conn.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("exec not ended after the client left")
	}
}

func TestBackupsAndNoRestore(t *testing.T) {
	f := newFixture(t, workstation())
	f.deploys.Backups = map[string]core.BackupStatus{"t1": {Configured: true}}
	path, _ := f.open(t, "s1", "p1")
	c := cl{path}
	if code, _, _ := c.call(t, "POST", "/v1/targets/staging/backups", nil, nil); code != 404 {
		t.Fatalf("backup without a deployment: %d", code)
	}
	var d wire.DeploymentView
	c.call(t, "POST", wire.PathDeployments, jsonBody(wire.DeployRequest{Target: "staging", Ref: "abc"}), &d)
	var snap core.BackupSnapshot
	if code, we, _ := c.call(t, "POST", "/v1/targets/staging/backups", nil, &snap); code != 200 || snap.ID == "" || snap.Commit != "abc" {
		t.Fatalf("backup: %d %+v %+v", code, we, snap)
	}
	var b wire.Backups
	c.call(t, "GET", "/v1/targets/staging/backups", nil, &b)
	if !b.Status.Configured || b.Status.Snapshots != 1 || len(b.Snapshots) != 1 || b.Snapshots[0].ID != snap.ID {
		t.Fatalf("backups %+v", b)
	}

	// What stays with the user has no endpoint at all.
	for _, tc := range [][2]string{
		{"POST", "/v1/targets/staging/restore"},
		{"POST", "/v1/targets/staging/backups/" + snap.ID + "/restore"},
		{"POST", "/v1/targets"},
		{"PUT", "/v1/targets/staging"},
		{"DELETE", "/v1/targets/staging"},
		{"GET", "/v1/keys"},
		{"POST", "/v1/keys"},
		{"POST", "/v1/targets/staging/check"},
	} {
		if code, _, _ := c.call(t, tc[0], tc[1], strings.NewReader("{}"), nil); code != 404 && code != 405 {
			t.Errorf("%s %s: %d, want no such endpoint", tc[0], tc[1], code)
		}
	}
}

func TestDeploymentsSwitchedOff(t *testing.T) {
	f := newFixture(t, workstation())
	deps := f.deps()
	deps.Deployments, deps.Previews, deps.ArtifactsDir = nil, nil, ""
	deps.SocketDir = filepath.Join(f.sockDir, "off")
	srv := agentapi.New(deps)
	defer srv.Close()
	path, closeFn, err := srv.Open(context.Background(), core.Session{ID: "s1", ProjectID: "p1"}, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	c := cl{path}
	for _, tc := range [][2]string{
		{"GET", wire.PathTargets}, {"POST", wire.PathDeployments}, {"GET", wire.PathDeployments},
		{"POST", "/v1/targets/x/rollback"}, {"POST", "/v1/targets/x/exec"}, {"GET", "/v1/targets/x/backups"},
		{"POST", wire.PathPreviews}, {"GET", wire.PathArtifacts}, {"POST", wire.PathArtifacts + "?name=a"}, {"POST", wire.PathSync},
	} {
		body := `{"target":"x","port":80,"argv":["id"]}`
		code, we, _ := c.call(t, tc[0], tc[1], strings.NewReader(body), nil)
		if code != http.StatusNotImplemented || we.Code != wire.CodeUnavailable || we.Message == "" {
			t.Errorf("%s %s: %d %+v, want unavailable", tc[0], tc[1], code, we)
		}
	}
	var st wire.Status
	if code := c.do(t, "GET", wire.PathStatus, nil, &st); code != 200 {
		t.Fatalf("status with features off: %d", code)
	}
}

// ---------------------------------------------------------------- artifacts

func TestArtifacts(t *testing.T) {
	f := newFixture(t, workstation())
	deps := f.deps()
	deps.ArtifactMaxFile, deps.ArtifactMaxSession = 1000, 1500
	deps.SocketDir = filepath.Join(f.sockDir, "a")
	srv := agentapi.New(deps)
	defer srv.Close()
	open := func(id string) cl {
		path, closeFn, err := srv.Open(context.Background(), core.Session{ID: id, ProjectID: "p1"}, f.dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeFn() })
		return cl{path}
	}
	a, b := open("sA"), open("sB")

	content := bytes.Repeat([]byte("binary\x00"), 100) // 700 bytes
	sum := sha256.Sum256(content)
	var art wire.Artifact
	if code, we, _ := a.call(t, "POST", wire.PathArtifacts+"?name=app-linux", bytes.NewReader(content), &art); code != 200 {
		t.Fatalf("put: %d %+v", code, we)
	}
	if art.Name != "app-linux" || art.Size != 700 || art.SHA256 != hex.EncodeToString(sum[:]) || art.SessionID != "sA" || art.ProjectID != "p1" || art.CreatedAt.IsZero() {
		t.Fatalf("artifact %+v", art)
	}
	msgs := f.bus.Topic(agentapi.TopicArtifact)
	if len(msgs) != 1 || msgs[0].Topic != "artifact" || !reflect.DeepEqual(msgs[0].Payload.(agentapi.Artifact), art) {
		t.Fatalf("bus %+v", msgs)
	}
	if b, err := os.ReadFile(filepath.Join(f.artDir, "sA", "index.json")); err != nil || !strings.Contains(string(b), `"sha256"`) {
		t.Fatalf("index file: %v %s", err, b)
	}

	// The API side: list and open, with or without the session's socket.
	list, err := srv.Artifacts("sA")
	if err != nil || len(list) != 1 || !reflect.DeepEqual(list[0], art) {
		t.Fatalf("Artifacts: %v %+v", err, list)
	}
	rd, meta, err := srv.OpenArtifact("sA", "app-linux")
	if err != nil || !reflect.DeepEqual(meta, art) {
		t.Fatalf("OpenArtifact: %v %+v", err, meta)
	}
	got, _ := io.ReadAll(rd)
	if _, err := rd.Seek(690, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	tail, _ := io.ReadAll(rd)
	rd.Close()
	if !bytes.Equal(got, content) || len(tail) != 10 {
		t.Fatalf("content %d bytes, tail %d", len(got), len(tail))
	}
	if _, _, err := srv.OpenArtifact("sA", "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("missing artifact: %v", err)
	}
	if _, _, err := srv.OpenArtifact("sB", "app-linux"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("another session's artifact: %v", err)
	}
	for _, bad := range []string{"../sA", "", "a/b", ".."} {
		if _, err := srv.Artifacts(bad); err == nil {
			t.Errorf("Artifacts(%q) accepted", bad)
		}
		if _, _, err := srv.OpenArtifact(bad, "app-linux"); err == nil {
			t.Errorf("OpenArtifact(%q) accepted", bad)
		}
	}
	if list, err := srv.Artifacts("never-seen"); err != nil || len(list) != 0 {
		t.Fatalf("session without artifacts: %v %+v", err, list)
	}

	// Scoping over the socket.
	var seen []wire.Artifact
	_, _, raw := b.call(t, "GET", wire.PathArtifacts, nil, &seen)
	if len(seen) != 0 || strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("B sees A's artifacts: %s", raw)
	}

	// Caps, with errors that say the numbers.
	code, we, _ := a.call(t, "POST", wire.PathArtifacts+"?name=big", bytes.NewReader(make([]byte, 1001)), nil)
	if code/100 == 2 || !strings.Contains(we.Message, "allowed per artifact") {
		t.Fatalf("file over the cap: %d %+v", code, we)
	}
	// Same, when the client does not announce the size.
	code, we, _ = a.call(t, "POST", wire.PathArtifacts+"?name=big", io.MultiReader(bytes.NewReader(make([]byte, 1001))), nil)
	if code != 400 || !strings.Contains(we.Message, "allowed per artifact") {
		t.Fatalf("streamed file over the cap: %d %+v", code, we)
	}
	code, we, _ = a.call(t, "POST", wire.PathArtifacts+"?name=second", bytes.NewReader(make([]byte, 900)), nil)
	if code != 400 || !strings.Contains(we.Message, "allowed per session") {
		t.Fatalf("session over the cap: %d %+v", code, we)
	}
	for _, bad := range []string{"", "../x", "a/b", ".hidden", "index json"} {
		if code, _, _ := a.call(t, "POST", wire.PathArtifacts+"?name="+url.QueryEscape(bad), strings.NewReader("x"), nil); code != 400 {
			t.Errorf("name %q: %d", bad, code)
		}
	}
	// Replacing does not count the old copy against the cap.
	if code, we, _ := a.call(t, "POST", wire.PathArtifacts+"?name=app-linux", bytes.NewReader(make([]byte, 950)), &art); code != 200 || art.Size != 950 {
		t.Fatalf("replace: %d %+v", code, we)
	}
	a.call(t, "GET", wire.PathArtifacts, nil, &seen)
	if len(seen) != 1 || seen[0].Size != 950 {
		t.Fatalf("after replace: %+v", seen)
	}
	// Nothing of the refused uploads stays behind.
	entries, _ := os.ReadDir(filepath.Join(f.artDir, "sA"))
	if len(entries) != 2 {
		t.Fatalf("session directory has %d entries, want files/ and index.json", len(entries))
	}

	// A new server (restart) still has them.
	srv2 := agentapi.New(deps)
	defer srv2.Close()
	if list, err := srv2.Artifacts("sA"); err != nil || len(list) != 1 {
		t.Fatalf("after restart: %v %+v", err, list)
	}
}

// ---------------------------------------------------------------- sync, doctor

// ownResult has the shape of project.SyncResult: identical fields, a type of
// its own, as the wiring sees it.
type ownResult struct {
	DefaultBranch string `json:"default_branch"`
	Fetched       bool   `json:"fetched"`
	NewCommits    int    `json:"new_commits"`
	Message       string `json:"message"`
}

func ownSync(ctx context.Context, projectID, sessionID string) (ownResult, error) {
	if sessionID != "s1" {
		return ownResult{}, fmt.Errorf("checkout %s: %w", sessionID, core.ErrNotFound)
	}
	return ownResult{DefaultBranch: "trunk", Fetched: true, NewCommits: 4, Message: "fetched"}, nil
}

func TestSync(t *testing.T) {
	f := newFixture(t, workstation())
	path, _ := f.open(t, "s1", "p1")
	code, we, _ := (cl{path}).call(t, "POST", wire.PathSync, nil, nil)
	if code != http.StatusNotImplemented || we.Code != wire.CodeUnavailable {
		t.Fatalf("sync without the capability: %d %+v", code, we)
	}

	with := func(tweak func(*agentapi.Deps), s core.Session) cl {
		deps := f.deps()
		tweak(&deps)
		deps.SocketDir = filepath.Join(f.sockDir, s.ID+"x")
		srv := agentapi.New(deps)
		t.Cleanup(func() { srv.Close() })
		path, closeFn, err := srv.Open(context.Background(), s, f.dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeFn() })
		return cl{path}
	}
	// A Projects with the method on core's type is used directly.
	sp := &agentapitest.SyncProjects{Projects: f.projects, Result: core.SyncResult{Fetched: true, NewCommits: 3},
		Status: core.CheckoutStatus{Branch: "galactus/s1", DefaultBranch: "main", Behind: 2, Uncommitted: 1}}
	var res wire.SyncResult
	c := with(func(d *agentapi.Deps) { d.Projects = sp }, core.Session{ID: "s2", ProjectID: "p1", CheckoutID: "s1"})
	if code, we, _ := c.call(t, "POST", wire.PathSync, nil, &res); code != 200 {
		t.Fatalf("sync: %d %+v", code, we)
	}
	// The default branch is filled in from the project when the result has none.
	if res.Ref != "origin/main" || res.DefaultBranch != "main" || !res.Fetched || res.NewCommits != 3 {
		t.Fatalf("result %+v", res)
	}
	if calls := sp.SyncCalls(); len(calls) != 1 || calls[0] != [2]string{"p1", "s1"} {
		t.Fatalf("SyncCheckout calls %v, want the checkout ID", calls)
	}
	var st wire.Status
	if code, _, _ := c.call(t, "GET", wire.PathStatus, nil, &st); code != 200 || st.Checkout == nil || st.Checkout.Behind != 2 {
		t.Fatalf("status with checkout: %d %+v", code, st.Checkout)
	}

	// The wiring's adapter over a method with its own result type.
	c = with(func(d *agentapi.Deps) {
		d.Sync = func(ctx context.Context, p, s string) (core.SyncResult, error) {
			r, err := ownSync(ctx, p, s)
			return core.SyncResult(r), err
		}
	}, core.Session{ID: "s1", ProjectID: "p1"})
	if code, we, _ := c.call(t, "POST", wire.PathSync, nil, &res); code != 200 {
		t.Fatalf("sync through the adapter: %d %+v", code, we)
	}
	if res.Ref != "origin/trunk" || res.NewCommits != 4 || res.Message != "fetched" || !res.Fetched {
		t.Fatalf("result %+v", res)
	}
	st = wire.Status{}
	if code, _, _ := c.call(t, "GET", wire.PathStatus, nil, &st); code != 200 || st.Checkout != nil {
		t.Fatalf("status without checkout status: %d %+v", code, st.Checkout)
	}
	c = with(func(d *agentapi.Deps) {
		d.Sync = func(ctx context.Context, p, s string) (core.SyncResult, error) {
			r, err := ownSync(ctx, p, s)
			return core.SyncResult(r), err
		}
	}, core.Session{ID: "s3", ProjectID: "p1"})
	if code, _, _ := c.call(t, "POST", wire.PathSync, nil, nil); code != 404 {
		t.Fatalf("error from SyncCheckout: %d", code)
	}
}

func TestDoctor(t *testing.T) {
	f := newFixture(t, workstation(), laptop())
	f.deploys.AddTarget(core.DeployTarget{ID: "t3", Name: "fresh", Kind: core.TargetTest})
	path, _ := f.open(t, "s1", "p1")
	c := cl{path}
	status := func() map[string]wire.Check {
		var d wire.Doctor
		if code := c.do(t, "GET", wire.PathDoctor, nil, &d); code != 200 {
			t.Fatal(code)
		}
		m := map[string]wire.Check{}
		for _, ck := range d.Checks {
			m[ck.Name] = ck
		}
		return m
	}
	m := status()
	for name, want := range map[string]string{"session": wire.CheckOK, "run": wire.CheckOK, "preview": wire.CheckWarn, "deploy": wire.CheckOK, "artifact": wire.CheckOK, "sync": wire.CheckUnavailable} {
		if m[name].Status != want {
			t.Errorf("%s: %+v, want %s", name, m[name], want)
		}
	}
	if !strings.Contains(m["run"].Detail, "usable: workstation") || !strings.Contains(m["run"].Detail, "laptop (offline") {
		t.Errorf("run: %s", m["run"].Detail)
	}
	if !strings.Contains(m["deploy"].Detail, "staging (test), prod (production)") || !strings.Contains(m["deploy"].Detail, "not ready (never checked by the user): fresh (test)") {
		t.Errorf("deploy: %s", m["deploy"].Detail)
	}
	if len(f.deploys.Checked()) != 0 {
		t.Error("doctor contacted targets")
	}

	// What it learned from use: previews work, or have no domain.
	f.nodes.LocalTunnels, f.nodes.Listening = true, map[int]bool{80: true, 81: true}
	c.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 80, Node: "workstation", Local: true}), nil)
	if m = status(); m["preview"].Status != wire.CheckOK {
		t.Errorf("preview after one was created: %+v", m["preview"])
	}
	f.previews.Domain = ""
	c.call(t, "POST", wire.PathPreviews, jsonBody(wire.PreviewRequest{Port: 81, Node: "workstation", Local: true}), nil)
	if m = status(); m["preview"].Status != wire.CheckUnavailable || !strings.Contains(m["preview"].Hint, "screenshot") {
		t.Errorf("preview without a domain: %+v", m["preview"])
	}

	f2 := newFixture(t, laptop())
	path2, _ := f2.open(t, "s1", "p2")
	c = cl{path2}
	m = status()
	if m["run"].Status != wire.CheckUnavailable || !strings.Contains(m["run"].Detail, "laptop (offline") || m["session"].Status != wire.CheckWarn {
		t.Errorf("no usable machine, no GitHub link: %+v %+v", m["run"], m["session"])
	}
}

func TestArtifactDeleteEvictionAndNames(t *testing.T) {
	f := newFixture(t, workstation())
	deps := f.deps()
	deps.ArtifactMaxFile, deps.ArtifactMaxSession, deps.ArtifactMaxTotal = 1000, 2400, 2500
	deps.SocketDir = filepath.Join(f.sockDir, "e")
	srv := agentapi.New(deps)
	defer srv.Close()
	open := func(id string) cl {
		path, closeFn, err := srv.Open(context.Background(), core.Session{ID: id, ProjectID: "p1"}, f.dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeFn() })
		return cl{path}
	}
	a, b := open("sA"), open("sB")
	put := func(c cl, name string, size int) (int, wire.Artifact, wire.Error) {
		var art wire.Artifact
		code, we, _ := c.call(t, "POST", wire.PathArtifacts+"?name="+url.QueryEscape(name), bytes.NewReader(make([]byte, size)), &art)
		return code, art, we
	}
	names := func(id string) []string {
		as, err := srv.Artifacts(id)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range as {
			out = append(out, x.Name)
		}
		return out
	}

	for _, bad := range []string{"CON", "nul.txt", "Lpt1.log", "trailing.", ".env", "a\\b", strings.Repeat("x", 129)} {
		if code, _, we := put(a, bad, 1); code != 400 || !strings.Contains(we.Message, "not usable") {
			t.Errorf("name %q: %d %+v", bad, code, we)
		}
	}
	if code, _, _ := put(a, strings.Repeat("x", 128), 1); code != 200 {
		t.Errorf("128 characters: %d", code)
	}

	// Delete one over the socket; another session cannot.
	if code, _, _ := b.call(t, "DELETE", "/v1/artifacts/"+strings.Repeat("x", 128), nil, nil); code != 404 {
		t.Fatalf("B deleting A's artifact: %d", code)
	}
	var gone wire.Artifact
	if code, we, _ := a.call(t, "DELETE", "/v1/artifacts/"+strings.Repeat("x", 128), nil, &gone); code != 200 || gone.SessionID != "sA" {
		t.Fatalf("delete: %d %+v", code, we)
	}
	if n := names("sA"); len(n) != 0 {
		t.Fatalf("after delete: %v", n)
	}
	if code, _, _ := a.call(t, "DELETE", "/v1/artifacts/nope", nil, nil); code != 404 {
		t.Fatalf("delete missing: %d", code)
	}
	if msgs := f.bus.Topic(agentapi.TopicArtifactRemoved); len(msgs) != 1 {
		t.Fatalf("removed events %+v", msgs)
	}

	// The overall cap evicts the oldest artifacts of any session.
	put(a, "a1", 900)
	time.Sleep(5 * time.Millisecond)
	put(b, "b1", 900)
	time.Sleep(5 * time.Millisecond)
	code, art, we := put(b, "b2", 900) // 2700 > 2500: a1 goes
	if code != 200 || len(art.Evicted) != 1 || art.Evicted[0] != "sA/a1" {
		t.Fatalf("eviction: %d %+v %+v", code, art, we)
	}
	if n := names("sA"); len(n) != 0 {
		t.Fatalf("sA after eviction: %v", n)
	}
	if _, err := os.Stat(filepath.Join(f.artDir, "sA", "files", "a1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("evicted file still there: %v", err)
	}
	// Replacing an artifact counts only the new copy.
	if code, art, _ := put(b, "b2", 950); code != 200 || len(art.Evicted) != 0 {
		t.Fatalf("replace: %d %+v", code, art)
	}
	// An own older artifact is evicted too, never the new one.
	put(a, "a2", 200)
	if code, art, _ := put(b, "b3", 500); code != 200 || len(art.Evicted) != 1 || art.Evicted[0] != "sB/b1" {
		t.Fatalf("own eviction: %d %+v", code, art)
	}
	if n := names("sB"); strings.Join(n, ",") != "b2,b3" {
		t.Fatalf("sB: %v", n)
	}

	// Deleting a session's artifacts removes everything; twice is fine.
	if err := srv.DeleteArtifacts("sB"); err != nil {
		t.Fatal(err)
	}
	if err := srv.DeleteArtifacts("sB"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.artDir, "sB")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session directory left: %v", err)
	}
	if err := srv.DeleteArtifacts("../sA"); err == nil {
		t.Fatal("DeleteArtifacts accepted a path")
	}
}

func TestPerSessionLimits(t *testing.T) {
	f := newFixture(t, workstation())
	f.srv.SetLimits(1, 2, 1)
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
	}
	path, _ := f.open(t, "s1", "p1")
	c := cl{path}

	s := c.run(t, wire.RunRequest{Argv: []string{"sleep"}, Cwd: f.dir})
	s.next(t)
	upgrade := func() (int, string) {
		conn, err := net.Dial("unix", c.sock)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		b, _ := json.Marshal(wire.RunRequest{Argv: []string{"x"}, Cwd: f.dir})
		hreq, _ := http.NewRequest("POST", "http://x"+wire.PathRun, bytes.NewReader(b))
		hreq.Header.Set("Connection", "Upgrade")
		hreq.Header.Set("Upgrade", wire.RunUpgrade)
		hreq.Write(conn)
		resp, err := http.ReadResponse(bufio.NewReader(conn), hreq)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, string(body)
	}
	if code, body := upgrade(); code != http.StatusTooManyRequests || !strings.Contains(body, "streams open") {
		t.Fatalf("second stream: %d %s", code, body)
	}
	wire.WriteFrame(s.conn, wire.FrameCancel, nil)
	s.collect(t)
	waitFor(t, "stream slot", func() bool { code, _ := upgrade(); return code == http.StatusSwitchingProtocols })

	for i := range 2 {
		if code, we, _ := c.call(t, "POST", wire.PathQuestions, jsonBody(wire.AskRequest{Text: fmt.Sprint("q", i)}), nil); code != 200 {
			t.Fatalf("question %d: %d %+v", i, code, we)
		}
	}
	if code, we, _ := c.call(t, "POST", wire.PathQuestions, jsonBody(wire.AskRequest{Text: "q3"}), nil); code != 409 || !strings.Contains(we.Message, "unanswered questions") {
		t.Fatalf("third open question: %d %+v", code, we)
	}
	if code, _, _ := c.call(t, "POST", wire.PathQuestions, jsonBody(wire.AskRequest{Text: strings.Repeat("x", 17<<10)}), nil); code != 400 {
		t.Fatalf("long question: %d", code)
	}

	c.call(t, "POST", wire.PathArtifacts+"?name=one", strings.NewReader("1"), nil)
	if code, we, _ := c.call(t, "POST", wire.PathArtifacts+"?name=two", strings.NewReader("2"), nil); code != 400 || !strings.Contains(we.Message, "the most it may have") {
		t.Fatalf("second artifact: %d %+v", code, we)
	}
	if code, _, _ := c.call(t, "POST", wire.PathArtifacts+"?name=one", strings.NewReader("11"), nil); code != 200 {
		t.Fatalf("replacing at the limit: %d", code)
	}
}

// ---------------------------------------------------------------- models

func TestModelsIsTheCatalogueOnly(t *testing.T) {
	f := newFixture(t)
	path, _ := f.open(t, "s1", "p1")
	// Without accounts wired the answer is an empty catalogue, not an error.
	code, _, raw := (cl{path}).call(t, "GET", wire.PathModels, nil, nil)
	if code != 200 || strings.TrimSpace(string(raw)) != "{}" {
		t.Fatalf("no accounts: %d %q", code, raw)
	}

	checked := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	sockDir, err := os.MkdirTemp("", "ga")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	d := f.deps()
	d.SocketDir = sockDir
	d.Accounts = agentapitest.Accounts{
		{
			ID: "acc-secret-1", Provider: core.AgentClaude, Label: "private-label", ConfigDir: "/secret/config/dir",
			Usage: core.Usage{WindowPercent: 37.5, WeeklyPercent: 81.25},
			Info: core.AgentInfo{
				Plan: "Claude Max", CLIVersion: "2.1.0", LoggedIn: true, CheckedAt: checked,
				Models: []core.Model{
					{ID: "opus", Name: "Opus", Resolved: "claude-opus-5-5", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium", Default: true},
					{ID: "claude-old-1", Legacy: true},
				},
			},
		},
		{
			ID: "acc-secret-2", Provider: core.AgentClaude, Label: "second-label",
			Info: core.AgentInfo{
				Plan: "Claude Pro", CLIVersion: "2.0.0", LoggedIn: true, CheckedAt: checked.Add(-time.Hour),
				Models: []core.Model{{ID: "opus"}, {ID: "sonnet"}},
			},
		},
		// Never checked: its provider is left out.
		{ID: "acc-secret-3", Provider: core.AgentCodex, Label: "third-label"},
	}
	srv := agentapi.New(d)
	t.Cleanup(func() { srv.Close() })
	path, closeFn, err := srv.Open(context.Background(), core.Session{ID: "s1", ProjectID: "p1", Agent: core.AgentClaude, State: core.SessionRunning}, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeFn() })

	var got map[core.AgentKind]core.AgentCatalog
	code, _, raw = (cl{path}).call(t, "GET", wire.PathModels, nil, &got)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	c, ok := got[core.AgentClaude]
	if !ok || len(got) != 1 {
		t.Fatalf("catalogue %+v", got)
	}
	var ids []string
	for _, m := range c.Models {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, " ") != "opus claude-old-1 sonnet" {
		t.Errorf("models %v", ids)
	}
	if m := c.Models[0]; m.Resolved != "claude-opus-5-5" || m.DefaultEffort != "medium" || !reflect.DeepEqual(m.Efforts, []string{"low", "medium", "high"}) || !m.Default {
		t.Errorf("opus = %+v", m)
	}
	if !c.Models[1].Legacy {
		t.Errorf("claude-old-1 = %+v", c.Models[1])
	}
	if c.CLIVersion != "2.1.0" || !reflect.DeepEqual(c.Plans, []string{"Claude Max", "Claude Pro"}) || !c.CheckedAt.Equal(checked) {
		t.Errorf("catalogue header %+v", c)
	}
	for _, secret := range []string{"acc-secret", "label", "/secret", "config_dir", "usage", "37.5", "81.25", "logged_in"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the answer contains %q:\n%s", secret, raw)
		}
	}
}
