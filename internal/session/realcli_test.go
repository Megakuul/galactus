//go:build realcli

package session

// Verification against the real Claude Code binary. Not part of the normal
// test run (it needs the CLI, see CONTRIBUTING): run it in the dev shell with
//
//	nix develop -c go test -tags realcli -run TestRealClaude -v ./internal/session/
//
// The CLI runs through the whole session manager, in the real sandbox with
// egress filtering on, so its only way out is the proxy, and the proxy leads
// to a scripted stand-in for the Messages API in this process. The login is
// a made-up OAuth token; no request can reach Anthropic. What this proves and
// what it cannot is written down in docs/spikes/agent-clis.md.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// mockAPI answers /v1/messages. What it says is scripted by the last user
// message: MOCK:text:{…} MOCK:read:{path} MOCK:think MOCK:bash:{cmd} MOCK:bgbash:{cmd}
// MOCK:slow MOCK:limit. After a tool result it says "The tool finished."
type mockAPI struct {
	mu       sync.Mutex
	requests []mockRequest
	own      string // command the next turn about a background task runs
}

type mockRequest struct {
	Model  string
	Effort string
	Stream bool
	Last   string
	System string
	Result string // the output of the tools that ran
}

var mockDirective = regexp.MustCompile(`(?s)MOCK:(\w+)(?::\{(.*?)\})?`)

func (m *mockAPI) seen() []mockRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]mockRequest(nil), m.requests...)
}

