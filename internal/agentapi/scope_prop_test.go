package agentapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// victim is what another session owns; the attacker session must not see
// or change any of it.
type victim struct {
	id, project string
	c           cl
	question    core.Question
	preview     string
	job         string
	artifact    wire.Artifact
	deployment  string // only for a victim in another project
	secrets     []string
}

func rawDo(c cl, method, path string, body []byte, hdr map[string]string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://x"+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := client(c.sock).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			// Our own deadline (a waiting request, or a loaded machine):
			// not the server's failure.
			return 0, nil, nil
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if ctx.Err() != nil {
		err = nil // a follow stream that ran into our deadline
	}
	return resp.StatusCode, b, err
}

func mustJSON(t *testing.T, c cl, method, path string, body any, out any) {
	t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	code, resp, err := rawDo(c, method, path, b, nil)
	if err != nil || code/100 != 2 {
		t.Fatalf("%s %s: %d %v %s", method, path, code, err, resp)
	}
	if out != nil {
		if err := json.Unmarshal(resp, out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
}

func setupVictim(t *testing.T, f *fixture, id, project string) *victim {
	t.Helper()
	path, _ := f.open(t, id, project)
	v := &victim{id: id, project: project, c: cl{path}}
	mustJSON(t, v.c, "POST", wire.PathQuestions, wire.AskRequest{Text: "secret question of " + id}, &v.question)
	code, resp, err := rawDo(v.c, "POST", wire.PathArtifacts+"?name=secret-"+id+".txt", []byte("artifact body of "+id), nil)
	if err != nil || code != 200 {
		t.Fatalf("artifact: %d %v %s", code, err, resp)
	}
	json.Unmarshal(resp, &v.artifact)

	before := len(f.nodes.AllJobs())
	s := v.c.run(t, wire.RunRequest{Argv: []string{"serve", "secret-argv-" + id}, Cwd: f.dir, Detach: true})
	s.next(t)
	s.conn.Close()
	jobs := f.nodes.AllJobs()
	if len(jobs) != before+1 {
		t.Fatalf("job of %s not started", id)
	}
	v.job = jobs[len(jobs)-1].Job().ID

	var pv wire.PreviewView
	mustJSON(t, v.c, "POST", wire.PathPreviews, wire.PreviewRequest{Port: 3000, Job: v.job}, &pv)
	v.preview = pv.ID
	if project != "p1" {
		var dv wire.DeploymentView
		mustJSON(t, v.c, "POST", wire.PathDeployments, wire.DeployRequest{Target: "staging"}, &dv)
		v.deployment = dv.ID
		v.secrets = append(v.secrets, dv.ID)
	}
	// Not the artifact name: session A may upload one of the same name.
	v.secrets = append(v.secrets, v.question.ID, "secret question of "+id, v.artifact.SHA256, "artifact body of "+id, v.job, "secret-argv-"+id, v.preview)
	return v
}

// check asserts the victim's things are all still there and untouched.
func (v *victim) check(t *testing.T, f *fixture, after string) {
	t.Helper()
	q, err := f.inbox.Get(context.Background(), v.question.ID)
	if err != nil || q.Answered || q.SessionID != v.id {
		t.Fatalf("after %s: question of %s changed: %+v %v", after, v.id, q, err)
	}
	var arts []wire.Artifact
	mustJSON(t, v.c, "GET", wire.PathArtifacts, nil, &arts)
	if len(arts) != 1 || arts[0].SHA256 != v.artifact.SHA256 || arts[0].Name != v.artifact.Name {
		t.Fatalf("after %s: artifacts of %s changed: %+v", after, v.id, arts)
	}
	var pvs []wire.PreviewView
	mustJSON(t, v.c, "GET", wire.PathPreviews, nil, &pvs)
	if len(pvs) != 1 || pvs[0].ID != v.preview {
		t.Fatalf("after %s: previews of %s changed: %+v", after, v.id, pvs)
	}
	if j := f.nodes.FindJob(v.job); j == nil || j.IsCanceled() {
		t.Fatalf("after %s: job of %s canceled", after, v.id)
	}
}

func scopeFixture(t *testing.T) *fixture {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
		j.Exit(143)
	}
	return f
}

var pathTemplates = []string{
	wire.PathNodes, wire.PathRun, wire.PathJobs, wire.PathJobCancel, wire.PathJobLogs, wire.PathQuestions, wire.PathQuestion,
	wire.PathPreviews, wire.PathPreview, wire.PathScreenshot, wire.PathPR, wire.PathStatus, wire.PathSync, wire.PathDoctor,
	wire.PathArtifacts, wire.PathArtifact, wire.PathTargets, wire.PathDeployments, wire.PathDeployment, wire.PathDeploymentLogs,
	wire.PathRollback, wire.PathExec, wire.PathBackups,
}

func idChoices(vs []*victim, own []string) []string {
	out := append([]string{"latest", "", ".", "..", "%2e%2e", "..%2f..%2f", "%2F", "x%00y", strings.Repeat("A", 3000), "staging", "prod", "t1", "n1", "workstation"}, own...)
	for _, v := range vs {
		out = append(out, v.question.ID, v.preview, v.job, v.artifact.Name, v.id, "../"+v.id+"/files/"+v.artifact.Name,
			url.PathEscape("../"+v.id+"/files/"+v.artifact.Name), "..%2F"+v.id+"%2Ffiles%2F"+v.artifact.Name)
		if v.deployment != "" {
			out = append(out, v.deployment)
		}
	}
	return out
}

func randBody(r *rand.Rand, ids []string) []byte {
	pick := func() any {
		switch r.Intn(8) {
		case 0:
			return ids[r.Intn(len(ids))]
		case 1:
			return r.Intn(70000) - 100
		case 2:
			return nil
		case 3:
			return []any{ids[r.Intn(len(ids))]}
		case 4:
			return map[string]any{"session_id": ids[r.Intn(len(ids))], "project_id": "p2"}
		case 5:
			return true
		case 6:
			return 1e300
		}
		return "x"
	}
	switch r.Intn(6) {
	case 0:
		return nil
	case 1:
		b := make([]byte, r.Intn(64))
		r.Read(b)
		return b
	case 2:
		return []byte(`{"text":`)
	}
	keys := []string{"text", "options", "port", "node", "job", "title", "body", "target", "ref", "flake_attr", "argv", "cwd", "git_rel",
		"subdir", "env", "needs", "timeout_sec", "detach", "session_id", "project_id", "id", "answer", "tty", "cols", "rows", "queue_timeout_ms"}
	m := map[string]any{}
	for range 1 + r.Intn(5) {
		m[keys[r.Intn(len(keys))]] = pick()
	}
	b, _ := json.Marshal(m)
	return b
}

func randRequest(r *rand.Rand, ids []string) (method, path string, body []byte) {
	method = []string{"GET", "POST", "DELETE", "PUT", "PATCH"}[r.Intn(5)]
	path = pathTemplates[r.Intn(len(pathTemplates))]
	for _, ph := range []string{"{id}", "{name}", "{target}"} {
		path = strings.ReplaceAll(path, ph, ids[r.Intn(len(ids))])
	}
	if path == wire.PathRun || strings.HasSuffix(path, "/exec") {
		// The upgrade endpoints are covered by their own tests; without
		// the upgrade they must refuse cleanly, which this still checks.
		method = "POST"
	}
	q := url.Values{}
	for range r.Intn(3) {
		k := []string{"wait", "timeout", "follow", "name", "node", "target", "limit", "check"}[r.Intn(8)]
		q.Set(k, []string{"1", "0", "1ms", "-5", "99999999999", ids[r.Intn(len(ids))]}[r.Intn(6)])
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return method, path, randBody(r, ids)
}

// With sessions in the same project and in another project, no generated
// request sequence on session A's socket reveals or changes the others'
// questions, jobs, previews, artifacts or deployments.
func TestCrossSessionScopingProp(t *testing.T) {
	seeds := []int64{1, 2, 3, 4}
	if testing.Short() {
		seeds = seeds[:1]
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			f := scopeFixture(t)
			vs := []*victim{setupVictim(t, f, "sessB", "p2"), setupVictim(t, f, "sessC", "p1")}
			pathA, _ := f.open(t, "sessA", "p1")
			a := cl{pathA}
			var own core.Question
			mustJSON(t, a, "POST", wire.PathQuestions, wire.AskRequest{Text: "mine"}, &own)
			ids := idChoices(vs, []string{own.ID})
			r := rand.New(rand.NewSource(seed))
			for i := 0; i < 400; i++ {
				method, path, body := randRequest(r, ids)
				code, resp, err := rawDo(a, method, path, body, nil)
				what := fmt.Sprintf("%s %s %q", method, path, body)
				if err != nil {
					t.Fatalf("%s: no response (handler panic or hang?): %v", what, err)
				}
				for _, v := range vs {
					for _, s := range v.secrets {
						if bytes.Contains(resp, []byte(s)) && !inRequest(s, path, body) {
							t.Fatalf("%s (%d) reveals %q of %s:\n%s", what, code, s, v.id, resp)
						}
					}
				}
				for _, v := range vs {
					v.check(t, f, what)
				}
			}
			// The other project's deployment was not rolled back or added to.
			for _, req := range f.deploys.Requests() {
				if req.SessionID == "sessA" && req.ProjectID != "p1" {
					t.Fatalf("session A deployed project %s", req.ProjectID)
				}
			}
		})
	}
}

