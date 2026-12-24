package agent

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Gemini drives Google's Gemini CLI (researched against 0.47.0).
//
// Headless mode runs one prompt per process; a follow-up is a new process
// with --resume <session uuid>. The only long-lived mode is ACP (--acp), a
// different protocol in which the client has to serve file access and
// permission requests, so it is not used.
//
// Google stopped serving consumer Google logins (free, AI Pro, AI Ultra) in
// Gemini CLI on 2026-06-18. The adapter still works with the logins Google
// continues to serve; see docs/spikes/agent-clis.md.
type Gemini struct{}

func (Gemini) Kind() core.AgentKind   { return core.AgentGemini }
func (Gemini) LongLived() bool        { return false }
func (Gemini) InterruptInput() []byte { return nil }

// NewRef: gemini accepts a caller-chosen session UUID (--session-id).
func (Gemini) NewRef() string { return newUUID() }

func (Gemini) Input(string) ([]byte, error) {
	return nil, fmt.Errorf("gemini headless mode takes one prompt per process: %w", ErrNotSupported)
}

// The session's private GEMINI_CLI_HOME gets the owner's settings, memory
// file, extensions, skills, commands and policies. Chats (tmp/) and history
// are the session's own.
func (Gemini) SeedConfig(account, private string) error {
	var names []string
	for _, n := range []string{"settings.json", "GEMINI.md", "extensions", "skills", "commands", "policies", "google_accounts.json", "installation_id"} {
		names = append(names, filepath.Join(".gemini", n))
	}
	return seedConfig(account, private, names...)
}

func (Gemini) CredentialFile() string { return filepath.Join(".gemini", "oauth_creds.json") }

func (Gemini) ReadCredential(data []byte) Credential {
	var v struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	if json.Unmarshal(data, &v) != nil {
		return Credential{}
	}
	// No expiry: Galactus has no way to renew this login, see below.
	return Credential{Access: v.Access, Refresh: v.Refresh}
}

// SessionCredential is the whole login: Google's refresh tokens work any
// number of times, so each session renews for itself, in its own copy.
func (Gemini) SessionCredential(account, _ []byte) []byte { return account }

func (Gemini) DueCredential(data []byte) []byte { return data }

func (Gemini) ValidCredential(data []byte) bool {
	return jsonHasStrings(data, nil, "refresh_token", "access_token")
}

func (Gemini) EgressHosts() []string {
	return []string{"*.googleapis.com", "accounts.google.com", "oauth2.googleapis.com", "*.gstatic.com"}
}

func (Gemini) Usage(Session) (core.Usage, bool) {
	// Remaining quota is only shown by the interactive /stats command.
	return core.Usage{}, false
}

const geminiSettingsFile = "gemini-settings.json"

func (Gemini) Install(s Session) error {
	if err := installHook(s, "deny"); err != nil {
		return err
	}
	// Loaded through GEMINI_CLI_SYSTEM_SETTINGS_PATH, the highest settings
	// layer, so neither the account's nor the project's settings are edited.
	settings := map[string]any{
		"hooks": map[string]any{
			"AfterAgent": []any{map[string]any{
				"hooks": []any{map[string]any{
					"type":    "command",
					"name":    "galactus-memory",
					"command": stopHookCommand(s, "deny"),
					"timeout": 120000, // milliseconds
				}},
			}},
		},
		// The outer sandbox is the boundary; gemini's container and
		// bubblewrap tool sandboxes must not nest inside it.
		"tools":    map[string]any{"sandbox": false},
		"security": map[string]any{"toolSandboxing": false},
		// Usage statistics are on by default. Training on personal accounts
		// is a setting of the Google account (D59).
		"privacy":   map[string]any{"usageStatisticsEnabled": false},
		"telemetry": map[string]any{"enabled": false},
	}
	b, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.InstallDir, geminiSettingsFile), append(b, '\n'), 0o644)
}

