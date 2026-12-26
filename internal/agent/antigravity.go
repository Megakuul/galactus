package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Antigravity drives Google's Antigravity CLI, `agy` (researched against
// 1.5.29; see docs/spikes/agent-clis.md for what was run and what was only
// read). It is where Google serves personal subscriptions (free, AI Pro,
// AI Ultra) since Gemini CLI stopped doing so on 2026-06-18.
//
// One process per turn: `agy --print <prompt> --output-format stream-json`,
// resumed with --conversation <id>. The CLI also has a mode that keeps one
// process for many turns (--input-format stream-json), but there the process
// ends on every interrupt and after every failed turn, right behind the
// result line, and the session manager would write the next message into a
// process that is on its way out. A turn's process starts in well under a
// second, so nothing is gained by it either.
type Antigravity struct{}

func (Antigravity) Kind() core.AgentKind   { return core.AgentAntigravity }
func (Antigravity) LongLived() bool        { return false }
func (Antigravity) NewRef() string         { return "" } // the CLI assigns conversation IDs
func (Antigravity) InterruptInput() []byte { return nil }

func (Antigravity) Input(string) ([]byte, error) {
	return nil, fmt.Errorf("antigravity runs one prompt per process: %w", ErrNotSupported)
}

// EgressHosts: sign-in, the callback page, and the Google APIs the CLI talks
// to (personal accounts are served from daily-cloudcode-pa and aicode, the
// model catalog and settings from cloudcode-pa; all under googleapis.com).
func (Antigravity) EgressHosts() []string {
	return []string{"accounts.google.com", "antigravity.google", "*.googleapis.com"}
}

// Usage: the CLI leaves no quota numbers on disk in a documented form. They
// come from `agy usage --json`, a command of its own, which this interface
// has no way to ask the session manager to run.
func (Antigravity) Usage(Session) (core.Usage, bool) { return core.Usage{}, false }

const (
	agySettingsFile = "antigravity-settings.json"
	// agyHookDir is added to the CLI's workspace (--add-dir) so that the
	// hooks.json in its .agents folder is loaded. Hooks are only read from
	// the project, from the account's ~/.gemini/config, or from a plugin;
	// an extra workspace folder is the one way that touches neither.
	agyHookDir = "antigravity-hooks"
)

func (a Antigravity) Install(s Session) error {
	if s.WorkDir == "" {
		return fmt.Errorf("agent: antigravity install needs WorkDir")
	}
	if err := installHook(s, "continue"); err != nil {
		return err
	}
	// Passed with --settings: applies to the session only and is never
	// saved, so the account's settings.json stays as the user has it.
	settings := map[string]any{
		// The outer sandbox is the boundary; the CLI's own terminal sandbox
		// must not nest inside it. "auto" mode needs that sandbox, so the
		// plain mode is pinned and --dangerously-skip-permissions approves.
		"enableTerminalSandbox": false,
		"agentMode":             "",
		// The interactive UI asks before it works in a folder it has not
		// seen; the working tree is ours.
		"trustedWorkspaces": []string{s.WorkDir},
		// Prompts typed in the terminal are not kept.
		"historySize": 0,
	}
	b, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(s.InstallDir, agySettingsFile), append(b, '\n'), 0o644); err != nil {
		return err
	}
	// The CLI runs hook commands in the folder of hooks.json, the shared
	// script expects the working tree.
	hooks := map[string]any{
		"galactus-memory": map[string]any{
			"Stop": []any{map[string]any{
				"type":    "command",
				"command": "cd " + shellQuote(s.WorkDir) + " && " + stopHookCommand(s, "continue"),
				"timeout": 120, // seconds
			}},
			"PreToolUse": []any{map[string]any{
				"matcher": "write_file|edit_file",
				"hooks": []any{map[string]any{
					"type":    "command",
					"command": editHookCommand(s, core.AgentAntigravity),
					"timeout": 10,
				}},
			}},
		},
	}
	if b, err = json.MarshalIndent(hooks, "", "  "); err != nil {
		return err
	}
	dir := filepath.Join(s.InstallDir, agyHookDir, ".agents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "hooks.json"), append(b, '\n'), 0o644)
}

