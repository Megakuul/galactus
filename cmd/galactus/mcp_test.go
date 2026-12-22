package main

import (
	"archive/tar"
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// mcpSession drives `galactus mcp` over pipes, as an agent CLI does.
type mcpSession struct {
	t      *testing.T
	w      io.WriteCloser
	lines  chan map[string]any
	done   chan int
	id     int
	pushed []map[string]any // notifications seen while waiting
}

func (h *harness) mcp(t *testing.T) *mcpSession {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	inv := h.app("", false)
	inv.a.stdin, inv.a.stdout = inR, outW
	m := &mcpSession{t: t, w: inW, lines: make(chan map[string]any, 64), done: make(chan int, 1)}
	go func() {
		m.done <- inv.a.main([]string{"mcp"})
		outW.Close()
	}()
	go func() {
		defer close(m.lines)
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			var v map[string]any
			if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
				t.Errorf("server wrote a line that is not a JSON object: %v: %s", err, sc.Bytes())
				continue
			}
			if v["jsonrpc"] != "2.0" {
				t.Errorf("message without jsonrpc 2.0: %s", sc.Bytes())
			}
			m.lines <- v
		}
	}()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-m.done:
		case <-time.After(10 * time.Second):
			t.Error("mcp server did not end after stdin closed")
		}
	})
	return m
}

func (m *mcpSession) write(v any) {
	b, _ := json.Marshal(v)
	if _, err := m.w.Write(append(b, '\n')); err != nil {
		m.t.Fatal(err)
	}
}

// request sends a request and returns its response.
func (m *mcpSession) request(method string, params any) map[string]any {
	m.t.Helper()
	m.id++
	id := float64(m.id)
	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	m.write(msg)
	return m.await(id)
}

func (m *mcpSession) await(id any) map[string]any {
	m.t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case v, ok := <-m.lines:
			if !ok {
				m.t.Fatal("server closed its output")
			}
			if v["id"] == id && v["method"] == nil {
				return v
			}
			m.pushed = append(m.pushed, v)
		case <-timeout:
			m.t.Fatalf("no response to request %v", id)
		}
	}
}

type callResult struct {
	text       string
	structured map[string]any
	content    []any
	isError    bool
}

func (m *mcpSession) call(name string, args map[string]any) callResult {
	m.t.Helper()
	resp := m.request("tools/call", map[string]any{"name": name, "arguments": args})
	if resp["error"] != nil {
		m.t.Fatalf("%s: JSON-RPC error %v", name, resp["error"])
	}
	res := resp["result"].(map[string]any)
	var r callResult
	r.isError, _ = res["isError"].(bool)
	r.structured, _ = res["structuredContent"].(map[string]any)
	r.content, _ = res["content"].([]any)
	var texts []string
	for _, c := range r.content {
		if c := c.(map[string]any); c["type"] == "text" {
			texts = append(texts, c["text"].(string))
		}
	}
	r.text = strings.Join(texts, "\n")
	return r
}

func (m *mcpSession) ok(name string, args map[string]any, wants ...string) callResult {
	m.t.Helper()
	r := m.call(name, args)
	if r.isError {
		m.t.Fatalf("%s(%v) failed:\n%s", name, args, r.text)
	}
	for _, w := range wants {
		if !strings.Contains(r.text, w) {
			m.t.Errorf("%s(%v) lacks %q:\n%s", name, args, w, r.text)
		}
	}
	return r
}

