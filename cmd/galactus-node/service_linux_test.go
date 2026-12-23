package main

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/node/nodetest"
)

// fakeMachine stands in for systemctl, loginctl and nix-store: it records
// every command and answers from a table keyed by a prefix of the command
// line. Nothing in these tests starts a real program.
type fakeMachine struct {
	calls []string
	out   map[string]string
	fail  map[string]string
}

func (f *fakeMachine) run(name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	for prefix, out := range f.fail {
		if strings.HasPrefix(line, prefix) {
			return out, errors.New("exit status 1")
		}
	}
	for prefix, out := range f.out {
		if strings.HasPrefix(line, prefix) {
			return out, nil
		}
	}
	return "", nil
}

func (f *fakeMachine) called(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

const storeExe = "/nix/store/abc123-galactus-node-0.9.0/bin/galactus-node"

func fakeEnv(t *testing.T, state string, f *fakeMachine) (*svcEnv, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	home := t.TempDir()
	tools := t.TempDir()
	e := &svcEnv{stateDir: state, home: home, user: "alice", uid: "1000", exe: storeExe, out: out,
		getenv: func(string) string { return "" },
		lookPath: func(name string) (string, error) {
			switch name {
			case "podman":
				return filepath.Join(tools, "podman"), nil
			case "nix":
				// From a nix shell: gone tomorrow, so not for the unit.
				return "/nix/store/zzz-nix-2.31/bin/nix", nil
			}
			return "", errors.New("not found")
		},
		run:         f.run,
		systemUnits: []string{filepath.Join(home, "etc-systemd-user", unitName)},
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("output:\n%s\ncommands:\n  %s", out, strings.Join(f.calls, "\n  "))
		}
	})
	return e, out
}

func consentArgs(t *testing.T, args ...string) func(*localConfig) (bool, error) {
	t.Helper()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	apply := consentFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return apply
}

func enrolled(t *testing.T) string {
	t.Helper()
	cp := nodetest.New(t)
	state := t.TempDir()
	if _, errOut, code := run(t, "enrol", "--state-dir", state, "--url", cp.Srv.URL, "--token", cp.NewToken(), "--name", "svc"); code != 0 {
		t.Fatalf("enrol: %s", errOut)
	}
	return state
}

