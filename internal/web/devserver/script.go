package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// A script is a recorded conversation. The same script can be loaded into a
// session as history (timestamps spread backwards from an end time) or played
// in real time (deltas streamed, jobs moving through their phases), so the
// canned and the live sessions cannot drift apart in shape.
//
// The builder produces the normalized events of internal/agent: the shapes
// follow internal/agent/testdata/*/*.golden.
type script struct {
	flavor core.AgentKind
	tag    string // distinguishes tool IDs of different scripts
	steps  []step
	n      int
	parent string        // parent_tool_use_id for sub-agent events
	wait   time.Duration // explicit gap for the next step
	waited bool
}

type step struct {
	kind core.EventKind // empty: no event, only the gap and the hook
	data obj
	// gap is the time before the step.
	gap time.Duration
	// hook changes the world when the step happens (a job starts, a pull
	// request is recorded). It runs with the lock held; at is the step's time.
	hook func(s *server, sid string, at time.Time)
}

func newScript(flavor core.AgentKind, tag string) *script {
	return &script{flavor: flavor, tag: tag}
}

var defaultGap = map[core.EventKind]time.Duration{
	core.EventUser: 0, core.EventThinking: 1500 * time.Millisecond, core.EventAssistant: 2 * time.Second,
	core.EventToolUse: 900 * time.Millisecond, core.EventToolResult: 1400 * time.Millisecond,
	core.EventState: 150 * time.Millisecond, core.EventUsage: 100 * time.Millisecond,
	core.EventError: 600 * time.Millisecond, core.EventRaw: 50 * time.Millisecond,
}

func (b *script) add(kind core.EventKind, data obj) {
	gap := defaultGap[kind]
	if b.waited {
		gap, b.wait, b.waited = b.wait, 0, false
	}
	if b.parent != "" && data != nil {
		data["parent_tool_use_id"] = b.parent
	}
	b.steps = append(b.steps, step{kind: kind, data: data, gap: gap})
}

// Wait sets the time before the next step, e.g. how long a command ran.
func (b *script) Wait(d time.Duration) *script {
	b.wait, b.waited = d, true
	return b
}

// Hook attaches a side effect to the step added last.
func (b *script) Hook(f func(s *server, sid string, at time.Time)) {
	b.steps[len(b.steps)-1].hook = f
}

// Pause is a step without an event.
func (b *script) Pause(d time.Duration, f func(s *server, sid string, at time.Time)) {
	b.steps = append(b.steps, step{gap: d, hook: f})
	b.wait, b.waited = 0, false
}

func (b *script) User(text string)      { b.add(core.EventUser, obj{"text": text}) }
func (b *script) Synthetic(text string) { b.add(core.EventUser, obj{"synthetic": true, "text": text}) }
func (b *script) Think(text string)     { b.add(core.EventThinking, obj{"text": text}) }
func (b *script) Say(text string)       { b.add(core.EventAssistant, obj{"text": text}) }
func (b *script) Raw(v obj)             { b.add(core.EventRaw, v) }
func (b *script) Err(msg string)        { b.add(core.EventError, obj{"message": msg}) }
func (b *script) Warn(msg string)       { b.add(core.EventError, obj{"message": msg, "warning": true}) }
func (b *script) Usage(v obj)           { b.add(core.EventUsage, v) }

func (b *script) State(st core.SessionState, detail string) {
	b.add(core.EventState, obj{"state": string(st), "detail": detail})
}

// Note is a state event that does not change the state: what internal/session
// records about queued messages, attached files and terminals.
func (b *script) Note(st core.SessionState, detail string, extra obj) {
	b.add(core.EventState, stateData(st, detail, time.Time{}, extra))
}

// Turn starts a user turn. Codex numbers its items from zero in every turn
// (one process per turn), so the same item_N recurs within a session.
func (b *script) Turn(text string) {
	if b.flavor == core.AgentCodex {
		b.n = 0
	}
	b.User(text)
	b.State(core.SessionRunning, "")
}