// hookWorkspace returns the folder to add to the workspace for the Stop
// hook, and whether adding it is safe. The CLI runs the agent's commands in
// the workspace folder that sorts first, so a hook folder that sorts before
// the working tree would move every command of the agent into it. In that
// case the hook is left out and the session manager's own memory check,
// which runs whenever the CLI's hook did not, does the work.
func (Antigravity) hookWorkspace(s Session) (string, bool) {
	if s.InstallDir == "" || s.WorkDir == "" {
		return "", false
	}
	dir := filepath.Join(s.InstallDir, agyHookDir)
	if _, err := os.Stat(filepath.Join(dir, ".agents", "hooks.json")); err != nil {
		return "", false
	}
	if !(filepath.Clean(s.WorkDir) < dir) {
		return "", false
	}
	if s.Sandboxed {
		return dir, true
	}
	// The CLI may compare resolved paths; be right for both spellings.
	work, err1 := filepath.EvalSymlinks(s.WorkDir)
	real, err2 := filepath.EvalSymlinks(dir)
	if err1 != nil || err2 != nil || !(work < real) {
		return "", false
	}
	return dir, true
}

func (Antigravity) env() []string {
	return []string{
		// The binary comes from the Nix store and cannot replace itself.
		"AGY_CLI_DISABLE_AUTO_UPDATE=true",
	}
}

// common are the options every agy invocation of a session gets.
func (a Antigravity) common(s Session) []string {
	args := []string{
		// The session sandbox is the boundary (D3).
		"--dangerously-skip-permissions",
		"--settings", filepath.Join(s.InstallDir, agySettingsFile),
	}
	if dir, ok := a.hookWorkspace(s); ok {
		args = append(args, "--add-dir", dir)
	}
	if s.Model != "" {
		// A slug from `agy models`; an unknown one fails the run instead of
		// silently falling back.
		args = append(args, "--model", s.Model)
	}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	return args
}

// HomeLinks: agy keeps configuration, conversations and credentials in
// $HOME/.gemini and has no variable or flag that moves them (see the spike).
// The session's home gets .gemini as a link into the account's directory, so
// the account is the same in every session while each session keeps a home
// of its own for everything else. agy 1.5.29 was seen to follow the link.
func (Antigravity) HomeLinks(s Session) map[string]string {
	if s.ConfigDir == "" {
		return nil
	}
	return map[string]string{".gemini": filepath.Join(s.ConfigDir, ".gemini")}
}

// SkillsDir: one of the places agy reads skills from, and the only one that
// is the session's own.
func (Antigravity) SkillsDir(s Session) string { return filepath.Join(s.Home, ".agents", "skills") }

// PrivateDirs: agy stores conversations, their transcripts, attachments, an
// index of them and its logs beside the login and the owner's settings.
//
// [RUN] agy 1.6.2 worked with a mount over each of the directories and with
// the index as a link into cache/, resumed with an empty cache, and left
// nothing of a conversation in the account's directory. history.jsonl, the
// prompts typed in the terminal, is from its documentation.
func (Antigravity) PrivateDirs(account string) (string, []string, map[string]string) {
	return filepath.Join(account, ".gemini", "antigravity-cli"),
		[]string{"brain", "cache", "conversations", "crashes", "implicit", "log", "media_cas", "presence"},
		map[string]string{
			"conversation_summaries.db": "cache/conversation_summaries.db",
			"history.jsonl":             "cache/history.jsonl",
		}
}

// PrivateSettings: settings, hooks, MCP servers, plugins and rules are spread
// over $HOME/.gemini. Google's refresh tokens work any number of times, so
// each session renews the login for itself, in its copy.
func (Antigravity) PrivateSettings(account string) (root, login string) {
	return filepath.Join(account, ".gemini"), filepath.Join("antigravity-cli", "antigravity-oauth-token")
}

// The login file is written by agy alone and its layout is not documented. So
// only what cannot be a login is refused: nothing at all, and JSON without any
// text in it.

func (a Antigravity) SeedConfig(account, private string) error {
	base, dirs, links := a.PrivateDirs(account)
	root, login := a.PrivateSettings(account)
	inRoot, err := filepath.Rel(root, base)
	if err != nil {
		return err
	}
	own, _ := a.PrivateSettings(private)
	return copySettings(root, own, login, inRoot, dirs, links)
}

