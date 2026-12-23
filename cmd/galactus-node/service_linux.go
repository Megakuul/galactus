package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func platformSupported() error { return nil }

func unitPath(e *svcEnv) string {
	base := e.getenv("XDG_CONFIG_HOME")
	if base == "" || !filepath.IsAbs(base) {
		base = filepath.Join(e.home, ".config")
	}
	return filepath.Join(base, "systemd", "user", unitName)
}

func (e *svcEnv) systemctl(args ...string) (string, error) {
	return e.run("systemctl", append([]string{"--user"}, args...)...)
}

func platformActive(e *svcEnv) bool {
	out, _ := e.systemctl("is-active", unitName)
	return out == "active" || out == "activating" || out == "reloading"
}

// platformPreflight refuses to put a second service over one the system's
// configuration already defines: a unit in the user's directory would
// silently take the place of the NixOS module's.
func platformPreflight(e *svcEnv) error {
	for _, p := range e.systemUnits {
		if _, err := os.Stat(p); err == nil {
			return fmt.Errorf("this machine already has a galactus-node service from its system configuration (%s, on NixOS the services.galactus-node module). A unit installed by this command would replace it for you, so nothing was changed: pass options through the system configuration instead (docs/deploy.md), and owner settings with `galactus-node config`", p)
		}
	}
	return nil
}

// servicePath is the PATH the service gets. A user service starts with
// systemd's minimal one, and the interactive PATH of whoever runs this is
// full of things that are gone tomorrow (nix shells, virtualenvs); so it is
// the fixed places a helper needs, as in packaging/linux and
// nix/node-module.nix: the setuid newuidmap/newgidmap wrappers of NixOS
// first, the helper's own directory, the user's and the system's profiles.
// Directories of the tools the runner starts are added when they are found
// somewhere else today.
func servicePath(e *svcEnv) []string {
	dirs := []string{}
	add := func(d string, always bool) {
		if d == "" || slices.Contains(dirs, d) {
			return
		}
		if !always {
			if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
				return
			}
		}
		dirs = append(dirs, d)
	}
	add("/run/wrappers/bin", false)
	add(filepath.Dir(e.exe), true)
	add(filepath.Join(e.home, ".local/bin"), true)
	add(filepath.Join(e.home, ".nix-profile/bin"), true)
	add(filepath.Join(e.home, ".local/state/nix/profile/bin"), false)
	add("/etc/profiles/per-user/"+e.user+"/bin", false)
	add("/nix/var/nix/profiles/default/bin", true)
	add("/run/current-system/sw/bin", false)
	for _, d := range []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		add(d, true)
	}
	for _, tool := range serviceTools {
		p, err := e.lookPath(tool)
		if err != nil {
			continue
		}
		// A store path on today's PATH comes from a shell that will not
		// exist when the service starts, and nothing keeps it alive.
		if d := filepath.Dir(p); nixStorePath(d) == "" {
			add(d, false)
		}
	}
	return dirs
}

// serviceTools are the programs the helper starts by name: the container
// runtime and what rootless containers need, Nix and git for workspaces,
// systemd-run for limits without containers, systemd-inhibit against sleep, lspci for the hardware report.
var serviceTools = []string{"podman", "newuidmap", "newgidmap", "nix", "git", "systemd-run", "systemd-inhibit", "lspci"}

