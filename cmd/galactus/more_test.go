package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func TestMatrixSignalCancelsEveryRun(t *testing.T) {
	h := newHarness(t, workstation(), winvm())
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		j.Stdout("started\n")
		<-j.Canceled()
		j.Exit(-1)
	})
	inv := h.app("", false)
	done := make(chan int)
	go func() { done <- inv.a.main([]string{"matrix", "--os", "linux,windows", "--", "sleep", "1000"}) }()
	waitFor(t, "both running", func() bool {
		return strings.Count(inv.stdout.String(), "started") == 2
	})
	inv.signals <- os.Interrupt
	if code := <-done; code != wire.ExitSIGINT {
		t.Fatalf("exit %d, want 130\n%s\n%s", code, inv.stdout.String(), inv.stderr.String())
	}
	for _, j := range h.nodes.Placed() {
		if !j.IsCanceled() {
			t.Fatalf("job on %s not canceled", j.Job().NodeID)
		}
	}
	contains(t, "summary", inv.stdout.String(), "linux    canceled", "windows  canceled")
}

func TestMatrixArchAxis(t *testing.T) {
	arm := workstation()
	arm.ID, arm.Name, arm.Capabilities.Arch = "n4", "pi", "arm64"
	h := newHarness(t, workstation(), arm, winvm())
	code, out, errOut := h.run(t, "matrix", "-q", "--os", "linux,windows", "--arch", "amd64,arm64", "--", "true")
	if code != wire.ExitNoCapacity {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	contains(t, "summary", out, "linux/amd64    ok", "linux/arm64    ok", "windows/amd64  ok", "windows/arm64  no machine")
	got := map[string]bool{}
	for _, r := range h.nodes.Reqs() {
		got[r.Needs.OS+"/"+r.Needs.Arch] = true
	}
	if len(got) != 4 {
		t.Fatalf("requests %v", got)
	}
	if code, out, _ := h.run(t, "matrix", "-q", "--arch", "amd64,arm64", "--", "true"); code != 0 || !strings.Contains(out, "arm64   ok") {
		t.Fatalf("arch alone: %d\n%s", code, out)
	}
	if code, _, _ := h.run(t, "matrix", "--arch", "amd64,amd64", "--", "true"); code != wire.ExitUsage {
		t.Fatalf("duplicate cell: %d", code)
	}
}

func TestDeployExitCodesFromOutcome(t *testing.T) {
	h := newHarness(t, workstation())
	for _, tc := range []struct {
		outcome string
		msg     string
		code    int
	}{
		{"unchanged", "the health check failed; the target runs the previous system", wire.ExitDeployFailed},
		{"reverted", "build failed", wire.ExitDeployReverted},
		{"unknown", "build failed", wire.ExitDeployAttention},
	} {
		h.deploys.Script = func(d *agentapitest.Deploy) error {
			d.Outcome(tc.outcome)
			return errors.New(tc.msg)
		}
		if code, _, errOut := h.run(t, "deploy", "staging"); code != tc.code {
			t.Errorf("outcome %s: exit %d, want %d\n%s", tc.outcome, code, tc.code, errOut)
		}
	}
	h.deploys.DeployErr = fmt.Errorf("target staging: %w", core.ErrHostKeyChanged)
	code, _, errOut := h.run(t, "deploy", "staging")
	if code != wire.ExitHostKeyChanged || !strings.Contains(errOut, "Only the user can") || !strings.Contains(errOut, "do not retry") {
		t.Fatalf("host key changed: %d %s", code, errOut)
	}
	h.deploys.DeployErr = nil
	_, out, _ := h.run(t, "deployments")
	contains(t, "deployments", out, "failed", "reverted", "attention")
}

func TestArtifactDeleteAndPreviewLocal(t *testing.T) {
	h := newHarness(t, workstation())
	file := filepath.Join(h.dir, "report.txt")
	os.WriteFile(file, []byte("hello"), 0o644)
	if code, _, errOut := h.run(t, "artifact", file); code != 0 {
		t.Fatalf("store: %d %s", code, errOut)
	}
	if code, out, errOut := h.run(t, "artifact", "--delete", "report.txt"); code != 0 || out != "deleted artifact report.txt\n" {
		t.Fatalf("delete: %d %q %s", code, out, errOut)
	}
	if code, _, _ := h.run(t, "artifact", "--delete", "report.txt"); code != wire.ExitNotFound {
		t.Fatalf("delete again: %d", code)
	}
	if code, _, _ := h.run(t, "artifact", file, "--name", "con.txt"); code != wire.ExitUsage {
		t.Fatalf("device name: %d", code)
	}

	if code, _, errOut := h.run(t, "preview", "--local", "--port", "8080"); code != wire.ExitUsage || !strings.Contains(errOut, "--node") {
		t.Fatalf("--local without --node: %d %s", code, errOut)
	}
	code, _, errOut := h.run(t, "preview", "--local", "--node", "workstation", "--port", "8080")
	if code != wire.ExitForbidden || !strings.Contains(errOut, "--allow-local-tunnels") {
		t.Fatalf("local preview refused by the machine: %d %s", code, errOut)
	}
	h.nodes.LocalTunnels, h.nodes.Listening = true, map[int]bool{8080: true}
	if code, out, errOut := h.run(t, "preview", "--local", "--node", "workstation", "--port", "8080"); code != 0 || !strings.Contains(out, "preview.example.com") {
		t.Fatalf("local preview: %d %q %s", code, out, errOut)
	}
}