func (a Antigravity) CredentialFile() string {
	root, login := a.PrivateSettings("")
	return filepath.Join(root, login)
}

func (Antigravity) ValidCredential(data []byte) bool {
	if len(bytes.TrimSpace(data)) == 0 || bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	if c := bytes.TrimSpace(data)[0]; c != '{' && c != '[' {
		return true
	}
	var v any
	return json.Unmarshal(data, &v) == nil && findText(v, "") != ""
}

func (Antigravity) ReadCredential(data []byte) Credential {
	var v any
	if json.Unmarshal(data, &v) != nil {
		return Credential{}
	}
	return Credential{Access: findText(v, "access_token"), Refresh: findText(v, "refresh_token")}
}

// findText returns a text that is not empty and is stored under the key, at any
// depth of a decoded JSON value; "" stands for every key.
func findText(v any, key string) string {
	switch v := v.(type) {
	case map[string]any:
		for k, in := range v {
			if s, ok := in.(string); ok && s != "" && (key == "" || k == key) {
				return s
			} else if s := findText(in, key); s != "" {
				return s
			}
		}
	case []any:
		for _, in := range v {
			if s := findText(in, key); s != "" {
				return s
			}
		}
	}
	return ""
}

func (Antigravity) ConversationFiles(ref string) []string {
	if !validUUID(ref) {
		return nil
	}
	db := filepath.Join("conversations", ref+".db")
	return []string{db, db + "-wal", db + "-shm", filepath.Join("brain", ref), filepath.Join("presence", ref+".lock")}
}

// argv is the CLI with its arguments.
func (Antigravity) argv(s Session, args ...string) ([]string, error) {
	if s.ConfigDir == "" {
		return nil, fmt.Errorf("antigravity needs the account's config directory")
	}
	if s.Bin == "" {
		return nil, fmt.Errorf("antigravity: no path of the agy binary")
	}
	return append([]string{s.Bin}, args...), nil
}

func (Antigravity) resumeArgs(s Session) []string {
	if s.Ref == "" {
		return nil
	}
	return []string{"--conversation", s.Ref}
}

func (a Antigravity) Headless(s Session, prompt string) (Command, error) {
	if strings.TrimSpace(prompt) == "" {
		return Command{}, fmt.Errorf("antigravity headless mode needs a prompt")
	}
	cmd := Command{Env: a.env(), CloseStdin: true}
	var args []string
	if len(prompt) <= maxArg {
		// --print takes the next argument as the prompt whatever it looks
		// like. Print mode does not read a prompt from stdin.
		args = []string{"--print", prompt}
	} else {
		// Too long for an argument: the stream input takes the prompt as
		// one line on stdin and ends the session when stdin closes.
		line, err := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"content": prompt}})
		if err != nil {
			return Command{}, err
		}
		args = []string{"--input-format", "stream-json"}
		cmd.Stdin = append(line, '\n')
	}
	args = append(args, "--output-format", "stream-json")
	args = append(args, a.common(s)...)
	args = append(args, a.resumeArgs(s)...)
	argv, err := a.argv(s, args...)
	if err != nil {
		return Command{}, err
	}
	cmd.Argv = argv
	return cmd, nil
}

func (a Antigravity) Attach(s Session) (Command, error) {
	if s.Ref == "" {
		// A conversation started on the terminal gets an ID nobody tells
		// Galactus; later messages would start a second conversation.
		return Command{}, fmt.Errorf("the session has no antigravity conversation yet; send a message first: %w", ErrNotSupported)
	}
	argv, err := a.argv(s, append(a.common(s), a.resumeArgs(s)...)...)
	if err != nil {
		return Command{}, err
	}
	return Command{Argv: argv, Env: a.env()}, nil
}

func (a Antigravity) Login(s Session) (Command, error) {
	// Prints the sign-in URL and reads the authorization code from the
	// terminal instead of opening a browser on the server.
	argv, err := a.argv(s, "login", "--no-browser")
	if err != nil {
		return Command{}, err
	}
	return Command{Argv: argv, Env: a.env()}, nil
}

