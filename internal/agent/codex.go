package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentfile"
	"github.com/megakuul/galactus/internal/core"
)

// Codex drives the OpenAI Codex CLI (researched against 0.166.0, command
// line re-checked against 0.177.4).
//
// `codex exec --json` runs one turn per process; a follow-up is a new
// process on `codex exec resume <thread id>`. The long-lived alternative,
// `codex app-server`, is labelled experimental by the CLI and would have
// Galactus answer the CLI's approval requests itself, so it is not used.
type Codex struct{}

func (Codex) Kind() core.AgentKind   { return core.AgentCodex }
func (Codex) LongLived() bool        { return false }
func (Codex) NewRef() string         { return "" } // the CLI assigns thread IDs
func (Codex) InterruptInput() []byte { return nil }

func (Codex) Input(string) ([]byte, error) {
	return nil, fmt.Errorf("codex exec takes one prompt per process: %w", ErrNotSupported)
}

func (Codex) Install(s Session) error { return installHook(s, "block") }

// The session's private CODEX_HOME gets the owner's config.toml, AGENTS.md,
// prompts, skills, rules and hooks. Threads (sessions/), history and the
// CLI's databases are the session's own.
func (Codex) SeedConfig(account, private string) error {
	return seedConfig(account, private, "config.toml", "AGENTS.md", "prompts", "skills", "rules", "hooks.json")
}

func (Codex) CredentialFile() string { return "auth.json" }

func (Codex) ReadCredential(data []byte) Credential {
	var v struct {
		Tokens struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
		} `json:"tokens"`
	}
	if json.Unmarshal(data, &v) != nil {
		return Credential{}
	}
	c := Credential{Access: v.Tokens.Access, Refresh: v.Tokens.Refresh}
	// The expiry is in the access token, a JWT; nobody checks its signature
	// here, codex goes by the same field.
	if parts := strings.Split(c.Access, "."); len(parts) == 3 {
		var claims struct {
			Exp int64 `json:"exp"`
		}
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
		if err == nil && json.Unmarshal(b, &claims) == nil && claims.Exp > 0 {
			c.Expires = time.Unix(claims.Exp, 0)
		}
	}
	return c
}

// SessionCredential: codex needs the field but takes it empty, and then
// works until the access token expires (seen with 0.179.0). last_refresh is
// set to now for versions that renew by its age.
func (Codex) SessionCredential(account, _ []byte) []byte {
	data := setIn(account, "tokens", "refresh_token", "")
	all := jsonObject(data)
	if _, ok := all["last_refresh"]; !ok {
		return data
	}
	all["last_refresh"], _ = json.Marshal(time.Now().UTC().Format(time.RFC3339))
	b, _ := json.Marshal(all)
	return b
}

// DueCredential: codex is asked to renew (usageprobe.RenewerFor); the file
// has no say in it.
func (Codex) DueCredential(data []byte) []byte { return data }

// ValidCredential: auth.json of a ChatGPT login. Codex replaces the file
// (write to a temporary file, rename) when it refreshes, which is why the
// file cannot simply be bound into the sandbox: the rename fails on a mount
// point and every attempt spends the refresh token (seen with 0.177.4).
func (Codex) ValidCredential(data []byte) bool {
	return jsonHasStrings(data, []string{"tokens"}, "access_token", "refresh_token") || jsonHasStrings(data, nil, "OPENAI_API_KEY")
}

// UserInstructions: the text is passed as the developer_instructions
// configuration value, which codex sends as a developer message ahead of
// the conversation. AGENTS.md of the account and the project load as always.
func (Codex) UserInstructions() bool { return true }

func (Codex) EgressHosts() []string {
	return []string{"chatgpt.com", "*.chatgpt.com", "auth.openai.com", "api.openai.com", "*.openai.com", "*.oaiusercontent.com"}
}

func (Codex) env(s Session) []string {
	return []string{"CODEX_HOME=" + s.ConfigDir}
}