func (m *mockAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/v1/messages") || strings.Contains(r.URL.Path, "count_tokens") {
		w.Header().Set("content-type", "application/json")
		if strings.Contains(r.URL.Path, "count_tokens") {
			fmt.Fprint(w, `{"input_tokens":100}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"type":"error","error":{"type":"not_found_error","message":"mock"}}`)
		return
	}
	var req struct {
		Model    string                  `json:"model"`
		Stream   bool                    `json:"stream"`
		System   json.RawMessage         `json:"system"`
		Output   struct{ Effort string } `json:"output_config"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &req)
	// The text of the user messages after the last assistant message.
	var texts []string
	toolResult, result := false, ""
	start := 0
	for i, msg := range req.Messages {
		if msg.Role == "assistant" {
			start = i + 1
		}
	}
	for _, msg := range req.Messages[start:] {
		if msg.Role != "user" {
			continue
		}
		var s string
		if json.Unmarshal(msg.Content, &s) == nil {
			texts = append(texts, s)
			continue
		}
		var blocks []struct {
			Type    string          `json:"type"`
			Text    string          `json:"text"`
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(msg.Content, &blocks)
		for _, b := range blocks {
			switch {
			case b.Type == "tool_result":
				toolResult = true
				result += string(b.Content)
			case b.Type == "text" && !strings.Contains(b.Text, "<system-reminder>"):
				texts = append(texts, b.Text)
			}
		}
	}
	last := strings.Join(texts, "\n")
	m.mu.Lock()
	if m.own != "" && !toolResult && start < len(req.Messages) && strings.Contains(string(req.Messages[len(req.Messages)-1].Content), "task-notification") {
		last, m.own = "MOCK:bash:{"+m.own+"}", ""
	}
	m.requests = append(m.requests, mockRequest{Model: req.Model, Effort: req.Output.Effort, Stream: req.Stream, Last: last, System: string(req.System), Result: result})
	m.mu.Unlock()

	type block struct {
		kind, a string
		input   map[string]any
		pause   time.Duration
	}
	var blocks []block
	switch directives := mockDirective.FindAllStringSubmatch(last, -1); {
	case toolResult && len(directives) == 0:
		blocks = []block{{kind: "text", a: "The tool finished. Done."}}
	case len(directives) == 0:
		blocks = []block{{kind: "text", a: "ok (mock default reply)"}}
	default:
		for _, d := range directives {
			switch d[1] {
			case "text":
				blocks = append(blocks, block{kind: "text", a: d[2]})
			case "think":
				blocks = append(blocks, block{kind: "thinking", a: "let me think about this carefully"})
			case "bash":
				blocks = append(blocks, block{kind: "tool", a: "Bash", input: map[string]any{"command": d[2], "description": "mock command"}})
			case "read":
				blocks = append(blocks, block{kind: "tool", a: "Read", input: map[string]any{"file_path": d[2]}})
			case "bgbash":
				blocks = append(blocks, block{kind: "tool", a: "Bash", input: map[string]any{"command": d[2], "description": "mock background command", "run_in_background": true}})
			case "slow":
				blocks = append(blocks, block{kind: "text", a: strings.Repeat("slow ", 400), pause: 100 * time.Millisecond})
			case "limit":
				reset := fmt.Sprint(time.Now().Add(time.Hour).Unix())
				for k, v := range map[string]string{"anthropic-ratelimit-unified-status": "rejected", "anthropic-ratelimit-unified-reset": reset,
					"anthropic-ratelimit-unified-representative-claim": "five_hour", "anthropic-ratelimit-unified-5h-status": "rejected",
					"anthropic-ratelimit-unified-5h-reset": reset, "anthropic-ratelimit-unified-5h-utilization": "1.0", "retry-after": "3600"} {
					w.Header().Set(k, v)
				}
				w.Header().Set("content-type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"This request would exceed your account's rate limit."}}`)
				return
			}
		}
	}
	if !req.Stream {
		w.Header().Set("content-type", "application/json")
		fmt.Fprintf(w, `{"id":"msg_mock","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":5}}`, req.Model)
		return
	}
	reset := fmt.Sprint(time.Now().Add(time.Hour).Unix())
	for k, v := range map[string]string{"content-type": "text/event-stream", "cache-control": "no-cache",
		"anthropic-ratelimit-unified-status": "allowed", "anthropic-ratelimit-unified-reset": reset, "anthropic-ratelimit-unified-representative-claim": "five_hour",
		"anthropic-ratelimit-unified-5h-status": "allowed", "anthropic-ratelimit-unified-5h-reset": reset, "anthropic-ratelimit-unified-5h-utilization": "0.37",
		"anthropic-ratelimit-unified-7d-status": "allowed", "anthropic-ratelimit-unified-7d-reset": reset, "anthropic-ratelimit-unified-7d-utilization": "0.42"} {
		w.Header().Set(k, v)
	}
	flusher, _ := w.(http.Flusher)
	ev := func(name string, data any) bool {
		b, _ := json.Marshal(data)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return r.Context().Err() == nil
	}
	obj := func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	id := fmt.Sprintf("msg_mock%d", time.Now().UnixNano())
	ev("message_start", obj("type", "message_start", "message", obj("id", id, "type", "message", "role", "assistant", "model", req.Model, "content", []any{},
		"stop_reason", nil, "stop_sequence", nil, "usage", obj("input_tokens", 1000*len(req.Messages), "output_tokens", 1, "cache_creation_input_tokens", 0, "cache_read_input_tokens", 0))))
	stop := "end_turn"
	for i, b := range blocks {
		switch b.kind {
		case "text":
			ev("content_block_start", obj("type", "content_block_start", "index", i, "content_block", obj("type", "text", "text", "")))
			for _, word := range strings.SplitAfter(b.a, " ") {
				if !ev("content_block_delta", obj("type", "content_block_delta", "index", i, "delta", obj("type", "text_delta", "text", word))) {
					return
				}
				time.Sleep(b.pause + 10*time.Millisecond)
			}
		case "thinking":
			ev("content_block_start", obj("type", "content_block_start", "index", i, "content_block", obj("type", "thinking", "thinking", "", "signature", "")))
			for _, word := range strings.SplitAfter(b.a, " ") {
				ev("content_block_delta", obj("type", "content_block_delta", "index", i, "delta", obj("type", "thinking_delta", "thinking", word)))
				time.Sleep(10 * time.Millisecond)
			}
			ev("content_block_delta", obj("type", "content_block_delta", "index", i, "delta", obj("type", "signature_delta", "signature", "c2ln")))
		case "tool":
			stop = "tool_use"
			ev("content_block_start", obj("type", "content_block_start", "index", i, "content_block", obj("type", "tool_use", "id", fmt.Sprintf("toolu_mock%d", time.Now().UnixNano()%1e9), "name", b.a, "input", obj())))
			time.Sleep(200 * time.Millisecond)
			in, _ := json.Marshal(b.input)
			ev("content_block_delta", obj("type", "content_block_delta", "index", i, "delta", obj("type", "input_json_delta", "partial_json", string(in))))
		}
		ev("content_block_stop", obj("type", "content_block_stop", "index", i))
	}
	ev("message_delta", obj("type", "message_delta", "delta", obj("stop_reason", stop, "stop_sequence", nil), "usage", obj("output_tokens", 20)))
	ev("message_stop", obj("type", "message_stop"))
}

