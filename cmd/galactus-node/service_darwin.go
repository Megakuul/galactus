package main

// Written from launchd's documentation and packaging/macos/install.sh, which
// it mirrors; not run on a real Mac.

import (
	"os"
	"path/filepath"
	"strings"
)

func platformSupported() error          { return nil }
func platformPreflight(e *svcEnv) error { return nil }

func plistPath(e *svcEnv) string {
	return filepath.Join(e.home, "Library", "LaunchAgents", agentLabel+".plist")
}

func agentTarget(e *svcEnv) string { return "gui/" + e.uid + "/" + agentLabel }

func platformActive(e *svcEnv) bool {
	out, err := e.run("launchctl", "print", agentTarget(e))
	return err == nil && strings.Contains(out, "state = running")
}

func platformInstall(e *svcEnv) error {
	pinStorePath(e)
	path := plistPath(e)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(renderPlist(e.exe, e.stateDir, e.home, e.user)), 0o644); err != nil {
		return err
	}
	e.say("Wrote %s", path)
	e.say("  starts:  %s run --state-dir %s", e.exe, e.stateDir)
	// Unload a previous copy first: bootstrap refuses a label that is
	// already loaded.
	e.run("launchctl", "bootout", agentTarget(e))
	e.run("launchctl", "enable", agentTarget(e))
	if out, err := e.run("launchctl", "bootstrap", "gui/"+e.uid, path); err != nil {
		e.say("NOT STARTED: %v. A LaunchAgent can only be loaded into a desktop session: log in at this Mac (not only over SSH) and run:", commandFailed(out, err, "launchctl", "bootstrap", "gui/"+e.uid, path))
		e.say("    launchctl bootstrap gui/%s %s", e.uid, path)
		return nil
	}
	e.say("Loaded %s: the helper runs while you are logged in at this Mac and starts again at every login (log: ~/Library/Logs/galactus-node.log).", agentLabel)
	e.say("Jobs on macOS are never isolated: they run as you (docs/node-install.md, macOS).")
	return nil
}

func platformUninstall(e *svcEnv) error {
	path := plistPath(e)
	e.run("launchctl", "bootout", agentTarget(e))
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	} else if err != nil {
		e.say("No service installed by this command (%s does not exist).", path)
	} else {
		e.say("Stopped and removed the LaunchAgent (%s).", path)
	}
	if err := os.Remove(filepath.Join(e.stateDir, gcRootName)); err == nil {
		e.say("Removed the garbage collector root %s.", filepath.Join(e.stateDir, gcRootName))
	}
	e.say("The enrolment and the workspaces in %s are untouched: `galactus-node run` still connects as this node.", e.stateDir)
	return nil
}

func platformStatus(e *svcEnv) svcState {
	st := svcState{what: "LaunchAgent " + agentLabel, file: plistPath(e)}
	b, err := os.ReadFile(st.file)
	if err != nil {
		return st
	}
	st.installed = true
	// The first <string> after ProgramArguments is the program.
	if _, rest, ok := strings.Cut(string(b), "<key>ProgramArguments</key>"); ok {
		if _, rest, ok = strings.Cut(rest, "<string>"); ok {
			st.exe, _, _ = strings.Cut(rest, "</string>")
		}
	}
	out, err := e.run("launchctl", "print", agentTarget(e))
	switch {
	case err != nil:
		st.enabled = "not loaded in this login session (launchctl bootstrap gui/" + e.uid + " " + st.file + ")"
		st.running = "not running"
	case strings.Contains(out, "state = running"):
		st.enabled = "loaded: at every login, while you are logged in"
		st.running = "running"
	default:
		st.enabled = "loaded: at every login, while you are logged in"
		st.running = "not running (log: ~/Library/Logs/galactus-node.log)"
	}
	return st
}

// platformStop unloads the agent; launchd loads its file again at the next
// login.
func platformStop(e *svcEnv) error {
	if out, err := e.run("launchctl", "bootout", agentTarget(e)); err != nil && platformActive(e) {
		return commandFailed(out, err, "launchctl", "bootout", agentTarget(e))
	}
	return nil
}

func platformStart(e *svcEnv) error {
	if platformActive(e) {
		return nil
	}
	if out, err := e.run("launchctl", "bootstrap", "gui/"+e.uid, plistPath(e)); err != nil {
		return commandFailed(out, err, "launchctl", "bootstrap", "gui/"+e.uid, plistPath(e))
	}
	return nil
}
