package fakecli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// ------------------------------------------------------------- antigravity
//
// The lines are shaped after runs of agy 1.5.29 (docs/spikes/agent-clis.md).

type agySink struct {
	f    *fake
	step *int
}

func (s agySink) update(index int, state, stepType string, more obj) {
	u := obj{"conversation_id": s.f.session, "step_index": index, "state": state, "step_type": stepType}
	for k, v := range more {
		u[k] = v
	}
	s.f.emit(obj{"event": "step_update", "step_update": u})
}

func (s agySink) next() int { *s.step++; return *s.step - 1 }

func (s agySink) text(t string) {
	// The real CLI sends deltas and closes the step with a newline.
	i, half := s.next(), len(t)/2
	for _, part := range []string{t[:half], t[half:]} {
		s.update(i, "ACTIVE", "agent_response", obj{"text_delta": part})
	}
	s.update(i, "DONE", "agent_response", obj{"text_delta": "\n", "duration_seconds": 0.3,
		"usage": obj{"input_tokens": 100, "output_tokens": 10, "thinking_tokens": 3, "cache_read_tokens": 0, "total_tokens": 110}})
}

func (s agySink) thinking(string) {} // thoughts are not in the stream

func (s agySink) tool(name string, input obj, output string) {
	i := s.next()
	s.update(i, "ACTIVE", "tool", obj{"tool_name": name, "tool_info": obj{"name": name, "parameters": input}})
	s.update(i, "DONE", "tool", obj{"tool_name": name, "duration_seconds": 0.1, "tool_info": obj{"name": name, "parameters": input, "output": output}})
}

func (f *fake) agyResult(status, response, errText, finished string, turns int) {
	r := obj{"conversation_id": f.session, "status": status, "response": response, "duration_seconds": 0.5, "num_turns": turns,
		"usage": obj{"input_tokens": 100 * turns, "output_tokens": 10 * turns, "thinking_tokens": 3 * turns, "cache_read_tokens": 0, "total_tokens": 110 * turns}}
	if errText != "" {
		r["error"] = errText
	}
	if finished != "" {
		r["finished_reason"] = finished
	}
	f.emit(obj{"event": "result", "result": r})
}

