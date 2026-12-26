package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"

	"github.com/megakuul/galactus/internal/node/nodetest"
	"github.com/megakuul/galactus/internal/proto"
)

// TestMSI installs the package named by GALACTUS_TEST_MSI on this very
// machine as an administrator would, has the node run a job, installs it again
// over itself and removes it. Like TestWindowsSetup it is for throwaway
// machines (.github/workflows/node-release.yml).
func TestMSI(t *testing.T) {
	msi := os.Getenv("GALACTUS_TEST_MSI")
	if msi == "" {
		t.Skip("installs a service and changes power settings: set GALACTUS_TEST_MSI to the package on a machine that may be changed")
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
	t.Cleanup(func() { os.RemoveAll(stateDir) })
	log := filepath.Join(t.TempDir(), "msi.log")
	msiexec := func(args ...string) (string, error) {
		t.Helper()
		start := time.Now()
		err := exec.Command("msiexec", append(args, "/qn", "/norestart", "/l*v", log)...).Run()
		said, _ := os.ReadFile(filepath.Join(progDir, winSetupLog))
		t.Logf("msiexec %s after %v: %v\n%s", args[0], time.Since(start).Round(time.Second), err, said)
		return string(said), err
	}
	fail := func(what string) {
		t.Helper()
		b, _ := os.ReadFile(log)
		text := strings.ReplaceAll(string(b), "\x00", "") // UTF-16
		if len(text) > 12000 {
			text = text[len(text)-12000:]
		}
		t.Fatalf("%s\n%s", what, text)
	}
	installed := func() bool {
		m, s, err := openService()
		if err != nil {
			t.Fatal(err)
		}
		defer m.Disconnect()
		if s != nil {
			s.Close()
		}
		return s != nil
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
		if r := c.Job(t, id, 60*time.Second); r.Exit.ExitCode != 0 || !strings.Contains(strings.ToLower(r.Stdout), `nt service\galactusnode`) || !strings.Contains(r.Stdout, "synced") {
			t.Fatalf("job: %+v", r)
		}
	}

	// Without a token it changes nothing and leaves the reason.
	if said, err := msiexec("/i", msi); err == nil || !strings.Contains(said, "not enrolled yet") || installed() {
		fail("installing without a token")
	}
	token := cp.NewToken()
	if said, err := msiexec("/i", msi, "URL="+cp.Srv.URL, "TOKEN="+token); err != nil || !strings.Contains(said, "running and connected") {
		fail("installing")
	}
	if b, _ := os.ReadFile(log); strings.Contains(strings.ReplaceAll(string(b), "\x00", ""), token) {
		t.Error("the token is in the installer's log")
	}
	job("first")
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, trayRunKey, registry.QUERY_VALUE); err != nil {
		t.Error(err)
	} else if v, _, err := k.GetStringValue(winServiceName); err != nil || !strings.Contains(v, trayExeName) {
		t.Errorf("start at logon: %q %v", v, err)
	}
	// Repairing is what installing the same package again does.
	if said, err := msiexec("/fa", msi); err != nil || !strings.Contains(said, "running and connected") {
		fail("repairing")
	}
	job("second")
	if newer := os.Getenv("GALACTUS_TEST_MSI_NEWER"); newer != "" {
		if said, err := msiexec("/i", newer); err != nil || !strings.Contains(said, "running and connected") {
			fail("a newer package")
		}
		job("third")
		if _, err := msiexec("/i", msi); err == nil {
			t.Error("an older package installs over a newer one")
		}
		msi = newer
	}
	if _, err := msiexec("/x", msi); err != nil || installed() {
		fail("removing")
	}
	if left, _ := filepath.Glob(filepath.Join(progDir, "*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
