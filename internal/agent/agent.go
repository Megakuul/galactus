// Package agent holds the only agent-specific code of Galactus: one Adapter
// per coding-agent CLI. An adapter knows how to start the unmodified CLI
// headless, how to read its output, and how to hook into its own extension
// points. It never reimplements or restricts the CLI's loop.
//
// What the adapters rely on was researched in docs/spikes/agent-clis.md,
// which also lists what could not be verified against a logged-in CLI.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// ErrNotSupported marks something a CLI cannot do (or that could not be
// established well enough to build on). Errors wrapping it explain what.
var ErrNotSupported = errors.New("not supported by this agent CLI")

// Session is what an adapter needs to know about the session it builds
// commands for. All paths are the same inside and outside the sandbox.
type Session struct {
	// Bin is the absolute path of the CLI.
	Bin string
	// WorkDir is the session's working tree.
	WorkDir string
	// ConfigDir is the account's config/credential home (core.Account.ConfigDir).
	ConfigDir string
	// InstallDir is where Install put the session's hook and settings files.
	// The agent can read but not write it.
	InstallDir string
	// StateDir is a directory private to the session that the agent can
	// write; the end-of-turn hook keeps its markers there.
	StateDir string
	// Ref is the CLI's own conversation ID; empty before the first turn.
	Ref string
	// RefAssigned is true when Ref was chosen by Galactus (NewRef) and the
	// CLI has not created that conversation yet.
	RefAssigned bool
	// Model and Effort are the session's model selection and reasoning
	// effort, passed to the CLI the way it expects; empty means the CLI's
	// own default. An adapter whose CLI has no such knob ignores the field.
	Model  string
	Effort string
	// Instructions is the composed instruction text (Galactus rules and the
	// user's global defaults) for an adapter that places it in a
	// per-session, user-level location of its CLI (see UserInstructions).
	// Empty when the instructions were written into the working tree.
	Instructions string
	// NoAttribution: the project forbids traces of the agent in commits and
	// pull requests, so the CLI's own attribution (Co-Authored-By trailers,
	// "Generated with" lines) is switched off where the CLI has a switch.
	// Only Claude Code has one; the project's push check covers the rest.
	NoAttribution bool
	// NoTools: Look answers from the prompt alone, without any tool, where
	// the CLI has a switch for that.
	NoTools bool
	// Sandboxed: the CLI sees the directories above at exactly these paths,
	// also those that are symbolic links outside of the sandbox.
	Sandboxed bool
	// ReadDirs are directories outside WorkDir that a Looker may read.
	ReadDirs []string
}

// Command is a process to run inside the session's sandbox.
type Command struct {
	Argv []string
	// Env are additions to the session environment.
	Env []string
	// Stdin is written to the process's stdin right after start.
	Stdin []byte
	// CloseStdin closes stdin after writing Stdin. CLIs that take one prompt
	// per process wait for end of input.
	CloseStdin bool
}

// Adapter hides the differences between the agent CLIs.
type Adapter interface {
	Kind() core.AgentKind

	// LongLived reports whether one headless process serves many turns, with
	// user messages written to its stdin (Input), or whether every turn is
	// its own process resumed on the conversation (Headless with a prompt).
	LongLived() bool

	// NewRef returns a fresh conversation ID if the CLI lets the caller
	// choose it, or "" if the CLI assigns it and reports it in its output.
	NewRef() string

	// Install writes the session's end-of-turn hook and permission
	// configuration into s.InstallDir. Nothing is written to the working
	// tree or the account's config directory.
	Install(s Session) error

	// Headless returns the command for a headless process. For per-turn
	// CLIs prompt is the turn's user message; long-lived CLIs ignore it.
	Headless(s Session, prompt string) (Command, error)

	// Input encodes one user message for the stdin of a long-lived process.
	Input(text string) ([]byte, error)

	// InterruptInput returns what to write to a long-lived process's stdin
	// to stop the current turn while keeping the process, or nil if the CLI
	// is interrupted with SIGINT.
	InterruptInput() []byte

	// NewParser returns a parser for the stdout of one headless process.
	NewParser() Parser

	// Attach returns the interactive command that continues the session's
	// conversation on a terminal.
	Attach(s Session) (Command, error)

	// Login returns the CLI's interactive login for the account whose
	// config directory is s.ConfigDir.
	Login(s Session) (Command, error)

	// Usage reads the account's subscription usage from what the CLI left
	// on disk after a turn, where a CLI records it. ok is false when
	// nothing is known.
	Usage(s Session) (u core.Usage, ok bool)
}