// TestRealClaude runs in both network modes that give a session a network
// of its own.
func TestRealClaude(t *testing.T) {
	for _, mode := range []string{egressOpen, egressAllowlist} {
		t.Run(mode, func(t *testing.T) { realClaude(t, mode) })
	}
}

// routeHTTP makes every name resolve to a public address; plain HTTP (port
// 80) is led to the stand-in at url, everything else is refused and
// counted. It returns the refused destinations by name.
func (h *harness) routeHTTP(url string) func() map[string]int {
	var mu sync.Mutex
	names := map[netip.Addr]string{}
	refused := map[string]int{}
	next := netip.MustParseAddr("93.184.216.1")
	h.m.egressResolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		for a, n := range names {
			if n == host {
				return []netip.Addr{a}, nil
			}
		}
		next = next.Next()
		names[next] = host
		return []netip.Addr{next}, nil
	}
	h.m.egressDialAddr = func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
		mu.Lock()
		name := names[addr.Addr()]
		if addr.Port() != 80 || url == "" {
			refused[fmt.Sprintf("%s:%d", name, addr.Port())]++
			mu.Unlock()
			return nil, fmt.Errorf("test: not connecting to %s (%s)", name, addr)
		}
		mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, network, strings.TrimPrefix(url, "http://"))
	}
	return func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]int{}
		for k, v := range refused {
			out[k] = v
		}
		return out
	}
}