func onPath(dirs []string, tool string) bool {
	for _, d := range dirs {
		if fi, err := os.Stat(filepath.Join(d, tool)); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}

func platformInstall(e *svcEnv) error {
	pinStorePath(e)
	dirs := servicePath(e)
	unit := renderUnit(e.exe, e.stateDir, strings.Join(dirs, ":"))
	path := unitPath(e)
	wasActive := platformActive(e)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(unit), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	e.say("Wrote %s", path)
	e.say("  starts:  %s run --state-dir %s", e.exe, e.stateDir)
	e.say("  PATH:    %s", strings.Join(dirs, ":"))
	var missing []string
	for _, tool := range []string{"podman", "nix", "git"} {
		if tool == "podman" && bundledPodman != "" {
			continue
		}
		if !onPath(dirs, tool) {
			missing = append(missing, tool)
		}
	}
	if len(missing) > 0 {
		e.say("  not on that PATH: %s. Without podman jobs are isolated with the bubblewrap the helper brings along, which does not do for --isolation=strong; without nix and git, projects with a flake cannot build their toolchain.", strings.Join(missing, ", "))
	}

	byHand := fmt.Sprintf("systemctl --user daemon-reload && systemctl --user enable --now %s", unitName)
	steps := [][]string{{"daemon-reload"}, {"enable", "--now", unitName}}
	if wasActive {
		// enable --now leaves a running service as it is; it has to pick
		// up the new unit.
		steps = append(steps, []string{"restart", unitName})
	}
	for _, args := range steps {
		if out, err := e.systemctl(args...); err != nil {
			return fmt.Errorf("the unit is written, but systemd's user manager did not take it: %w. This happens in a session without one (su, sudo -u, some SSH setups). Log in as %s and run: %s", commandFailed(out, err, "systemctl", append([]string{"--user"}, args...)...), e.user, byHand)
		}
	}
	e.say("Enabled and started %s (systemctl --user status galactus-node; logs: journalctl --user -u galactus-node -f).", unitName)

	// Lingering: without it the user manager, and the helper with it, only
	// lives while the user is logged in.
	if out, _ := e.run("loginctl", "show-user", e.user, "--property=Linger", "--value"); out == "yes" {
		e.say("Lingering is on for %s: the service starts at boot and keeps running after you log out.", e.user)
	} else if out, err := e.run("loginctl", "--no-ask-password", "enable-linger", e.user); err != nil {
		if out != "" {
			out = " (" + out + ")"
		}
		e.say("NOT DONE: the service runs only while %s is logged in. Starting it at boot and keeping it after logout needs lingering, which needs an administrator%s. Run once:", e.user, out)
		e.say("    sudo loginctl enable-linger %s", e.user)
	} else {
		e.say("Turned on lingering for %s: the service starts at boot and keeps running after you log out.", e.user)
	}
	if e.nixOS {
		e.say("\nOn NixOS the declarative way is better: the services.galactus-node module (nix/node-module.nix, docs/deploy.md) runs this same user service and also sets up what this command cannot, because it needs root: rootless podman, subordinate ids and cgroup delegation, which is what makes jobs run in containers with enforced limits. With the module in your configuration, remove this one with `galactus-node service uninstall`.")
	} else {
		e.say("\nJobs are isolated with rootless podman, or without it with the bubblewrap the helper brings along. Both take user namespaces, and core and memory limits that the kernel enforces take cgroup controllers delegated to your user; these are root's to set up (docs/node-install.md, Linux).")
	}
	return nil
}

func platformUninstall(e *svcEnv) error {
	path := unitPath(e)
	_, statErr := os.Stat(path)
	if statErr != nil {
		e.say("No service installed by this command (%s does not exist).", path)
	} else {
		if out, err := e.systemctl("disable", "--now", unitName); err != nil {
			e.say("warning: %v. If the helper still runs: systemctl --user stop %s", commandFailed(out, err, "systemctl", "--user", "disable", "--now", unitName), unitName)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		if out, err := e.systemctl("daemon-reload"); err != nil {
			e.say("warning: %v", commandFailed(out, err, "systemctl", "--user", "daemon-reload"))
		}
		e.say("Stopped and removed the service (%s).", path)
	}
	// The root is a symlink; removing it is what un-registers it.
	if err := os.Remove(filepath.Join(e.stateDir, gcRootName)); err == nil {
		e.say("Removed the garbage collector root %s.", filepath.Join(e.stateDir, gcRootName))
	}
	e.say("The enrolment and the workspaces in %s are untouched: `galactus-node run` still connects as this node. Lingering, if it was turned on, stays (undo: sudo loginctl disable-linger %s).", e.stateDir, e.user)
	return nil
}

func platformStatus(e *svcEnv) svcState {
	st := svcState{what: "systemd user service", file: unitPath(e)}
	b, err := os.ReadFile(st.file)
	if err != nil {
		for _, p := range e.systemUnits {
			if _, err := os.Stat(p); err == nil {
				st.notes = append(st.notes, "a galactus-node service from the system configuration exists ("+p+"); see `systemctl --user status galactus-node`")
			}
		}
		return st
	}
	st.installed = true
	st.exe = unitExec(string(b))
	if _, err := os.Stat(st.exe); err != nil {
		st.exe += " (MISSING: run `galactus-node service install` again from a helper that exists)"
	}
	enabled, err := e.systemctl("is-enabled", unitName)
	active, _ := e.systemctl("is-active", unitName)
	// is-enabled answers with one word; anything else is an error message
	// (no user manager in this session, no systemctl).
	if enabled == "" || strings.ContainsAny(enabled, " \n") {
		why := enabled
		if why == "" && err != nil {
			why = err.Error()
		}
		st.enabled = "unknown: systemd's user manager cannot be asked from this session (" + why + ")"
		st.running = "unknown"
		return st
	}
	linger, _ := e.run("loginctl", "show-user", e.user, "--property=Linger", "--value")
	switch {
	case enabled != "enabled":
		st.enabled = enabled + ": not started automatically (systemctl --user enable galactus-node)"
	case linger == "yes":
		st.enabled = "enabled: at boot, and it keeps running after logout (lingering is on)"
	default:
		st.enabled = "enabled: when " + e.user + " logs in, until logout (for boot and after logout: sudo loginctl enable-linger " + e.user + ")"
	}
	if active == "active" {
		st.running = "running"
	} else {
		st.running = "not running (" + active + "; journalctl --user -u galactus-node -e)"
	}
	return st
}

// platformStop leaves the service enabled: it is back at the next boot.
func platformStop(e *svcEnv) error {
	if out, err := e.systemctl("stop", unitName); err != nil {
		return commandFailed(out, err, "systemctl", "--user", "stop", unitName)
	}
	return nil
}

func platformStart(e *svcEnv) error {
	if out, err := e.systemctl("start", unitName); err != nil {
		return commandFailed(out, err, "systemctl", "--user", "start", unitName)
	}
	return nil
}
