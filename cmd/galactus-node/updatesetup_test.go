//go:build linux

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploy"
	"github.com/megakuul/galactus/internal/store"
)

const (
	// beforeUpdates is the last version of this repository whose cluster
	// machines did not update themselves, and olderNixpkgs an unstable channel
	// from before the one it is locked to, with another kernel.
	beforeUpdates = "c570fd7a0837ad8a145b3a64e50592ab223b8899"
	olderNixpkgs  = "78cc855faf4382e44b781c23bf9f456b924ef0e2"
)

// TestUpdateSetup installs a cluster machine as it was before there were
// updates, with 2 GB of memory, and lets the control plane turn them on: with
// a change of the user's that cuts off SSH, which is taken back, and without.
// Then the machine updates itself and restarts for the new kernel.
//
// The machine follows GitHub's main, or, with GALACTUS_TEST_UPSTREAM=tree,
// this working tree. It needs what TestRollout needs:
//
//	GALACTUS_TEST_ROLLOUT=1 go test -v -timeout 60m -run TestUpdateSetup ./cmd/galactus-node
func TestUpdateSetup(t *testing.T) {
	if os.Getenv("GALACTUS_TEST_ROLLOUT") == "" {
		t.Skip("installs a virtual machine: set GALACTUS_TEST_ROLLOUT=1")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	step := stepper(t)
	tmp := t.TempDir()
	run := func(name string, args ...string) string {
		t.Helper()
		c := exec.Command(name, args...)
		c.Stderr = os.Stderr
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%s %v: %v", name, args, err)
		}
		return strings.TrimSpace(string(out))
	}
	nix := func(args ...string) string {
		t.Helper()
		return run("nix", append([]string{"--extra-experimental-features", "nix-command flakes"}, args...)...)
	}

	upstream, why := "github:megakuul/galactus", "taken back"
	if os.Getenv("GALACTUS_TEST_UPSTREAM") == "tree" {
		why = "taken back: SSH does not answer"
		archive := filepath.Join(tmp, "galactus.tar.gz")
		run("tar", "-C", filepath.Dir(root), "--exclude=.git", "--exclude=node_modules", "-czf", archive, filepath.Base(root))
		repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, archive) }))
		defer repo.Close()
		upstream = strings.Replace(repo.URL, "127.0.0.1", hostInGuest, 1) + "/galactus.tar.gz"
	}
	old := filepath.Join(tmp, "old")
	source := nix("eval", "--raw", "--impure", "--expr", `(builtins.getFlake "github:megakuul/galactus/`+beforeUpdates+`").outPath`)
	run("cp", "-r", "--no-preserve=mode", source, old)
	nix("flake", "lock", "path:"+old, "--override-input", "nixpkgs", "github:NixOS/nixpkgs/"+olderNixpkgs)

	installer := nix("build", "--no-link", "--print-out-paths", "path:"+root+"#install-cluster-machine")
	t.Setenv("PATH", filepath.Join(installer, "bin")+":"+os.Getenv("PATH"))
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
		svc, err := deploy.New(config.Config{DataDir: data, NodeHelperFlake: "path:" + old}, st, nil, nil, nil)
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
	var facts core.MachineFacts
	// Emulated, it is too slow for the installer's patience while it still boots.
	waitFor(t, "a look at the machine", 2*time.Minute, func() bool {
		facts, err = svc.LookAtMachine(t.Context(), login)
		return err == nil
	})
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
	// As in TestClusterInstall.
	gone := make(chan struct{})
	go func() { booted.Wait(); close(gone) }()
	waitFor(t, "the installation", 20*time.Minute, func() bool {
		if v := installState(t, svc, m.ID); ended(v) {
			t.Fatalf("the installation: %+v", v)
		}
		select {
		case <-gone:
			return true
		default:
			return false
		}
	})
	waitFor(t, "the installer to notice the reboot", 2*time.Minute, func() bool { return strings.Contains(log.String(), "waiting for s1 to start") })
	svc.Close()
	endInstaller(t, data)
	vm.memory = 2048
	installed := vm.boot()
	waitFor(t, "the installed system", 3*time.Minute, func() bool { out, err := vm.try("hostname"); return err == nil && out == "s1" })
	kernel, system := vm.in("uname -r"), vm.in("readlink -f /run/current-system")
	step("the old system is up, with Linux " + kernel)
	if out, err := vm.try("systemctl cat galactus-machine-update.timer"); err == nil {
		t.Fatalf("it has updates already:\n%s", out)
	}

	// From here on it follows upstream, locked to what it runs. The user has
	// changed something, too: harmless, and what cuts off SSH.
	vm.in(`cd /etc/nixos && sed -i 's|"path:[^"]*"|"` + upstream + `"|' flake.nix && grep -q '` + upstream + `' flake.nix &&
sed -i 's/^}$/  environment.etc."mine".text = "kept";\n  galactus.machine.autoUpdate.reboot = false;\n  services.openssh.enable = lib.mkForce false;\n}/' machine.nix &&
sed -i '0,/^{$/s//{ lib, ... }:\n{/' machine.nix && cat machine.nix >&2`)
	lock := vm.in("sha256sum /etc/nixos/*")
	// How little memory was left, and what the units took.
	vm.in(`systemd-run --quiet --unit memory -E PATH=/run/current-system/sw/bin bash -c 'low=99999999; while sleep 0.3; do a=$(sed -n "s/^MemAvailable: *\([0-9]*\) kB/\1/p" /proc/meminfo); [ "$a" -ge "$low" ] || { low=$a; echo $((low/1024)) > /run/low; }; for u in setup update; do p=$(cat /sys/fs/cgroup/system.slice/galactus-machine-$u.service/memory.peak 2>/dev/null) && echo $((p/1048576)) > /run/peak-$u; done; done'`)
	memory := func() string {
		out, _ := vm.try("echo least available: $(cat /run/low) MB, most used: $(head /run/peak-* 2>/dev/null) MB; free -m; journalctl -k --no-pager | grep -i 'out of memory' | tail -n 3")
		return out
	}

	svc = open()
	joined, err := svc.JoinCluster(t.Context(), core.ClusterJoin{ClusterID: cluster.ID, MachineLogin: core.MachineLogin{Host: "127.0.0.1", Port: port, KeyID: k.ID}, Name: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	said := ""
	until := func(what string, limit time.Duration, want ...core.SystemUpdate) core.ClusterMachine {
		t.Helper()
		var m core.ClusterMachine
		waitFor(t, what, limit, func() bool {
			v, err := svc.Cluster(t.Context(), "main")
			if err != nil {
				t.Fatal(err)
			}
			m = v.Machines[0]
			if now := string(m.Update) + ": " + m.UpdateDetail + " " + m.Error; now != said {
				said = now
				step(said)
			}
			for _, w := range want {
				if m.Update == w && m.Reachable {
					return true
				}
			}
			return false
		})
		return m
	}
	// Nobody asks for it.
	until("the control plane to begin", 3*time.Minute, core.SystemUpdateSetup)
	m1 := until("the version without SSH to be taken back", 45*time.Minute, core.SystemUpdateSetupFailed, core.SystemUpdateOn, core.SystemUpdateRestart)
	journal, _ := vm.try("journalctl -u galactus-machine-setup -o cat --no-pager | tail -n 60")
	step(memory())
	if m1.Update != core.SystemUpdateSetupFailed || !strings.Contains(m1.UpdateDetail, why) || m1.UpdateRetryAt.IsZero() {
		t.Fatalf("%+v\n%s", m1, journal)
	}
	if now := vm.in("readlink -f /run/current-system"); now != system {
		t.Errorf("it runs %s, not %s", now, system)
	}
	if now := vm.in("readlink -f /nix/var/nix/profiles/system"); now != system {
		t.Errorf("the next boot starts %s", now)
	}
	if now := vm.in("sha256sum /etc/nixos/*"); now != lock {
		t.Errorf("/etc/nixos was changed:\n%s\n%s", lock, now)
	}

	vm.in("sed -i '/openssh.enable/d' /etc/nixos/machine.nix; rm -f /run/low /run/peak-*")
	lock = vm.in("cd /etc/nixos && sha256sum flake.nix machine.nix hardware-configuration.nix")
	// What failed holds only for the configuration it failed with.
	m1 = until("updates to be set up", 45*time.Minute, core.SystemUpdateRestart, core.SystemUpdateOn)
	journal, _ = vm.try("journalctl -u galactus-machine-setup -o cat --no-pager | tail -n 60")
	step(memory())
	if m1.Update != core.SystemUpdateRestart {
		t.Errorf("no new kernel waits: %+v\n%s", m1, journal)
	}
	if now := vm.in("cd /etc/nixos && sha256sum flake.nix machine.nix hardware-configuration.nix"); now != lock {
		t.Errorf("the user's files were changed:\n%s\n%s", lock, now)
	}
	if vm.in("cat /etc/mine") != "kept" || vm.in("uname -r") != kernel {
		t.Error("the user's change is not there, or it restarted")
	}
	if out := vm.in("ls /var/lib/galactus-machine-update; systemctl --failed --no-legend --plain"); strings.Contains(out, "setup") && !strings.Contains(out, "setup.lock") || strings.Contains(out, ".service") {
		t.Errorf("left behind:\n%s", out)
	}
	if _, err := vm.try("systemctl is-active galactus-machine-update.timer galactus-cluster-net galactus-cluster-proxy"); err != nil {
		t.Error("the timer, the network or the proxy does not run")
	}
	step("updates are on; the kernel is still " + kernel + "\n" + vm.in("systemctl list-timers --no-pager galactus-machine-update.timer | head -n 2; jq -c .nodes.galactus.locked /etc/nixos/flake.lock 2>/dev/null || grep -A 8 '\"galactus\": {' /etc/nixos/flake.lock"))

	// The update of any other night: the user allows restarts again. That one
	// still has the setting from before; the next restarts.
	vm.in("sed -i '/autoUpdate.reboot/d' /etc/nixos/machine.nix; systemctl start galactus-machine-update")
	step("the change is applied")
	vm.in("systemctl start --no-block galactus-machine-update")
	ended := make(chan struct{})
	go func() { installed.Wait(); close(ended) }()
	select {
	case <-ended: // QEMU ends where a server would start again
	case <-time.After(20 * time.Minute * slow):
		out, _ := vm.try("journalctl -u galactus-machine-update -o cat --no-pager | tail -n 60")
		t.Fatalf("it does not restart:\n%s", out)
	}
	vm.boot()
	waitFor(t, "the machine after its restart", 3*time.Minute, func() bool { _, err := vm.try("true"); return err == nil })
	now := vm.in("uname -r")
	step("restarted into Linux " + now + "\n" + vm.in("journalctl -b -1 -u galactus-machine-update -o cat --no-pager | tail -n 12"))
	if now == kernel {
		t.Error("the same kernel")
	}
	until("nothing to be left to do", 2*time.Minute, core.SystemUpdateOn)
	if joined.Address != "10.87.0.1" {
		t.Errorf("%+v", joined)
	}
	waitFor(t, "network and proxy", time.Minute, func() bool {
		_, err := vm.try("systemctl is-active galactus-cluster-net galactus-cluster-proxy && ip -o -4 addr show dev galactus0 | grep 10.87.0.1/24")
		return err == nil
	})
}
