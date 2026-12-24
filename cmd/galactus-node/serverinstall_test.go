//go:build linux

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploy"
	"github.com/megakuul/galactus/internal/store"
)

// serverInstall starts to install a cluster machine, as from the console, on
// a server that is no installer, listens on another port than 22 and reads
// its SSH keys from an unusual place. portAfter is where the installer looks
// for the machine from then on, boot starts it as it is before.
func serverInstall(t *testing.T, vm *testVM, portAfter, patience string, boot func(root string) *exec.Cmd) (svc *deploy.Service, booted *exec.Cmd, m core.MachineInstall, log *syncBuffer) {
	t.Helper()
	if os.Getenv("GALACTUS_TEST_ROLLOUT") == "" {
		t.Skip("installs a virtual machine: set GALACTUS_TEST_ROLLOUT=1")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	built := exec.Command("nix", "--extra-experimental-features", "nix-command flakes", "build", "--no-link", "--print-out-paths", "path:"+root+"#install-cluster-machine")
	built.Stderr = os.Stderr
	installer, err := built.Output()
	if err != nil {
		t.Fatal(err)
	}
	// The console has no need for these two options.
	bin := t.TempDir()
	wrapper := fmt.Sprintf("#!/bin/sh\nt=$1\nshift\nexec %s/bin/install-cluster-machine \"$t\" --port-after %s --wait %s \"$@\"\n", strings.TrimSpace(string(installer)), portAfter, patience)
	if err := os.WriteFile(filepath.Join(bin, "install-cluster-machine"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	booted = boot(root)

	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "galactus.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err = deploy.New(config.Config{DataDir: data, NodeHelperFlake: "path:" + root}, st, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	t.Cleanup(func() { endInstaller(t, data) })
	private, err := os.ReadFile(vm.key)
	if err != nil {
		t.Fatal(err)
	}
	k, err := svc.ImportKey(t.Context(), "servers", private)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(vm.rescuePort)
	login := core.MachineLogin{Host: "127.0.0.1", User: vm.user, Port: port, KeyID: k.ID, Role: core.MachineCluster}
	facts, err := svc.LookAtMachine(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts.Disks) != 1 {
		t.Fatalf("what the machine is: %+v", facts)
	}
	cluster, err := svc.CreateCluster(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	m, err = svc.InstallMachine(t.Context(), core.MachineInstallRequest{ClusterID: cluster.ID, MachineLogin: login, Name: "s1", Disk: facts.Disks[0].Path, HostKey: facts.HostKey})
	if err != nil {
		t.Fatal(err)
	}
	log = &syncBuffer{}
	go svc.MachineLog(t.Context(), m.ID, io.MultiWriter(log, os.Stderr), true)
	return svc, booted, m, log
}

func installState(t *testing.T, svc *deploy.Service, id string) core.MachineInstall {
	t.Helper()
	all, err := svc.MachineInstalls(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.ID == id {
			return m
		}
	}
	t.Fatal("the installation is gone")
	return core.MachineInstall{}
}

func ended(m core.MachineInstall) bool {
	return m.State == core.MachineInstalled || m.State == core.MachineFailed || m.State == core.MachineInterrupted
}

// TestServerInstallOddKeys installs such a server from start to finish. It
// needs what TestRollout needs, and 6 GB of memory.
func TestServerInstallOddKeys(t *testing.T) {
	step := stepper(t)
	vm := newTestVM(t, "root")
	patience := "300"
	if !haveKVM() {
		patience = "1500"
	}
	svc, booted, m, log := serverInstall(t, vm, vm.port, patience, vm.bootServer)
	id := m.ID
	step("the installation runs")
	gone := make(chan struct{})
	go func() { booted.Wait(); close(gone) }()
	for end := time.Now().Add(100 * time.Minute); ; {
		select {
		case <-gone:
		case <-time.After(time.Second):
			if m := installState(t, svc, id); ended(m) {
				t.Fatalf("it ended before the restart: %+v", m)
			}
			if time.Now().After(end) {
				t.Fatal("the installation does not end")
			}
			continue
		}
		break
	}
	step("installed")
	vm.boot()
	// By itself it joins on port 22, which this test has not got.
	waitFor(t, "the installer to reach the new system", 10*time.Minute, func() bool { return strings.Contains(log.String(), "it runs NixOS") })
	waitFor(t, "the installation to end", 3*time.Minute, func() bool { return ended(installState(t, svc, id)) })
	if m := installState(t, svc, id); m.State != core.MachineInstalled && !strings.Contains(m.Error, "it is installed, but could not be added") {
		t.Fatalf("%+v", m)
	}
	if s := log.String(); !strings.Contains(s, "the key was added to /root/.ssh/authorized_keys") || !strings.Contains(s, "machine will boot into nixos") {
		t.Error("the key was not placed, or the installer not started: this tested something else")
	}
	port, _ := strconv.Atoi(vm.port)
	if _, err := svc.JoinCluster(t.Context(), core.ClusterJoin{ClusterID: m.ClusterID, MachineLogin: core.MachineLogin{Host: "127.0.0.1", Port: port, KeyID: m.KeyID}, Name: "s1"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the cluster to see its machine", 2*time.Minute, func() bool {
		v, err := svc.Cluster(t.Context(), "main")
		return err == nil && len(v.Machines) == 1 && v.Machines[0].Reachable && v.Machines[0].Error == ""
	})
	step("joined")
	if out := vm.in("ip -4 -o address show scope global; ip -4 route show default; cat /etc/resolv.conf"); !strings.Contains(out, "10.0.2.77/24") || strings.Contains(out, "10.0.2.15") || !strings.Contains(out, "via 10.0.2.2") || !strings.Contains(out, "nameserver 10.0.2.3") {
		t.Errorf("the network was not carried over:\n%s", out)
	}
	vm.in("getent hosts cache.nixos.org")
}

// TestServerInstallLockedOut: the installer has started, and rejects the key.
// What answers is a stand-in, everything before is real; the user is one with
// sudo.
func TestServerInstallLockedOut(t *testing.T) {
	vm := newTestVM(t, "nixos")
	lockedOut(t, vm, vm.bootServer)
}

// lockedOut installs what boot starts, with a stand-in for the installer that
// rejects the key, and expects the installation to give up and say why.
func lockedOut(t *testing.T, vm *testVM, boot func(root string) *exec.Cmd) (booted *exec.Cmd) {
	t.Helper()
	step := stepper(t)
	home := "/home/" + vm.user
	svc, booted, m, log := serverInstall(t, vm, rejectingSSH(t), "60", boot)
	waitFor(t, "the installer to start", 10*time.Minute, func() bool {
		if m := installState(t, svc, m.ID); ended(m) {
			t.Fatalf("it ended before: %+v", m)
		}
		return strings.Contains(log.String(), "\nmachine will boot into nixos")
	})
	step("the installer starts")
	started := time.Now()
	for !ended(installState(t, svc, m.ID)) {
		if time.Since(started) > 3*time.Minute {
			t.Fatal("it still tries to log in")
		}
		time.Sleep(time.Second)
	}
	m = installState(t, svc, m.ID)
	step("given up: %s", m.Error)
	for _, want := range []string{"rejects the key", "Permission denied", "The disk was not erased", "brings back the system"} {
		if !strings.Contains(m.Error, want) {
			t.Errorf("the error lacks %q", want)
		}
	}
	if !strings.Contains(log.String(), "the key was added to "+home+"/.ssh/authorized_keys") {
		t.Error("the key was not placed for the user")
	}
	// The real one, which the stand-in hid, does let the key in as root.
	vm.user = "root"
	waitFor(t, "the real installer", 5*time.Minute, func() bool {
		out, err := vm.try("grep VARIANT_ID /etc/os-release")
		return err == nil && strings.Contains(out, "installer")
	})
	step("the real installer lets the key in")
	return booted
}

// TestServerInstallOtherLinux does the same on Debian (or another
// distribution with cloud-init), whose sshd asks a command for the keys. The
// power button then brings Debian back, with the keys it had. It needs a
// cloud image besides:
//
//	GALACTUS_TEST_CLOUD_IMAGE=debian-13-genericcloud-amd64.qcow2
func TestServerInstallOtherLinux(t *testing.T) {
	image := os.Getenv("GALACTUS_TEST_CLOUD_IMAGE")
	if image == "" {
		t.Skip("sets up a virtual machine: set GALACTUS_TEST_CLOUD_IMAGE to a qcow2 image")
	}
	step := stepper(t)
	vm := newTestVM(t, "dev")
	vm.memory = 4096
	if out, err := exec.Command("qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", image, vm.disk, "12G").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img: %v\n%s", err, out)
	}
	pub, err := os.ReadFile(vm.key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	const other = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl other"
	seed := t.TempDir()
	os.WriteFile(filepath.Join(seed, "meta-data"), []byte("instance-id: test\nlocal-hostname: rented\n"), 0o644)
	os.WriteFile(filepath.Join(seed, "vendor-data"), nil, 0o644)
	// The key file that is there ends without a newline.
	os.WriteFile(filepath.Join(seed, "user-data"), fmt.Appendf(nil, `#cloud-config
users:
  - name: dev
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
write_files:
  - path: /usr/local/sbin/ssh-keys
    permissions: "0755"
    content: |
      #!/bin/sh
      echo %q
  - path: /etc/ssh/sshd_config.d/00-keys.conf
    content: |
      Port 2222
      AuthorizedKeysFile none
      AuthorizedKeysCommand /usr/local/sbin/ssh-keys
      AuthorizedKeysCommandUser nobody
runcmd:
  - install -d -m 0700 -o dev -g dev /home/dev/.ssh
  - printf %%s %q > /home/dev/.ssh/authorized_keys
  - chown dev:dev /home/dev/.ssh/authorized_keys
  - chmod 0600 /home/dev/.ssh/authorized_keys
  - systemctl restart ssh
`, strings.TrimSpace(string(pub)), other), 0o644)
	web := httptest.NewServer(http.FileServer(http.Dir(seed)))
	defer web.Close()
	boot := func(string) *exec.Cmd {
		c := vm.boot("-smbios", "type=1,serial=ds=nocloud;s="+strings.Replace(web.URL, "127.0.0.1", hostInGuest, 1)+"/")
		waitFor(t, "Debian", 4*time.Minute, func() bool { _, err := vm.tryPort(vm.rescuePort, "true"); return err == nil })
		step("the server is up")
		return c
	}
	booted := lockedOut(t, vm, boot)

	booted.Process.Kill()
	booted.Wait()
	vm.user = "dev"
	boot("")
	out, err := vm.tryPort(vm.rescuePort, "hostname; stat -c '%a %U' .ssh .ssh/authorized_keys; cat .ssh/authorized_keys")
	if want := "rented\n700 dev\n600 dev\n" + other + "\n" + strings.Join(strings.Fields(string(pub))[:2], " ") + " galactus-install"; err != nil || out != want {
		t.Errorf("the server after the power button: %v\n%s\nwant:\n%s", err, out, want)
	}
	step("the old system is back")
}

// rejectingSSH is an SSH server that lets nobody in; it returns its port.
func rejectingSSH(t *testing.T) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	conf := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
		return nil, errors.New("no")
	}}
	conf.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _, _, _ = ssh.NewServerConn(c, conf)
			}()
		}
	}()
	return fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
}