func (Antigravity) NewParser() Parser { return &agyParser{started: map[string]bool{}} }

type agyParser struct {
	text      strings.Builder // assistant text arrives as deltas
	textStep  string          // the step the collected text belongs to
	sawText   bool            // the turn produced assistant text
	started   map[string]bool // tool steps already reported as tool_use
	turnEnded bool
}

type agyLine struct {
	Event          string     `json:"event"`
	ConversationID string     `json:"conversation_id"`
	Step           *agyStep   `json:"step_update"`
	Result         *agyResult `json:"result"`
}

type agyStep struct {
	ConversationID string `json:"conversation_id"`
	StepIndex      int    `json:"step_index"`
	State          string `json:"state"`
	StepType       string `json:"step_type"`
	ToolName       string `json:"tool_name"`
	TextDelta      string `json:"text_delta"`
	ToolInfo       *struct {
		Name       string          `json:"name"`
		Parameters json.RawMessage `json:"parameters"`
		Output     json.RawMessage `json:"output"`
		Error      json.RawMessage `json:"error"`
	} `json:"tool_info"`
	SubagentInfo json.RawMessage `json:"subagent_info"`
}

type agyResult struct {
	Status         string          `json:"status"`
	Response       string          `json:"response"`
	Error          string          `json:"error"`
	FinishedReason string          `json:"finished_reason"`
	Usage          json.RawMessage `json:"usage"`
	DeniedActions  []struct {
		Action      string `json:"action"`
		DisplayName string `json:"display_name"`
	} `json:"denied_actions"`
}

// flush emits the assistant text collected so far as one event. The CLI
// ends every response with a newline of its own.
func (p *agyParser) flush(evs []core.Event) []core.Event {
	text := strings.TrimRight(p.text.String(), "\n")
	p.text.Reset()
	p.textStep = ""
	if text == "" {
		return evs
	}
	p.sawText = true
	return append(evs, event(core.EventAssistant, textData{text}))
}

func (p *agyParser) Line(line []byte) Output {
	var l agyLine
	if err := json.Unmarshal(line, &l); err != nil || l.Event == "" {
		return Output{} // plain text; kept as raw by the caller
	}
	var out Output
	switch l.Event {
	case "init":
		// Only here: step updates of subagents carry their own IDs.
		out.Ref = l.ConversationID
	case "step_update":
		if l.Step != nil {
			out.Events = p.step(*l.Step)
			if l.Step.StepType == "agent_response" && l.Step.State == "ACTIVE" && l.Step.TextDelta != "" {
				// Shown live; the joined message follows when the step is done.
				out.Deltas = []Delta{{Text: l.Step.TextDelta}}
			}
		}
	case "result":
		if l.Result == nil {
			break
		}
		out.Events = p.flush(nil)
		out.Events, out.Turn = p.result(*l.Result, out.Events)
		p.turnEnded = true
	}
	// command_result (the CLI's own answer to a slash command) and whatever
	// comes next are kept raw; the result line carries their text.
	return out
}

func (p *agyParser) step(st agyStep) []core.Event {
	key := st.ConversationID + "/" + strconv.Itoa(st.StepIndex)
	if st.StepType == "agent_response" {
		var evs []core.Event
		if p.textStep != "" && p.textStep != key {
			evs = p.flush(evs)
		}
		p.textStep = key
		p.text.WriteString(st.TextDelta)
		if st.State != "ACTIVE" {
			evs = p.flush(evs)
		}
		return evs
	}
	evs := p.flush(nil)
	switch st.StepType {
	case "user_input":
		// A new turn; only a stream-input session has more than one.
		p.sawText, p.turnEnded = false, false
	case "tool":
		id := "step-" + strconv.Itoa(st.StepIndex)
		name, input := st.ToolName, json.RawMessage(nil)
		var output, toolErr json.RawMessage
		if st.ToolInfo != nil {
			name = firstNonEmpty(name, st.ToolInfo.Name)
			input, output, toolErr = st.ToolInfo.Parameters, st.ToolInfo.Output, st.ToolInfo.Error
		}
		if len(input) == 0 {
			input = st.SubagentInfo // steps that start subagents have this instead
		}
		if !p.started[key] {
			p.started[key] = true
			evs = append(evs, event(core.EventToolUse, toolUseData{ID: id, Name: name, Input: rawOrNull(input)}))
		}
		if st.State != "ACTIVE" {
			delete(p.started, key)
			failed := st.State == "ERROR" || len(toolErr) > 0
			if len(output) == 0 {
				output = toolErr
			}
			evs = append(evs, event(core.EventToolResult, toolResultData{ID: id, Output: rawOrNull(output), IsError: failed}))
		}
	}
	// system_message, error_message, checkpoint and unknown step types say
	// nothing the result line does not.
	return evs
}

