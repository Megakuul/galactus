package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/megakuul/galactus/internal/agentfile"
	"github.com/megakuul/galactus/internal/core"
)

// Claude drives Claude Code (researched against 2.1.318, re-verified against
// 2.1.347).
//
// One `claude -p` process with stream-json on both stdin and stdout serves
// many turns: a user message is one JSON line on stdin, every turn ends with
// one `result` line, and a turn is stopped with an `interrupt` control
// request that leaves the process (its background shells, MCP servers and
// caches) alive. This is the same protocol the Claude Agent SDK speaks to
// the CLI.
type Claude struct{}

func (Claude) Kind() core.AgentKind { return core.AgentClaude }
func (Claude) LongLived() bool      { return true }

// NewRef: claude accepts a caller-chosen session UUID (--session-id).
func (Claude) NewRef() string { return newUUID() }

func (Claude) Usage(Session) (core.Usage, bool) {
	// Usage arrives in the output stream (rate_limit_event).
	return core.Usage{}, false
}

const (
	claudeSettingsFile     = "claude-settings.json"
	claudeInstructionsFile = "claude-instructions.md"
)

// The session's private CLAUDE_CONFIG_DIR gets the owner's settings, user
// memory, skills, agents, commands, plugins and output styles, and
// .claude.json (MCP servers of user scope, the finished onboarding) without
// its per-project records, which name the owner's other projects.
// Conversations (projects/), history and caches are the session's own.
func (Claude) SeedConfig(account, private string) error {
	if err := seedConfig(account, private, "settings.json", "CLAUDE.md", "keybindings.json", "skills", "agents", "commands", "plugins", "output-styles", "rules"); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(account, ".claude.json"))
	if err != nil {
		return nil // a new account has none
	}
	var state map[string]json.RawMessage
	if json.Unmarshal(b, &state) != nil {
		return nil // not ours to repair; the CLI starts without it
	}
	delete(state, "projects")
	if b, err = json.Marshal(state); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(private, ".claude.json"), b, 0o600)
}

// maxClaudeState bounds a session's .claude.json. With the history of many
// projects it has a few megabytes.
const maxClaudeState = 64 << 20

// ChangeAccount: .claude.json names the account's user and organisation,
// which must not stay behind next to another account's token.
func (Claude) ChangeAccount(account, private string) error {
	root, err := os.OpenRoot(private)
	if err != nil {
		return err
	}
	defer root.Close()
	b, err := agentfile.Read(root, ".claude.json", maxClaudeState)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var state map[string]json.RawMessage
	if json.Unmarshal(b, &state) != nil {
		return nil
	}
	delete(state, "oauthAccount")
	var of struct {
		OAuthAccount json.RawMessage `json:"oauthAccount"`
	}
	if b, err := os.ReadFile(filepath.Join(account, ".claude.json")); err == nil && json.Unmarshal(b, &of) == nil && len(of.OAuthAccount) > 0 {
		state["oauthAccount"] = of.OAuthAccount
	}
	if b, err = json.Marshal(state); err != nil {
		return err
	}
	return agentfile.Write(root, ".claude.json", b, 0o600)
}

func (Claude) CredentialFile() string { return ".credentials.json" }

