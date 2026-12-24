//go:build linux

package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Stand-ins for what nix/install-machine.sh runs. $W is the test's directory:
// `after` says how the machine answers once the installer was started, one
// line per login, the last one for ever.
const (
	fakeSSH = `#!/usr/bin/env bash
for a in "$@"; do case $a in UserKnownHostsFile=*) known=${a#*=} ;; esac; done
[ -s "$known" ] || echo "h $(cut -d ' ' -f 1,2 "$W/key.pub")" >"$known"
case "$*" in
*"uname -m"*) printf 'arch=x86_64\nname=old\ndisk=/dev/sda 20GB X\n'; cat "$W/net" 2>/dev/null; true ;;
*"sh -s -- "*) cat >/dev/null; [ ! -e "$W/unplaceable" ] || { echo "cannot write /root/.ssh/authorized_keys"; exit 1; } ;;
*)
	how=$(head -n 1 "$W/after")
	[ "$(wc -l <"$W/after")" -le 1 ] || sed -i 1d "$W/after"
	case $how in
	installed) case "$*" in *machine.nix*) echo installed ;; esac ;;
	installer) case "$*" in *machine.nix*) echo installer ;; esac ;;
	old) exit 1 ;;
	*) echo "Warning: Permanently added 'h' (ED25519) to the list of known hosts." >&2; echo "$how" >&2; exit 255 ;;
	esac ;;
esac
`
	fakeAnywhere = `#!/usr/bin/env bash
touch "$W/started"
echo "### Uploading install SSH keys ###"
echo "### Gathering machine facts ###"
echo "machine will boot into nixos in 6s..."
. "$W/anywhere"
`
	anywhereDone = `echo "### Gathering machine facts ###"
echo "### Formatting hard drive with disko ###"
echo "### Rebooting ###"
echo "### Waiting for the machine to become unreachable due to reboot ###"
echo "### Done! ###"
`
)

