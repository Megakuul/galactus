package agent

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// MemoryFiles are the project memory files (requirement R3.1), relative to
// the working tree.
var MemoryFiles = []string{"docs/STATUS.md", "docs/DECISIONS.md", "docs/IDEA.md", "docs/REQUIREMENTS.md"}

// MemoryReminder is what the agent is told when a turn changed files without
// bringing the project memory up to date. The CLI's own end-of-turn hook
// sends it where that exists; otherwise the session manager sends it as one
// automatic follow-up turn.
const MemoryReminder = "Before you stop: this turn changed files in the repository, but the project memory was not updated. " +
	"Update docs/STATUS.md so it describes the current state (what is done, what is in progress, what is next), " +
	"and docs/DECISIONS.md, docs/REQUIREMENTS.md or docs/IDEA.md if this turn decided or changed anything they cover. " +
	"These files hold the current state, not a log of the conversation. Then commit your work, including the memory files. " +
	"If the memory really needs no change, say so in one sentence and stop."

// BriefReminder is what the agent is told when a turn changed files for a
// message whose meaning it has not written down (docs/ARCHITECTURE.md, "What
// the user really wants").
const BriefReminder = "Before you stop: you changed files for a message of the user, but did not file how you understood it. " +
	"Do it now with `galactus brief` (see `galactus brief --help`; `--small` for a tiny change, `--same` if the message belongs to the brief you filed). " +
	"Play the examples through against what you built, and change it where the result is not what a reasonable person would expect. " +
	"Then bring the project memory (docs/STATUS.md and the others) up to date if you have not, and commit."

// briefDenied is the answer to an edit before that.
const briefDenied = "Not yet: first work out what the user really wants and file it with `galactus brief` (`galactus brief --help`), then edit. " +
	"A tiny change: `galactus brief --small \"what it is\"`. A message that belongs to the brief you filed: `galactus brief --same`."

// briefDueFile marks, in the state directory, a message whose brief is due.
const briefDueFile = "brief-due"

// BriefFiled lets the session's agent edit.
func BriefFiled(stateDir string) error {
	if err := os.Remove(filepath.Join(stateDir, briefDueFile)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

//go:embed hook.sh
var hookScript string

const hookFile = "hook.sh"

// installHook writes the end-of-turn hook into s.InstallDir. decisions are
// the hook-protocol words for "do not stop yet" the session's CLI may be
// answered with.
func installHook(s Session, decisions ...string) error {
	if s.InstallDir == "" || s.StateDir == "" {
		return fmt.Errorf("agent: install needs InstallDir and StateDir")
	}
	script := strings.ReplaceAll(hookScript, "@STATE@", shellQuote(s.StateDir))
	script = strings.ReplaceAll(script, "@MEMORY_PATTERN@", strings.Join(MemoryFiles, " | "))
	if err := os.WriteFile(filepath.Join(s.InstallDir, hookFile), []byte(script), 0o755); err != nil {
		return err
	}
	for _, d := range decisions {
		// One line, so the hook can print it with the shell's read builtin.
		for name, reason := range map[string]string{"stop-": MemoryReminder, "brief-": BriefReminder} {
			if err := writeAnswer(s, name+d, map[string]string{"decision": d, "reason": reason}); err != nil {
				return err
			}
		}
	}
	deny := map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": briefDenied,
	}}
	for kind, answer := range map[core.AgentKind]any{
		core.AgentClaude: deny, core.AgentCodex: deny,
		core.AgentAntigravity: map[string]string{"decision": "deny", "reason": briefDenied},
	} {
		if err := writeAnswer(s, "edit-"+string(kind), answer); err != nil {
			return err
		}
	}
	return nil
}

func writeAnswer(s Session, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.InstallDir, name+".json"), append(b, '\n'), 0o644)
}

// HookArgv is the command that runs the installed hook script in the given
// mode ("base", "base due" or "check") from the session manager, inside the
// sandbox.
func HookArgv(s Session, mode ...string) []string {
	return append([]string{"/bin/sh", filepath.Join(s.InstallDir, hookFile)}, mode...)
}

// HookRan reports whether the CLI's own end-of-turn hook ran since the last
// "base". If it did, it has already done the memory check for the turn.
func HookRan(s Session) bool {
	_, err := os.Stat(filepath.Join(s.StateDir, "hook-ran"))
	return err == nil
}

// editHookCommand is the shell command line a CLI is configured to run before
// it edits a file: no edits before the request is understood. Commands can
// still write files; the check at the end of the turn sees that.
func editHookCommand(s Session, kind core.AgentKind) string {
	return "cd " + shellQuote(s.WorkDir) + " && /bin/sh " + shellQuote(filepath.Join(s.InstallDir, hookFile)) + " edit " + string(kind)
}

// stopHookCommand is the shell command line a CLI is configured to run as
// its end-of-turn hook.
func stopHookCommand(s Session, decision string) string {
	return "/bin/sh " + shellQuote(filepath.Join(s.InstallDir, hookFile)) + " stop " + decision
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// writeInstructions puts the session's instruction text where the command
// line points the CLI to, or removes the file when there is none.
func writeInstructions(path, text string) error {
	if text == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return os.WriteFile(path, []byte(text), 0o644)
}