func (Claude) ReadCredential(data []byte) Credential {
	var v struct {
		OAuth struct {
			Access  string `json:"accessToken"`
			Refresh string `json:"refreshToken"`
			Expires int64  `json:"expiresAt"` // milliseconds
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(data, &v) != nil {
		return Credential{}
	}
	c := Credential{Access: v.OAuth.Access, Refresh: v.OAuth.Refresh}
	if v.OAuth.Expires > 0 {
		c.Expires = time.UnixMilli(v.OAuth.Expires)
	}
	return c
}

// SessionCredential: without a refresh token Claude Code works until the
// access token expires and leaves the file alone (seen with 2.1.354). The
// file also holds the logins of MCP servers, which are the session's own.
func (Claude) SessionCredential(account, own []byte) []byte {
	all := jsonObject(account)
	login := jsonObject(all["claudeAiOauth"])
	delete(login, "refreshToken")
	for k, v := range jsonObject(own) {
		all[k] = v
	}
	all["claudeAiOauth"], _ = json.Marshal(login)
	b, _ := json.Marshal(all)
	return b
}

func (Claude) DueCredential(data []byte) []byte { return setIn(data, "claudeAiOauth", "expiresAt", 1) }

func (Claude) ValidCredential(data []byte) bool {
	return jsonHasStrings(data, []string{"claudeAiOauth"}, "accessToken", "refreshToken")
}

// UserInstructions: the text is appended to the system prompt from a file in
// the session's read-only install directory.
func (Claude) UserInstructions() bool { return true }

func (Claude) EgressHosts() []string {
	return []string{"api.anthropic.com", "claude.ai", "*.claude.ai", "console.anthropic.com", "platform.claude.com", "*.claude.com",
		"statsig.anthropic.com", "mcp-proxy.anthropic.com", "downloads.claude.ai"}
}

func (Claude) Install(s Session) error {
	if err := installHook(s, "block"); err != nil {
		return err
	}
	// Passed with --settings: an extra settings layer for this process, so
	// neither the account's settings.json nor the project's .claude/ is
	// edited, and the project's own settings and hooks keep working.
	settings := map[string]any{
		"hooks": map[string]any{
			"Stop": []any{map[string]any{
				"hooks": []any{map[string]any{
					"type":    "command",
					"command": stopHookCommand(s, "block"),
					"timeout": 120, // seconds
				}},
			}},
			"PreToolUse": []any{map[string]any{
				"matcher": "Edit|Write|MultiEdit|NotebookEdit",
				"hooks": []any{map[string]any{
					"type":    "command",
					"command": editHookCommand(s, core.AgentClaude),
					"timeout": 10,
				}},
			}},
		},
		// Pre-accepts the one-time "running in Bypass Permissions mode"
		// dialog of the interactive UI (Attach).
		"skipDangerousModePermissionPrompt": true,
		// Claude Code never signs commits and pull requests: a project hides
		// AI traces, or Galactus is named (project.CommitHook).
		// [RUN] the settings schema text of Claude Code 2.1.347 documents
		// "attribution" with the fields commit, pr and sessionUrl; empty
		// strings and false hide all of it. The object form is the one older
		// versions accept too.
		"attribution": map[string]any{"commit": "", "pr": "", "sessionUrl": false},
	}
	b, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(s.InstallDir, claudeSettingsFile), append(b, '\n'), 0o644); err != nil {
		return err
	}
	return writeInstructions(filepath.Join(s.InstallDir, claudeInstructionsFile), s.Instructions)
}

// claudeNoHistory keeps Claude Code from writing prompts and transcripts to
// disk. Only for processes in an account's directory: a conversation started
// with it cannot be resumed ("No conversation found with session ID", seen
// with 2.1.354), which every session relies on. What sessions write is in
// their private directory.
const claudeNoHistory = "CLAUDE_CODE_SKIP_PROMPT_HISTORY=1"

func (Claude) env(s Session) []string {
	return []string{
		// Relocates .claude.json, .credentials.json, settings.json and the
		// conversation transcripts.
		"CLAUDE_CONFIG_DIR=" + s.ConfigDir,
		// The CLI is installed read-only by the host.
		"DISABLE_AUTOUPDATER=1",
		// What could carry the owner's work to Anthropic beside the model
		// requests: error reports, /feedback and the rating surveys.
		// DISABLE_TELEMETRY is left alone on purpose: by Anthropic's
		// documentation its events hold no code, paths or commands, and it
		// also switches off features the CLI enables by flag (the advisor
		// tool, MCP tasks). Training is a setting of the account (D59).
		"DISABLE_ERROR_REPORTING=1",
		"DISABLE_FEEDBACK_COMMAND=1",
		"CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY=1",
	}
}

func (Claude) common(s Session) []string {
	argv := []string{
		// The sandbox is the boundary; nothing may block on a prompt.
		"--permission-mode", "bypassPermissions",
		"--settings", filepath.Join(s.InstallDir, claudeSettingsFile),
	}
	if s.Instructions != "" {
		// An addition to the CLI's own system prompt; CLAUDE.md files of the
		// account and the project are loaded as always. The CLI records the
		// system prompt with the conversation and re-renders it only after
		// a compaction, so a change of the instructions reaches a running
		// conversation then.
		argv = append(argv, "--append-system-prompt-file", filepath.Join(s.InstallDir, claudeInstructionsFile))
	}
	if s.Model != "" {
		argv = append(argv, "--model", s.Model)
	}
	if s.Effort != "" {
		argv = append(argv, "--effort", s.Effort)
	}
	switch {
	case s.Ref == "":
	case s.RefAssigned:
		argv = append(argv, "--session-id", s.Ref)
	default:
		argv = append(argv, "--resume", s.Ref)
	}
	return argv
}

func (c Claude) Headless(s Session, _ string) (Command, error) {
	argv := []string{s.Bin, "--print",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose", // required by stream-json output in print mode
		// One stream_event line per token; shown live, never stored.
		"--include-partial-messages",
		// Text and thinking of sub-agents, marked with parent_tool_use_id.
		"--forward-subagent-text",
	}
	return Command{Argv: append(argv, c.common(s)...), Env: c.env(s)}, nil
}

// Input gives the message an ID, so that the result can name it: see Answered
// in the parser.
func (Claude) Input(text string) ([]byte, error) {
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	b, err := json.Marshal(struct {
		Type    string  `json:"type"`
		UUID    string  `json:"uuid"`
		Message message `json:"message"`
	}{"user", newUUID(), message{"user", text}})
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

var claudeRequestSeq atomic.Int64

func (Claude) InterruptInput() []byte {
	return []byte(fmt.Sprintf(`{"type":"control_request","request_id":"galactus-%d","request":{"subtype":"interrupt"}}`+"\n", claudeRequestSeq.Add(1)))
}

func (Claude) NewAsideRef() string { return newUUID() }

// Aside branches the conversation with --fork-session.
//
// [RUN] Claude Code 2.1.347: `--resume A --fork-session --session-id B`
// answered from A's history under the new ID B and left A without the
// question; `--resume B` continued the branch; in plan mode it read a file
// and refused to create one.
//
// The session's settings file is left out on purpose: its Stop hook writes
// the end-of-turn marker of the session, which a side question must not do.
func (c Claude) Aside(s Session, ref string, first bool, question string) (Command, error) {
	if s.Ref == "" || s.RefAssigned {
		return Command{}, errors.New("the session has no conversation yet")
	}
	argv := c.look(s)
	if s.Instructions != "" {
		argv = append(argv, "--append-system-prompt-file", filepath.Join(s.InstallDir, claudeInstructionsFile))
	}
	if first {
		argv = append(argv, "--resume", s.Ref, "--fork-session", "--session-id", ref)
	} else {
		argv = append(argv, "--resume", ref)
	}
	for _, d := range s.ReadDirs {
		argv = append(argv, "--add-dir", d)
	}
	// The prompt goes through stdin: as an argument a question that starts
	// with a dash would be read as an option.
	return Command{Argv: argv, Env: c.env(s), Stdin: []byte(AsidePreface + question), CloseStdin: true}, nil
}

// claudeChatTools are the built-in tools of the project chat. Bash is as open
// as in plan mode, which lets it write and send; the sandbox bounds it.
const claudeChatTools = "Bash,Read,Glob,Grep,WebFetch,WebSearch,Agent,Skill,ToolSearch"

// look is a process that answers one prompt and changes nothing: plan mode,
// and none of the session's settings.
//
// A chat does without plan mode, whose instructions make the model tell the
// user about it and refuse what it is asked for.
//
// [RUN] Claude Code 2.1.354: what plan mode itself refuses is the tools of
// connectors that do not call themselves read-only ("Cannot call ... while in
// plan mode"); `touch` and `curl -X POST` in Bash ran. In dontAsk what is not
// allowed is refused without a prompt, but an allow rule in the user's
// settings lets a connector act. Denying mcp__* takes the tools of all
// connectors away whatever the settings allow; those that only read go too,
// since no rule tells them apart. --tools leaves out the built-in tools that
// act elsewhere (RemoteTrigger, Cron*, SendMessage) and plan mode itself.
func (Claude) look(s Session) []string {
	argv := []string{s.Bin, "--print",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
	}
	if s.Chat {
		argv = append(argv, "--permission-mode", "dontAsk",
			"--tools", claudeChatTools, "--allowedTools", claudeChatTools,
			"--disallowedTools", "mcp__*", "--strict-mcp-config")
	} else {
		argv = append(argv, "--permission-mode", "plan")
	}
	if s.Model != "" {
		argv = append(argv, "--model", s.Model)
	}
	if s.Effort != "" {
		argv = append(argv, "--effort", s.Effort)
	}
	if s.NoTools {
		argv = append(argv, "--tools", "")
	}
	return argv
}

// Look starts or continues a conversation of its own, as look says, with the
// prompt on stdin like Aside.
func (c Claude) Look(s Session, prompt string) (Command, error) {
	argv := c.look(s)
	switch {
	case s.Ref == "":
		return Command{}, errors.New("claude needs a conversation ID")
	case s.RefAssigned:
		argv = append(argv, "--session-id", s.Ref)
	default:
		argv = append(argv, "--resume", s.Ref)
	}
	// Without this, reading outside the working directory needs a permission
	// that nobody is there to give.
	for _, d := range s.ReadDirs {
		argv = append(argv, "--add-dir", d)
	}
	stdin := []byte(prompt)
	if s.NoTools && len(s.Images) > 0 {
		// Without tools it cannot open them.
		var err error
		if stdin, err = claudePictures(prompt, s.Images); err != nil {
			return Command{}, err
		}
		argv = append(argv, "--input-format", "stream-json")
	}
	return Command{Argv: argv, Env: c.env(s), Stdin: stdin, CloseStdin: true}, nil
}

// claudePictures is a user message for --input-format stream-json that carries
// JPEG files before its text.
//
// [RUN] Claude Code 2.1.347 answered from what was written in them, with
// --tools "" and in plan mode.
func claudePictures(text string, files []string) ([]byte, error) {
	type source struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      []byte `json:"data"` // encoded as base64
	}
	type block struct {
		Type   string  `json:"type"`
		Text   string  `json:"text,omitempty"`
		Source *source `json:"source,omitempty"`
	}
	var content []block
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		content = append(content, block{Type: "image", Source: &source{"base64", "image/jpeg", b}})
	}
	content = append(content, block{Type: "text", Text: text})
	b, err := json.Marshal(map[string]any{"type": "user", "uuid": newUUID(),
		"message": map[string]any{"role": "user", "content": content}})
	return append(b, '\n'), err
}