func (p *agyParser) result(r agyResult, evs []core.Event) ([]core.Event, *TurnEnd) {
	if len(r.Usage) > 0 {
		evs = append(evs, core.Event{Kind: core.EventUsage, Data: r.Usage})
	}
	switch {
	case r.Status == "SUCCESS":
		if !p.sawText && strings.TrimSpace(r.Response) != "" {
			// A slash command the CLI answered itself: no steps, only this.
			evs = append(evs, event(core.EventAssistant, textData{strings.TrimRight(r.Response, "\n")}))
		}
		if len(r.DeniedActions) > 0 {
			var names []string
			for _, d := range r.DeniedActions {
				names = append(names, firstNonEmpty(d.DisplayName, d.Action))
			}
			evs = append(evs, event(core.EventError, map[string]any{
				"message": "antigravity denied actions it could not ask about: " + strings.Join(names, ", "),
				"warning": true,
			}))
		}
		return evs, &TurnEnd{}
	case r.Status == "CANCELED" || r.Status == "INTERRUPTED" || r.FinishedReason == "interrupted" || r.Error == "interrupted":
		return evs, &TurnEnd{Interrupted: true, Message: "interrupted"}
	}
	msg := agyFailure(firstNonEmpty(r.Error, "antigravity reported status "+r.Status))
	evs = append(evs, event(core.EventError, errorData{msg}))
	limit := agyLimit(msg)
	if limit == nil && agyNotLoggedIn(msg) {
		return evs, loginFailed(msg)
	}
	return evs, &TurnEnd{Failed: true, Message: msg, Limit: limit, NoRetry: agyNoRetry(msg), Refusal: agyRefusal(msg)}
}

// agyRefusal: seen with 1.6.2 against an API that blocks the prompt, with
// "PROHIBITED_CONTENT" or nothing after it. Neither says what it was about.
func agyRefusal(msg string) string {
	if strings.Contains(msg, "blocked by content safety filters") {
		return RefusalUnnamed
	}
	return ""
}

// agyError is the line the CLI prints on stderr when a turn ends on a model
// or agent error: `AGY_ERROR: {...}`.
type agyError struct {
	ShortError string `json:"short_error"`
	Status     string `json:"status"`
	ErrorCode  int    `json:"error_code"`
}

func agyStderrError(stderr string) (agyError, bool) {
	const mark = "AGY_ERROR: "
	i := strings.LastIndex(stderr, mark)
	if i < 0 {
		return agyError{}, false
	}
	rest := stderr[i+len(mark):]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[:nl]
	}
	var e agyError
	if json.Unmarshal([]byte(rest), &e) != nil {
		return agyError{}, false
	}
	return e, true
}

func (p *agyParser) Exit(code int, stderr string, interrupted bool) Output {
	out := Output{Events: p.flush(nil)}
	if p.turnEnded {
		return out
	}
	if interrupted {
		out.Turn = &TurnEnd{Interrupted: true, Message: "interrupted"}
		return out
	}
	structured, ok := agyStderrError(stderr)
	msg := firstNonEmpty(structured.ShortError, lastLines(stderr, 5), fmt.Sprintf("agy exited with status %d without reporting a result", code))
	if code == 0 && !ok {
		msg = "agy exited without reporting a result"
	}
	msg = agyFailure(msg)
	limit := agyLimit(msg + "\n" + stderr)
	if limit == nil && (structured.Status == "RESOURCE_EXHAUSTED" || structured.ErrorCode == 429) {
		limit = &Limit{Message: firstLine(msg)}
	}
	if limit == nil && (agyNotLoggedIn(msg) || structured.Status == "UNAUTHENTICATED" || structured.ErrorCode == 401) {
		out.Turn = loginFailed(agyLoginText(msg))
		return out
	}
	// Status 2 is the CLI refusing its input or a command.
	out.Turn = &TurnEnd{Failed: true, Message: msg, Limit: limit, NoRetry: code == 2 || agyNoRetry(msg), Refusal: agyRefusal(msg)}
	return out
}