func (b *script) nextID(name string) string {
	b.n++
	switch b.flavor {
	case core.AgentCodex:
		return fmt.Sprintf("item_%d", b.n)
	case core.AgentGemini, core.AgentAntigravity:
		return fmt.Sprintf("%s-%d-%d", name, 1797881387300+int64(b.n)*1000+int64(len(b.tag))*7919, b.n-1)
	}
	const alpha = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz123456789"
	sum := sha256.Sum256(fmt.Appendf(nil, "%s/%d", b.tag, b.n))
	id := []byte("toolu_01")
	for _, c := range sum[:22] {
		id = append(id, alpha[int(c)%len(alpha)])
	}
	return string(id)
}

// Use emits a tool_use and returns its ID for the matching Result.
func (b *script) Use(name string, input any) string {
	id := b.nextID(name)
	b.UseID(id, name, input)
	return id
}

// UseID emits a tool_use with a given ID (Codex repeats its todo_list item).
func (b *script) UseID(id, name string, input any) {
	b.add(core.EventToolUse, obj{"id": id, "name": name, "input": input})
}

func (b *script) Result(id string, output any) {
	b.add(core.EventToolResult, obj{"id": id, "output": output, "is_error": false})
}

func (b *script) Fail(id string, output any) {
	b.add(core.EventToolResult, obj{"id": id, "output": output, "is_error": true})
}

// Call is a tool use with its result.
func (b *script) Call(name string, input, output any) string {
	id := b.Use(name, input)
	b.Result(id, output)
	return id
}

// Sub emits the events added by f as those of the sub-agent started by the
// tool use parent.
func (b *script) Sub(parent string, f func()) {
	old := b.parent
	b.parent = parent
	f()
	b.parent = old
}

// Shell emits the agent's shell tool in its own shape and returns the ID.
func (b *script) Shell(command, description string) string {
	switch b.flavor {
	case core.AgentCodex:
		return b.Use("command_execution", obj{"command": "bash -lc " + shellQuote(command)})
	case core.AgentGemini, core.AgentAntigravity:
		return b.Use("run_shell_command", obj{"command": command})
	}
	in := obj{"command": command}
	if description != "" {
		in["description"] = description
	}
	return b.Use("Bash", in)
}

// Sh is a shell command with its output.
func (b *script) Sh(command, description, output string) string {
	id := b.Shell(command, description)
	b.Result(id, output)
	return id
}

// ShFail is a shell command that exits non-zero.
func (b *script) ShFail(command, description, output string) string {
	id := b.Shell(command, description)
	b.Fail(id, output)
	return id
}

func shellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"$&|;<>()*?[]#~`\\!{}=") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// claudeText is the content-block form of a Claude tool result.
func claudeText(text string) []obj { return []obj{{"type": "text", "text": text}} }

// ------------------------------------------------------------ galactus run

// runSpec is one `galactus run` inside the agent's shell tool, together with
// the job it creates on a node.
type runSpec struct {
	jobID   string // empty: a new ID each time the script runs
	command string // the whole shell command line
	desc    string
	argv    []string // the job's command
	node    string   // node ID; the node's name is the same
	output  string   // what the command prints on the node
	exit    int
	wall    time.Duration
	detach  bool
}

