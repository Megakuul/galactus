package runner

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSkeletonFollowsTheSystem: a system update that turns /bin into a link,
// or back, reaches the containers of a helper that keeps running.
func TestSkeletonFollowsTheSystem(t *testing.T) {
	host, root := t.TempDir(), t.TempDir()
	dirs := []string{"/bin", "/usr", "/run/current-system"}
	link := func() {
		t.Helper()
		if err := linkSystemDirs(root, host, dirs); err != nil {
			t.Fatal(err)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"bin", "usr"} {
		must(os.Mkdir(filepath.Join(host, d), 0o755))
		must(os.Mkdir(filepath.Join(root, d), 0o755)) // the mountpoint
	}
	link()
	if !isDir(filepath.Join(root, "bin")) {
		t.Error("the mountpoint of a directory is gone")
	}
	must(os.Remove(filepath.Join(host, "bin")))
	must(os.Symlink("usr/bin", filepath.Join(host, "bin")))
	link()
	link()
	if l, _ := os.Readlink(filepath.Join(root, "bin")); l != "usr/bin" {
		t.Errorf("/bin links to %q, want usr/bin", l)
	}
	must(os.Remove(filepath.Join(host, "bin")))
	must(os.Mkdir(filepath.Join(host, "bin"), 0o755))
	link()
	if _, err := os.Lstat(filepath.Join(root, "bin")); !os.IsNotExist(err) {
		t.Errorf("the link is still there: %v", err)
	}
	if !isDir(filepath.Join(root, "usr")) {
		t.Error("another mountpoint is gone")
	}
}