func realClaude(t *testing.T, mode string) {
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not on PATH")
	}
	if out, err := exec.Command(claude, "--version").Output(); err == nil {
		t.Logf("claude %s, network mode %s", strings.TrimSpace(string(out)), mode)
	}
	mock := &mockAPI{}
	upstream := httptest.NewServer(mock)
	defer upstream.Close()

	t.Setenv("GALACTUS_SANDBOX_EGRESS", mode)
	t.Setenv("GALACTUS_SANDBOX_EGRESS_ALLOW", "mock.test")
	oldSettle := backgroundSettle
	backgroundSettle = 2 * time.Second
	defer func() { backgroundSettle = oldSettle }()

	h := newHarness(t, config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}})
	h.shutdown(h.m)
	h.cfg.Agents["claude"] = claude
	h.projects.text = "GALACTUS-INSTRUCTIONS-MARK: builds go to nodes."
	h.projectsDep = withInstructions{h.projects}
	h.open()
	if h.m.egressMode != mode || !h.m.egress {
		t.Fatalf("network mode %q, egress %v", h.m.egressMode, h.m.egress)
	}
	// The stand-in is plain HTTP on a made-up name; the proxy resolves it.
	testAgentEnv = append(testAgentEnv, "ANTHROPIC_BASE_URL=http://mock.test")
	refused := h.routeHTTP(upstream.URL)
	defer func() {
		t.Logf("destinations the CLI asked for besides the stand-in (all refused by the test): %v", refused())
	}()
	acc, _ := h.accounts.Get(ctx, "claude-a")
	os.WriteFile(filepath.Join(acc.ConfigDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-mock-token","refreshToken":"sk-ant-ort01-mock",`+
		`"expiresAt":4102444800000,"scopes":["user:inference","user:profile"],"subscriptionType":"max","rateLimitTier":"default_claude_max_5x"}}`), 0o600)

	// 1. A streamed turn with thinking, text and a tool; model and effort.
	s := h.start(core.StartSession{Model: "sonnet", Effort: "low", Prompt: "MOCK:think MOCK:text:{hello there this is a streamed reply} MOCK:bash:{echo hi-from-tool}"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "hello there this is a streamed reply")
	use := h.waitEvent(s.ID, 0, core.EventToolUse, "echo hi-from-tool")
	h.waitEvent(s.ID, use.Seq, core.EventToolResult, "hi-from-tool")
	h.waitEvent(s.ID, use.Seq, core.EventAssistant, "The tool finished")
	s = h.waitState(s.ID, core.SessionIdle)
	t.Logf("turn 1:\n%s", h.dump(s.ID))
	// The login reached the session's own config directory as a copy, and
	// the conversation is kept there, not in the account's directory.
	private := filepath.Join(h.cfg.SessionsDir(), s.ID, "config")
	if got := h.m.lookup(s.ID).agentSession().ConfigDir; got != private {
		t.Errorf("the session's config directory is %s", got)
	}
	if transcripts, _ := filepath.Glob(filepath.Join(private, "projects", "*", s.AgentRef+".jsonl")); len(transcripts) != 1 {
		t.Errorf("the conversation is not in the session's config directory: %v", transcripts)
	}
	if entries, _ := os.ReadDir(acc.ConfigDir); len(entries) != 1 || entries[0].Name() != ".credentials.json" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("the session wrote into the account directory: %v", names)
	}
	var text, thinking strings.Builder
	tools := map[string]bool{}
	for _, e := range h.deltas(s.ID) {
		var d deltaData
		json.Unmarshal(e.Data, &d)
		switch {
		case d.Tool != nil:
			tools[d.Tool.Name] = true
		case d.Thinking:
			thinking.WriteString(d.Text)
		default:
			text.WriteString(d.Text)
		}
	}
	if !strings.Contains(text.String(), "hello there this is a streamed reply") || thinking.String() != "let me think about this carefully" || !tools["Bash"] {
		t.Errorf("deltas: text %q thinking %q tools %v", text.String(), thinking.String(), tools)
	}
	if h.count(s.ID, core.EventRaw, `"stream_event"`) != 0 || h.count(s.ID, core.EventThinking, "let me think") != 1 {
		t.Errorf("stored events are wrong:\n%s", h.dump(s.ID))
	}
	if h.count(s.ID, core.EventUsage, "context_tokens") == 0 {
		t.Error("no context usage event")
	}
	var main []mockRequest
	for _, r := range mock.seen() {
		if strings.Contains(r.Last, "MOCK:") {
			main = append(main, r)
		}
	}
	if len(main) == 0 || !strings.Contains(main[0].Model, "sonnet") || main[0].Effort != "low" {
		t.Errorf("--model sonnet --effort low did not reach the API: %+v", main)
	}
	if len(main) > 0 && !strings.Contains(main[0].System, "GALACTUS-INSTRUCTIONS-MARK") {
		t.Error("the session's instructions are not in the system prompt")
	}
	if u := h.accounts.usage("claude-a"); u.WindowPercent != 37 || u.WeeklyPercent != 42 {
		t.Errorf("usage from rate_limit_event: %+v", u)
	}

	// 2. A background task: the session stays running after the turn, the
	// CLI's own turn about the result is recorded, then it is idle.
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "MOCK:bgbash:{sleep 4; echo bg-done}")
	ended := h.waitEvent(s.ID, mark, core.EventState, "background work is still in flight")
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionRunning {
		t.Errorf("state %q with a background task in flight", got.State)
	}
	h.waitEvent(s.ID, ended.Seq, core.EventState, "background work completed")
	// The CLI tells the model about the finished task in a turn of its own;
	// the stand-in has no directive in that message and gives its default.
	h.waitEvent(s.ID, ended.Seq, core.EventAssistant, "mock default reply")
	h.waitState(s.ID, core.SessionIdle)
	t.Logf("background turn:\n%s", h.dump(s.ID))
	for _, e := range h.events(s.ID) {
		if e.Seq > mark && e.Seq < ended.Seq && e.Kind == core.EventState && strings.Contains(string(e.Data), `"state":"idle"`) {
			t.Errorf("idle while the background task ran: %s", e.Data)
		}
	}

	// A message that arrives while the CLI's own turn uses a tool is
	// answered within that turn; what is queued behind it follows.
	mark = h.lastSeq(s.ID)
	mock.mu.Lock()
	mock.own = "sleep 4; echo own-tool-done"
	mock.mu.Unlock()
	h.send(s.ID, "MOCK:bgbash:{sleep 1; echo bg-done}")
	h.waitEvent(s.ID, mark, core.EventToolUse, "own-tool-done")
	h.send(s.ID, "MOCK:text:{taken into the own turn}")
	h.send(s.ID, "MOCK:text:{and the next one}")
	h.waitEvent(s.ID, mark, core.EventAssistant, "taken into the own turn")
	h.waitEvent(s.ID, mark, core.EventAssistant, "and the next one")
	h.waitState(s.ID, core.SessionIdle)
	if h.count(s.ID, core.EventRaw, `"user_message_uuid"`) == 0 {
		t.Error("the CLI no longer names the message a turn answered")
	}

	// 3. Interrupt keeps the process; SendNow interrupts and continues.
	mark = h.lastSeq(s.ID)
	h.send(s.ID, "MOCK:slow")
	deadline := time.Now().Add(waitFor)
	for len(h.deltas(s.ID)) < 10 || !strings.Contains(string(h.deltas(s.ID)[len(h.deltas(s.ID))-1].Data), "slow") {
		if time.Now().After(deadline) {
			t.Fatal("the slow reply never streamed")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := h.m.SendNow(ctx, s.ID, "MOCK:text:{after the interrupt}"); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, mark, core.EventState, "turn interrupted; continuing with the queued message")
	h.waitEvent(s.ID, mark, core.EventAssistant, "after the interrupt")
	h.waitState(s.ID, core.SessionIdle)
	if h.count(s.ID, core.EventError, "did not stop when interrupted") != 0 {
		t.Error("the interrupt did not reach the CLI")
	}
	if n := h.count(s.ID, core.EventRaw, `"subtype":"init"`); n < 4 {
		t.Errorf("%d turns seen", n)
	}

	// 4. Compaction by slash command, then the idle stop and a resume.
	mark = h.lastSeq(s.ID)
	h.send(s.ID, "/compact")
	h.waitEvent(s.ID, mark, core.EventState, "compacted its conversation (manual)")
	h.waitState(s.ID, core.SessionIdle)
	r := h.m.lookup(s.ID)
	r.stopProc(true)
	mark = h.lastSeq(s.ID)
	h.send(s.ID, "MOCK:text:{resumed fine}")
	h.waitEvent(s.ID, mark, core.EventAssistant, "resumed fine")
	got := h.waitState(s.ID, core.SessionIdle)
	if got.AgentRef != s.AgentRef {
		t.Errorf("the conversation changed from %q to %q", s.AgentRef, got.AgentRef)
	}

	// 5. The usage limit.
	mark = h.lastSeq(s.ID)
	h.send(s.ID, "MOCK:limit")
	limited := h.waitState(s.ID, core.SessionLimited)
	if d := time.Until(limited.LimitedUntil); d < 50*time.Minute || d > 70*time.Minute {
		t.Errorf("limit lifts in %s, the API said one hour", d)
	}
	t.Logf("all events:\n%s", h.dump(s.ID))
	for _, e := range h.events(s.ID) {
		if e.Kind == core.EventError && strings.Contains(string(e.Data), "egress_denied") {
			t.Logf("blocked by the allowlist during the run: %s", e.Data)
		}
	}
}