// UserInstructions is implemented by adapters that can give their CLI
// Session.Instructions from a per-session location outside the working tree
// (written by Install, referenced by the command line). For adapters without
// it the session manager has the instructions written into the working tree.
type UserInstructions interface {
	UserInstructions() bool
}

// HomeLinks is implemented by adapters whose CLI only looks for its files
// under $HOME: it names entries of the session's home directory that must be
// links to somewhere else, by name relative to the home and absolute
// target. The session manager creates them (LinkHome) before it starts a
// process; the targets have to lie in a directory the sandbox shows, in
// practice the account's ConfigDir.
type HomeLinks interface {
	HomeLinks(s Session) map[string]string
}

// LinkHome creates the links an adapter wants in the home directory used for
// its processes. A target that does not exist is created as a directory. An
// entry that exists and is not the wanted link is an error: nothing of the
// user's is replaced.
func LinkHome(a Adapter, s Session, home string) error {
	hl, ok := a.(HomeLinks)
	if !ok {
		return nil
	}
	for name, target := range hl.HomeLinks(s) {
		if name == "" || filepath.IsAbs(name) || strings.Contains(name, "..") || !filepath.IsAbs(target) {
			return fmt.Errorf("agent: bad home link %q -> %q", name, target)
		}
		if err := os.MkdirAll(target, 0o700); err != nil {
			return err
		}
		link := filepath.Join(home, name)
		if got, err := os.Readlink(link); err == nil && got == target {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			return err
		}
		if err := os.Symlink(target, link); err != nil {
			return fmt.Errorf("agent: home entry %s cannot be linked to %s: %w", link, target, err)
		}
	}
	return nil
}

// PrivateDirs is implemented by adapters whose CLI writes what it does into
// the account's directory and cannot be told to write elsewhere. The session
// manager mounts a directory of the session over each of these, so that no
// conversation is left with the account or seen by another session.
type PrivateDirs interface {
	// PrivateDirs returns the directory of the account they are in, their
	// names, and files beside them that have to be links into one of them
	// (name to relative target).
	PrivateDirs(account string) (base string, dirs []string, links map[string]string)
	// ConversationFiles are the paths, relative to base, that hold the
	// conversation ref.
	ConversationFiles(ref string) []string
}

// UsageCommand is implemented by adapters whose CLI reports the account's
// subscription usage through a command of its own rather than in its output
// or on disk. The session manager runs the command in the session's sandbox
// after a turn and hands its stdout to ParseUsage.
type UsageCommand interface {
	UsageCommand(s Session) (Command, bool)
	ParseUsage(stdout []byte) (core.Usage, bool)
}

// EgressHosts is implemented by adapters that know which hosts their CLI
// must reach (model provider, login, telemetry). The patterns are added to
// the session's network allowlist when egress filtering is on; "*.host"
// matches every subdomain.
type EgressHosts interface {
	EgressHosts() []string
}

// Parser turns the output of one headless process into events.
type Parser interface {
	// Line handles one line of stdout.
	Line(line []byte) Output
	// Exit is called once after the process has ended and all its output
	// was handed to Line. It returns events still held back and, in Turn,
	// how a turn that was still running ended, classifying what the CLI only
	// says on stderr or through its exit status. The caller ignores Turn if
	// no turn was running. interrupted tells that Galactus asked the turn to
	// stop.
	Exit(code int, stderr string, interrupted bool) Output
}