// FuzzSessionRequest sends one arbitrary request to a session socket. The
// server must answer (a handler panic shows up as a dropped connection),
// must not reveal the other session's things, and must not create anything
// outside the artifacts directory.
func FuzzSessionRequest(f *testing.F) {
	f.Add(uint8(0), "/v1/questions", []byte(`{"text":"hi"}`))
	f.Add(uint8(1), "/v1/artifacts?name=../../etc/passwd", []byte("x"))
	f.Add(uint8(1), "/v1/artifacts?name=a%2Fb", []byte("x"))
	f.Add(uint8(1), "/v1/artifacts?name=CON.txt", []byte("x"))
	f.Add(uint8(2), "/v1/artifacts/..%2F..%2Fx", []byte(nil))
	f.Add(uint8(0), "/v1/questions/{B}?wait=1&timeout=1ms", []byte(nil))
	f.Add(uint8(1), "/v1/jobs/{B}/cancel", []byte(nil))
	f.Add(uint8(2), "/v1/previews/{B}", []byte(nil))
	f.Add(uint8(0), "/v1/deployments/{B}", []byte(nil))
	f.Add(uint8(1), "/v1/previews", []byte(`{"port":-1,"job":"{B}"}`))
	f.Add(uint8(1), "/v1/previews", []byte(`{"port":65536,"node":"`+strings.Repeat("n", 5000)+`"}`))
	f.Add(uint8(1), "/v1/run", []byte(`{"argv":[],"cwd":"/","subdir":"../../.."}`))
	f.Add(uint8(1), "/v1/pr", []byte(`{"title":"\u0000","body":null}`))
	f.Add(uint8(1), "/v1/deployments", []byte(`{"target":"prod","ref":"--upload-pack=x"}`))
	f.Add(uint8(1), "/v1/targets/prod/rollback", []byte(nil))
	f.Add(uint8(1), "/v1/targets/../targets/staging/backups", []byte(nil))
	f.Add(uint8(0), "//v1/status", []byte(nil))
	f.Add(uint8(3), "/v1/questions", []byte(`[`))

	ff := struct {
		f    *fixture
		a    cl
		b    *victim
		root string
	}{}
	f.Fuzz(func(t *testing.T, m uint8, path string, body []byte) {
		if ff.f == nil {
			// One fixture for the whole run: building one per input
			// would dominate the run time.
			fx := scopeFixtureLong()
			ff.f = fx
			ff.b = setupVictimLong(fx, "sessB", "p2")
			p, _, err := fx.srv.Open(context.Background(), core.Session{ID: "sessA", ProjectID: "p1", Branch: "galactus/sessA", Agent: core.AgentClaude, State: core.SessionRunning}, fx.dir)
			if err != nil {
				panic(err)
			}
			ff.a = cl{p}
		}
		if len(path) > 8192 || len(body) > 1<<16 {
			return
		}
		path = strings.ReplaceAll(path, "{B}", ff.b.job)
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \r\n\t\x00#") || strings.Contains(path, "follow") {
			return
		}
		if _, err := url.ParseRequestURI(path); err != nil {
			return
		}
		method := []string{"GET", "POST", "DELETE", "PUT"}[int(m)%4]
		code, resp, err := rawDo(ff.a, method, path, body, nil)
		if err != nil {
			var ne net.Error
			if !(errorsAs(err, &ne) && ne.Timeout()) {
				t.Fatalf("%s %s: no response: %v", method, path, err)
			}
		}
		for _, s := range ff.b.secrets {
			if s != "" && bytes.Contains(resp, []byte(s)) && !inRequest(s, path, body) {
				t.Fatalf("%s %s (%d) reveals %q", method, path, code, s)
			}
		}
		// Artifacts land in <artDir>/<session>/files/<name> and nowhere else.
		filepath.WalkDir(filepath.Dir(ff.f.artDir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(ff.f.artDir, p)
			parts := strings.Split(filepath.ToSlash(rel), "/")
			ok := len(parts) == 2 && (parts[1] == "index.json" || parts[1] == "index.json.tmp") ||
				len(parts) == 3 && parts[1] == "files" && !strings.HasPrefix(parts[2], ".")
			if !ok && !strings.HasPrefix(rel, "..") {
				t.Fatalf("%s %s created %s", method, path, rel)
			}
			return nil
		})
	})
}