// AsideFiles: transcripts live under projects/<working directory with every
// non-alphanumeric character as a dash>/<id>.jsonl.
func (Claude) AsideFiles(s Session, ref string) []string {
	if !validUUID(ref) {
		return nil
	}
	slug := []byte(s.WorkDir)
	for i, c := range slug {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			slug[i] = '-'
		}
	}
	dir := filepath.Join(s.ConfigDir, "projects", string(slug))
	return []string{filepath.Join(dir, ref+".jsonl"), filepath.Join(dir, ref)}
}

func validUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range []byte(s) {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f'):
			return false
		}
	}
	return true
}

func (c Claude) Attach(s Session) (Command, error) {
	return Command{Argv: append([]string{s.Bin}, c.common(s)...), Env: c.env(s)}, nil
}

func (c Claude) Login(s Session) (Command, error) {
	// Prints a URL and accepts the pasted code when no browser can be opened.
	return Command{Argv: []string{s.Bin, "auth", "login", "--claudeai"}, Env: append(c.env(s), claudeNoHistory)}, nil
}

func (Claude) NewParser() Parser { return &claudeParser{} }

type claudeParser struct {
	// rejected is the last rate-limit report that refused a request; the
	// result line that follows names the error but not the reset time.
	rejected *claudeRateLimit
	// apiError is the text of the last synthetic API-error message, which
	// the result line repeats.
	apiError string
	// authFailed: that message was about the login.
	authFailed bool
	// refusal is what the provider's filter stopped the turn for.
	refusal string
	// model is the one the CLI said it works with.
	model string
	// context is the size of the last request of the main conversation: what
	// the context window holds now.
	context int64
	// tools maps the content block index of the message being streamed to
	// the tool call written there, per (sub-)agent.
	tools map[string]*ToolRef
}