// Output is what one line of CLI output means.
type Output struct {
	// Events are the events to record, in order. Only Kind and Data are set.
	// The line itself is recorded as core.EventRaw by the caller.
	Events []core.Event
	// Ref is the CLI's conversation ID, when the line carries it.
	Ref string
	// Turn is set when the line ends the current turn.
	Turn *TurnEnd
	// Usage is set when the line reports subscription usage numbers.
	Usage *core.Usage

	// Deltas are streaming pieces of the message being written. They are
	// shown live and never stored; the complete message follows in Events.
	Deltas []Delta
	// Transient marks a line that only carries streaming pieces or progress
	// counters. The caller does not record it as core.EventRaw: there is one
	// per token.
	Transient bool
	// TurnStart is set when the line opens a turn. A long-lived CLI opens
	// turns on its own for background work; the caller tells those apart by
	// whether it sent a message.
	TurnStart bool
	// Tasks is set when the line reports the background work the CLI has in
	// flight (shells, sub-agents) that outlives the current turn: the
	// complete list, empty when the last one ended.
	Tasks *[]Task
	// Notices are things the CLI did that the user should see in the
	// session's stream but that are not conversation: compaction, the end of
	// a background task. The caller records them as state events.
	Notices []Notice
}

// Delta is one streaming piece. Exactly one of the three shapes: text
// (Thinking false), reasoning text (Thinking true), or a tool call the model
// has started to write (Tool set; Text then carries pieces of its input as
// raw JSON text, empty in the announcing delta).
type Delta struct {
	Text     string
	Thinking bool
	Tool     *ToolRef
	// Parent is the tool call of the sub-agent that is writing, or "".
	Parent string
}

// ToolRef names a tool call.
type ToolRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Task is one piece of background work a CLI reports as in flight.
type Task struct {
	ID          string `json:"id"`
	Kind        string `json:"kind,omitempty"` // the CLI's word, e.g. local_bash, local_agent
	Description string `json:"description,omitempty"`
}

// Notice is something to tell the user outside the conversation.
type Notice struct {
	Detail string
	// Data is merged into the state event, e.g. {"compaction": {...}}.
	Data map[string]any
}

// TurnEnd says how a turn ended.
type TurnEnd struct {
	// Failed: the turn ended with an error. Message explains.
	Failed bool
	// Interrupted: the turn was stopped on request.
	Interrupted bool
	Message     string
	// Limit is set when the account's usage limit stopped the turn.
	Limit *Limit
	// NotLoggedIn: the account has no usable login (any more), so nothing
	// but a login helps it. Failed and NoRetry are set too.
	NotLoggedIn bool `json:",omitempty"`
	// Spontaneous: the turn was not started by a user message but by the CLI
	// itself (the end of a background task). It ends a turn the caller is
	// waiting for only if it Answered its message.
	Spontaneous bool
	// Answered: the CLI took a user message into a turn it had started by
	// itself. No other result follows for that message.
	Answered bool `json:",omitempty"`
	// NoRetry: the process ended for a reason that starting it again cannot
	// change (not logged in, rejected input). Without it a process that died
	// instead of finishing its turn is restarted once.
	NoRetry bool
	// Refusal is set when the safety filter of the model's provider stopped
	// the model: RefusalCyber, RefusalUnnamed or the provider's name for
	// something else. A turn that another model then finished has not Failed.
	Refusal string `json:",omitempty"`
}

// What a provider's filter took a request for, as far as Galactus cares.
const (
	RefusalCyber   = "cyber"   // an attack on computers
	RefusalBio     = "bio"     // biological risk
	RefusalUnnamed = "unnamed" // the provider did not say

	RefusalDecompiling = "decompiling"
	RefusalCopyright   = "copyright"
)

var (
	decompilingRe = regexp.MustCompile(`(?i)\b(?:de-?compil|dekompil|disassembl|reverse[- ]engineer|jadx\b|apktool\b|ghidra\b)`)
	copyrightRe   = regexp.MustCompile(`(?i)\bcopyright(?:s|ed)?\b|\burheberrecht|\b(?:song )?lyrics\b|\bliedtext`)
)

// HarmlessRefusal says whether text is about something that models often
// refuse although it attacks nobody: RefusalDecompiling, RefusalCopyright or
// "". The providers have no name for these, or count them as RefusalCyber.
func HarmlessRefusal(text string) string {
	switch {
	case decompilingRe.MatchString(text):
		return RefusalDecompiling
	case copyrightRe.MatchString(text):
		return RefusalCopyright
	}
	return ""
}

