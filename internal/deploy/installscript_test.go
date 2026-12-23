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
*"uname -m"*) printf 'arch=x86_64\nname=old\ndisk=/dev/sda 20GB X\n' ;;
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
	for _, tool := range []string{"bash", "ssh-keygen"} {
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
	for name, c := range map[string]struct {
		anywhere, after string
		unplaceable, ok bool
		want            []string // in the output
		started         bool
	}{
		"key cannot be placed": {unplaceable: true, want: []string{"cannot write /root/.ssh/authorized_keys", "Nothing was changed"}},
		"installer rejects the key": {anywhere: hang, after: "root@h: Permission denied (publickey).", started: true,
			want: []string{"rejects the key: root@h: Permission denied (publickey).", "The disk was not erased: a restart"}},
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
			if c.unplaceable {
				write("unplaceable", "")
			}
			write("run", "set -euo pipefail\nrole=cluster name=install-cluster-machine template="+template+" release=26.11\n"+string(body))
			cmd := exec.Command("bash", filepath.Join(w, "run"), "h", "--ssh-key", filepath.Join(w, "key"), "--yes", "--wait", "3")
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
			if _, err := os.Stat(filepath.Join(w, "started")); (err == nil) != c.started {
				t.Errorf("nixos-anywhere was started: %v", err == nil)
			}
			if t.Failed() {
				t.Logf("output:\n%s", out)
			}
		})
	}
}