type claudeLine struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	Model     string `json:"model"` // system/init
	Message   *struct {
		Content json.RawMessage `json:"content"`
		Usage   *claudeUsage    `json:"usage"`
	} `json:"message"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	AgentID         string          `json:"agent_id"`
	Event           json.RawMessage `json:"event"`       // stream_event
	Status          *string         `json:"status"`      // system/status
	Tasks           json.RawMessage `json:"tasks"`       // system/background_tasks_changed
	Summary         string          `json:"summary"`     // system/task_notification
	TaskID          string          `json:"task_id"`     //
	Description     string          `json:"description"` // system/task_started
	TaskType        string          `json:"task_type"`   //
	ToolUseID       string          `json:"tool_use_id"` //
	Compact         json.RawMessage `json:"compact_metadata"`
	CompactResult   string          `json:"compact_result"`
	Origin          json.RawMessage `json:"origin"`            // result: set for turns the CLI started itself
	UserMessage     string          `json:"user_message_uuid"` // result: the last message it answers, if that had an ID
	ModelUsage      map[string]struct {
		ContextWindow int64 `json:"contextWindow"`
	} `json:"modelUsage"`
	IsAPIError    bool            `json:"is_api_error_message"`
	IsReplay      bool            `json:"isReplay"`
	IsSynthetic   bool            `json:"isSynthetic"`
	Error         string          `json:"error"`
	RateLimitInfo json.RawMessage `json:"rate_limit_info"`
	// result
	IsError        bool            `json:"is_error"`
	Result         string          `json:"result"`
	Errors         []string        `json:"errors"`
	APIErrorStatus int             `json:"api_error_status"`
	APIError       string          `json:"api_error"`
	TerminalReason string          `json:"terminal_reason"`
	StopReason     string          `json:"stop_reason"`
	Usage          json.RawMessage `json:"usage"`
	TotalCostUSD   *float64        `json:"total_cost_usd"`
	NumTurns       *int            `json:"num_turns"`
	DurationMS     *int64          `json:"duration_ms"`
	// system/model_refusal_no_fallback, system/model_refusal_fallback
	Trigger         string `json:"trigger"`
	RefusalCategory string `json:"api_refusal_category"`
	// system/api_retry, system/permission_denied
	Attempt    int    `json:"attempt"`
	MaxRetries int    `json:"max_retries"`
	ToolName   string `json:"tool_name"`
}

type claudeUsage struct {
	InputTokens         int64 `json:"input_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
}