func TestMCPSession(t *testing.T) {
	ws := workstation()
	ws.Capabilities.Screenshots = "on"
	h := newHarness(t, ws, winvm())
	h.nodes.PNG = []byte("\x89PNG fake")
	h.nodes.Listening = map[int]bool{3000: true}
	h.deploys.Backups = map[string]core.BackupStatus{"t1": {Configured: true}}
	tarScript := fakeTar(map[string][]tarEntry{"report.txt": {{name: "./report.txt", typ: tar.TypeReg, data: []byte("all green")}}})
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		switch argv := j.Job().Argv; argv[0] {
		case "tar":
			tarScript(j)
		case "serve", "sleep":
			j.Stdout("listening\n")
			<-j.Canceled()
			j.Exit(-1)
		case "fail":
			j.Stderr("boom\n")
			j.Exit(3)
		case "cat":
			j.Stdout("got " + string(j.ReadAllStdin()))
		default:
			if j.Job().NodeID == "n3" {
				j.Stdout("windows says hi\n")
				return
			}
			j.Stdout("ok " + strings.Join(argv, " ") + "\n")
			j.Stderr("warning: x\n")
		}
	})
	m := h.mcp(t)

	// Handshake.
	init := m.request("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}})
	res := init["result"].(map[string]any)
	if res["protocolVersion"] != "2025-06-18" || res["capabilities"].(map[string]any)["tools"] == nil || res["serverInfo"].(map[string]any)["name"] != "galactus" {
		t.Fatalf("initialize: %v", init)
	}
	m.write(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if v := m.request("initialize", map[string]any{"protocolVersion": "1999-01-01"}); v["result"].(map[string]any)["protocolVersion"] != mcpProtocols[0] {
		t.Fatalf("unknown version not answered with ours: %v", v)
	}
	if v := m.request("ping", nil); v["error"] != nil || v["result"] == nil {
		t.Fatalf("ping: %v", v)
	}
	if v := m.request("resources/list", nil); v["error"].(map[string]any)["code"] != float64(rpcMethodNotFound) {
		t.Fatalf("unknown method: %v", v)
	}
	m.w.Write([]byte("{not json\n"))
	if v := m.await(nil); v["error"].(map[string]any)["code"] != float64(rpcParseError) {
		t.Fatalf("parse error: %v", v)
	}

	// The list: every tool with a schema and a description.
	list := m.request("tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	var names []string
	for _, x := range list {
		tool := x.(map[string]any)
		names = append(names, tool["name"].(string))
		schema := tool["inputSchema"].(map[string]any)
		if schema["type"] != "object" || len(tool["description"].(string)) < 40 {
			t.Errorf("tool %v: schema or description missing", tool["name"])
		}
	}
	for _, want := range []string{"nodes", "run", "job_logs", "job_cancel", "jobs", "matrix", "fetch", "ask", "answer", "questions", "preview", "previews", "screenshot", "artifact", "artifacts", "sync", "ship", "targets", "deploy", "deployments", "deploy_logs", "rollback", "exec", "backup", "backups", "status", "models", "doctor"} {
		if !slices.Contains(names, want) {
			t.Errorf("tool %s missing", want)
		}
	}

	// Protocol errors against tool errors.
	if v := m.request("tools/call", map[string]any{"name": "frobnicate", "arguments": map[string]any{}}); v["error"].(map[string]any)["code"] != float64(rpcInvalidParams) {
		t.Fatalf("unknown tool: %v", v)
	}
	if r := m.call("run", map[string]any{"command": "go test"}); !r.isError || !strings.Contains(r.text, "array of strings") {
		t.Fatalf("bad argument type: %+v", r)
	}
	if r := m.call("run", map[string]any{"command": []any{"true"}, "bogus": 1}); !r.isError || !strings.Contains(r.text, "unknown argument(s) bogus") {
		t.Fatalf("unknown argument: %+v", r)
	}
	if r := m.call("run", map[string]any{}); !r.isError || !strings.Contains(r.text, "command is required") {
		t.Fatalf("missing argument: %+v", r)
	}
	if r := m.call("run", map[string]any{"command": []any{"true"}, "memory": "lots"}); !r.isError || !strings.Contains(r.text, "invalid size") {
		t.Fatalf("argument the command rejects: %+v", r)
	}

	// One call of each tool.
	m.ok("nodes", nil, `"name": "workstation"`)
	r := m.ok("run", map[string]any{"command": []any{"go", "test", "-run", "X Y"}, "os": "linux", "env": map[string]any{"CI": "1"}, "dir": "sub"}, "exit code 0 on workstation")
	if r.structured["stdout"] != "ok go test -run X Y\n" || r.structured["stderr"] != "warning: x\n" || r.structured["node"] != "workstation" || r.structured["exit_code"] != float64(0) {
		t.Fatalf("run result %v", r.structured)
	}
	req := h.nodes.Reqs()[len(h.nodes.Reqs())-1]
	if req.Env["CI"] != "1" || req.Needs.OS != "linux" || req.Subdir != "sub" || len(req.Argv) != 4 {
		t.Fatalf("run request %+v", req)
	}
	if r := m.call("run", map[string]any{"command": []any{"fail"}}); r.isError || r.structured["exit_code"] != float64(3) || r.structured["stderr"] != "boom\n" {
		t.Fatalf("a failing command is a result, not a tool error: %+v", r)
	}
	if r := m.ok("run", map[string]any{"command": []any{"cat"}, "stdin": "abc"}); r.structured["stdout"] != "got abc" {
		t.Fatalf("stdin: %v", r.structured)
	}
	r = m.ok("run", map[string]any{"command": []any{"serve"}, "detach": true}, "started on workstation")
	jobID, _ := r.structured["job_id"].(string)
	if jobID == "" {
		t.Fatalf("detached run: %v", r.structured)
	}
	m.ok("jobs", nil, jobID)
	m.ok("job_logs", map[string]any{"job": jobID}, "listening")
	m.ok("preview", map[string]any{"port": 3000, "job": jobID}, "preview.example.com")
	m.ok("previews", nil, jobID)
	shot := m.ok("screenshot", nil, "screen of workstation")
	img := shot.content[1].(map[string]any)
	if data, _ := base64.StdEncoding.DecodeString(img["data"].(string)); img["type"] != "image" || img["mimeType"] != "image/png" || string(data) != "\x89PNG fake" {
		t.Fatalf("screenshot content %v", shot.content)
	}
	m.ok("job_cancel", map[string]any{"job": jobID}, "canceled")

	r = m.call("matrix", map[string]any{"command": []any{"hello"}, "os": []any{"linux", "windows"}})
	if r.isError || r.structured["exit_code"] != float64(0) || len(r.structured["cells"].([]any)) != 2 || !strings.Contains(r.text, "windows: ok") {
		t.Fatalf("matrix: %+v", r)
	}
	if cell := r.structured["cells"].([]any)[1].(map[string]any); cell["stdout"] != "windows says hi\n" || cell["node"] != "winvm" {
		t.Fatalf("matrix cell %v", cell)
	}

	r = m.ok("fetch", map[string]any{"remote_path": "report.txt", "local_path": filepath.Join(h.dir, "out.txt"), "on": "workstation"})
	if b, _ := os.ReadFile(filepath.Join(h.dir, "out.txt")); string(b) != "all green" {
		t.Fatalf("fetch wrote %q: %s", b, r.text)
	}

	r = m.ok("ask", map[string]any{"question": "-Postgres or SQLite?", "options": []any{"Postgres", "SQLite"}}, "the user answers later")
	qid := r.structured["question_id"].(string)
	if q, _ := h.inbox.Get(t.Context(), qid); q.Text != "-Postgres or SQLite?" || len(q.Options) != 2 {
		t.Fatalf("question %+v", q)
	}
	m.ok("questions", nil, qid)
	if r := m.call("answer", map[string]any{"id": qid}); r.isError || !strings.Contains(r.text, "exit code 3") || r.structured["answered"] != false {
		t.Fatalf("open question: %+v", r)
	}
	h.inbox.Answer(t.Context(), qid, "SQLite")
	if r := m.ok("answer", map[string]any{"id": qid}); r.structured["answer"] != "SQLite" {
		t.Fatalf("answer %v", r.structured)
	}

	file := filepath.Join(h.dir, "app.bin")
	os.WriteFile(file, []byte("binary"), 0o644)
	m.ok("artifact", map[string]any{"path": file, "name": "app-v1"}, `"sha256"`)
	m.ok("artifacts", nil, "app-v1")
	m.ok("artifact", map[string]any{"delete": "app-v1"}, `"name": "app-v1"`)

	if r := m.call("sync", nil); !r.isError || !strings.Contains(r.text, "exit code 69") {
		t.Fatalf("sync without the capability: %+v", r)
	}
	m.ok("ship", map[string]any{"title": "Add queue", "body": "## Why"}, "github.com/u/demo/pull/1")
	m.ok("targets", map[string]any{"no_check": true}, `"name": "staging"`)
	m.ok("deploy", map[string]any{"target": "staging"}, "LIVE")
	m.ok("deployments", nil, `"outcome": "live"`)
	m.ok("deploy_logs", map[string]any{"target": "staging"})
	m.ok("rollback", map[string]any{"target": "staging"}, "ROLLED BACK")
	r = m.ok("exec", map[string]any{"target": "staging", "command": []any{"systemctl", "status"}}, "exit code 0 on staging")
	if r.structured["target"] != "staging" {
		t.Fatalf("exec %v", r.structured)
	}
	if r := m.call("exec", map[string]any{"target": "prod", "command": []any{"ls"}}); !r.isError || !strings.Contains(r.text, "126") {
		t.Fatalf("exec on production: %+v", r)
	}
	m.ok("backup", map[string]any{"target": "staging"}, "snap0001")
	m.ok("backups", map[string]any{"target": "staging"}, "snap0001")
	m.ok("status", nil, `"session"`)
	m.ok("doctor", nil, `"checks"`)

	// Cancelling a call cancels its job.
	m.id++
	id := float64(m.id)
	m.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": "run", "arguments": map[string]any{"command": []any{"sleep"}}, "_meta": map[string]any{"progressToken": "p1"}}})
	waitFor(t, "the job", func() bool {
		jobs := h.nodes.Placed()
		return len(jobs) > 0 && slices.Equal(jobs[len(jobs)-1].Job().Argv, []string{"sleep"}) && jobs[len(jobs)-1].Job().State == core.JobRunning
	})
	m.write(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id, "reason": "user"}})
	resp := m.await(id)
	if out := resp["result"].(map[string]any); out["isError"] != true || !strings.Contains(fmt.Sprint(out["content"]), "canceled") {
		t.Fatalf("canceled call: %v", resp)
	}
	jobs := h.nodes.Placed()
	if !jobs[len(jobs)-1].IsCanceled() {
		t.Fatal("the job of a canceled call runs on")
	}
	progress := false
	for _, p := range m.pushed {
		if p["method"] == "notifications/progress" && p["params"].(map[string]any)["progressToken"] == "p1" {
			progress = true
		}
	}
	if !progress {
		t.Errorf("no progress notifications for a call with a progress token: %v", m.pushed)
	}

}