// realBin finds a CLI on PATH or, for agy (not in the dev shell), through
// GALACTUS_AGY_BIN.
func realBin(t *testing.T, name string) string {
	t.Helper()
	if name == "agy" && os.Getenv("GALACTUS_AGY_BIN") != "" {
		return os.Getenv("GALACTUS_AGY_BIN")
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s is not on PATH", name)
	}
	return bin
}

var realCLIs = []struct {
	kind    core.AgentKind
	bin     string
	account string
}{{core.AgentClaude, "claude", "claude-a"}, {core.AgentCodex, "codex", "codex-a"}, {core.AgentGemini, "gemini", "gemini-a"}, {core.AgentAntigravity, "agy", "agy-a"}}

// TestRealClaudeChat: the project chat with the real CLI, which has to work
// in a directory it cannot write, resume, and not write there when told to.
func TestRealClaudeChat(t *testing.T) {
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not on PATH")
	}
	mock := &mockAPI{}
	upstream := httptest.NewServer(mock)
	defer upstream.Close()
	h := newHarness(t, config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}})
	h.cfg.Agents["claude"] = claude
	h.shutdown(h.m)
	h.open()
	testAgentEnv = append(testAgentEnv, "ANTHROPIC_BASE_URL=http://mock.test")
	h.routeHTTP(upstream.URL)
	acc, _ := h.accounts.Get(ctx, "claude-a")
	os.WriteFile(filepath.Join(acc.ConfigDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-mock-token","refreshToken":"sk-ant-ort01-mock",`+
		`"expiresAt":4102444800000,"scopes":["user:inference","user:profile"],"subscriptionType":"max","rateLimitTier":"default_claude_max_5x"}}`), 0o600)

	evs, err := h.ask(ctx, "MOCK:text:{it is going well}")
	if m := last(h.chat(ctx)); err != nil || m.Text != "it is going well" || m.Error != "" {
		t.Fatalf("%v %+v\n%+v", err, m, evs)
	}
	ref := func() string {
		rec, err := h.m.loadChat(ctx, chatKey("p1", "installation"))
		if err != nil {
			t.Fatal(err)
		}
		return rec.Ref
	}
	first := ref()
	if _, err := h.ask(ctx, "MOCK:bash:{echo broken > docs/STATUS.md}"); err != nil {
		t.Fatal(err)
	}
	if m := last(h.chat(ctx)); !strings.Contains(m.Text, "The tool finished") || m.Error != "" {
		t.Errorf("second answer %+v", m)
	}
	if ref() != first {
		t.Errorf("the conversation was not continued: %s, then %s", first, ref())
	}
	if b, _ := os.ReadFile(filepath.Join(h.projects.dir("look-installation"), "docs", "STATUS.md")); string(b) != "the status\n" {
		t.Errorf("the copy was changed: %q", b)
	}
	// The transcript of a session lies outside the working directory: its
	// own tool may read it as well as the shell.
	s := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "say:the_parser_is_done"})
	h.waitState(s.ID, core.SessionIdle)
	file := filepath.Join(h.m.chatDir("p1", "installation"), "sessions", s.ID+".md")
	for _, q := range []string{"MOCK:read:{" + file + "}", "MOCK:bash:{tail -n 5 " + file + "}"} {
		if _, err := h.ask(ctx, q); err != nil {
			t.Fatal(err)
		}
		seen := mock.seen()
		if r := seen[len(seen)-1]; !strings.Contains(r.Result, "AGENT: the parser is done") {
			t.Errorf("%s gave %q", q, r.Result)
		}
	}
	// An idea goes through the CLI's own streaming, too.
	rec, _ := h.m.loadChat(ctx, chatKey("p1", "installation"))
	evs, err = h.ask(ctx, "MOCK:text:{Noted.\n\n"+ideaOpen(rec.IdeaKey)+">\nexport notes\n</idea>}")
	if m := last(h.chat(ctx)); err != nil || m.Text != "Noted." || len(m.Ideas) != 1 || m.Ideas[0].Text != "export notes" {
		t.Errorf("writing an idea down: %v %+v\n%+v", err, m, evs)
	}
	if _, err := h.ask(ctx, "MOCK:limit"); err != nil {
		t.Fatal(err)
	}
	if m := last(h.chat(ctx)); !strings.Contains(m.Error, "usage limit") {
		t.Errorf("at the limit: %+v", m)
	}
	for i, r := range mock.seen() {
		if strings.Contains(r.Last, "MOCK:text") && !strings.Contains(r.Last, "<project_state>") {
			t.Errorf("request %d carries no project state: %s", i, r.Last)
		}
	}
}