// Run emits the tool use, moves the job through its phases while the tool is
// "running", and emits the result with the CLI's progress lines around the
// job's output, as cmd/galactus/run.go prints them.
func (b *script) Run(r runSpec) string {
	// The ID is fixed when the script is built: live scripts are built anew
	// for every turn, so each run still gets its own job.
	jid := r.jobID
	if jid == "" {
		jid = core.NewID()
	}
	id := b.Shell(r.command, r.desc)
	b.Hook(func(s *server, sid string, at time.Time) {
		project := ""
		if ss := s.sess[sid]; ss != nil {
			project = ss.ProjectID
		}
		s.putJob(&core.Job{ID: jid, NodeID: r.node, ProjectID: project, SessionID: sid, Argv: r.argv,
			State: core.JobQueued, CreatedAt: at.UTC(), Detach: r.detach})
		s.turnJobs[sid] = append(s.turnJobs[sid], jid)
	})
	b.Pause(400*time.Millisecond, func(s *server, _ string, _ time.Time) { s.jobPhase(jid, core.JobSyncing) })
	b.Pause(900*time.Millisecond, func(s *server, _ string, _ time.Time) { s.jobPhase(jid, core.JobPreparing) })
	b.Pause(1100*time.Millisecond, func(s *server, _ string, _ time.Time) { s.jobPhase(jid, core.JobRunning) })

	progress := fmt.Sprintf("galactus: syncing working tree to %s\ngalactus: preparing toolchain on %s\ngalactus: running on %s\n", r.node, r.node, r.node)
	if r.detach {
		// A detached job keeps running: the CLI returns as soon as it runs.
		b.Pause(300*time.Millisecond, func(s *server, _ string, _ time.Time) { s.logAppend(jid, r.output) })
		b.Wait(200 * time.Millisecond)
		b.Result(id, progress+jid+"\n"+
			fmt.Sprintf("galactus: job %s keeps running on %s; output: galactus logs %s -f; stop: galactus cancel %s\n", jid, r.node, jid, jid))
		return id
	}

	// The output arrives in a few pieces so a log follower sees it grow.
	lines := strings.SplitAfter(r.output, "\n")
	const pieces = 6
	per := (len(lines) + pieces - 1) / pieces
	if per < 1 {
		per = 1
	}
	chunks := 0
	for i := 0; i < len(lines); i += per {
		chunks++
	}
	for i := 0; i < len(lines); i += per {
		chunk := strings.Join(lines[i:min(i+per, len(lines))], "")
		b.Pause(r.wall/time.Duration(chunks), func(s *server, _ string, _ time.Time) { s.logAppend(jid, chunk) })
	}
	out := progress + r.output
	if r.exit != 0 {
		out += fmt.Sprintf("galactus: exit code %d on %s after %s\n", r.exit, r.node, r.wall.Round(100*time.Millisecond))
	}
	b.Wait(200 * time.Millisecond)
	if r.exit != 0 {
		b.Fail(id, out)
	} else {
		b.Result(id, out)
	}
	b.Hook(func(s *server, _ string, at time.Time) {
		s.endJob(jid, core.JobDone, &proto.JobExit{ExitCode: r.exit, WallSeconds: r.wall.Seconds(),
			CPUSeconds: r.wall.Seconds() * 6.4, PeakMemoryBytes: 1380 << 20}, at)
	})
	return id
}

// ------------------------------------------------------------------ replay

// load writes a script into a session as history ending at end: locked.
func (s *server) load(sid string, sc *script, end time.Time) {
	var total time.Duration
	for _, st := range sc.steps {
		total += st.gap
	}
	t := end.Add(-total)
	for _, st := range sc.steps {
		t = t.Add(st.gap)
		if st.kind != "" {
			s.appendEventAt(sid, st.kind, st.data, t)
		}
		if st.hook != nil {
			st.hook(s, sid, t)
		}
	}
}

// play runs a script in real time and reports whether it reached the end.
func (s *server) play(ctx context.Context, sid string, steps []step) bool {
	for _, st := range steps {
		if !s.sleep(ctx, st.gap) {
			return false
		}
		if st.kind == core.EventAssistant || st.kind == core.EventThinking {
			// Deltas carry no parent, so a sub-agent's text is not streamed:
			// the UI would show it as the main agent writing.
			if _, sub := st.data["parent_tool_use_id"]; !sub {
				if !s.stream(ctx, sid, st.data["text"].(string), st.kind == core.EventThinking) {
					return false
				}
			}
		}
		s.mu.Lock()
		if ctx.Err() != nil || s.sess[sid] == nil {
			s.mu.Unlock()
			return false
		}
		if st.kind != "" {
			s.appendEvent(sid, st.kind, st.data)
		}
		if st.hook != nil {
			st.hook(s, sid, time.Now())
		}
		s.mu.Unlock()
	}
	return true
}