func (Gemini) env(s Session) []string {
	return []string{
		// Replaces the home directory: configuration, credentials and
		// sessions live in $GEMINI_CLI_HOME/.gemini.
		"GEMINI_CLI_HOME=" + s.ConfigDir,
		"GEMINI_CLI_SYSTEM_SETTINGS_PATH=" + filepath.Join(s.InstallDir, geminiSettingsFile),
		// Headless runs exit with status 55 in a folder that was not
		// trusted interactively.
		"GEMINI_CLI_TRUST_WORKSPACE=true",
		"GEMINI_SANDBOX=false",
		// By default the launcher re-spawns itself as a child and swallows
		// signals; without the relaunch SIGINT reaches the real process.
		"GEMINI_CLI_NO_RELAUNCH=true",
	}
}

// modelArgs: gemini has a model flag and no effort knob; Session.Effort is
// ignored.
func (Gemini) modelArgs(s Session) []string {
	if s.Model == "" {
		return nil
	}
	return []string{"--model", s.Model}
}

func (Gemini) resumeArgs(s Session) []string {
	switch {
	case s.Ref == "":
		return nil
	case s.RefAssigned:
		return []string{"--session-id", s.Ref}
	default:
		return []string{"--resume", s.Ref}
	}
}

// maxArg stays well below the kernel's limit for one argument (128 KiB).
const maxArg = 96 << 10

func (g Gemini) Headless(s Session, prompt string) (Command, error) {
	if strings.TrimSpace(prompt) == "" {
		return Command{}, fmt.Errorf("gemini headless mode needs a prompt")
	}
	argv := []string{s.Bin, "--output-format", "stream-json", "--approval-mode", "yolo", "--skip-trust"}
	argv = append(argv, g.modelArgs(s)...)
	argv = append(argv, g.resumeArgs(s)...)
	cmd := Command{Env: append(g.env(s), "NO_COLOR=1"), CloseStdin: true}
	if len(prompt) <= maxArg {
		// Stdin is closed empty: gemini reads piped stdin to its end and
		// prepends it to the prompt.
		cmd.Argv = append(argv, "--prompt", prompt)
	} else {
		cmd.Stdin = []byte(prompt)
		cmd.Argv = append(argv, "--prompt", "Follow the instructions given above.")
	}
	return cmd, nil
}

func (g Gemini) Attach(s Session) (Command, error) {
	argv := []string{s.Bin, "--approval-mode", "yolo", "--skip-trust"}
	argv = append(argv, g.modelArgs(s)...)
	return Command{Argv: append(argv, g.resumeArgs(s)...), Env: g.env(s)}, nil
}

func (g Gemini) Login(s Session) (Command, error) {
	// The login is part of the interactive UI (it opens on first start, or
	// with /auth). NO_BROWSER makes it print the URL and ask for the code
	// instead of trying to open a browser on the server.
	return Command{Argv: []string{s.Bin, "--skip-trust"}, Env: append(g.env(s), "NO_BROWSER=true")}, nil
}

func (Gemini) NewParser() Parser { return &geminiParser{} }

type geminiParser struct {
	text      strings.Builder // assistant text arrives as deltas only
	turnEnded bool
	lastError string
}

type geminiLine struct {
	Type       string          `json:"type"`
	SessionID  string          `json:"session_id"`
	Role       string          `json:"role"`
	Content    string          `json:"content"`
	ToolName   string          `json:"tool_name"`
	ToolID     string          `json:"tool_id"`
	Parameters json.RawMessage `json:"parameters"`
	Status     string          `json:"status"`
	Output     json.RawMessage `json:"output"`
	Error      json.RawMessage `json:"error"`
	Severity   string          `json:"severity"`
	Message    string          `json:"message"`
	Stats      json.RawMessage `json:"stats"`
}

// flush emits the assistant text collected so far as one event.
func (p *geminiParser) flush(evs []core.Event) []core.Event {
	if p.text.Len() == 0 {
		return evs
	}
	evs = append(evs, event(core.EventAssistant, textData{p.text.String()}))
	p.text.Reset()
	return evs
}