func TestServiceInstallSystemd(t *testing.T) {
	state := enrolled(t)
	f := &fakeMachine{out: map[string]string{"systemctl --user is-active": "inactive", "loginctl show-user": "no"}}
	e, out := fakeEnv(t, state, f)
	e.nixOS = true
	if err := serviceInstall(e, consentArgs(t, "--require-isolation", "--allow-screenshots=false", "--allow-local-tunnels=false", "--allow-display=false")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.home, ".config/systemd/user/galactus-node.service")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	unit := string(b)
	if !strings.Contains(unit, "\nExecStart="+storeExe+" run --state-dir "+state+"\n") {
		t.Errorf("ExecStart does not name the store path and the state directory:\n%s", unit)
	}
	var pathLine string
	for _, l := range strings.Split(unit, "\n") {
		if strings.HasPrefix(l, "Environment=PATH=") {
			pathLine = strings.TrimPrefix(l, "Environment=PATH=")
		}
	}
	dirs := strings.Split(pathLine, ":")
	has := func(d string) bool {
		for _, x := range dirs {
			if x == d {
				return true
			}
		}
		return false
	}
	podmanDir := filepath.Dir(func() string { p, _ := e.lookPath("podman"); return p }())
	for _, d := range []string{filepath.Dir(storeExe), filepath.Join(e.home, ".local/bin"), filepath.Join(e.home, ".nix-profile/bin"), "/nix/var/nix/profiles/default/bin", "/usr/bin", "/bin", podmanDir} {
		if !has(d) {
			t.Errorf("PATH of the unit lacks %s: %s", d, pathLine)
		}
	}
	if has("/nix/store/zzz-nix-2.31/bin") {
		t.Errorf("PATH of the unit names a store path nothing keeps alive: %s", pathLine)
	}
	// The interactive PATH of the test is not copied.
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if strings.Contains(d, "go-build") || (nixStorePath(d) != "" && has(d)) {
			t.Errorf("PATH of the unit took %s from the caller's PATH", d)
		}
	}
	if _, ok := os.Stat("/run/wrappers/bin"); ok == nil && dirs[0] != "/run/wrappers/bin" {
		t.Errorf("/run/wrappers/bin exists here and is not first: %s", pathLine)
	}

	want := []string{
		"nix-store --realise /nix/store/abc123-galactus-node-0.9.0 --add-root " + filepath.Join(state, "helper-gcroot"),
		"systemctl --user daemon-reload",
		"systemctl --user enable --now galactus-node.service",
		"loginctl show-user alice --property=Linger --value",
		"loginctl --no-ask-password enable-linger alice",
	}
	var got []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "systemctl --user is-active") {
			got = append(got, c)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("commands:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	for _, c := range f.calls {
		if strings.Contains(c, "sudo") || strings.Contains(c, "restart") {
			t.Errorf("ran %q", c)
		}
	}
	local, err := loadConfig(state)
	if err != nil || !local.RequireIsolation || local.AllowScreenshots {
		t.Errorf("stored settings: %+v %v", local, err)
	}
	for _, s := range []string{"isolation:       standard", "screenshots:     off", "garbage collector root", "Turned on lingering for alice", "services.galactus-node module", "node-1"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("output lacks %q", s)
		}
	}

	// Status reads it back.
	f.calls, f.out = nil, map[string]string{"systemctl --user is-enabled": "enabled", "systemctl --user is-active": "active", "loginctl show-user": "yes"}
	out.Reset()
	if err := serviceStatus(e); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"installed (systemd user service, " + path, "enabled: at boot", "state:           running", "executable:      " + storeExe, "MISSING", "isolation:       standard"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("status lacks %q", s)
		}
	}

	// Installing again while the service runs: it holds the state
	// directory, which is no obstacle, and it is restarted.
	unlock, err := lockState(state)
	if err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	out.Reset()
	if err := serviceInstall(e, consentArgs(t)); err != nil {
		t.Fatalf("reinstall under the running service: %v", err)
	}
	unlock()
	if !f.called("systemctl --user restart galactus-node.service") || f.called("loginctl --no-ask-password enable-linger") {
		t.Errorf("reinstall: %q", f.calls)
	}
	// No flags: the stored decisions stand.
	if local, _ := loadConfig(state); !local.RequireIsolation {
		t.Error("a reinstall without flags dropped --require-isolation")
	}

	// Uninstall removes the unit and the root, and leaves the enrolment.
	os.Symlink("/nix/store/abc123-galactus-node-0.9.0", filepath.Join(state, gcRootName))
	f.calls = nil
	out.Reset()
	if err := platformUninstall(e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the unit is still there")
	}
	if _, err := os.Lstat(filepath.Join(state, gcRootName)); err == nil {
		t.Error("the garbage collector root is still there")
	}
	if !f.called("systemctl --user disable --now galactus-node.service") || !f.called("systemctl --user daemon-reload") {
		t.Errorf("uninstall: %q", f.calls)
	}
	if _, err := os.Stat(filepath.Join(state, "node.key")); err != nil {
		t.Error("uninstall removed the enrolment")
	}
	out.Reset()
	if err := platformUninstall(e); err != nil || !strings.Contains(out.String(), "No service installed") {
		t.Errorf("second uninstall: %v %q", err, out)
	}
}