// stream publishes the text as session.delta pieces, the way a CLI with
// partial messages writes it. The complete event follows from play.
func (s *server) stream(ctx context.Context, sid, text string, thinking bool) bool {
	runes := []rune(text)
	for i := 0; i < len(runes); {
		s.mu.Lock()
		n := 2 + s.rng.IntN(4)
		pause := time.Duration(20+s.rng.IntN(41)) * time.Millisecond
		if thinking {
			n = 4 + s.rng.IntN(9)
			pause = time.Duration(30+s.rng.IntN(51)) * time.Millisecond
		}
		piece := string(runes[i:min(i+n, len(runes))])
		i += n
		if ctx.Err() != nil {
			s.mu.Unlock()
			return false
		}
		s.publish(topicSessionDelta, core.Event{SessionID: sid, Time: time.Now().UTC(), Kind: core.EventDelta,
			Data: mustJSON(obj{"text": piece, "thinking": thinking})})
		s.mu.Unlock()
		if !s.sleep(ctx, pause) {
			return false
		}
	}
	return true
}

// replyScript answers a user message in any session: a short turn in the
// shapes of the session's agent that quotes the prompt and runs a few tools.
func (s *server) replyScript(agent core.AgentKind, prompt string) *script {
	s.gen++
	b := newScript(agent, fmt.Sprintf("reply-%d", s.gen))
	quote := "> " + strings.ReplaceAll(firstLine(prompt), "\n", " ")
	switch agent {
	case core.AgentCodex:
		b.n = 0
		b.Think("**Reading the request**\n\nThe user wants: " + firstLine(prompt) + ". I should look at the working tree before answering.")
		b.Say("On it.\n\n" + quote + "\n\nI'll check the working tree first.")
		b.Wait(1200*time.Millisecond).Sh("git status --short", "", " M internal/sched/queue.go\n?? internal/sched/queue_test.go\n")
		id := b.Use("file_change", obj{"changes": []obj{{"path": "/work/internal/sched/queue.go", "kind": "update"}}})
		b.Result(id, "completed")
		b.Wait(2500*time.Millisecond).Sh("go test ./internal/sched/...", "", "ok  \tgithub.com/megakuul/galactus/internal/sched\t0.412s\n")
		b.Say("Done. This is the devserver's scripted reply, so nothing was really changed:\n\n- looked at `git status`\n- touched `internal/sched/queue.go`\n- the package tests pass\n\n```bash\ngo test ./internal/sched/...\n```")
		b.Usage(obj{"input_tokens": 18422, "cached_input_tokens": 16384, "cache_write_input_tokens": 0, "output_tokens": 311, "reasoning_output_tokens": 64})
	case core.AgentGemini, core.AgentAntigravity:
		b.Say("Understood.\n\n" + quote + "\n\nLet me look at the files involved.")
		b.Call("read_file", obj{"file_path": "/work/src/bvh.cpp", "offset": 0, "limit": 40}, "#include \"bvh.hpp\"\n\nnamespace pt {\n\nBVH::BVH(std::span<const Triangle> tris) { build(tris); }\n")
		b.Wait(3*time.Second).Sh("cmake --build build -j 16 2>&1 | tail -n 3", "", "[ 96%] Building CXX object CMakeFiles/pathtracer.dir/src/bvh.cpp.o\n[100%] Linking CXX executable pathtracer\n[100%] Built target pathtracer\n")
		b.Say("That builds. This is the devserver's scripted reply; say what to do next:\n\n1. run the render tests on `atlas`\n2. open a pull request\n3. something else")
		b.Usage(obj{"total_tokens": 2210, "input_tokens": 1984, "output_tokens": 226, "cached": 0, "input": 1984, "duration_ms": 9120, "tool_calls": 2,
			"models": obj{"gemini-3.1-pro-preview": obj{"total_tokens": 2210, "input_tokens": 1984, "output_tokens": 226, "cached": 0, "input": 1984}}})
	default:
		b.Think("The user says: " + firstLine(prompt) + "\n\nI should find where this touches the code before changing anything. A quick search, then read the most relevant file.")
		b.Say("Got it.\n\n" + quote + "\n\nI'll find the relevant code first.")
		b.Call("Grep", obj{"pattern": "func \\(s \\*Server\\)", "path": "internal", "glob": "*.go", "output_mode": "content", "-n": true},
			"internal/api/routes.go:175:func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {\ninternal/api/routes.go:184:func (s *Server) sessionEvents(w http.ResponseWriter, r *http.Request) {\ninternal/api/server.go:61:func (s *Server) Handler() http.Handler {")
		b.Call("Read", obj{"file_path": "/work/internal/api/routes.go", "offset": 170, "limit": 12},
			"   170→\n   171→// getSession returns one session.\n   172→//\n   173→// The UI polls it only after a reconnect; live changes arrive over\n   174→// the event stream.\n   175→func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {\n   176→\tsess, err := s.deps.Sessions.Get(r.Context(), r.PathValue(\"id\"))\n   177→\tif err != nil {\n   178→\t\ts.writeErr(w, r, err)\n   179→\t\treturn\n   180→\t}\n   181→\twriteJSON(w, http.StatusOK, sess)")
		id := b.Shell("go vet ./internal/api/... && go test ./internal/api/... 2>&1 | tail -n 4", "Vet and test the API package")
		b.Wait(3500*time.Millisecond).Result(id, "ok  \tgithub.com/megakuul/galactus/internal/api\t1.204s\n")
		b.Say("Here is what I found. This is the devserver's **scripted reply**, so nothing was really changed.\n\n- the handlers live in `internal/api/routes.go`\n- `go vet` is clean and the package tests pass\n\n```go\nfunc (s *Server) getSession(w http.ResponseWriter, r *http.Request) {\n\tsess, err := s.deps.Sessions.Get(r.Context(), r.PathValue(\"id\"))\n\t// ...\n}\n```\n\nTell me what to do next.")
		b.Usage(claudeResultUsage(14200, 6, 0.0412, 2140, 388))
	}
	return b
}

