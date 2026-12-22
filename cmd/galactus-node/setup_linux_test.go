package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestSetupLinux: after the enrolment, setup installs the service, writes
// the two sleep settings as root and the autostart entry of the tray icon,
// does nothing twice, and uninstalling takes all of it back.
func TestSetupLinux(t *testing.T) {
	setupPatience = 0
	state := enrolled(t)
	f := &fakeMachine{out: map[string]string{"systemctl --user is-active": "inactive", "loginctl show-user": "yes"}}
	e, out := fakeEnv(t, state, f)
	e.etc = t.TempDir()
	e.getenv = func(k string) string { return map[string]string{"DISPLAY": ":0"}[k] }
	var asRoot []string
	e.sudo = func(script string) error {
		asRoot = append(asRoot, script)
		if strings.Contains(script, "'") {
			t.Errorf("the printed command breaks at a quote: %s", script)
		}
		// Really run it, except for the part that touches this machine.
		script, ok := strings.CutSuffix(script, " && "+reloadLogind)
		if !ok {
			t.Errorf("logind is not told: %s", script)
		}
		return exec.Command("sh", "-c", script).Run()
	}
	if err := setupMachine(e, true, consentArgs(t, "--require-isolation")); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(state)
	if err != nil || !c.KeepAwake || !c.RequireIsolation {
		t.Errorf("settings: %+v %v", c, err)
	}
	for _, d := range sleepDropIns {
		if b, err := os.ReadFile(filepath.Join(e.etc, d.path)); err != nil || string(b) != d.text {
			t.Errorf("%s: %v\n%s", d.path, err, b)
		}
	}
	desktop := filepath.Join(e.home, ".config/autostart/galactus-node-tray.desktop")
	if b, err := os.ReadFile(desktop); err != nil || !strings.Contains(string(b), "\nExec=\""+storeExe+"\" tray --autostart --state-dir \""+state+"\"\n") {
		t.Errorf("autostart: %v\n%s", err, b)
	}
	if !f.called("systemd-run --user --collect --quiet --unit=galactus-node-tray " + storeExe + " tray --state-dir " + state) {
		t.Error("the tray icon was not started in this session")
	}

	if err := setupMachine(e, true, consentArgs(t)); err != nil {
		t.Fatal(err)
	}
	if len(asRoot) != 1 {
		t.Errorf("setup asked for root %d times, want once: %q", len(asRoot), asRoot)
	}
	if c, _ := loadConfig(state); !c.RequireIsolation {
		t.Error("running setup again forgot a decision of the owner")
	}

	if err := platformStop(e); err != nil || !f.called("systemctl --user stop galactus-node.service") || f.called("systemctl --user disable") {
		t.Errorf("quitting the tray icon: %v", err)
	}

	removeTray(e)
	restoreSleep(e)
	for _, p := range []string{desktop, filepath.Join(e.etc, sleepDropIns[0].path), filepath.Join(e.etc, sleepDropIns[1].path)} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is left behind", p)
		}
	}
	if len(asRoot) != 2 {
		t.Errorf("uninstalling: %q", asRoot)
	}
	restoreSleep(e)
	if len(asRoot) != 2 {
		t.Error("asked for root with nothing to restore")
	}
	_ = out
}

func TestSetupLinuxDeclined(t *testing.T) {
	setupPatience = 0
	f := &fakeMachine{out: map[string]string{"systemctl --user is-active": "inactive", "loginctl show-user": "yes"}}
	e, out := fakeEnv(t, enrolled(t), f)
	e.etc = t.TempDir()
	e.sudo = func(string) error { return errors.New("exit status 1") }
	if err := setupMachine(e, false, consentArgs(t)); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "NOT DONE") || strings.Contains(s, "also with its lid closed. `") {
		t.Errorf("a declined sudo is not reported:\n%s", s)
	}
	e.keepPower = true
	e.sudo = func(string) error { t.Error("asked for root with --keep-power-settings"); return nil }
	if err := setupMachine(e, false, consentArgs(t)); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfig(e.stateDir); c.KeepAwake {
		t.Error("--keep-power-settings leaves the machine awake")
	}
	// The NixOS module's machine: only the settings are stored.
	unit := e.systemUnits[0]
	os.MkdirAll(filepath.Dir(unit), 0o755)
	os.WriteFile(unit, nil, 0o644)
	f.calls = nil
	if err := setupMachine(e, true, consentArgs(t, "--require-isolation")); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Errorf("changed a machine with a declared service: %q", f.calls)
	}
	if c, _ := loadConfig(e.stateDir); !c.RequireIsolation {
		t.Error("the owner's setting was dropped")
	}
}

func TestDesktopWord(t *testing.T) {
	if got, want := desktopWord(`/a b/$x/50%`), `"/a b/\\$x/50%%"`; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}