func TestInstallScript(t *testing.T) {
	for _, tool := range []string{"bash", "ssh-keygen", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is missing")
		}
	}
	body, err := os.ReadFile("../../nix/install-machine.sh")
	if err != nil {
		t.Fatal(err)
	}
	template, err := filepath.Abs("../../dataplane/cluster")
	if err != nil {
		t.Fatal(err)
	}
	const hang = "sleep 60\n"
	// eth0 is fixed, eth1 has DHCP, docker0 is nobody's way in.
	const fixedNet = `addresses=[{"ifname":"lo","address":"00:00:00:00:00:00","addr_info":[{"family":"inet","local":"127.0.0.1","prefixlen":8,"scope":"host"}]},` +
		`{"ifname":"eth0","address":"52:54:00:00:00:01","addr_info":[{"family":"inet","local":"192.0.2.5","prefixlen":32,"scope":"global"},{"family":"inet6","local":"2001:db8::5","prefixlen":64,"scope":"global"},{"family":"inet6","local":"2001:db8::aaaa","prefixlen":64,"scope":"global","dynamic":true},{"family":"inet6","local":"fe80::1","prefixlen":64,"scope":"link"}]},` +
		`{"ifname":"eth1","address":"52:54:00:00:00:02","addr_info":[{"family":"inet","local":"10.1.0.9","prefixlen":24,"scope":"global","dynamic":true}]},` +
		`{"ifname":"docker0","address":"02:42:00:00:00:01","addr_info":[{"family":"inet","local":"172.17.0.1","prefixlen":16,"scope":"global"}]}]
routes4=[{"dst":"default","gateway":"192.0.2.1","dev":"eth0","flags":["onlink"]},{"dst":"10.9.0.0/16","gateway":"192.0.2.9","dev":"eth0"},{"dst":"10.1.0.0/24","dev":"eth1","protocol":"kernel"},{"dst":"default","gateway":"10.1.0.1","dev":"eth1","protocol":"dhcp","metric":100}]
routes6=[{"dst":"default","gateway":"fe80::1","dev":"eth0","protocol":"static"}]
card=eth0 52:54:00:00:00:01
card=eth1 52:54:00:00:00:02
dns=127.0.0.53
dns=192.0.2.53
dns=fe80::1%eth0
dns=192.0.2.53
`
	bridged := strings.NewReplacer(`"ifname":"eth0"`, `"ifname":"vmbr0"`, `"dev":"eth0"`, `"dev":"vmbr0"`).Replace(fixedNet)
	dhcpNet := strings.ReplaceAll(fixedNet, `"scope":"global"}`, `"scope":"global","dynamic":true}`)
	kept := []string{
		`matchConfig.MACAddress = "52:54:00:00:00:01"; linkConfig.Name = "lan0";`,
		"networking.interfaces.lan0 = {\n    useDHCP = false;\n",
		`ipv4.addresses = [ { address = "192.0.2.5"; prefixLength = 32; } ];`,
		`ipv6.addresses = [ { address = "2001:db8::5"; prefixLength = 64; } ];`,
		`ipv4.routes = [ { address = "10.9.0.0"; prefixLength = 16; via = "192.0.2.9"; } ];`,
		`networking.defaultGateway = { address = "192.0.2.1"; interface = "lan0"; };`,
		`networking.defaultGateway6 = { address = "fe80::1"; interface = "lan0"; };`,
		`networking.nameservers = [ "192.0.2.53" ];`,
	}
	for name, c := range map[string]struct {
		anywhere, after string
		unplaceable, ok bool
		want            []string // in the output
		started         bool
		net             string
		config, without []string // in machine.nix
	}{
		"fixed address": {anywhere: anywhereDone, after: "installed", started: true, ok: true, net: fixedNet,
			want: []string{"keeps its fixed addresses: 192.0.2.5, 2001:db8::5"}, config: kept, without: []string{"lan1", "172.17", "aaaa", "10.1.0"}},
		"fixed address on a bridge": {anywhere: anywhereDone, after: "installed", started: true, ok: true, net: bridged, config: kept, without: []string{"lan1", "vmbr0"}},
		"address by DHCP": {anywhere: anywhereDone, after: "installed", started: true, ok: true, net: dhcpNet,
			want: []string{"by DHCP"}, without: []string{"networking.interfaces", "nameservers"}},
		"fixed address on a VLAN": {net: fixedNet + "vlan=eth0\n", want: []string{"a fixed address on eth0, which is a VLAN", "Nothing was changed"}},
		"route that cannot be kept": {net: strings.Replace(fixedNet, `"gateway":"192.0.2.1"`, `"via":{"family":"inet6","host":"fe80::1"}`, 1),
			want: []string{"cannot be carried over", "Nothing was changed"}},
		"key cannot be placed": {unplaceable: true, want: []string{"cannot write /root/.ssh/authorized_keys", "Nothing was changed"}},
		"installer rejects the key": {anywhere: hang, after: "root@h: Permission denied (publickey).", started: true,
			want: []string{"rejects the key: root@h: Permission denied (publickey). The disk was not erased: a restart"}},
		"installer does not answer": {anywhere: hang, after: "ssh: connect to host h port 22: Connection timed out", started: true,
			want: []string{"no answer: ssh: connect", "The disk was not erased: a restart"}},
		"old system goes on": {anywhere: hang, after: "old", started: true,
			want: []string{"did not switch to the installer"}},
		"fails before erasing": {anywhere: "echo 'error: no build'; exit 1\n", started: true,
			want: []string{"error: no build", "The disk was not erased: a restart"}},
		"fails after erasing": {anywhere: "echo '### Formatting hard drive with disko ###'; echo 'error: no space'; exit 1\n", started: true,
			want: []string{"step: Formatting hard drive with disko", "error: no space", "The disk was erased already"}},
		"comes up slowly": {anywhere: anywhereDone, started: true, ok: true,
			after: "ssh: connect to host h port 22: No route to host\nssh: connect to host h port 22: Connection refused\ninstalled",
			want:  []string{"not yet: no route to it", "not yet: it is there, but nothing answers", "it runs NixOS"}},
		"never comes up": {anywhere: anywhereDone, after: "Host key verification failed.", started: true,
			want: []string{"not yet: the host key has changed", "nobody can log in", "The disk was erased"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := t.TempDir()
			write := func(name, s string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(w, name), []byte(s), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(w, "key")).CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			write("ssh", fakeSSH)
			write("nixos-anywhere", fakeAnywhere)
			write("nix", "#!/bin/sh\n")
			write("anywhere", c.anywhere)
			write("after", c.after+"\n")
			write("net", c.net)
			if c.unplaceable {
				write("unplaceable", "")
			}
			write("run", "set -euo pipefail\nrole=cluster name=install-cluster-machine template="+template+" release=26.11\n"+string(body))
			cmd := exec.Command("bash", filepath.Join(w, "run"), "h", "--ssh-key", filepath.Join(w, "key"), "--yes", "--wait", "3", "--save", filepath.Join(w, "saved"))
			cmd.Env = append(os.Environ(), "W="+w, "TMPDIR="+w, "PATH="+w+":"+os.Getenv("PATH"))
			cmd.WaitDelay = time.Second
			begun := time.Now()
			out, err := cmd.CombinedOutput()
			if (err == nil) != c.ok {
				t.Errorf("result: %v", err)
			}
			if d := time.Since(begun); d > 40*time.Second {
				t.Errorf("took %s", d)
			}
			for _, s := range c.want {
				if !strings.Contains(string(out), s) {
					t.Errorf("lacks %q", s)
				}
			}
			if len(c.config)+len(c.without) > 0 {
				b, err := os.ReadFile(filepath.Join(w, "saved", "machine.nix"))
				if err != nil {
					t.Error(err)
				}
				for _, s := range c.config {
					if !strings.Contains(string(b), s) {
						t.Errorf("machine.nix lacks %q", s)
					}
				}
				for _, s := range c.without {
					if strings.Contains(string(b), s) {
						t.Errorf("machine.nix has %q", s)
					}
				}
				if t.Failed() {
					t.Logf("machine.nix:\n%s", b)
				}
			}
			if _, err := os.Stat(filepath.Join(w, "started")); (err == nil) != c.started {
				t.Errorf("nixos-anywhere was started: %v", err == nil)
			}
			if t.Failed() {
				t.Logf("output:\n%s", out)
			}
		})
	}
}
