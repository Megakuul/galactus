package rmtree

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveReadOnlyTree(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, []byte("stays"), 0o400); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(root, "tree")
	pkg := filepath.Join(tree, "nix", "store", "pkg")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	const big = 1 << 20
	if err := os.WriteFile(filepath.Join(pkg, "bin"), make([]byte, big), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(pkg, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(pkg, "dirlink")); err != nil {
		t.Fatal(err)
	}
	// As Nix leaves them; one cannot even be listed.
	os.Chmod(pkg, 0o555)
	os.Chmod(filepath.Dir(pkg), 0o555)
	os.Chmod(filepath.Join(tree, "nix"), 0)

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Remove(stopped, tree); err == nil {
		t.Error("a cancelled removal reported success")
	}
	freed, err := Remove(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	if freed < big {
		t.Errorf("freed %d bytes, the file alone had %d", freed, big)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Errorf("the tree is still there: %v", err)
	}
	if fi, err := os.Stat(outside); err != nil || fi.Mode().Perm() != 0o400 {
		t.Errorf("a link was followed: %v %v", fi, err)
	}
	if _, err := Remove(context.Background(), tree); err != nil {
		t.Errorf("removing nothing: %v", err)
	}
}
