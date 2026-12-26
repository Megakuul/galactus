package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// soon fails the test when f does not return, with a deadline of its own: the
// operations under test hold the project's lock while they hang.
func soon(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatalf("%s hangs", what)
	}
}

func plantFIFO(t *testing.T, name string) {
	t.Helper()
	os.RemoveAll(name)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(name, 0o644); err != nil {
		t.Fatal(err)
	}
}

// plantHuge makes a file that claims a terabyte and takes no space.
func plantHuge(t *testing.T, name string) {
	t.Helper()
	os.RemoveAll(name)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(1 << 40); err != nil {
		t.Skipf("no sparse files here: %v", err)
	}
}

// TestPlantedFiles: whatever an agent puts where galactusd reads its
// checkout, every operation ends soon, its work is not deleted, and the
// project's other sessions go on.
func TestPlantedFiles(t *testing.T) {
	defer func(d time.Duration) { fifoSearchAfter = d }(fifoSearchAfter)
	fifoSearchAfter = 100 * time.Millisecond
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a.txt": "a\n", "CLAUDE.md": "Rules.\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	other := core.NewID()
	if _, _, err := e.svc.Checkout(ctx, p.ID, other); err != nil {
		t.Fatal(err)
	}
	pack := "objects/pack/pack-" + strings.Repeat("a", 40)
	for _, c := range []struct {
		name  string
		plant func(*testing.T, string)
		// tells: the status cannot be told, and the error says so.
		tells bool
	}{
		{".gitignore", plantFIFO, true},
		{"sub/.gitignore", plantFIFO, true},
		{".gitattributes", plantFIFO, true},
		{".gitignore", plantHuge, true},
		{"CLAUDE.md", plantFIFO, false},
		{"CLAUDE.md", plantHuge, false},
		{"AGENTS.md", plantFIFO, false},
		{"AGENTS.md", plantHuge, false},
		{".git/HEAD", plantFIFO, true},
		{".git/HEAD", plantHuge, true},
		{".git/config", plantFIFO, true},
		{".git/config", plantHuge, true},
		{".git/index", plantFIFO, true},
		{".git/index", plantHuge, true},
		{".git/packed-refs", plantFIFO, true},
		{".git/packed-refs", plantHuge, true},
		{".git/BRANCH", plantFIFO, true},
		{".git/BRANCH", plantHuge, true},
		{".git/refs/heads", plantFIFO, true},
		{".git/refs/heads/other", plantFIFO, true},
		{".git/refs/stash", plantFIFO, true},
		{".git/info/exclude", plantFIFO, false},
		{".git/info/exclude", plantHuge, false},
		{".git/objects", plantFIFO, true},
		{".git/objects/pack", plantFIFO, true},
		{".git/objects/ab", plantFIFO, true},
		{".git/" + pack + ".idx", plantHuge, true},
		{".git/objects/ab/" + strings.Repeat("c", 38), plantHuge, true},
		{".git/refs/remotes/origin/main", plantFIFO, false},
		{".git/refs/remotes/origin/.galactus-main.tmp", plantFIFO, false},
		{".git/.galactus-index.tmp", plantFIFO, false},
	} {
		kind := "FIFO"
		if fmt.Sprintf("%p", c.plant) == fmt.Sprintf("%p", plantHuge) {
			kind = "sparse"
		}
		t.Run(kind+" "+strings.ReplaceAll(c.name, "/", ":"), func(t *testing.T) {
			sid := core.NewID()
			dir, branch, err := e.svc.Checkout(ctx, p.ID, sid)
			if err != nil {
				t.Fatal(err)
			}
			commitIn(t, dir, "work", map[string]string{"work.txt": "w\n"})
			name := strings.ReplaceAll(c.name, "BRANCH", "refs/heads/"+branch)
			c.plant(t, filepath.Join(dir, name))
			if base, ok := strings.CutSuffix(name, ".idx"); ok {
				plantHuge(t, filepath.Join(dir, base+".pack"))
			}

			soon(t, "CheckoutStatus", func() {
				_, err := e.svc.CheckoutStatus(ctx, p.ID, sid)
				if c.tells != (err != nil) {
					t.Errorf("status: %v", err)
				}
				if err != nil && strings.HasPrefix(filepath.Base(name), ".git") && !strings.Contains(err.Error(), name) {
					t.Errorf("the error does not name the file: %v", err)
				}
			})
			soon(t, "WriteInstructions", func() {
				err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentClaude)
				t.Log("instructions:", err)
			})
			soon(t, "SyncCheckout", func() {
				_, err := e.svc.SyncCheckout(ctx, p.ID, sid)
				t.Log("sync:", err)
			})
			soon(t, "ReleaseFinished", func() {
				if err := e.svc.ReleaseFinished(ctx, p.ID, sid); err == nil {
					t.Error("a checkout with undelivered work counted as finished")
				}
			})
			if _, err := os.Stat(filepath.Join(dir, "work.txt")); err != nil {
				t.Errorf("the work is gone: %v", err)
			}
			soon(t, "another session of the project", func() {
				if _, err := e.svc.CheckoutStatus(ctx, p.ID, other); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// Untracked directories with a .git of their own are asked whether they are
// repositories, which opens files as well.
func TestPlantedNestedRepository(t *testing.T) {
	defer func(d time.Duration) { fifoSearchAfter = d }(fifoSearchAfter)
	fifoSearchAfter = 100 * time.Millisecond
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	sid := core.NewID()
	dir, _, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"objects", "refs"} {
		os.MkdirAll(filepath.Join(dir, "lib/.git", d), 0o755)
	}
	plantFIFO(t, filepath.Join(dir, "lib/.git/HEAD"))
	soon(t, "CheckoutStatus", func() {
		if _, err := e.svc.CheckoutStatus(ctx, p.ID, sid); err == nil || !strings.Contains(err.Error(), "lib/.git/HEAD") {
			t.Errorf("status: %v", err)
		}
	})
}

// TestViewTimeout: git that waits for something the search does not know is
// stopped all the same.
func TestViewTimeout(t *testing.T) {
	defer func(a, b time.Duration) { fifoSearchAfter, viewTimeout = a, b }(fifoSearchAfter, viewTimeout)
	fifoSearchAfter, viewTimeout = time.Hour, 2*time.Second
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	sid := core.NewID()
	dir, _, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	plantFIFO(t, filepath.Join(dir, ".gitignore"))
	soon(t, "CheckoutStatus", func() {
		if _, err := e.svc.CheckoutStatus(ctx, p.ID, sid); !errors.Is(err, errViewTimeout) {
			t.Errorf("status: %v", err)
		}
	})
}

// TestLargeRepository: an index of more than 100 MB and some hundred thousand
// packed refs are real, and work.
func TestLargeRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("writes some hundred megabytes")
	}
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	sid := core.NewID()
	dir, branch, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	head := commitIn(t, dir, "work", map[string]string{"work.txt": "w\n"})
	blob := gitT(t, dir, "rev-parse", "HEAD:a.txt")
	var in, refs bytes.Buffer
	const files = 230_000
	long := strings.Repeat("d", 200) + "/" + strings.Repeat("e", 200)
	for i := range files {
		fmt.Fprintf(&in, "100644 %s\t%s/%06d\n", blob, long, i)
	}
	if _, err := e.svc.gitWith(ctx, dir, gitOpts{stdin: in.Bytes()}, "update-index", "--index-version", "2", "--add", "--index-info"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, ".git/index")); err != nil || fi.Size() < 100<<20 {
		t.Fatalf("the index is not large: %v %v", fi, err)
	}
	refs.WriteString("# pack-refs with: peeled fully-peeled sorted \n")
	fmt.Fprintf(&refs, "%s refs/heads/%s\n", head, branch)
	for i := range 400_000 {
		fmt.Fprintf(&refs, "%s refs/tags/v%06d\n", head, i)
	}
	writeFile(t, filepath.Join(dir, ".git/packed-refs"), refs.String())
	if err := os.Remove(filepath.Join(dir, ".git/refs/heads", branch)); err != nil {
		t.Fatal(err)
	}
	st, err := e.svc.CheckoutStatus(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if st.Unpushed != 1 || st.Uncommitted < files {
		t.Errorf("status: %d unpushed, %d uncommitted", st.Unpushed, st.Uncommitted)
	}
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentClaude); err != nil {
		t.Error(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, ".git/index")); err != nil || fi.Size() < 100<<20 {
		t.Errorf("the index after WriteInstructions: %v %v", fi, err)
	}
}
