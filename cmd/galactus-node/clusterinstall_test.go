//go:build linux

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploy"
	"github.com/megakuul/galactus/internal/store"
)

// The deployment service of these tests starts the test binary as the runner
// of the installation, as it starts galactusd.
func init() { deploy.MaybeRunInstall() }

// endInstaller stops the runner in data, which waits for the machine on port
// 22. It would outlive the test.
func endInstaller(t *testing.T, data string) {
	locks, _ := filepath.Glob(filepath.Join(data, "deploy", "install", "*", "lock"))
	for _, l := range locks {
		b, _ := os.ReadFile(l)
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 1 {
			syscall.Kill(pid, syscall.SIGTERM)
		}
	}
}

// TestClusterInstall turns a rented server into a machine of the production
// cluster, as the console does: a virtual machine with an empty disk is
// booted into a rescue system, looked at, erased and installed over SSH, and
// joins. What the cluster then does with it is nix/tests/cluster.nix.
//
// It needs what TestRollout needs:
//
//	GALACTUS_TEST_ROLLOUT=1 go test -v -timeout 30m -run TestClusterInstall ./cmd/galactus-node
func TestClusterInstall(t *testing.T) {
	if os.Getenv("GALACTUS_TEST_ROLLOUT") == "" {
		t.Skip("installs a virtual machine: set GALACTUS_TEST_ROLLOUT=1")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	step := stepper(t)
	built := exec.Command("nix", "--extra-experimental-features", "nix-command flakes", "build", "--no-link", "--print-out-paths", "path:"+root+"#install-cluster-machine")
	built.Stderr = os.Stderr
	installer, err := built.Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(strings.TrimSpace(string(installer)), "bin")+":"+os.Getenv("PATH"))
	vm := newTestVM(t, "root")
	booted := vm.bootRescue(root)
	step("the rescue system is up")

	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "galactus.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	open := func() *deploy.Service {
		t.Helper()
		svc, err := deploy.New(config.Config{DataDir: data, NodeHelperFlake: "path:" + root}, st, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	svc := open()
	defer func() { svc.Close() }()
	private, err := os.ReadFile(vm.key)
	if err != nil {
		t.Fatal(err)
	}
	k, err := svc.ImportKey(t.Context(), "servers", private)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(vm.port)
	login := core.MachineLogin{Host: "127.0.0.1", Port: port, KeyID: k.ID, Role: core.MachineCluster}
	facts, err := svc.LookAtMachine(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts.Disks) != 1 || facts.System != "x86_64-linux" {
		t.Fatalf("what the machine is: %+v", facts)
	}
	cluster, err := svc.CreateCluster(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	m, err := svc.InstallMachine(t.Context(), core.MachineInstallRequest{ClusterID: cluster.ID, MachineLogin: login, Name: "s1", Disk: facts.Disks[0].Path, HostKey: facts.HostKey})
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuffer{}
	go svc.MachineLog(t.Context(), m.ID, io.MultiWriter(log, os.Stderr), true)
	// As in TestRollout: the installer reboots the machine and then waits for
	// it on port 22, which this test has not got. So it joins below, with the
	// port it has, instead of by itself.
	gone := make(chan struct{})
	go func() { booted.Wait(); close(gone) }()
	select {
	case <-gone:
	case <-time.After(20 * time.Minute * slow):
		t.Fatal("the installation does not end")
	}
	waitFor(t, "the installer to notice the reboot", 2*time.Minute, func() bool { return strings.Contains(log.String(), "waiting for s1 to start") })
	step("installed")
	svc.Close()
	endInstaller(t, data)
	installed := vm.boot()
	waitFor(t, "the installed system", 3*time.Minute, func() bool { out, err := vm.try("hostname"); return err == nil && out == "s1" })
	step("the installed system is up")
	if _, err := vm.try("test -d /sys/firmware/efi"); (err == nil) != (os.Getenv("GALACTUS_TEST_UEFI") != "") {
		t.Errorf("it booted with UEFI: %v", err == nil)
	}

	svc = open()
	joined, err := svc.JoinCluster(t.Context(), core.ClusterJoin{ClusterID: cluster.ID, MachineLogin: core.MachineLogin{Host: "127.0.0.1", Port: port, KeyID: k.ID}, Name: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if joined.Address != "10.87.0.1" || joined.System != "x86_64-linux" || joined.MemoryMB < 256 {
		t.Errorf("the machine that joined: %+v", joined)
	}
	waitFor(t, "the cluster to see its machine", 2*time.Minute, func() bool {
		v, err := svc.Cluster(t.Context(), "main")
		if err != nil {
			t.Fatal(err)
		}
		if len(v.Machines) != 1 {
			t.Fatalf("machines: %+v", v.Machines)
		}
		return v.Machines[0].Reachable && v.Machines[0].Error == ""
	})
	step("joined")
	running := func() {
		t.Helper()
		waitFor(t, "network and proxy", time.Minute, func() bool {
			out, err := vm.try("systemctl is-active galactus-cluster-net galactus-cluster-proxy && ip -o -4 addr show dev galactus0")
			return err == nil && strings.Contains(out, "10.87.0.1/24")
		})
	}
	running()
	if out := vm.in("systemctl --failed --no-legend --plain"); out != "" {
		t.Errorf("failed units:\n%s", out)
	}
	// The control plane is not needed for the machine to come back.
	svc.Close()
	vm.try("systemctl reboot")
	waitFor(t, "the machine to go down", time.Minute, func() bool { _, err := vm.try("true"); return err != nil })
	installed.Wait() // QEMU ends with the reboot and lets go of the disk
	vm.boot()
	waitFor(t, "the machine after a reboot", 3*time.Minute, func() bool { _, err := vm.try("true"); return err == nil })
	running()
	step("back after a reboot")
}