// codexPrivacy turns off what Codex sends beside the model requests: usage
// analytics (with the metrics exporter that follows them) and /feedback,
// whose conversations may be trained on even when the account opted out.
// Training itself is a setting of the ChatGPT account (D59). It also keeps
// no history of prompts (history.jsonl); the rollout files, which resuming
// needs, are in the session's private directory and go with it.
var codexPrivacy = []string{"-c", "analytics.enabled=false", "-c", "feedback.enabled=false", "-c", `history.persistence="none"`}

// common are the options every codex process of a session's own thread gets.
func (c Codex) common(s Session) []string {
	// A TOML inline table; JSON string syntax is valid TOML for the command.
	stop, _ := json.Marshal(stopHookCommand(s, "block"))
	edit, _ := json.Marshal(editHookCommand(s, core.AgentCodex))
	return append(c.options(s),
		// Hooks from the command line count as untrusted and are skipped
		// silently without this.
		"--dangerously-bypass-hook-trust",
		"-c", "hooks.Stop=[{hooks=[{type=\"command\",command="+string(stop)+",timeout=120}]}]",
		"-c", "hooks.PreToolUse=[{matcher=\"^apply_patch$\",hooks=[{type=\"command\",command="+string(edit)+",timeout=10}]}]")
}

// options are what every codex process gets.
func (Codex) options(s Session) []string {
	argv := []string{
		// The outer sandbox is the boundary. Codex's own bubblewrap sandbox
		// works nested, but would stop the agent from using the network and
		// the agent socket; this flag is documented as "intended solely for
		// running in environments that are externally sandboxed".
		"--dangerously-bypass-approvals-and-sandbox",
		"-c", "check_for_update_on_startup=false",
	}
	argv = append(argv, codexPrivacy...)
	if s.Model != "" {
		argv = append(argv, "-m", s.Model)
	}
	if s.Effort != "" {
		// There is no flag; the CLI's own help names this key for it.
		argv = append(argv, "-c", "model_reasoning_effort="+tomlString(s.Effort))
	}
	if s.Instructions != "" {
		argv = append(argv, "-c", "developer_instructions="+tomlString(s.Instructions))
	}
	return argv
}

// tomlString quotes s as a TOML basic string. A JSON string is one, except
// that JSON leaves DEL unescaped and TOML forbids it raw.
func tomlString(s string) string {
	b, _ := json.Marshal(s)
	return strings.ReplaceAll(string(b), "\x7f", `\u007f`)
}

func (c Codex) Headless(s Session, prompt string) (Command, error) {
	if strings.TrimSpace(prompt) == "" {
		return Command{}, fmt.Errorf("codex exec needs a prompt")
	}
	if len(s.Instructions) > maxArg {
		return Command{}, fmt.Errorf("the session's instructions (%d bytes) do not fit codex's command line", len(s.Instructions))
	}
	argv := []string{s.Bin, "exec"}
	if s.Ref == "" {
		argv = append(argv, codexImages(s)...)
	}
	argv = append(append(argv, "--json", "-C", s.WorkDir), c.common(s)...)
	if s.Ref != "" {
		// Options go before the subcommand: `exec resume` rejects -C.
		argv = append(append(argv, "resume", s.Ref), codexImages(s)...)
	}
	// "-" reads the prompt from stdin, which keeps it out of argv (size
	// limit, visible in ps) and makes codex stop waiting for more input.
	argv = append(argv, "-")
	return Command{Argv: argv, Env: c.env(s), Stdin: []byte(prompt), CloseStdin: true}, nil
}

// NewAsideRef: the CLI names the branch itself and reports it.
func (Codex) NewAsideRef() string { return "" }

// Aside branches the thread with `codex exec fork`.
//
// [RUN] Codex 0.179.0 with a real account: the fork answered from the thread's
// history under a new ID, `exec resume` continued it, and the rollout of the
// thread itself stayed byte for byte the same.
//
// The session's Stop hook is left out, as with Claude Code. Codex
// has no mode that only looks but its own sandbox, which would keep it from
// the network; the caller mounts the working tree read-only.
func (c Codex) Aside(s Session, ref string, first bool, question string) (Command, error) {
	if s.Ref == "" {
		return Command{}, fmt.Errorf("the session has no codex thread yet")
	}
	if len(s.Instructions) > maxArg {
		return Command{}, fmt.Errorf("the session's instructions (%d bytes) do not fit codex's command line", len(s.Instructions))
	}
	argv := append([]string{s.Bin, "exec", "--json", "-C", s.WorkDir}, c.options(s)...)
	if first {
		argv = append(argv, "fork", s.Ref)
	} else {
		argv = append(argv, "resume", ref)
	}
	argv = append(append(argv, codexImages(s)...), "-")
	return Command{Argv: argv, Env: c.env(s), Stdin: []byte(AsidePreface + question), CloseStdin: true}, nil
}