// TestRealProxyProbe shows, in the default network mode, whether each CLI
// sends its traffic through the session's proxy, and to which hosts. Codex
// and Gemini CLI get a made-up API key (no login exists here), agy runs
// logged out. Every connection the proxy would open is refused and logged
// instead; nothing leaves the machine.
func TestRealProxyProbe(t *testing.T) {
	for _, k := range realCLIs[1:] {
		t.Run(k.bin, func(t *testing.T) {
			bin := realBin(t, k.bin)
			h := newHarness(t, config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}})
			h.shutdown(h.m)
			h.cfg.Agents[string(k.kind)] = bin
			h.open()
			if h.m.egressMode != egressOpen || !h.m.egress {
				t.Fatalf("expected the default network mode, got %q", h.m.egressMode)
			}
			testAgentEnv = append(testAgentEnv, "CODEX_API_KEY=sk-not-a-key", "GEMINI_API_KEY=not-a-key")
			refused := h.routeHTTP("")
			s := h.start(core.StartSession{Agent: k.kind, Prompt: "say hello"})
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionRunning {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			_ = h.m.Interrupt(ctx, s.ID)
			asked := refused()
			t.Logf("%s asked the proxy for: %v", k.bin, asked)
			t.Logf("events:\n%s", h.dump(s.ID))
			if len(asked) == 0 {
				if k.kind == core.AgentAntigravity {
					t.Log("agy made no request while logged out; whether it honours the proxy variables is not shown by this run")
					return
				}
				t.Errorf("%s made no request through the proxy: it does not honour the proxy variables, or never tried", k.bin)
			}
		})
	}
}