// claudeStream is the Messages API streaming event inside a stream_event.
type claudeStream struct {
	Type         string `json:"type"`
	Index        int    `json:"index"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
	} `json:"delta"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type claudeRateLimit struct {
	Status         string   `json:"status"`
	ResetsAt       int64    `json:"resetsAt"` // unix seconds
	RateLimitType  string   `json:"rateLimitType"`
	Utilization    *float64 `json:"utilization"` // 0-1
	UnifiedWindows map[string]struct {
		Utilization *float64 `json:"utilization"`
		ResetsAt    int64    `json:"resetsAt"`
		Status      string   `json:"status"`
	} `json:"unifiedWindows"`
}

func (p *claudeParser) Line(line []byte) Output {
	var l claudeLine
	if err := json.Unmarshal(line, &l); err != nil || l.Type == "" {
		return Output{}
	}
	var out Output
	parent := ""
	if l.ParentToolUseID != nil {
		parent = *l.ParentToolUseID
	}
	// with marks events of subagents, so a UI can nest them under the tool
	// call that started the sub-agent.
	with := func(data map[string]any) map[string]any {
		if parent != "" {
			data["parent_tool_use_id"] = parent
		}
		if l.AgentID != "" {
			data["agent_id"] = l.AgentID
		}
		return data
	}
	switch l.Type {
	case "stream_event":
		out.Transient = true
		out.Deltas = p.stream(l.Event, parent)
	case "system":
		switch l.Subtype {
		case "init":
			out.Ref = l.SessionID
			out.TurnStart = true
			p.model = l.Model
		case "thinking_tokens":
			out.Transient = true // a counter per thinking token
		case "status":
			switch {
			case l.Status != nil && *l.Status == "compacting":
				out.Notices = append(out.Notices, Notice{Detail: "the agent is compacting its conversation to free context", Data: map[string]any{"compacting": true}})
			case l.CompactResult != "" && l.CompactResult != "success":
				out.Notices = append(out.Notices, Notice{Detail: "compacting the conversation failed: " + l.CompactResult, Data: map[string]any{"compacting": false}})
			}
		case "compact_boundary":
			var m struct {
				Trigger    string `json:"trigger"`
				PreTokens  int64  `json:"pre_tokens"`
				PostTokens int64  `json:"post_tokens"`
			}
			_ = json.Unmarshal(l.Compact, &m)
			p.context = m.PostTokens
			out.Notices = append(out.Notices, Notice{
				Detail: fmt.Sprintf("the agent compacted its conversation (%s): %d tokens of context before, %d after. Older messages are now a summary.",
					firstNonEmpty(m.Trigger, "auto"), m.PreTokens, m.PostTokens),
				Data: map[string]any{"compaction": map[string]any{"trigger": m.Trigger, "pre_tokens": m.PreTokens, "post_tokens": m.PostTokens}},
			})
		case "model_refusal_no_fallback", "model_refusal_fallback":
			// With a fallback, an older model goes on with the turn. That
			// also happens when a model is overloaded or gone.
			if parent == "" && (l.Trigger == "" || l.Trigger == "refusal") {
				p.refusal = firstNonEmpty(l.RefusalCategory, RefusalUnnamed)
			}
		case "background_tasks_changed":
			var raw []struct {
				TaskID      string `json:"task_id"`
				TaskType    string `json:"task_type"`
				Description string `json:"description"`
			}
			_ = json.Unmarshal(l.Tasks, &raw)
			tasks := make([]Task, 0, len(raw))
			for _, t := range raw {
				tasks = append(tasks, Task{ID: t.TaskID, Kind: t.TaskType, Description: t.Description})
			}
			out.Tasks = &tasks
		case "task_started":
			out.Notices = append(out.Notices, Notice{
				Detail: "background work started: " + firstNonEmpty(l.Description, l.TaskType, l.TaskID),
				Data:   map[string]any{"task": map[string]any{"id": l.TaskID, "kind": l.TaskType, "status": "started", "tool_use_id": l.ToolUseID}},
			})
		case "task_notification":
			status := "ended"
			if l.Status != nil && *l.Status != "" {
				status = *l.Status
			}
			out.Notices = append(out.Notices, Notice{
				Detail: "background work " + status + ": " + firstNonEmpty(l.Summary, l.TaskID),
				Data:   map[string]any{"task": map[string]any{"id": l.TaskID, "status": status, "tool_use_id": l.ToolUseID}},
			})
		case "api_retry":
			out.Events = append(out.Events, event(core.EventError, map[string]any{
				"message": fmt.Sprintf("API request failed (%s), retrying (attempt %d of %d)", firstNonEmpty(l.Error, "error"), l.Attempt, l.MaxRetries),
				"warning": true,
			}))
		case "permission_denied":
			var m struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(line, &m)
			out.Events = append(out.Events, event(core.EventError, map[string]any{"message": m.Message, "warning": true}))
		}
	case "assistant":
		if l.Message == nil {
			break
		}
		if u := l.Message.Usage; u != nil && parent == "" && !l.IsAPIError {
			if n := u.InputTokens + u.CacheCreationTokens + u.CacheReadTokens; n > 0 {
				p.context = n
			}
		}
		for _, b := range claudeBlocks(l.Message.Content) {
			switch b.Type {
			case "text":
				if l.IsAPIError {
					// A synthetic message carrying an API error ("Not
					// logged in", a usage limit); the result line follows.
					if parent == "" && l.Error == "authentication_failed" {
						p.authFailed = true // the result line says it again
						continue
					}
					p.apiError = b.Text
					out.Events = append(out.Events, event(core.EventError, errorData{b.Text}))
				} else if b.Text != "" {
					out.Events = append(out.Events, event(core.EventAssistant, with(map[string]any{"text": b.Text})))
				}
			case "thinking":
				if b.Thinking != "" {
					out.Events = append(out.Events, event(core.EventThinking, with(map[string]any{"text": b.Thinking})))
				}
			case "tool_use", "server_tool_use", "mcp_tool_use":
				out.Events = append(out.Events, event(core.EventToolUse, with(map[string]any{"id": b.ID, "name": b.Name, "input": rawOrNull(b.Input)})))
			}
		}
	case "user":
		if l.Message == nil || l.IsReplay {
			break
		}
		for _, b := range claudeBlocks(l.Message.Content) {
			switch b.Type {
			case "tool_result":
				out.Events = append(out.Events, event(core.EventToolResult, with(map[string]any{"id": b.ToolUseID, "output": rawOrNull(b.Content), "is_error": b.IsError})))
			case "text":
				// Text the CLI itself put into the conversation: stop-hook
				// feedback, the interruption marker.
				if b.Text != "" {
					out.Events = append(out.Events, event(core.EventUser, with(map[string]any{"text": b.Text, "synthetic": true})))
				}
			}
		}
	case "rate_limit_event":
		var info claudeRateLimit
		if json.Unmarshal(l.RateLimitInfo, &info) != nil {
			break
		}
		out.Events = append(out.Events, core.Event{Kind: core.EventUsage, Data: l.RateLimitInfo})
		u := info.usage(p.model)
		out.Usage = &u
		if info.Status == "rejected" {
			p.rejected = &info
		} else {
			p.rejected = nil
		}
	case "result":
		usage := map[string]any{}
		if len(l.Usage) > 0 {
			usage["usage"] = l.Usage
		}
		if l.TotalCostUSD != nil {
			// Cumulative for the process; for a subscription it is the
			// API-price equivalent, not money owed.
			usage["total_cost_usd"] = *l.TotalCostUSD
		}
		if l.NumTurns != nil {
			usage["num_turns"] = *l.NumTurns
		}
		if l.DurationMS != nil {
			usage["duration_ms"] = *l.DurationMS
		}
		if p.context > 0 {
			// How full the context window is: the number a person watches
			// in the CLI's status line.
			usage["context_tokens"] = p.context
			var window int64
			for _, m := range l.ModelUsage {
				if m.ContextWindow > window {
					window = m.ContextWindow
				}
			}
			if window > 0 {
				usage["context_window"] = window
			}
		}
		if len(usage) > 0 {
			out.Events = append(out.Events, event(core.EventUsage, usage))
		}
		out.Turn = p.result(l)
		if l.StopReason == "refusal" && p.refusal == "" {
			p.refusal = RefusalUnnamed
		}
		if out.Turn.Limit == nil && !out.Turn.NotLoggedIn {
			out.Turn.Refusal = p.refusal
		}
		p.refusal = ""
		// The CLI names what started a turn it began on its own (the end of
		// a background task); a turn answering a message has no origin.
		// [RUN] 2.1.354: a message that arrives while such a turn uses a tool
		// is handed to the model with the tool's result and answered there.
		// The turn's result, origin and all, is then the only one.
		out.Turn.Spontaneous = len(l.Origin) > 0 && string(l.Origin) != "null"
		out.Turn.Answered = out.Turn.Spontaneous && l.UserMessage != ""
		p.tools, p.authFailed = nil, false
		if out.Turn.Failed && out.Turn.Message != p.apiError {
			out.Events = append(out.Events, event(core.EventError, errorData{out.Turn.Message}))
		}
		p.apiError = ""
	}
	return out
}

// stream turns one Messages API streaming event into deltas.
func (p *claudeParser) stream(raw json.RawMessage, parent string) []Delta {
	var e claudeStream
	if json.Unmarshal(raw, &e) != nil {
		return nil
	}
	key := fmt.Sprintf("%s/%d", parent, e.Index)
	switch e.Type {
	case "content_block_start":
		if b := e.ContentBlock; b != nil && strings.HasSuffix(b.Type, "tool_use") {
			if p.tools == nil {
				p.tools = map[string]*ToolRef{}
			}
			ref := &ToolRef{ID: b.ID, Name: b.Name}
			p.tools[key] = ref
			return []Delta{{Tool: ref, Parent: parent}}
		}
	case "content_block_delta":
		if e.Delta == nil {
			return nil
		}
		switch e.Delta.Type {
		case "text_delta":
			if e.Delta.Text != "" {
				return []Delta{{Text: e.Delta.Text, Parent: parent}}
			}
		case "thinking_delta":
			if e.Delta.Thinking != "" {
				return []Delta{{Text: e.Delta.Thinking, Thinking: true, Parent: parent}}
			}
		case "input_json_delta":
			if ref := p.tools[key]; ref != nil && e.Delta.PartialJSON != "" {
				return []Delta{{Text: e.Delta.PartialJSON, Tool: ref, Parent: parent}}
			}
		}
	case "content_block_stop":
		delete(p.tools, key)
	}
	return nil
}

// result classifies a result line. The subtype is not enough: API and login
// failures arrive as subtype "success" with is_error set.
func (p *claudeParser) result(l claudeLine) *TurnEnd {
	if !l.IsError {
		return &TurnEnd{}
	}
	msg := firstNonEmpty(l.Result, strings.Join(l.Errors, "; "), "claude reported an error ("+firstNonEmpty(l.TerminalReason, l.Subtype)+")")
	if l.APIErrorStatus == 429 || l.APIError == "usage_limit_reached" {
		limit := &Limit{Message: msg}
		if p.rejected != nil && p.rejected.ResetsAt > 0 {
			limit.Until = time.Unix(p.rejected.ResetsAt, 0)
		}
		if p.rejected != nil {
			limit.Model = p.rejected.model(p.model)
		} else if m := claudeModelLimitRe.FindStringSubmatch(msg); m != nil {
			limit.Model = m[1]
		}
		return &TurnEnd{Failed: true, Message: msg, Limit: limit}
	}
	if strings.HasPrefix(l.TerminalReason, "aborted") {
		return &TurnEnd{Interrupted: true, Message: "interrupted"}
	}
	if l.APIErrorStatus == 401 || (p.authFailed && l.APIErrorStatus != 403) || claudeAuthRe.MatchString(msg) {
		return loginFailed(msg)
	}
	return &TurnEnd{Failed: true, Message: msg}
}

// claudeAuthRe finds what Claude Code says without a usable login. Seen with
// 2.1.354: "Not logged in · Please run /login", "Failed to authenticate:
// OAuth session expired and could not be refreshed" and "Failed to
// authenticate. API Error: 401 …". It only matches at the beginning of a
// line, because an answer the CLI marks as an error can quote any of them. A
// 403 alone is no lost login: a proxy or the provider's firewall says it too.
var claudeAuthRe = regexp.MustCompile(`(?im)^(?:error: )?(?:not logged in\b|please run /login|invalid api key · please run /login|oauth (?:token|session) (?:has )?(?:been )?(?:expired|revoked)|failed to authenticate(?:: oauth|\. api error: 401|[^\n]*(?:revoked|expired)))`)

func (p *claudeParser) Exit(code int, stderr string, interrupted bool) Output {
	if interrupted {
		return Output{Turn: &TurnEnd{Interrupted: true, Message: "interrupted"}}
	}
	msg := firstNonEmpty(lastLines(stderr, 5), fmt.Sprintf("claude exited with status %d before the turn ended", code))
	if claudeAuthRe.MatchString(stderr) {
		return Output{Turn: loginFailed(msg)}
	}
	// A conversation that cannot be created or found is not repaired by
	// running the same command again.
	noRetry := strings.Contains(msg, "already in use") || strings.Contains(msg, "No conversation found")
	return Output{Turn: &TurnEnd{Failed: true, Message: msg, NoRetry: noRetry}}
}

// claudeBlocks reads message content, which is a string or a list of blocks.
func claudeBlocks(raw json.RawMessage) []claudeBlock {
	var blocks []claudeBlock
	if json.Unmarshal(raw, &blocks) == nil {
		return blocks
	}
	var text string
	if json.Unmarshal(raw, &text) == nil && text != "" {
		return []claudeBlock{{Type: "text", Text: text}}
	}
	return nil
}

// claudeModelLimitRe finds the model in what the CLI says about its limit.
// The strings of 2.1.354: "Opus limit", "Sonnet limit", "You've reached your
// Fable limit for this week".
var claudeModelLimitRe = regexp.MustCompile(`\b(Opus|Sonnet|Haiku|Fable) limit\b`)

var claudeFamilyRe = regexp.MustCompile(`opus|sonnet|haiku|fable`)

// model is the model whose limit the report is about, "" for the account's.
// A weekly limit for one model has the model in its type. The one of
// seven_day_overage_included is for the models a plan allows on top, which the
// type does not name: Fable by the rows of /usage, unless another one ran.
func (r claudeRateLimit) model(running string) string {
	return claudeLimitModel(r.RateLimitType, r.Status == "rejected", running)
}

func claudeLimitModel(kind string, rejected bool, running string) string {
	name := ""
	switch rest, ok := strings.CutPrefix(kind, "seven_day_"); {
	case !ok:
		return ""
	case rest == "overage_included":
		name = "fable"
		if m := claudeFamilyRe.FindString(strings.ToLower(running)); rejected && m != "" {
			name = m
		}
	default:
		name = claudeFamilyRe.FindString(rest)
	}
	if name == "" {
		return ""
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

func (r claudeRateLimit) usage(running string) core.Usage {
	u := unknownUsage(now())
	set := func(kind string, util *float64, resets int64) {
		if util == nil {
			return
		}
		var at time.Time
		if resets > 0 {
			at = time.Unix(resets, 0)
		}
		switch {
		case kind == "five_hour":
			u.WindowPercent, u.WindowResets = *util*100, at
		case kind == "seven_day":
			u.WeeklyPercent, u.WeeklyResets = *util*100, at
		case claudeLimitModel(kind, r.Status == "rejected" && kind == r.RateLimitType, running) != "":
			l := core.ModelLimit{Name: claudeLimitModel(kind, r.Status == "rejected" && kind == r.RateLimitType, running),
				WindowPercent: -1, NoWindow: true, WeeklyPercent: *util * 100, WeeklyResets: at}
			l.Models = core.LimitWords(l.Name)
			if i := slices.IndexFunc(u.Models, l.Same); i >= 0 {
				u.Models[i] = l
			} else {
				u.Models = append(u.Models, l)
			}
		case strings.HasPrefix(kind, "seven_day") && u.WeeklyPercent < *util*100:
			// A week of something that is not known here.
			u.WeeklyPercent, u.WeeklyResets = *util*100, at
		}
	}
	// The account's week first, so that an unknown one only adds to it.
	for _, kind := range append([]string{"seven_day", "five_hour"}, slices.Sorted(maps.Keys(r.UnifiedWindows))...) {
		if w, ok := r.UnifiedWindows[kind]; ok {
			set(kind, w.Utilization, w.ResetsAt)
		}
	}
	set(r.RateLimitType, r.Utilization, r.ResetsAt)
	if r.Status == "rejected" && r.ResetsAt > 0 && r.model(running) == "" {
		// The limit of one model is reported by whoever ran into it, who
		// knows the session's model (core.Account.LimitReport).
		u.LimitedUntil = time.Unix(r.ResetsAt, 0)
	}
	return u
}

func (Claude) SkillsDir(s Session) string { return filepath.Join(s.ConfigDir, "skills") }