// AsideFiles: the rollout of a thread is
// sessions/<year>/<month>/<day>/rollout-<time>-<id>.jsonl.
func (Codex) AsideFiles(s Session, ref string) []string {
	if !validUUID(ref) || s.ConfigDir == "" {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(s.ConfigDir, "sessions", "*", "*", "*", "rollout-*-"+ref+".jsonl"))
	return files
}

// codexImages passes the pictures of a prompt. [RUN] Codex 0.179.0 with a real
// account: with only the path of a picture in the prompt gpt-6-luna answered
// that it could not view the file; with --image it saw it, on exec, resume and
// fork. On exec the option takes several values, so another option has to
// follow it.
func codexImages(s Session) (argv []string) {
	for _, f := range s.Images {
		argv = append(argv, "--image", f)
	}
	return argv
}

func (c Codex) Attach(s Session) (Command, error) {
	if s.Ref == "" {
		return Command{}, fmt.Errorf("the session has no codex thread yet; send a message first: %w", ErrNotSupported)
	}
	argv := append([]string{s.Bin, "resume"}, c.common(s)...)
	return Command{Argv: append(argv, s.Ref), Env: c.env(s)}, nil
}

func (c Codex) Login(s Session) (Command, error) {
	// The browser flow needs a callback on localhost:1455 of the machine
	// running the browser; the device flow works on a server.
	return Command{Argv: append([]string{s.Bin, "login", "--device-auth"}, codexPrivacy...), Env: c.env(s)}, nil
}

func (Codex) NewParser() Parser { return &codexParser{started: map[string]bool{}} }

type codexParser struct {
	started   map[string]bool
	turnEnded bool
	lastError string
}

type codexLine struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Message  string          `json:"message"`
	Usage    json.RawMessage `json:"usage"`
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"`
	Item json.RawMessage `json:"item"`
}