// claudeRateUsage is the usage event Claude Code's rate_limit_event becomes.
func claudeRateUsage(window, weekly float64, resets time.Time) obj {
	status := "allowed"
	if window >= 1 {
		status = "rejected"
	} else if window > 0.8 {
		status = "allowed_warning"
	}
	return obj{"status": status, "resetsAt": resets.Unix(), "rateLimitType": "five_hour", "isUsingOverage": false,
		"unifiedWindows": obj{
			"five_hour": obj{"utilization": window, "resetsAt": resets.Unix(), "status": status},
			"seven_day": obj{"utilization": weekly, "resetsAt": resets.Add(71 * time.Hour).Unix(), "status": "allowed"},
		}}
}

// claudeResultUsage is the usage event Claude Code's result line becomes.
func claudeResultUsage(durationMS, turns int, cost float64, in, out int) obj {
	return obj{"duration_ms": durationMS, "num_turns": turns, "total_cost_usd": cost,
		"usage": obj{"input_tokens": in, "cache_creation_input_tokens": in * 3, "cache_read_input_tokens": in * 41,
			"output_tokens": out, "output_tokens_details": obj{"thinking_tokens": out / 5},
			"server_tool_use": obj{"web_search_requests": 0, "web_fetch_requests": 0}, "service_tier": "standard"}}
}