// TestMCPBatch checks the array form separately, since the line reader
// above decodes objects only.
func TestMCPBatch(t *testing.T) {
	h := newHarness(t, workstation())
	inR, inW := io.Pipe()
	var out lockedBuf
	inv := h.app("", false)
	inv.a.stdin, inv.a.stdout = inR, &out
	done := make(chan int)
	go func() { done <- inv.a.main([]string{"mcp"}) }()
	io.WriteString(inW, `[{"jsonrpc":"2.0","id":"a","method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":"b","method":"tools/call","params":{"name":"nodes","arguments":{}}}]`+"\n")
	inW.Close()
	<-done
	var batch []map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &batch); err != nil || len(batch) != 2 {
		t.Fatalf("batch answer %v: %s", err, out.String())
	}
	ids := []string{batch[0]["id"].(string), batch[1]["id"].(string)}
	slices.Sort(ids)
	if ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("batch ids %v", ids)
	}
}

// Every command is a tool or excluded with a reason, and every flag of a
// command is an argument of its tool or skipped with a reason: the two
// faces of galactus stay equivalent.
func TestMCPToolsCoverTheCLI(t *testing.T) {
	h := newHarness(t)
	inv := h.app("", false)
	tree := inv.a.helpTree()
	tools := map[string]*mcpTool{}
	for _, tl := range mcpTools() {
		if tools[tl.cli] != nil {
			t.Errorf("command %s has two tools", tl.cli)
		}
		tools[tl.cli] = tl
	}
	for _, c := range tree.Commands {
		tl := tools[c.Name]
		if tl == nil {
			if mcpExcluded[c.Name] == "" {
				t.Errorf("command %s has no MCP tool and is not in mcpExcluded with a reason", c.Name)
			}
			continue
		}
		if c.MCPTool != tl.name {
			t.Errorf("help --json names tool %q for %s, want %q", c.MCPTool, c.Name, tl.name)
		}
		mapped := map[string]bool{}
		for _, p := range tl.params {
			if p.flag != "" {
				mapped[p.flag] = true
			}
		}
		for _, f := range c.Flags {
			if !mapped[f.Name] && tl.skip[f.Name] == "" {
				t.Errorf("flag --%s of %s is neither an argument of tool %s nor skipped with a reason", f.Name, c.Name, tl.name)
			}
		}
		flagNames := map[string]bool{}
		for _, f := range c.Flags {
			flagNames[f.Name] = true
		}
		for _, p := range tl.params {
			if p.flag != "" && !flagNames[p.flag] {
				t.Errorf("tool %s maps %s to --%s, which %s does not have", tl.name, p.name, p.flag, c.Name)
			}
		}
		for f := range tl.skip {
			if !flagNames[f] {
				t.Errorf("tool %s skips --%s, which %s does not have", tl.name, f, c.Name)
			}
		}
	}
	for cli := range tools {
		if commands[cli] == nil {
			t.Errorf("tool for unknown command %s", cli)
		}
	}
	if mcpExcluded["help"] == "" {
		t.Error("help is neither a command nor excluded")
	}
}