func (p *geminiParser) Line(line []byte) Output {
	var l geminiLine
	if err := json.Unmarshal(line, &l); err != nil || l.Type == "" {
		return Output{}
	}
	var out Output
	if l.Type == "message" && l.Role == "assistant" {
		// The CLI streams its reply in pieces and never sends it whole: the
		// pieces are shown live and joined into one message at the next
		// other event.
		p.text.WriteString(l.Content)
		if l.Content != "" {
			out.Deltas = []Delta{{Text: l.Content}}
		}
		return out
	}
	out.Events = p.flush(nil)
	switch l.Type {
	case "init":
		out.Ref = l.SessionID
		p.turnEnded = false
	case "tool_use":
		out.Events = append(out.Events, event(core.EventToolUse, toolUseData{ID: l.ToolID, Name: l.ToolName, Input: rawOrNull(l.Parameters)}))
	case "tool_result":
		output := l.Output
		if len(output) == 0 {
			output = l.Error
		}
		out.Events = append(out.Events, event(core.EventToolResult, toolResultData{ID: l.ToolID, Output: rawOrNull(output), IsError: l.Status == "error"}))
	case "error":
		// Not fatal: loop detection, a blocked stop, turn limits.
		p.lastError = l.Message
		out.Events = append(out.Events, event(core.EventError, map[string]any{"message": l.Message, "warning": l.Severity == "warning"}))
	case "result":
		if len(l.Stats) > 0 {
			out.Events = append(out.Events, core.Event{Kind: core.EventUsage, Data: l.Stats})
		}
		p.turnEnded = true
		out.Turn = &TurnEnd{}
		if l.Status != "success" {
			msg := geminiErrorMessage(l.Error)
			if msg == "" {
				msg = firstNonEmpty(p.lastError, "gemini reported status "+l.Status)
			}
			out.Events = append(out.Events, event(core.EventError, errorData{msg}))
			out.Turn = &TurnEnd{Failed: true, Message: msg, Limit: geminiLimit(msg)}
		}
	}
	return out
}

func geminiErrorMessage(raw json.RawMessage) string {
	var e struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return ""
	}
	return e.Message
}

func (p *geminiParser) Exit(code int, stderr string, interrupted bool) Output {
	out := Output{Events: p.flush(nil)}
	if p.turnEnded {
		return out
	}
	// On SIGINT the CLI cleans up and exits 0 without a result line.
	if interrupted {
		out.Turn = &TurnEnd{Interrupted: true, Message: "interrupted"}
		return out
	}
	tail := lastLines(stderr, 5)
	var msg string
	switch code {
	case 41:
		msg = "gemini is not logged in for this account: " + firstNonEmpty(tail, "authentication required")
	case 42:
		msg = "gemini rejected the input: " + tail
	case 52:
		msg = "gemini configuration error: " + tail
	case 55:
		msg = "gemini refused the working directory as untrusted: " + tail
	case 0:
		msg = "gemini exited without reporting a result"
	default:
		msg = firstNonEmpty(tail, p.lastError, fmt.Sprintf("gemini exited with status %d", code))
	}
	out.Turn = &TurnEnd{Failed: true, Message: msg, Limit: geminiLimit(msg + "\n" + stderr),
		NoRetry: code == 41 || code == 42 || code == 52 || code == 55}
	return out
}

// Quota errors carry no code in the output, and the exit status is the HTTP
// status modulo 256, so the text is all there is (googleQuotaErrors.ts).
var geminiLimitRe = regexp.MustCompile(`(?i)exhausted your (daily )?quota|quota exceeded|QUOTA_EXHAUSTED|RESOURCE_EXHAUSTED|RATE_LIMIT_EXCEEDED|INSUFFICIENT_G1_CREDITS_BALANCE`)
var geminiRetryRe = regexp.MustCompile(`(?i)retry (?:after|in) ([0-9hms.]+[hms])`)

func geminiLimit(msg string) *Limit {
	if !geminiLimitRe.MatchString(msg) {
		return nil
	}
	l := &Limit{Message: strings.TrimSpace(firstLine(msg))}
	if m := geminiRetryRe.FindStringSubmatch(msg); m != nil {
		if d, err := time.ParseDuration(strings.TrimSuffix(m[1], ".")); err == nil && d > 0 {
			l.Until = now().Add(d)
		}
	}
	return l
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func firstNonEmpty(candidates ...string) string {
	for _, c := range candidates {
		if strings.TrimSpace(c) != "" {
			return c
		}
	}
	return ""
}
