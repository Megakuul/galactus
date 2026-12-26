package runner

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"
)

const nixDaemonSocket = "/nix/var/nix/daemon-socket/socket"

// singleUserNixNote warns when Nix, installed at root (/nix), works without
// its daemon. The store then belongs to the user and jobs write to it, or
// Nix would not work in them, so what a job leaves there runs as the user
// outside of any walls. The strong level refuses this; at the others it was
// allowed all along.
func singleUserNixNote(root string) string {
	if fi, err := os.Stat(filepath.Join(root, "store")); err != nil || !fi.IsDir() {
		return ""
	}
	rel, _ := filepath.Rel("/nix", nixDaemonSocket)
	if _, err := os.Stat(filepath.Join(root, rel)); err == nil {
		return ""
	}
	return "Nix is installed for a single user here: a job can change the programs that user runs from " + root + ", isolated or not. Install Nix with its daemon (multi-user) to close this"
}

// nixTrustNote warns when the helper's user is a trusted user of the nix
// daemon. Jobs reach the daemon as that user, and a trusted user can make
// it do what root can (substitute unsigned paths, build without the
// sandbox), so on such a machine a container is not the boundary it looks
// like. It returns "" when the user is not trusted or that cannot be told.
func nixTrustNote(nix string) string {
	_, why, _ := nixTrust(nix)
	return why
}

// nixTrust reports whether the helper's user is a trusted user, why that
// matters if so, and an error when it cannot be told.
func nixTrust(nix string) (bool, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, nix, "--extra-experimental-features", "nix-command", "config", "show", "trusted-users").Output()
	if err != nil {
		return false, "", err
	}
	u, err := user.Current()
	if err != nil {
		return false, "", err
	}
	if trustedBy(strings.Fields(string(out)), u.Username, groupNames(u)) {
		return true, "user " + u.Username + " is a trusted user of the nix daemon (trusted-users in nix.conf): a job can use the daemon to act as root on this machine, container or not. Run the helper as a user that is not trusted", nil
	}
	return false, "", nil
}

func groupNames(u *user.User) []string {
	var names []string
	ids, _ := u.GroupIds()
	for _, id := range ids {
		if g, err := user.LookupGroupId(id); err == nil {
			names = append(names, g.Name)
		}
	}
	return names
}

// trustedBy applies nix's trusted-users syntax: user names, @group, and *.
func trustedBy(entries []string, name string, groups []string) bool {
	for _, e := range entries {
		if e == "*" || e == name {
			return true
		}
		if g, ok := strings.CutPrefix(e, "@"); ok {
			for _, have := range groups {
				if have == g {
					return true
				}
			}
		}
	}
	return false
}