func TestHelpJSON(t *testing.T) {
	h := newHarness(t)
	code, out, errOut := h.run(t, "help", "--json")
	if code != 0 {
		t.Fatalf("help --json: %d %s", code, errOut)
	}
	var doc struct {
		Name      string `json:"name"`
		ExitCodes []struct {
			Code    int    `json:"code"`
			Meaning string `json:"meaning"`
		} `json:"exit_codes"`
		Commands []struct {
			Name      string   `json:"name"`
			Summary   string   `json:"summary"`
			Synopsis  []string `json:"synopsis"`
			Help      string   `json:"help"`
			MCPTool   string   `json:"mcp_tool"`
			ExitCodes []struct {
				Code    int    `json:"code"`
				Meaning string `json:"meaning"`
			} `json:"exit_codes"`
			Flags []struct {
				Name, Type, Arg, Default, Usage string
			} `json:"flags"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Name != "galactus" || len(doc.Commands) != len(commands) || len(doc.ExitCodes) < 10 {
		t.Fatalf("doc: %s, %d commands, %d exit codes", doc.Name, len(doc.Commands), len(doc.ExitCodes))
	}
	for _, c := range doc.Commands {
		if c.Summary == "" || len(c.Synopsis) == 0 || !strings.HasPrefix(c.Synopsis[0], "galactus "+c.Name) || !strings.HasPrefix(c.Help, "usage: ") {
			t.Errorf("%s: summary %q synopsis %q", c.Name, c.Summary, c.Synopsis)
		}
		for _, e := range c.ExitCodes {
			if e.Meaning == "" {
				t.Errorf("%s: exit code %d without meaning", c.Name, e.Code)
			}
		}
		if c.Name == "run" {
			byName := map[string]string{}
			for _, f := range c.Flags {
				byName[f.Name] = f.Type + " " + f.Arg
			}
			for name, want := range map[string]string{"on": "string NODE", "gpu": "bool ", "gpu-api": "list APIS", "min-vram": "size SIZE", "timeout": "duration ", "cores": "float N", "e": "repeat KEY=VALUE"} {
				if byName[name] != want {
					t.Errorf("run --%s: %q, want %q", name, byName[name], want)
				}
			}
			if c.MCPTool != "run" {
				t.Errorf("run's tool %q", c.MCPTool)
			}
		}
	}
	// The plain help still works after the JSON one, and names the tree.
	if _, out, _ := h.run(t, "--help"); !strings.Contains(out, "help --json") {
		t.Error("the top-level help does not mention help --json")
	}
	if code, _, _ := h.run(t, "help", "frobnicate"); code != wire.ExitUsage {
		t.Errorf("help for an unknown command: %d", code)
	}
}