func errorsAs(err error, target *net.Error) bool {
	for err != nil {
		if ne, ok := err.(net.Error); ok {
			*target = ne
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// The fuzz fixture outlives a single *testing.T, so it is built without one.
func scopeFixtureLong() *fixture {
	sockDir, _ := os.MkdirTemp("", "ga")
	artParent, _ := os.MkdirTemp("", "gaart")
	art := filepath.Join(artParent, "artifacts")
	os.Mkdir(art, 0o700)
	dir, _ := os.MkdirTemp("", "gadir")
	f := &fixture{
		nodes:    agentapitest.NewNodes(workstation()),
		inbox:    agentapitest.NewInbox(),
		projects: agentapitest.NewProjects(core.Project{ID: "p1", Slug: "demo", Name: "Demo", GitHubRepo: "u/demo", DefaultBranch: "main", Delivery: core.DeliveryPullRequest}, core.Project{ID: "p2", Slug: "other", Name: "Other"}),
		bus:      &agentapitest.Bus{},
		previews: &agentapitest.Previews{Domain: "preview.example.com"},
		deploys:  agentapitest.NewDeployments(staging(), prod()),
		dir:      dir, sockDir: sockDir, artDir: art,
	}
	f.projects.Bus = f.bus
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
		j.Exit(143)
	}
	// The artifact store lives in a temp dir, often RAM: keep a long run
	// from filling it.
	d := f.deps()
	d.ArtifactMaxTotal = 4 << 20
	f.srv = agentapi.New(d)
	return f
}

// setupVictimLong is setupVictim without a *testing.T (failures panic).
func setupVictimLong(f *fixture, id, project string) *victim {
	p, _, err := f.srv.Open(context.Background(), core.Session{ID: id, ProjectID: project, Branch: "galactus/" + id, Agent: core.AgentClaude, State: core.SessionRunning}, f.dir)
	if err != nil {
		panic(err)
	}
	v := &victim{id: id, project: project, c: cl{p}}
	do := func(method, path string, body []byte, out any) {
		code, resp, err := rawDo(v.c, method, path, body, nil)
		if err != nil || code/100 != 2 {
			panic(fmt.Sprintf("%s %s: %d %v %s", method, path, code, err, resp))
		}
		if out != nil {
			json.Unmarshal(resp, out)
		}
	}
	b, _ := json.Marshal(wire.AskRequest{Text: "secret question of " + id})
	do("POST", wire.PathQuestions, b, &v.question)
	do("POST", wire.PathArtifacts+"?name=secret-"+id+".txt", []byte("artifact body of "+id), &v.artifact)
	b, _ = json.Marshal(wire.DeployRequest{Target: "staging"})
	var dv wire.DeploymentView
	do("POST", wire.PathDeployments, b, &dv)
	v.deployment = dv.ID
	// A job, started through the fake directly (the run upgrade needs a
	// test helper), owned by this session.
	h, err := f.nodes.Run(context.Background(), core.JobRequest{ProjectID: project, SessionID: id, Argv: []string{"secret-argv-" + id}, Detach: true})
	if err != nil {
		panic(err)
	}
	v.job = h.Job().ID
	v.secrets = []string{v.question.ID, "secret question of " + id, v.artifact.SHA256, "artifact body of " + id, v.job, "secret-argv-" + id, v.deployment}
	return v
}

// inRequest reports whether the request itself named s: echoing what the
// caller sent ("no job X in this session") reveals nothing.
func inRequest(s, path string, body []byte) bool {
	dec, _ := url.PathUnescape(path)
	qdec, _ := url.QueryUnescape(path)
	return strings.Contains(path, s) || strings.Contains(dec, s) || strings.Contains(qdec, s) || bytes.Contains(body, []byte(s))
}

// Artifact caps hold after every upload and delete, from several sessions,
// and the index always matches the files on disk.
func TestArtifactCapsProp(t *testing.T) {
	const maxFile, maxSession, maxTotal = 100, 250, 600
	f := newFixture(t, workstation())
	d := f.deps()
	d.ArtifactMaxFile, d.ArtifactMaxSession, d.ArtifactMaxTotal = maxFile, maxSession, maxTotal
	f.srv = agentapi.New(d)
	t.Cleanup(func() { f.srv.Close() })
	sessions := []string{"s1", "s2", "s3"}
	cls := map[string]cl{}
	for i, s := range sessions {
		p, _ := f.open(t, s, []string{"p1", "p2"}[i%2])
		cls[s] = cl{p}
	}
	r := rand.New(rand.NewSource(5))
	names := []string{"a.txt", "b.bin", "c", "A.txt", "x+y-z_1.tar.gz", "../a", "a/b", ".hidden", "trail.", "con", "nul.txt", strings.Repeat("n", 129), "é.txt", ""}
	for i := 0; i < 300; i++ {
		s := sessions[r.Intn(len(sessions))]
		name := names[r.Intn(len(names))]
		if r.Intn(4) == 0 {
			rawDo(cls[s], "DELETE", "/v1/artifacts/"+url.PathEscape(name), nil, nil)
		} else {
			size := []int{0, 1, 50, maxFile, maxFile + 1, 200, 1000}[r.Intn(7)]
			body := bytes.Repeat([]byte{byte('a' + i%26)}, size)
			code, resp, err := rawDo(cls[s], "POST", wire.PathArtifacts+"?name="+url.QueryEscape(name), body, nil)
			if err != nil {
				t.Fatal(err)
			}
			if code/100 == 2 && size > maxFile {
				t.Fatalf("upload of %d bytes over the %d cap accepted: %s", size, maxFile, resp)
			}
		}
		total := int64(0)
		for _, s := range sessions {
			as, err := f.srv.Artifacts(s)
			if err != nil {
				t.Fatal(err)
			}
			sum := int64(0)
			for _, a := range as {
				if a.Size > maxFile {
					t.Fatalf("%s/%s has %d bytes", s, a.Name, a.Size)
				}
				fi, err := os.Stat(filepath.Join(f.artDir, s, "files", a.Name))
				if err != nil || fi.Size() != a.Size {
					t.Fatalf("index of %s lists %s (%d) but disk has %v %v", s, a.Name, a.Size, fi, err)
				}
				sum += a.Size
			}
			if sum > maxSession {
				t.Fatalf("session %s holds %d bytes, cap %d", s, sum, maxSession)
			}
			total += sum
			ents, _ := os.ReadDir(filepath.Join(f.artDir, s, "files"))
			if len(ents) != len(as) {
				t.Fatalf("session %s: %d files on disk, %d in the index", s, len(ents), len(as))
			}
		}
		if total > maxTotal {
			t.Fatalf("all sessions hold %d bytes, cap %d", total, maxTotal)
		}
	}
}

var clients sync.Map // socket path -> *http.Client

// client returns one client per socket that closes its connections after
// each request: a client per request (cl.http) leaks idle connections over
// a long fuzz run until the process runs out of file descriptors.
func client(sock string) *http.Client {
	if c, ok := clients.Load(sock); ok {
		return c.(*http.Client)
	}
	c := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
	got, _ := clients.LoadOrStore(sock, c)
	return got.(*http.Client)
}

// openFDs counts this process's open file descriptors (Linux only).
func openFDs(t *testing.T) int {
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("no /proc/self/fd")
	}
	return len(ents)
}

// Finding: the per-session HTTP server has no ReadHeaderTimeout or
// IdleTimeout and no cap on connections, so an agent (or a runaway script
// in its sandbox) can hold any number of half-sent requests open, each one
// a file descriptor and goroutine in galactusd, until the control plane runs
// out of descriptors for everyone. The bound checked here, 4×32 (the stream
// limit), is a suggestion; the point is that there is one.
func TestFindingIdleConnectionsUnbounded(t *testing.T) {
	f := newFixture(t, workstation())
	path, _ := f.open(t, "s1", "p1")
	before := openFDs(t)
	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i := 0; i < 1000; i++ {
		c, err := net.Dial("unix", path)
		if err != nil {
			break
		}
		c.Write([]byte("GET /v1/status HTTP/1.1\r\nHost: x\r\n"))
		conns = append(conns, c)
	}
	time.Sleep(200 * time.Millisecond)
	// Our own ends account for len(conns); the rest is held by the server.
	if held := openFDs(t) - before - len(conns); held > 4*32 {
		t.Fatalf("the server holds %d descriptors for %d half-sent requests", held, len(conns))
	}
}
