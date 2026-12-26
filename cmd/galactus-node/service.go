package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/node/identity"
	"github.com/megakuul/galactus/internal/proto"
)

// `galactus-node service` keeps `galactus-node run` going without a
// terminal: a systemd user service on Linux, a LaunchAgent on macOS, a
// Windows service (service_windows.go). On Linux and macOS it is the same service the installers in packaging/ set up, for a helper that
// is already on the machine and enrolled (for instance one started with
// `nix run`). Everything it does is done as the user; the steps that need
// root are printed, never run. Windows services need an administrator.

const serviceUsage = `Usage:
  galactus-node service install [owner settings]
      run the helper in the background from now on: it starts when you log in
      (on Linux with lingering: at boot) and is restarted when it exits.
      Needs an enrolled node. Accepts the settings of "galactus-node config"
      (--isolation, --allow-screenshots=false, ...) and stores them.
  galactus-node service uninstall
      stop and remove that service. The enrolment and the workspaces stay.
  galactus-node service stop | start
      stop the helper and its jobs until the next start of the machine (macOS:
      the next login), or start it again now. Quitting the tray icon stops it.
  galactus-node service status
      whether the service is installed, enabled and running, which
      executable it starts, and what this machine's owner allows.

Every form accepts --state-dir, except on Windows, where the service has one
of its own. There, "service install" is "galactus-node setup": it takes that
command's options and also keeps the machine awake.
`

// svcEnv is the machine as the service commands see it. Tests replace the
// parts that would touch the real one.
type svcEnv struct {
	stateDir string
	home     string
	user     string
	uid      string
	// exe is the running helper, the program the service will start.
	exe string
	out io.Writer

	getenv   func(string) string
	lookPath func(string) (string, error)
	// run executes a program and returns its output, both streams.
	run func(name string, args ...string) (string, error)
	// systemUnits are unit files of a service set up by the system's
	// configuration (the NixOS module), which this command must not shadow.
	systemUnits []string
	nixOS       bool
	// keepPower: leave the machine's sleep settings alone.
	keepPower bool
	// sudo runs a shell script as root, asking for the password where there
	// is a terminal to ask on.
	sudo func(script string) error
	// etc is /etc.
	etc string
}

func newSvcEnv(stateDir string) (*svcEnv, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("cannot find your home directory: %w", err)
	}
	exe, err := installedExe()
	if err != nil {
		return nil, fmt.Errorf("cannot find the path of this program: %w", err)
	}
	e := &svcEnv{stateDir: stateDir, home: home, exe: exe, out: os.Stdout, getenv: os.Getenv, lookPath: exec.LookPath, run: runCommand,
		sudo: runSudo, etc: "/etc",
		systemUnits: []string{"/etc/systemd/user/" + unitName}}
	if u, err := user.Current(); err == nil {
		e.user, e.uid = u.Username, u.Uid
	}
	if e.user == "" {
		e.user = os.Getenv("USER")
	}
	_, err = os.Stat("/etc/NIXOS")
	e.nixOS = err == nil
	return e, nil
}