func TestServiceInstallRefusals(t *testing.T) {
	// Not enrolled.
	f := &fakeMachine{}
	e, _ := fakeEnv(t, t.TempDir(), f)
	err := serviceInstall(e, consentArgs(t, "--require-isolation"))
	if err == nil || !strings.Contains(err.Error(), "not enrolled yet") || !strings.Contains(err.Error(), "galactus-node enrol --url") {
		t.Fatalf("not enrolled: %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("commands before the refusal: %q", f.calls)
	}

	// The `galactus-node run` from enrolling still runs in a terminal.
	state := enrolled(t)
	before, _ := os.ReadFile(filepath.Join(state, configFile))
	f = &fakeMachine{out: map[string]string{"systemctl --user is-active": "inactive"}}
	e, _ = fakeEnv(t, state, f)
	unlock, err := lockState(state)
	if err != nil {
		t.Fatal(err)
	}
	err = serviceInstall(e, consentArgs(t, "--require-isolation"))
	unlock()
	if err == nil || !strings.Contains(err.Error(), "Stop it first") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("foreground helper running: %v", err)
	}
	if _, serr := os.Stat(unitPath(e)); serr == nil {
		t.Error("the unit was written although a helper runs in the foreground")
	}
	if after, _ := os.ReadFile(filepath.Join(state, configFile)); string(after) != string(before) {
		t.Errorf("settings changed by a refused install:\n%s", after)
	}
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "systemctl --user is-active") {
			t.Errorf("ran %q before refusing", c)
		}
	}

	// A service from the system configuration (the NixOS module).
	os.MkdirAll(filepath.Dir(e.systemUnits[0]), 0o755)
	os.WriteFile(e.systemUnits[0], []byte("[Service]\n"), 0o644)
	if err := serviceInstall(e, consentArgs(t)); err == nil || !strings.Contains(err.Error(), "system configuration") {
		t.Fatalf("system unit present: %v", err)
	}
	os.Remove(e.systemUnits[0])

	// A bad owner setting.
	if err := serviceInstall(e, consentArgs(t, "--max-cores", "-1")); err == nil {
		t.Fatal("negative --max-cores accepted")
	}
	if _, serr := os.Stat(unitPath(e)); serr == nil {
		t.Error("the unit was written by a refused install")
	}
}

// TestServiceInstallDegraded: what needs an administrator or a working Nix
// is said, with the command to run, and never attempted with sudo.
func TestServiceInstallDegraded(t *testing.T) {
	state := enrolled(t)
	f := &fakeMachine{
		out: map[string]string{"systemctl --user is-active": "inactive", "loginctl show-user": "no"},
		fail: map[string]string{
			"loginctl --no-ask-password enable-linger": "Could not enable linger: Interactive authentication required.",
			"nix-store": "error: cannot connect to daemon",
		},
	}
	e, out := fakeEnv(t, state, f)
	if err := serviceInstall(e, consentArgs(t)); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"sudo loginctl enable-linger alice", "Interactive authentication required", "could not be protected from garbage collection", "cannot connect to daemon", "nix-store --realise /nix/store/abc123-galactus-node-0.9.0 --add-root"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("output lacks %q", s)
		}
	}
	if _, err := os.Stat(unitPath(e)); err != nil {
		t.Errorf("the unit was not written: %v", err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "sudo") {
			t.Errorf("ran %q", c)
		}
	}
	// A helper outside the Nix store needs no root.
	f.calls = nil
	e.exe = "/usr/local/bin/galactus-node"
	if err := serviceInstall(e, consentArgs(t)); err != nil {
		t.Fatal(err)
	}
	if f.called("nix-store") {
		t.Error("a garbage collector root was registered for a helper outside the store")
	}

	// No user manager in this session: the error says what to run.
	f.fail["systemctl --user daemon-reload"] = "Failed to connect to bus: No medium found"
	err := serviceInstall(e, consentArgs(t))
	if err == nil || !strings.Contains(err.Error(), "Failed to connect to bus") || !strings.Contains(err.Error(), "systemctl --user daemon-reload && systemctl --user enable --now galactus-node.service") {
		t.Fatalf("no user manager: %v", err)
	}
	// And status says that it cannot tell, instead of "disabled".
	out.Reset()
	f.out, f.fail = nil, map[string]string{"systemctl": "Failed to connect to bus: No medium found"}
	if err := serviceStatus(e); err != nil || !strings.Contains(out.String(), "unknown: systemd's user manager cannot be asked") {
		t.Errorf("status without a user manager: %v\n%s", err, out)
	}
}
