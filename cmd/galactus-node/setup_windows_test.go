package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/megakuul/galactus/internal/node/nodetest"
	"github.com/megakuul/galactus/internal/proto"
)

// TestWindowsSetup installs the helper as a service on this very machine,
// has it run a job, updates it, and removes it again. It changes the
// machine, so it runs only where it is asked for: in
// .github/workflows/windows.yml, on a throwaway Windows Server.
func TestWindowsSetup(t *testing.T) {
	if os.Getenv("GALACTUS_TEST_SETUP") == "" {
		t.Skip("installs a service and changes power settings: set GALACTUS_TEST_SETUP=1 on a machine that may be changed")
	}
	stateDir, err := serviceStateDir()
	if err != nil {
		t.Fatal(err)
	}
	progDir, err := programDir()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stateDir); err == nil {
		t.Fatalf("%s exists: this machine is a node already", stateDir)
	}
	t.Cleanup(func() {
		if t.Failed() {
			b, _ := os.ReadFile(serviceLog(stateDir))
			t.Logf("service log:\n%s", b)
		}
		run(t, "service", "uninstall")
		os.RemoveAll(stateDir)
	})
	must := func(args ...string) string {
		t.Helper()
		out, errOut, code := run(t, args...)
		t.Logf("galactus-node %s\n%s%s", args[0], out, errOut)
		if code != 0 {
			t.Fatalf("%v: exit %d", args, code)
		}
		return out
	}

	// A machine that sleeps, as a laptop does out of the box.
	plans, err := winPlans{}.plans()
	if err != nil {
		t.Fatal(err)
	}
	type key struct {
		plan, setting string
		onBattery     bool
	}
	values := func() map[key]uint32 {
		m := map[key]uint32{}
		for _, p := range plans {
			for _, s := range awakeSettings {
				for _, b := range []bool{false, true} {
					if v, err := (winPlans{}).read(p, s, b); err == nil {
						m[key{p, s.guid, b}] = v
					} else {
						t.Logf("%s (%s, plan %s): %v", s.name, powerSource(b), p, err)
					}
				}
			}
		}
		return m
	}
	for k := range values() {
		s, _ := awakeSetting(k.setting)
		if err := (winPlans{}).write(k.plan, s, k.onBattery, 1); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
	}
	asleep := values()
	lid := 0
	for k, v := range asleep {
		if v != 1 {
			t.Errorf("%+v is %d after writing 1", k, v)
		}
		if k.setting == awakeSettings[0].guid {
			lid++
		}
	}
	if lid != 2*len(plans) {
		t.Errorf("the lid action is readable in %d of %d places", lid, 2*len(plans))
	}

	if _, errOut, code := run(t, "setup"); code == 0 || !strings.Contains(errOut, "--url and --token") {
		t.Fatalf("setup without an enrolment: %d %q", code, errOut)
	}
	cp := nodetest.New(t)
	cp.Limits = proto.Limits{Cores: 1, MemoryBytes: 1 << 30}
	src := filepath.Join(cp.Src, "ws")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "file.txt"), []byte("synced\n"), 0o644)

	job := func(id string) {
		t.Helper()
		c := cp.Conn(t, 60*time.Second)
		c.Send(proto.MsgJobStart, id, proto.JobSpec{JobID: id, WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Argv: []string{"cmd", "/c", "whoami && type file.txt"}})
		r := c.Job(t, id, 60*time.Second)
		if r.Exit.ExitCode != 0 || !strings.Contains(strings.ToLower(r.Stdout), `nt service\galactusnode`) || !strings.Contains(r.Stdout, "synced") {
			t.Fatalf("job: %+v", r)
		}
	}

	out := must("setup", "--url", cp.Srv.URL, "--token", cp.NewToken(), "--name", "server")
	if !strings.Contains(out, "running and connected") || !strings.Contains(out, "stays awake") {
		t.Fatal("setup does not report a connected node that stays awake")
	}
	job("first")
	for k, v := range values() {
		if v != 0 {
			t.Errorf("after setup %+v is %d", k, v)
		}
	}
	if on, err := (winPlans{}).hibernation(); on || err != nil {
		t.Errorf("hibernation after setup: %v %v", on, err)
	}
	// Nobody but administrators, the system and the service reaches the key.
	sd, err := windows.GetNamedSecurityInfo(filepath.Join(stateDir, "node.key"), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if d := sd.String(); strings.Count(d, "(A;") != 3 || !strings.Contains(d, ";;;SY)") || !strings.Contains(d, ";;;BA)") || !strings.Contains(d, ";;;S-1-5-80-") {
		t.Errorf("access to the key: %s", d)
	}

	installed := filepath.Join(progDir, winExeName)
	if b, err := exec.Command(installed, "status").CombinedOutput(); err != nil || !strings.Contains(string(b), "connected since") {
		t.Errorf("status of the installed helper: %v\n%s", err, b)
	}
	if s := must("service", "status"); !strings.Contains(s, "at boot") || !strings.Contains(s, "running (pid") {
		t.Error("service status")
	}

	// The tray icon: a copy without a console, started at every logon, that
	// can read the status and nothing else as an ordinary user.
	tray, err := os.ReadFile(filepath.Join(progDir, trayExeName))
	if err != nil {
		t.Fatal(err)
	}
	if guiProgram(tray) == nil {
		t.Error("the tray icon would open a console window")
	}
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, trayRunKey, registry.QUERY_VALUE); err != nil {
		t.Error(err)
	} else if v, _, err := k.GetStringValue(winServiceName); err != nil || !strings.Contains(v, trayExeName) {
		t.Errorf("start at logon: %q %v", v, err)
	}
	sd, err = windows.GetNamedSecurityInfo(filepath.Join(stateDir, statusFile), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if d := sd.String(); !strings.Contains(d, "(A;;FR;;;BU)") {
		t.Errorf("access to the status: %s", d)
	}
	if v := readTray(stateDir, processAlive); v.State == trayOff {
		t.Errorf("the tray icon of a connected node: %+v", v)
	}
	// It runs until its program is replaced or removed.
	icon := exec.Command(filepath.Join(progDir, trayExeName))
	if err := icon.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- icon.Wait() }()

	// What quitting the icon runs, and the way back.
	must("service", "stop")
	if s := must("service", "status"); !strings.Contains(s, "stopped") || !strings.Contains(s, "at boot") {
		t.Error("a stopped service")
	}
	must("service", "start")

	// The update: the same command again, without a token.
	if out := must("setup"); !strings.Contains(out, "running and connected") {
		t.Error("the update does not report a connected node")
	}
	job("second")

	select {
	case err := <-ended:
		t.Logf("the tray icon made way for the update: %v", err)
	case <-time.After(20 * time.Second):
		t.Error("the tray icon outlives the update of its program")
		icon.Process.Kill()
	}

	must("service", "uninstall")
	for k, v := range values() {
		if v != asleep[k] {
			t.Errorf("after uninstalling %+v is %d, was %d", k, v, asleep[k])
		}
	}
	if m, s, err := openService(); err != nil || s != nil {
		t.Errorf("the service is still there: %v", err)
	} else {
		m.Disconnect()
	}
	if left, _ := filepath.Glob(filepath.Join(progDir, "*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "node.key")); err != nil {
		t.Errorf("uninstalling removed the enrolment: %v", err)
	}
}
