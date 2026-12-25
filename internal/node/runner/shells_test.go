package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// With the real nix and a store of its own: of the dev environments nobody
// uses only what nothing else needs goes, and only as much as is missing.
func TestFreeShells(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	if r.nix == "" {
		t.Skip("no nix")
	}
	store := t.TempDir()
	r.storeRoot = store
	t.Setenv("NIX_REMOTE", store)
	t.Setenv("NIX_CONFIG", "")
	nix := func(tool string, args ...string) string {
		t.Helper()
		cmd := exec.Command(filepath.Join(filepath.Dir(r.nix), tool), args...)
		var errOut strings.Builder
		cmd.Stderr = &errOut
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %v: %v %s", tool, args, err, errOut.String())
		}
		return strings.TrimSpace(string(out))
	}
	path := func(name string, size int, refs ...string) string {
		t.Helper()
		var b strings.Builder
		for i, ref := range refs {
			fmt.Fprintf(&b, "r%d = builtins.storePath %q; ", i, ref)
		}
		text := strings.Repeat("x", size)
		for i := range refs {
			text += fmt.Sprintf(" ${r%d}", i)
		}
		p := nix("nix-instantiate", "--eval", "--read-write-mode", "-E", fmt.Sprintf(`let %s in builtins.toFile %q "%s"`, b.String(), name, text))
		return strings.Trim(p, `"`)
	}
	// both: in every environment. mine: the user has something without a root
	// that needs it. rooted: the user keeps it.
	both, mine, rooted := path("both", 10), path("mine", 10), path("rooted", 10)
	user := path("user", 10, mine)
	nix("nix-store", "--realise", rooted, "--add-root", filepath.Join(t.TempDir(), "root"), "--indirect")
	onlyA, onlyB := path("only-a", 50000), path("only-b", 10)
	shell := map[string]string{
		"a": path("nix-shell-env", 10, both, onlyA, mine, rooted),
		"b": path("nix-shell-env", 11, both, onlyB),
		"c": path("nix-shell-env", 12, both),
	}
	ws := func(name string) string { return filepath.Join(r.cfg.WorkRoot, name) }
	for _, name := range []string{"a", "b", "c"} {
		dir := nixEnvDir(ws(name))
		os.MkdirAll(dir, 0o700)
		os.Symlink("profile-1-link", filepath.Join(dir, "profile"))
		os.Symlink(shell[name], filepath.Join(dir, "profile-1-link"))
		r.noteShells(ws(name))
	}
	check := func(when string, there ...string) {
		t.Helper()
		for _, p := range append(slices.Collect(func(yield func(string) bool) {
			for _, s := range shell {
				if !yield(s) {
					return
				}
			}
		}), both, mine, rooted, user, onlyA, onlyB) {
			_, err := os.Lstat(r.storeFile(p))
			if want := slices.Contains(there, p); (err == nil) != want {
				t.Errorf("%s: %s there: %v, want %v", when, p, err == nil, want)
			}
		}
	}
	free := func(missing uint64) uint64 {
		t.Helper()
		n, err := r.freeShells(context.Background(), missing)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	all := []string{shell["a"], shell["b"], shell["c"], both, mine, rooted, user, onlyA, onlyB}
	if n := free(1 << 30); n != 0 {
		t.Errorf("freed %d of environments in use", n)
	}
	check("all in use", all...)

	// A job can write the link; what it names must be an environment.
	os.Remove(filepath.Join(nixEnvDir(ws("c")), "profile-1-link"))
	os.Symlink(user, filepath.Join(nixEnvDir(ws("c")), "profile-1-link"))
	if s := shellOf(ws("c")); s != "" {
		t.Errorf("%s is no environment", s)
	}
	os.Remove(filepath.Join(nixEnvDir(ws("c")), "profile-1-link"))
	os.Symlink(shell["c"], filepath.Join(nixEnvDir(ws("c")), "profile-1-link"))

	os.RemoveAll(ws("a"))
	os.RemoveAll(ws("b"))
	if n := free(20000); n < 50000 {
		t.Errorf("freed %d", n)
	}
	check("as much as is missing", shell["b"], shell["c"], both, mine, rooted, user, onlyB)
	free(1 << 30)
	check("the rest", shell["c"], both, mine, rooted, user)
	if l := r.readShells(); !slices.Equal(l, []string{shell["c"]}) {
		t.Errorf("list: %v", l)
	}
}