// Seen: all but the last two, which are what Google's APIs answer to a token
// that expired or was revoked.
var agyAuthRe = regexp.MustCompile(`(?i)authentication required|authentication failed or timed out|not signed in|please sign in|\binvalid_grant\b|\bstatus: UNAUTHENTICATED\b`)

// agyFailure makes the one failure the user has to act on recognizable. A
// headless run without credentials waits a minute for a sign-in nobody can
// give it and then says only "authentication failed or timed out".
func agyFailure(msg string) string {
	if agyAuthRe.MatchString(msg) {
		return agyLoginText(msg)
	}
	return msg
}

const agyNoLogin = "antigravity is not logged in for this account"

func agyLoginText(msg string) string {
	if strings.HasPrefix(msg, agyNoLogin) {
		return msg
	}
	return agyNoLogin + ": " + msg
}

func agyNotLoggedIn(msg string) bool { return strings.HasPrefix(msg, agyNoLogin) }

// agyNoRetry: failures that the same command would only repeat.
var agyNoRetryRe = regexp.MustCompile(`(?i)conversation "[^"]*" not found|invalid model selection`)

func agyNoRetry(msg string) bool { return agyNoRetryRe.MatchString(msg) }

// The quota conditions, as far as they are known. Observed: the API's own
// "Error 429 ... Status: RESOURCE_EXHAUSTED ... retryDelay:7200s" passed
// through by the CLI. From the binary's strings only: the messages a
// subscription gets ("You've reached your quota limit. Resets %s.", "You
// have exhausted your quota on this model.") and the two balances that end
// a turn at once.
var agyLimitRe = regexp.MustCompile(`(?i)RESOURCE_EXHAUSTED|QUOTA_EXCEEDED|QUOTA_EXHAUSTED|reached your quota limit|exhausted your quota|exceeded your current quota|AI credits balance is too low|prepaid balance is insufficient|\bError 429\b`)
var agyRetryDelayRe = regexp.MustCompile(`retryDelay"?:\s*"?([0-9.]+)s`)
var agyResetsRe = regexp.MustCompile(`(?i)\bresets? (?:in |at |on )?([^.\n]*[0-9][^.\n]*)`)
var agyCountdownRe = regexp.MustCompile(`^(?:(\d+)d)?\s*(?:(\d+)h)?\s*(?:(\d+)m)?\s*(?:(\d+)s)?$`)

func agyLimit(msg string) *Limit {
	if !agyLimitRe.MatchString(msg) {
		return nil
	}
	l := &Limit{Message: strings.TrimSpace(firstLine(msg))}
	if m := agyRetryDelayRe.FindStringSubmatch(msg); m != nil {
		if secs, err := strconv.ParseFloat(m[1], 64); err == nil && secs > 0 {
			l.Until = now().Add(time.Duration(secs * float64(time.Second)))
		}
	} else if m := agyResetsRe.FindStringSubmatch(msg); m != nil {
		l.Until = agyResetTime(strings.TrimSpace(m[1]), now())
	}
	return l
}

// agyResetTime reads when a quota resets: a countdown as the CLI's /usage
// prints it ("3d 3h 59m") or a timestamp. Zero if it is neither; the format
// in a real limit message has not been seen.
func agyResetTime(s string, ref time.Time) time.Time {
	if m := agyCountdownRe.FindStringSubmatch(s); m != nil && s != "" {
		var d time.Duration
		for i, unit := range []time.Duration{24 * time.Hour, time.Hour, time.Minute, time.Second} {
			if n, err := strconv.Atoi(m[i+1]); err == nil {
				d += time.Duration(n) * unit
			}
		}
		if d > 0 {
			return ref.Add(d)
		}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}