// TestRealLoginStarts opens each CLI's login on a terminal in the default
// network mode, the way the owner adds an account, and shows how far it
// gets without anyone signing in: what it prints and which hosts it asks
// the proxy for. It cannot complete a login.
func TestRealLoginStarts(t *testing.T) {
	for _, k := range realCLIs {
		t.Run(k.bin, func(t *testing.T) {
			bin := realBin(t, k.bin)
			h := newHarness(t, config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}})
			h.shutdown(h.m)
			h.cfg.Agents[string(k.kind)] = bin
			h.open()
			refused := h.routeHTTP("")
			term, err := h.m.Login(ctx, k.account, 100, 30)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var out strings.Builder
			go func() {
				buf := make([]byte, 4096)
				for {
					n, err := term.Read(buf)
					mu.Lock()
					out.Write(buf[:n])
					mu.Unlock()
					if err != nil {
						return
					}
				}
			}()
			time.Sleep(12 * time.Second)
			term.Close()
			mu.Lock()
			screen := out.String()
			mu.Unlock()
			plain := regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]|\x1b\][^\x07]*\x07`).ReplaceAllString(screen, "")
			if len(plain) > 900 {
				plain = plain[:900]
			}
			t.Logf("%s login printed %d bytes; start:\n%s", k.bin, len(screen), plain)
			t.Logf("%s login asked the proxy for: %v", k.bin, refused())
			if len(strings.TrimSpace(screen)) == 0 {
				t.Errorf("the %s login printed nothing on the terminal", k.bin)
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				entries, _ := os.ReadDir(h.cfg.SessionsDir())
				if len(entries) == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Errorf("the login's scratch directory was not removed: %v", entries)
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
}

// TestRealCodexRefresh: the login of an account has expired and two sessions
// start on it. The real codex renews it (against a stand-in token endpoint)
// for both; the sessions never present a refresh token themselves.
func TestRealCodexRefresh(t *testing.T) {
	bin := realBin(t, "codex")
	b64 := func(v any) string {
		b, _ := json.Marshal(v)
		return strings.TrimRight(base64.URLEncoding.EncodeToString(b), "=")
	}
	jwt := func(valid time.Duration) string {
		return b64(map[string]string{"alg": "none"}) + "." + b64(map[string]any{"email": "t@example.invalid", "exp": time.Now().Add(valid).Unix(),
			"https://api.openai.com/auth": map[string]string{"chatgpt_plan_type": "pro", "chatgpt_account_id": "acc", "chatgpt_user_id": "u"}}) + ".sig"
	}
	var mu sync.Mutex
	var used []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(r.URL.Path, "/oauth/token") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			RefreshToken string `json:"refresh_token"`
		}
		json.Unmarshal(body, &req)
		mu.Lock()
		used = append(used, req.RefreshToken)
		n := len(used)
		mu.Unlock()
		w.Header().Set("content-type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"id_token": jwt(24 * time.Hour), "access_token": jwt(24 * time.Hour), "refresh_token": fmt.Sprintf("refreshed-%d", n)})
	}))
	defer upstream.Close()

	h := newHarness(t, config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}})
	h.shutdown(h.m)
	h.cfg.Agents["codex"] = bin
	h.open()
	testAgentEnv = append(testAgentEnv, "CODEX_REFRESH_TOKEN_URL_OVERRIDE=http://token.test/oauth/token")
	refused := h.routeHTTP(upstream.URL)
	acc, _ := h.accounts.Get(ctx, "codex-a")
	auth := filepath.Join(acc.ConfigDir, "auth.json")
	stale, _ := json.Marshal(map[string]any{"OPENAI_API_KEY": nil, "last_refresh": "2020-01-01T00:00:00Z",
		"tokens": map[string]string{"id_token": jwt(-time.Hour), "access_token": jwt(-time.Hour), "refresh_token": "original", "account_id": "acc"}})
	os.WriteFile(auth, stale, 0o600)

	a := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "say hello"})
	b := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "say hello"})
	deadline := time.Now().Add(40 * time.Second)
	for {
		got, _ := os.ReadFile(auth)
		if strings.Contains(string(got), `"refreshed-`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the refreshed token did not reach the account's auth.json: %s\nA:\n%s\nB:\n%s", got, h.dump(a.ID), h.dump(b.ID))
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = h.m.Interrupt(ctx, a.ID)
	_ = h.m.Interrupt(ctx, b.ID)
	h.waitState(a.ID, core.SessionIdle)
	h.waitState(b.ID, core.SessionIdle)
	final, _ := os.ReadFile(auth)
	if !(Codex{}).valid(final) {
		t.Errorf("the account's auth.json is not a credential file any more: %s", final)
	}
	mu.Lock()
	// Codex renews an expired login when it starts and then once more
	// because it is asked to: one process, each token once.
	if len(used) == 0 || used[0] != "original" || len(slices.Compact(slices.Sorted(slices.Values(used)))) != len(used) || len(used) > 2 {
		t.Errorf("the refresh tokens presented are %v, want each once, by one process", used)
	}
	t.Logf("refresh tokens presented to the token endpoint: %v", used)
	mu.Unlock()
	t.Logf("account auth.json now holds: %s", regexp.MustCompile(`"refresh_token":\s*"[^"]*"`).Find(final))
	t.Logf("other destinations asked for (refused): %v", refused())
	for _, id := range []string{a.ID, b.ID} {
		if h.count(id, core.EventRaw, "Failed to refresh token") != 0 {
			t.Errorf("codex could not write its refreshed token:\n%s", h.dump(id))
		}
		own, _ := os.ReadFile(filepath.Join(h.cfg.SessionsDir(), id, "config", "auth.json"))
		t.Logf("session %s holds: %s", id, regexp.MustCompile(`"refresh_token":\s*"[^"]*"`).Find(own))
	}
	if entries, _ := os.ReadDir(acc.ConfigDir); len(entries) != 2 {
		t.Errorf("more than the login and its backup in the account directory: %d entries", len(entries))
	}
}

// Codex stands in for agent.Codex's credential check.
type Codex struct{}

func (Codex) valid(b []byte) bool {
	var v struct {
		Tokens struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
		} `json:"tokens"`
	}
	return json.Unmarshal(b, &v) == nil && v.Tokens.Access != "" && v.Tokens.Refresh != ""
}