type codexItem struct {
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	Text             string          `json:"text"`
	Message          string          `json:"message"`
	Command          string          `json:"command"`
	AggregatedOutput string          `json:"aggregated_output"`
	ExitCode         *int            `json:"exit_code"`
	Status           string          `json:"status"`
	Changes          json.RawMessage `json:"changes"`
	Server           string          `json:"server"`
	Tool             string          `json:"tool"`
	Arguments        json.RawMessage `json:"arguments"`
	Result           json.RawMessage `json:"result"`
	Error            *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (p *codexParser) Line(line []byte) Output {
	var l codexLine
	if err := json.Unmarshal(line, &l); err != nil || l.Type == "" {
		return Output{} // tracing or plain text; kept as raw by the caller
	}
	var out Output
	switch l.Type {
	case "thread.started":
		out.Ref = l.ThreadID
	case "turn.started":
		p.turnEnded = false
	case "turn.completed":
		if len(l.Usage) > 0 {
			out.Events = append(out.Events, core.Event{Kind: core.EventUsage, Data: l.Usage})
		}
		p.turnEnded = true
		out.Turn = &TurnEnd{}
	case "turn.failed":
		msg := p.lastError
		if l.Error != nil && l.Error.Message != "" {
			msg = l.Error.Message
		}
		p.turnEnded = true
		out.Turn = &TurnEnd{Failed: true, Message: msg, Limit: codexLimit(msg), Refusal: codexRefusal(msg)}
		if codexAuthRe.MatchString(msg) {
			out.Turn = loginFailed(msg)
		}
		if msg != p.lastError {
			out.Events = append(out.Events, event(core.EventError, errorData{msg}))
		}
	case "error":
		// Also used for retry notices ("Reconnecting... 2/5"); only
		// turn.failed is terminal.
		p.lastError = l.Message
		if codexAuthRe.MatchString(l.Message) {
			break // turn.failed follows; "sign in again" is for a terminal
		}
		out.Events = append(out.Events, event(core.EventError, errorData{l.Message}))
	case "item.started", "item.updated", "item.completed":
		out.Events = p.item(l.Type, l.Item)
	}
	return out
}

func (p *codexParser) item(phase string, raw json.RawMessage) []core.Event {
	var it codexItem
	if err := json.Unmarshal(raw, &it); err != nil || it.Type == "" {
		return nil
	}
	done := phase == "item.completed"
	var evs []core.Event
	// use records the tool call once, however many phases the item has.
	use := func(name string, input any) {
		if p.started[it.ID] {
			return
		}
		p.started[it.ID] = true
		in, _ := json.Marshal(input)
		evs = append(evs, event(core.EventToolUse, toolUseData{ID: it.ID, Name: name, Input: in}))
	}
	result := func(output json.RawMessage, isErr bool) {
		delete(p.started, it.ID)
		evs = append(evs, event(core.EventToolResult, toolResultData{ID: it.ID, Output: rawOrNull(output), IsError: isErr}))
	}
	failed := it.Status == "failed" || it.Status == "declined"
	switch it.Type {
	case "agent_message":
		if done {
			evs = append(evs, event(core.EventAssistant, textData{it.Text}))
		}
	case "reasoning":
		if done {
			evs = append(evs, event(core.EventThinking, textData{it.Text}))
		}
	case "error":
		// Codex reports non-fatal warnings as error items.
		evs = append(evs, event(core.EventError, map[string]any{"message": it.Message, "warning": true}))
	case "command_execution":
		use("command_execution", map[string]string{"command": it.Command})
		if done {
			result(jsonString(it.AggregatedOutput), failed || (it.ExitCode != nil && *it.ExitCode != 0))
		}
	case "tool_call":
		// [RUN] 0.179.0 names its own tools here, without input or output.
		// Commands and edits have items of their own; the image tool has not.
		if it.Tool != "image_generation" {
			break
		}
		use(it.Tool, struct{}{})
		if done {
			msg := it.Status
			if it.Error != nil {
				msg, failed = it.Error.Message, true
			}
			result(jsonString(msg), failed)
		}
	case "file_change":
		use("file_change", map[string]json.RawMessage{"changes": rawOrNull(it.Changes)})
		if done {
			result(jsonString(it.Status), failed)
		}
	case "mcp_tool_call":
		use(it.Server+"."+it.Tool, rawOrNull(it.Arguments))
		if done {
			if it.Error != nil {
				result(jsonString(it.Error.Message), true)
			} else {
				result(it.Result, failed)
			}
		}
	default:
		// web_search, todo_list, collab_tool_call and whatever comes next:
		// shown as a tool call carrying the item as it is.
		if phase == "item.updated" {
			delete(p.started, it.ID) // every update of a todo list is worth showing
		}
		use(it.Type, raw)
		if done {
			result(raw, failed)
		}
	}
	return evs
}

func (p *codexParser) Exit(code int, stderr string, interrupted bool) Output {
	if p.turnEnded {
		return Output{}
	}
	// On SIGINT codex interrupts the turn, records that in the rollout and
	// exits 1 without a terminal JSON event.
	if interrupted {
		return Output{Turn: &TurnEnd{Interrupted: true, Message: "interrupted"}}
	}
	msg := firstNonEmpty(p.lastError, lastLines(stderr, 5), fmt.Sprintf("codex exited with status %d without finishing the turn", code))
	if code == 0 {
		msg = "codex exited without reporting the end of the turn"
	}
	limit := codexLimit(msg + "\n" + stderr)
	// "Not logged in" comes as plain text before any event.
	if limit == nil && codexAuthRe.MatchString(msg+"\n"+stderr) {
		return Output{Turn: loginFailed(msg)}
	}
	noRetry := strings.Contains(msg+stderr, "no rollout found")
	return Output{Turn: &TurnEnd{Failed: true, Message: msg, Limit: limit, NoRetry: noRetry, Refusal: codexRefusal(p.lastError)}}
}

// The CLI prints only the text of an API error, not its code (cyber_policy,
// bio_policy, invalid_prompt). The first two texts are in the binary of
// 0.179.0, the last is what OpenAI's API answers to a flagged prompt.
var codexRefusals = []struct {
	re   *regexp.Regexp
	kind string
}{
	{regexp.MustCompile(`(?i)flagged for (?:possible|potential|potentially)\b[^.\n]*\bcyber`), RefusalCyber},
	{regexp.MustCompile(`(?i)flagged for possible biological risk|limited access to this content for safety reasons`), RefusalBio},
	{regexp.MustCompile(`(?i)flagged as potentially violating our usage policy`), RefusalUnnamed},
}

// codexRefusal says what the provider's filter stopped a turn for that ended
// with this error, "" if it was something else.
func codexRefusal(msg string) string {
	for _, r := range codexRefusals {
		if r.re.MatchString(msg) {
			return r.kind
		}
	}
	return ""
}

// codexAuthRe finds what Codex says without a usable login. Seen with
// 0.179.0: "Your access token could not be refreshed because your refresh
// token was already used. Please log out and sign in again." and the 401 of
// a request without a token. From its source only: "Not logged in" and the
// other reasons for a refused refresh, which end the same way.
var codexAuthRe = regexp.MustCompile(`(?i)\bnot logged in\b|access token could not be refreshed|log out and sign in again|please (?:try )?sign(?:ing)? in again|unexpected status 401 unauthorized`)

// The CLI prints its usage-limit errors as text only (protocol/src/error.rs).
// The apostrophe in "You’ve" is typographic, so the match starts after it.
var codexLimitRe = regexp.MustCompile(`(?i)hit your usage limit|workspace is out of credits|hit your spend cap`)

// codexModelRe finds the model in "You've hit your usage limit for <model>.
// Switch to another model now" (a string of 0.179.0; the limit it belongs to
// is the one of that model alone).
var codexModelRe = regexp.MustCompile(`(?i)hit your usage limit for (.+?)\.(?:\s|$)`)
var codexRetryRe = regexp.MustCompile(`(?i)try again at ([^\n]*?(?:AM|PM))`)

func codexLimit(msg string) *Limit {
	if !codexLimitRe.MatchString(msg) {
		return nil
	}
	l := &Limit{Message: strings.TrimSpace(firstLine(msg))}
	if m := codexRetryRe.FindStringSubmatch(msg); m != nil {
		l.Until = parseCodexTime(m[1], now())
	}
	if m := codexModelRe.FindStringSubmatch(msg); m != nil {
		l.Model = strings.TrimSpace(m[1])
	}
	return l
}

var ordinalRe = regexp.MustCompile(`(\d)(st|nd|rd|th),`)

// parseCodexTime reads the reset time codex prints in local time: "3:04 PM"
// for today, "Dec 22nd, 2026 3:04 PM" otherwise. Zero if it does not parse.
func parseCodexTime(s string, ref time.Time) time.Time {
	s = strings.TrimSpace(strings.ReplaceAll(s, " ", " "))
	loc := ref.Location()
	if t, err := time.ParseInLocation("Jan 2, 2006 3:04 PM", ordinalRe.ReplaceAllString(s, "$1,"), loc); err == nil {
		return t
	}
	if t, err := time.ParseInLocation("3:04 PM", s, loc); err == nil {
		at := time.Date(ref.Year(), ref.Month(), ref.Day(), t.Hour(), t.Minute(), 0, 0, loc)
		if at.Before(ref.Add(-time.Minute)) {
			at = at.AddDate(0, 0, 1) // printed just before midnight
		}
		return at
	}
	return time.Time{}
}

// Usage reads the last rate-limit snapshot codex stored in the thread's
// rollout file. `codex exec --json` does not print these snapshots.
//
// The agent can write to its config directory, so the file is opened through
// an os.Root of that directory (a symlink planted there cannot lead outside
// it), without blocking (a FIFO would hang the open), and only a regular
// file is read, at most its last megabyte.
func (Codex) Usage(s Session) (core.Usage, bool) {
	if s.Ref == "" || s.ConfigDir == "" || strings.ContainsAny(s.Ref, `/*?[\`) {
		return core.Usage{}, false
	}
	root, err := os.OpenRoot(s.ConfigDir)
	if err != nil {
		return core.Usage{}, false
	}
	defer root.Close()
	f, st, err := agentfile.Open(root, newestRollout(root, s.Ref))
	if err != nil {
		return core.Usage{}, false
	}
	defer f.Close()
	// The newest snapshot is near the end; a bounded tail is enough.
	const tail = 1 << 20
	if st.Size() > tail {
		_, _ = f.Seek(-tail, io.SeekEnd)
	}
	b, err := io.ReadAll(io.LimitReader(f, tail))
	if err != nil {
		return core.Usage{}, false
	}
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], []byte(`"rate_limits"`)) {
			continue
		}
		var rec struct {
			Payload struct {
				Type       string           `json:"type"`
				RateLimits *codexRateLimits `json:"rate_limits"`
			} `json:"payload"`
		}
		if json.Unmarshal(lines[i], &rec) != nil || rec.Payload.RateLimits == nil {
			continue
		}
		if u, ok := rec.Payload.RateLimits.usage(); ok {
			return u, true
		}
	}
	return core.Usage{}, false
}

// newestRollout finds sessions/<year>/<month>/<day>/rollout-<time>-<ref>.jsonl,
// "" if there is none. It is not a glob, which opens a FIFO in place of a
// directory and waits.
func newestRollout(root *os.Root, ref string) string {
	// One directory for each day the session ran, and then some.
	dirs := 5000
	var find func(dir string, depth int) string
	find = func(dir string, depth int) string {
		if dirs--; dirs < 0 {
			return ""
		}
		names, err := agentfile.Names(root, dir, 100_000)
		if err != nil {
			return ""
		}
		slices.Sort(names)
		for _, n := range slices.Backward(names) {
			if depth == 0 {
				if strings.HasPrefix(n, "rollout-") && strings.HasSuffix(n, "-"+ref+".jsonl") {
					return filepath.Join(dir, n)
				}
			} else if found := find(filepath.Join(dir, n), depth-1); found != "" {
				return found
			}
		}
		return ""
	}
	return find("sessions", 3)
}

type codexRateLimits struct {
	LimitID   string       `json:"limit_id"`
	LimitName string       `json:"limit_name"`
	Primary   *codexWindow `json:"primary"`
	Secondary *codexWindow `json:"secondary"`
}

type codexWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int64   `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"` // unix seconds
}

func (r codexRateLimits) usage() (core.Usage, bool) {
	u := unknownUsage(now())
	found := false
	for _, w := range []*codexWindow{r.Primary, r.Secondary} {
		if w == nil {
			continue
		}
		found = true
		var resets time.Time
		if w.ResetsAt > 0 {
			resets = time.Unix(w.ResetsAt, 0)
		}
		// Codex names its windows by length only; anything from six days
		// up is the weekly allowance.
		if w.WindowMinutes >= 6*24*60 {
			u.WeeklyPercent, u.WeeklyResets = w.UsedPercent, resets
		} else {
			u.WindowPercent, u.WindowResets = w.UsedPercent, resets
		}
	}
	if found {
		u = core.CodexLimit(u, r.LimitID, r.LimitName)
	}
	return u, found
}

// firstLine returns the first non-empty line of the first non-empty argument.
func firstLine(candidates ...string) string {
	for _, c := range candidates {
		for _, l := range strings.Split(c, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				return l
			}
		}
	}
	return ""
}

// lastLines returns the last n non-empty lines of s.
func lastLines(s string, n int) string {
	var keep []string
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0 && len(keep) < n; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			keep = append([]string{l}, keep...)
		}
	}
	return strings.Join(keep, "\n")
}

func (Codex) SkillsDir(s Session) string { return filepath.Join(s.ConfigDir, "skills") }