// loginFailed is the end of a turn on an account without a usable login.
func loginFailed(msg string) *TurnEnd {
	return &TurnEnd{Failed: true, Message: msg, NotLoggedIn: true, NoRetry: true}
}

// Limit is a usage limit reported by a CLI.
type Limit struct {
	// Until is when the limit lifts; zero if the CLI did not say.
	Until   time.Time
	Message string
}

// For returns the adapter for an agent kind.
func For(kind core.AgentKind) (Adapter, error) {
	switch kind {
	case core.AgentClaude:
		return Claude{}, nil
	case core.AgentCodex:
		return Codex{}, nil
	case core.AgentGemini:
		return Gemini{}, nil
	case core.AgentAntigravity:
		return Antigravity{}, nil
	}
	return nil, fmt.Errorf("unknown agent kind %q", kind)
}

// event builds an Output event; data must marshal.
func event(kind core.EventKind, data any) core.Event {
	b, err := json.Marshal(data)
	if err != nil {
		b, _ = json.Marshal(map[string]string{"message": "galactus: unencodable event: " + err.Error()})
		kind = core.EventError
	}
	return core.Event{Kind: kind, Data: b}
}

type textData struct {
	Text string `json:"text"`
}

type toolUseData struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type toolResultData struct {
	ID      string          `json:"id"`
	Output  json.RawMessage `json:"output"`
	IsError bool            `json:"is_error"`
}

type errorData struct {
	Message string `json:"message"`
}

func rawOrNull(r json.RawMessage) json.RawMessage {
	if len(r) == 0 {
		return json.RawMessage("null")
	}
	return r
}

func jsonString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// unknownUsage is a Usage in which nothing is known yet.
func unknownUsage(now time.Time) core.Usage {
	return core.Usage{WindowPercent: -1, WeeklyPercent: -1, UpdatedAt: now}
}

// now is a variable so tests get stable times.
var now = time.Now

// SkillsDir is implemented by adapters whose CLI reads user-level Agent
// Skills (<name>/SKILL.md) from a directory inside the session's private
// config directory. The session manager writes the skills of the project's
// audience profile there, never into the working tree.
//
// [RUN] Claude Code 2.1.347 lists a skill in $CLAUDE_CONFIG_DIR/skills in
// the init event of `claude -p --output-format stream-json`; Codex 0.177.4
// lists one in $CODEX_HOME/skills in `codex debug prompt-input`.
// Antigravity is left out on purpose: its only location is
// $HOME/.gemini/antigravity-cli/skills, and .gemini is a link into the
// account's directory (HomeLinks), shared by every session of the account.
type SkillsDir interface {
	SkillsDir(s Session) string
}

// Asider is implemented by adapters whose CLI can branch a conversation: a
// copy that knows everything said so far, is asked something on the side,
// and leaves the conversation itself as it was.
type Asider interface {
	// NewAsideRef returns the conversation ID for a new branch.
	NewAsideRef() string
	// Aside returns the command that puts question to the branch ref and
	// exits after the answer. first is true for the question that creates
	// the branch from the conversation s.Ref. The process must not be able
	// to change the working tree.
	Aside(s Session, ref string, first bool, question string) (Command, error)
	// AsideFiles lists what the CLI stored for the branch, for removal.
	AsideFiles(s Session, ref string) []string
}

// Looker is implemented by adapters whose CLI has a mode that only looks: one
// prompt, one answer, no change to the working tree. Session.Ref and
// RefAssigned name the conversation as for Headless. The project chat uses
// it; for a CLI that starts one process per turn anyway, Headless with the
// tree mounted read-only does the same.
type Looker interface {
	Look(s Session, prompt string) (Command, error)
}

// AsidePreface opens every side question, so the model answers it instead
// of carrying on with the work it was in the middle of.
const AsidePreface = "[A side question from the user, asked in a separate window. The work above continues elsewhere without you: do not continue it, do not change any file and do not run anything that changes state. Answer the question from what you know of this conversation, reading files if that is needed, briefly and in plain language.]\n\n"