func runCommand(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// commandFailed words the failure of a command for the person who may have to run
// it by hand.
func commandFailed(out string, err error, name string, args ...string) error {
	if out != "" {
		out = ": " + out
	}
	return fmt.Errorf("`%s` failed (%v)%s", strings.Join(append([]string{name}, args...), " "), err, out)
}

func runSudo(script string) error {
	args := []string{"sh", "-c", script}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		args = append([]string{"-n"}, args...)
	} else {
		tty.Close()
	}
	cmd := exec.Command("sudo", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func (e *svcEnv) say(format string, args ...any) { fmt.Fprintf(e.out, format+"\n", args...) }

func cmdService(args []string) error {
	if is, err := unattended(args, cmdService); is {
		return err
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(os.Stderr, serviceUsage)
		return flag.ErrHelp
	}
	sub := args[0]
	if !slices.Contains([]string{"install", "uninstall", "status", "stop", "start"}, sub) {
		fmt.Fprint(os.Stderr, serviceUsage)
		return fmt.Errorf("unknown service command %q", sub)
	}
	if runtime.GOOS == "windows" && sub == "install" {
		return cmdSetup(args[1:])
	}
	fs := flag.NewFlagSet("service "+sub, flag.ContinueOnError)
	var c common
	c.register(fs, false)
	apply := func(*localConfig) (bool, error) { return false, nil }
	if sub == "install" {
		apply = consentFlags(fs)
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if c.stateDir == "" {
		// The service's node, whichever copy of the helper is asked.
		dir, err := serviceStateDir()
		if err != nil {
			return err
		}
		c.stateDir = dir
	}
	if err := c.resolve(); err != nil {
		return err
	}
	e, err := newSvcEnv(c.stateDir)
	if err != nil {
		return err
	}
	switch sub {
	case "install":
		return serviceInstall(e, apply)
	case "uninstall":
		removeTray(e)
		if err := platformUninstall(e); err != nil {
			return err
		}
		restoreSleep(e)
		return nil
	case "stop":
		return platformStop(e)
	case "start":
		return platformStart(e)
	}
	return serviceStatus(e)
}

func serviceInstall(e *svcEnv, apply func(*localConfig) (bool, error)) error {
	if err := platformSupported(); err != nil {
		return err
	}
	id, err := identity.Load(e.stateDir)
	if errors.Is(err, identity.ErrNotEnrolled) {
		return fmt.Errorf("this machine is not enrolled yet (no identity in %s). Enrol it first with the command from the control panel (Fleet, Add a node): galactus-node enrol --url <node URL> --token <one-time token>; then run `galactus-node service install` again", e.stateDir)
	}
	if err != nil {
		return err
	}
	local, err := loadConfig(e.stateDir)
	if err != nil {
		return err
	}
	if _, err := apply(&local); err != nil {
		return err
	}
	if err := platformPreflight(e); err != nil {
		return err
	}
	// One helper per state directory. If the service itself holds it, this
	// is a reinstall and the service is restarted below; anything else is a
	// helper in a terminal, which its owner has to stop: taking the node
	// from under it would kill its jobs without a word.
	if !platformActive(e) {
		unlock, err := lockState(e.stateDir)
		if err != nil {
			return fmt.Errorf("a galactus-node is already running for this node (state directory %s), most likely the `galactus-node run` from enrolling. Stop it first (Ctrl+C in its terminal), then run `galactus-node service install` again; nothing was changed", e.stateDir)
		}
		unlock()
	}
	// Stored even when no flag was given, so the file spells out every
	// decision the service runs with.
	if err := saveConfig(e.stateDir, local); err != nil {
		return err
	}
	e.say("Installing the background service for node %s (%s) at %s.", id.NodeID, id.Name, id.URL)
	if err := platformInstall(e); err != nil {
		return err
	}
	e.say("\nWhat you, the owner of this machine, allow the control plane (change with `galactus-node config`; the service applies it within seconds):")
	for _, l := range local.lines() {
		e.say("%s", l)
	}
	switch none := local.Isolation.Norm() == proto.IsolationNone; {
	case local.RequireIsolation && runtime.GOOS == "windows", local.Isolation == proto.IsolationStrong && runtime.GOOS != "linux":
		e.say("WARNING: this node runs no jobs: this system has no %s isolation for them. `galactus-node config --isolation=none` lets them run as the account of the service.", local.Isolation)
	case local.Isolation == proto.IsolationStrong && bundledPodman == "":
		if _, err := e.lookPath("podman"); err != nil {
			fix := "Install podman"
			if e.nixOS {
				fix = "Set `virtualisation.podman.enable = true;` in your NixOS configuration, run `nixos-rebuild switch`"
			}
			e.say("WARNING: this node runs no jobs: strong isolation takes podman, which is not installed. %s and run `systemctl --user restart galactus-node`; or `galactus-node config --isolation=standard`, which does with the bubblewrap that comes with the helper.", fix)
		}
	case runtime.GOOS == "windows":
		e.say("                 Jobs are not isolated on Windows: they run as the account of the service, not as you.")
	case !local.RequireIsolation && !none:
		e.say("                 `galactus-node status` shows whether jobs are isolated on this machine. Where they are not, they run as you; `galactus-node config --isolation=standard` allows only isolated ones.")
	}
	return nil
}

// svcState is what `service status` reports.
type svcState struct {
	what      string // e.g. "systemd user service"
	file      string
	installed bool
	enabled   string
	running   string
	exe       string
	notes     []string
}

func serviceStatus(e *svcEnv) error {
	st := platformStatus(e)
	switch {
	case st.what == "":
		e.say("service:         %s", strings.Join(st.notes, " "))
		st.notes = nil
	case !st.installed:
		e.say("service:         not installed (%s; `galactus-node service install` sets it up)", st.what)
	default:
		e.say("service:         installed (%s, %s)", st.what, st.file)
		e.say("starts:          %s", st.enabled)
		e.say("state:           %s", st.running)
		e.say("executable:      %s", st.exe)
	}
	for _, n := range st.notes {
		e.say("                 note: %s", n)
	}
	switch _, err := identity.Load(e.stateDir); {
	case errors.Is(err, identity.ErrNotEnrolled):
		e.say("enrolment:       not enrolled (state directory %s)", e.stateDir)
	case err != nil:
		e.say("enrolment:       broken: %v", err)
	}
	local, err := loadConfig(e.stateDir)
	if err != nil {
		e.say("owner settings:  unreadable; a running helper allows nothing extra and runs jobs only in containers: %v", err)
		return nil
	}
	for _, l := range local.lines() {
		e.say("%s", l)
	}
	e.say("                 `galactus-node status` shows the connection and how jobs run here.")
	return nil
}

// ------------------------------------------------------------ nix store

// nixStorePath returns the store object a path lies in
// ("/nix/store/<hash>-<name>"), or "" for a path outside the store.
func nixStorePath(p string) string {
	const store = "/nix/store/"
	if !strings.HasPrefix(p, store) {
		return ""
	}
	name, _, _ := strings.Cut(p[len(store):], "/")
	if name == "" {
		return ""
	}
	return store + name
}

const gcRootName = "helper-gcroot"

// pinStorePath keeps a helper that lives in the Nix store (one started with
// `nix run`) from being garbage collected under the service: nothing else
// refers to it once the terminal is closed. The root is a symlink in the
// state directory that Nix records as an indirect root.
func pinStorePath(e *svcEnv) {
	store := nixStorePath(e.exe)
	if store == "" {
		return
	}
	root := filepath.Join(e.stateDir, gcRootName)
	args := []string{"--realise", store, "--add-root", root}
	if out, err := e.run("nix-store", args...); err != nil {
		e.say("WARNING: the helper runs from the Nix store (%s) and could not be protected from garbage collection: %v.", store, commandFailed(out, err, "nix-store", args...))
		e.say("         The service is installed all the same, but the next `nix-collect-garbage` may delete the helper, and the service then fails to start.")
		e.say("         Either run that nix-store command yourself, or install the helper permanently (`nix profile install <flake>#galactus-node`, or the NixOS module) and run `service install` from there.")
		return
	}
	e.say("The helper runs from the Nix store; registered %s as a garbage collector root for %s.", root, store)
	e.say("The service always starts from this version, which installs newer signed builds next to its state and runs those (`galactus-node config --auto-update=false` turns that off).")
}

// ------------------------------------------------------- systemd (Linux)

const unitName = "galactus-node.service"

// unitTemplate is packaging/linux/galactus-node.service without its
// commentary; the settings are explained there and a test holds the two
// together. ExecStart and PATH are filled in for this machine.
const unitTemplate = `# galactus-node.service: the Galactus node helper as a systemd user service.
# Written by "galactus-node service install"; "galactus-node service
# uninstall" removes it, and installing again replaces it. What each setting
# is for: packaging/linux/galactus-node.service in the Galactus repository.

[Unit]
Description=Galactus node helper
Documentation=https://github.com/megakuul/galactus/blob/main/docs/node-install.md
StartLimitIntervalSec=0

[Service]
ExecStart=%s
Environment=%s
Restart=always
RestartSec=15
Delegate=yes
KillMode=mixed
TimeoutStopSec=60

[Install]
WantedBy=default.target
`

// systemdWord writes one word of a unit file setting so that systemd reads
// it back unchanged: quoted when it has to be, with % (specifiers) and, in
// command lines, $ (variables) doubled.
func systemdWord(s string, command bool) string {
	s = strings.ReplaceAll(s, "%", "%%")
	if command {
		s = strings.ReplaceAll(s, "$", "$$")
	}
	plain := s != ""
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:,=@%$", r)) {
			plain = false
		}
	}
	if plain {
		return s
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

// renderUnit is the unit for a helper at exe. The state directory is always
// spelled out: the service's environment need not have the XDG_STATE_HOME
// of the shell that enrolled.
func renderUnit(exe, stateDir, path string) string {
	start := systemdWord(exe, true) + " run --state-dir " + systemdWord(stateDir, true)
	return fmt.Sprintf(unitTemplate, start, systemdWord("PATH="+path, false))
}

// unitExec reads the program of ExecStart back out of a unit, for status.
func unitExec(unit string) string {
	for _, line := range strings.Split(unit, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart=")
		if !ok {
			continue
		}
		if strings.HasPrefix(v, `"`) {
			var b strings.Builder
			for i := 1; i < len(v); i++ {
				if v[i] == '\\' && i+1 < len(v) {
					i++
				} else if v[i] == '"' {
					break
				}
				b.WriteByte(v[i])
			}
			v = b.String()
		} else {
			v, _, _ = strings.Cut(v, " ")
		}
		v = strings.ReplaceAll(v, "$$", "$")
		return strings.ReplaceAll(v, "%%", "%")
	}
	return ""
}

// ------------------------------------------------------ launchd (macOS)

const agentLabel = "org.galactus.node"

// plistTemplate is packaging/macos/org.galactus.node.plist without its
// commentary, with the state directory added to the arguments; a test holds
// the two together.
const plistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- org.galactus.node: the Galactus node helper as a per-user LaunchAgent.
     Written by "galactus-node service install"; "galactus-node service
     uninstall" removes it. What each key is for:
     packaging/macos/org.galactus.node.plist in the Galactus repository. -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>org.galactus.node</string>

	<key>ProgramArguments</key>
	<array>
		<string>__BIN__</string>
		<string>run</string>
		<string>--state-dir</string>
		<string>__STATE__</string>
	</array>

	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>15</integer>
	<key>ExitTimeOut</key>
	<integer>60</integer>

	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>__HOME__/.local/bin:__HOME__/.nix-profile/bin:/etc/profiles/per-user/__USER__/bin:/nix/var/nix/profiles/default/bin:/run/current-system/sw/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
	</dict>

	<key>ProcessType</key>
	<string>Interactive</string>

	<key>SoftResourceLimits</key>
	<dict>
		<key>NumberOfFiles</key>
		<integer>10240</integer>
	</dict>

	<key>StandardOutPath</key>
	<string>__HOME__/Library/Logs/galactus-node.log</string>
	<key>StandardErrorPath</key>
	<string>__HOME__/Library/Logs/galactus-node.log</string>
</dict>
</plist>
`

func renderPlist(exe, stateDir, home, userName string) string {
	return strings.NewReplacer(
		"__BIN__", html.EscapeString(exe),
		"__STATE__", html.EscapeString(stateDir),
		"__HOME__", html.EscapeString(home),
		"__USER__", html.EscapeString(userName),
	).Replace(plistTemplate)
}