func (f *fake) antigravity() int {
	if len(f.args) >= 1 && f.args[0] == "login" {
		if !f.has("--no-browser") {
			fmt.Fprintln(os.Stderr, "fake agy: the browser login cannot work on a server")
			return 1
		}
		return f.login("antigravity-oauth-token")
	}
	prompt, print := f.flag("--print")
	in, _ := f.flag("--input-format")
	stream := in == "stream-json"
	headless := print || stream
	if !f.has("--dangerously-skip-permissions") {
		fmt.Fprintln(os.Stderr, "fake agy: would deny every tool it cannot ask about")
		return 1
	}
	if id, ok := f.flag("--conversation"); ok {
		if !f.exists(id) {
			f.session = id
			msg := fmt.Sprintf("conversation %q not found", id)
			if headless {
				f.agyResult("ERROR", "", msg, "error", 0)
			}
			fmt.Fprintln(os.Stderr, "error: "+msg)
			return 1
		}
		f.session = id
	} else {
		f.session = newID()
	}
	if !headless {
		return f.interactive()
	}
	if out, _ := f.flag("--output-format"); out != "stream-json" {
		fmt.Fprintln(os.Stderr, "fake agy: only --output-format stream-json is implemented")
		return 1
	}
	if stream {
		// One prompt, then end of input: all the adapter uses this mode for.
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64<<10), 32<<20)
		var msg struct {
			Event   string `json:"event"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if !sc.Scan() || json.Unmarshal(sc.Bytes(), &msg) != nil || msg.Event != "user" {
			f.agyResult("ERROR", "", "invalid stream input", "error", 0)
			return 1
		}
		prompt = msg.Message.Content
	}
	sigint := make(chan os.Signal, 1)
	signal.Notify(sigint, syscall.SIGINT)

	f.emit(obj{"event": "init", "conversation_id": f.session, "init": obj{"cwd": cwd(), "tools": []string{"run_command", "view_file", "write_to_file"}, "permission_mode": "always-proceed"}})
	step := 0
	sink := agySink{f, &step}
	sink.update(sink.next(), "DONE", "user_input", nil)
	res := f.turn(sink, prompt, func() { <-sigint })
	if res == done && f.marker("fake-run-hooks") {
		f.agyStopHooks(sink)
	}
	b, _ := os.ReadFile(f.historyFile(f.session))
	turns := strings.Count(string(b), "\n")
	switch res {
	case done:
		f.agyResult("SUCCESS", "done\n", "", "", turns)
		return 0
	case failed:
		const msg = "agent executor error: generating and executing: Error 400, Message: the fake model failed on request, Status: INVALID_ARGUMENT, Details: []"
		sink.update(sink.next(), "DONE", "error_message", nil)
		f.agyResult("ERROR", "", msg, "error", turns)
		f.agyStderr(msg, "INVALID_ARGUMENT", 400, false)
		return 3
	case loggedOut:
		const msg = "agent executor error: generating and executing: Error 401, Message: Request had invalid authentication credentials., Status: UNAUTHENTICATED, Details: []"
		sink.update(sink.next(), "DONE", "error_message", nil)
		f.agyResult("ERROR", "", msg, "error", turns)
		f.agyStderr(msg, "UNAUTHENTICATED", 401, false)
		return 3
	case limited:
		const msg = "agent executor error: generating and executing: Error 429, Message: You exceeded your current quota, please check your plan and billing details., Status: RESOURCE_EXHAUSTED, Details: [map[@type:type.googleapis.com/google.rpc.RetryInfo retryDelay:5400s]]"
		sink.update(sink.next(), "DONE", "error_message", nil)
		f.agyResult("ERROR", "", msg, "error", turns)
		f.agyStderr(msg, "RESOURCE_EXHAUSTED", 429, true)
		return 3
	case interrupted:
		f.agyResult("ERROR", "", "interrupted", "interrupted", turns)
		fmt.Fprintln(os.Stderr, "error: interrupted")
		return 1
	}
	fmt.Fprintln(os.Stderr, "fake agy: crashing as asked")
	return 3
}

func (f *fake) agyStderr(msg, status string, code int, retryable bool) {
	fmt.Fprintln(os.Stderr, "error: "+msg)
	b, _ := json.Marshal(obj{"short_error": msg, "status": status, "error_code": code, "code_kind": "http", "retryable": retryable, "error_id": newID() + "-1"})
	fmt.Fprintf(os.Stderr, "AGY_ERROR: %s\n", b)
}

// agyStopHooks runs the Stop hooks of every added workspace folder the way
// agy does: in the folder of hooks.json, with the payload on stdin; a
// "continue" decision is given to the agent as a system message and the
// same turn goes on, then the hooks run again with continuationActive.
func (f *fake) agyStopHooks(sink agySink) {
	var commands []struct{ dir, command string }
	for i, a := range f.args {
		if a != "--add-dir" || i+1 >= len(f.args) {
			continue
		}
		dir := filepath.Join(f.args[i+1], ".agents")
		b, err := os.ReadFile(filepath.Join(dir, "hooks.json"))
		if err != nil {
			continue
		}
		var hooks map[string]struct {
			Stop []struct {
				Command string `json:"command"`
			} `json:"Stop"`
		}
		if json.Unmarshal(b, &hooks) != nil {
			continue
		}
		for _, h := range hooks {
			for _, s := range h.Stop {
				commands = append(commands, struct{ dir, command string }{dir, s.Command})
			}
		}
	}
	for round := 0; round < 3; round++ {
		reason := ""
		for _, c := range commands {
			cmd := exec.Command("/bin/sh", "-c", c.command)
			cmd.Dir = c.dir
			in, _ := json.Marshal(obj{"conversationId": f.session, "hookEventName": "Stop", "executionNum": round, "terminationReason": "NO_TOOL_CALL",
				"fullyIdle": true, "continuationActive": round > 0, "cwd": cwd(), "workspacePaths": []string{cwd()}})
			cmd.Stdin = strings.NewReader(string(in))
			out, err := cmd.Output()
			if err != nil {
				continue // hooks fail open
			}
			var d struct {
				Decision string `json:"decision"`
				Reason   string `json:"reason"`
			}
			if json.Unmarshal(out, &d) == nil && d.Decision == "continue" {
				reason = d.Reason
			}
		}
		if reason == "" {
			return
		}
		sink.update(sink.next(), "DONE", "system_message", obj{"duration_seconds": 0})
		f.turn(sink, reason, func() {})
	}
}
