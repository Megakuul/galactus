package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// TestSessionCannotPullOtherProjects is security review finding M1: a
// session of project A plants alternates, symlinked refs or a symlinked
// packed-refs in its own .git pointing into project B, then asks Galactus to
// collect its branch. Nothing of B may reach A's repo.git or A's GitHub repo.
func TestSessionCannotPullOtherProjects(t *testing.T) {
	bothFormats(t, testSessionCannotPullOtherProjects)
}

func testSessionCannotPullOtherProjects(t *testing.T) {
	ctx := context.Background()
	type attack struct {
		name  string
		plant func(t *testing.T, aDir, aBranch, bRepo, bDir, bSecret string)
	}
	ref := func(aDir, aBranch string) string {
		return filepath.Join(aDir, ".git", "refs", "heads", filepath.FromSlash(aBranch))
	}
	alternates := func(t *testing.T, aDir, target string) {
		writeFile(t, filepath.Join(aDir, ".git", "objects", "info", "alternates"), target+"\n")
	}
	attacks := []attack{
		{"alternates to B's repo.git, ref set to B's commit", func(t *testing.T, aDir, aBranch, bRepo, bDir, bSecret string) {
			alternates(t, aDir, filepath.Join(bRepo, "objects"))
			writeFile(t, ref(aDir, aBranch), bSecret+"\n")
		}},
		{"alternates to B's session clone, ref symlinked to B's session ref", func(t *testing.T, aDir, aBranch, bRepo, bDir, bSecret string) {
			alternates(t, aDir, filepath.Join(bDir, ".git", "objects"))
			os.Remove(ref(aDir, aBranch))
			bBranch := gitT(t, bDir, "branch", "--show-current")
			if err := os.Symlink(filepath.Join(bDir, ".git", "refs", "heads", filepath.FromSlash(bBranch)), ref(aDir, aBranch)); err != nil {
				t.Fatal(err)
			}
		}},
		{"relative alternates, packed-refs symlinked into B", func(t *testing.T, aDir, aBranch, bRepo, bDir, bSecret string) {
			rel, _ := filepath.Rel(filepath.Join(aDir, ".git", "objects"), filepath.Join(bRepo, "objects"))
			alternates(t, aDir, rel)
			os.Remove(ref(aDir, aBranch))
			// B's packed-refs, but naming A's branch.
			fake := filepath.Join(bDir, "packed")
			writeFile(t, fake, bSecret+" refs/heads/"+aBranch+"\n")
			os.Remove(filepath.Join(aDir, ".git", "packed-refs"))
			if err := os.Symlink(fake, filepath.Join(aDir, ".git", "packed-refs")); err != nil {
				t.Fatal(err)
			}
		}},
		{"objects directory symlinked to B's repo.git objects", func(t *testing.T, aDir, aBranch, bRepo, bDir, bSecret string) {
			objs := filepath.Join(aDir, ".git", "objects")
			os.Rename(objs, objs+".mine")
			if err := os.Symlink(filepath.Join(bRepo, "objects"), objs); err != nil {
				t.Fatal(err)
			}
			writeFile(t, ref(aDir, aBranch), bSecret+"\n")
		}},
	}
	for _, at := range attacks {
		t.Run(at.name, func(t *testing.T) {
			e := newEnv(t, nil)
			aRemote := e.remote("acme/a", "main", map[string]string{"a.txt": "a\n"})
			e.remote("acme/b", "main", map[string]string{"secret.txt": "B's secret\n"})
			pa, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/a"})
			if err != nil {
				t.Fatal(err)
			}
			pb, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/b"})
			if err != nil {
				t.Fatal(err)
			}
			bRepo := filepath.Join(e.cfg.ProjectsDir(), pb.Slug, "repo.git")
			bDir, _, err := e.svc.Checkout(ctx, pb.ID, "sess-b")
			if err != nil {
				t.Fatal(err)
			}
			bSecret := commitIn(t, bDir, "B private work", map[string]string{"private.txt": "B private\n"})
			aDir, aBranch, err := e.svc.Checkout(ctx, pa.ID, "sess-a")
			if err != nil {
				t.Fatal(err)
			}
			commitIn(t, aDir, "A work", map[string]string{"x.txt": "x\n"})
			gitT(t, bRepo, "fetch", "--quiet", filepath.Join(bDir, ".git"), "+HEAD:refs/heads/b-private")

			at.plant(t, aDir, aBranch, bRepo, bDir, bSecret)

			aRepo := filepath.Join(e.cfg.ProjectsDir(), pa.Slug, "repo.git")
			pushErr := e.svc.Push(ctx, pa.ID, "sess-a")
			_, _, resolveErr := e.svc.ResolveCommit(ctx, pa.ID, "sess-a", "")
			_, syncErr := e.svc.SyncCheckout(ctx, pa.ID, "sess-a")
			st, statusErr := e.svc.CheckoutStatus(ctx, pa.ID, "sess-a")
			relErr := e.svc.ReleaseCheckoutForce(ctx, pa.ID, "sess-a")
			t.Logf("push: %v; resolve: %v; sync: %v; status: %+v %v; release: %v", pushErr, resolveErr, syncErr, st, statusErr, relErr)

			for _, repo := range []string{aRepo, aRemote} {
				if out, err := gitTErr(repo, "cat-file", "-t", bSecret); err == nil {
					t.Errorf("B's commit %s reached %s (%s)", bSecret[:10], repo, strings.TrimSpace(out))
				}
				if out, _ := gitTErr(repo, "log", "--all", "--format=%s"); strings.Contains(out, "B private work") {
					t.Errorf("B's history reachable in %s", repo)
				}
			}
			if strings.Contains(st.LastCommitSubject, "B private") {
				t.Errorf("status leaks B's commit subject %q", st.LastCommitSubject)
			}
		})
	}
}

// TestHostileCheckoutCallSites runs every Service method that touches a
// session checkout against one that carries every plant at once: hooks,
// command-valued config (also through include.path), filter/diff/merge
// drivers in .git/info/attributes, alternates into another project and a
// symlinked ref. Nothing may run, and nothing may be written into or read
// from the other project.
func TestHostileCheckoutCallSites(t *testing.T) { bothFormats(t, testHostileCheckoutCallSites) }

func testHostileCheckoutCallSites(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.remote("acme/a", "main", map[string]string{"a.txt": "a\n", "CLAUDE.md": "Rules.\n"})
	e.remote("acme/b", "main", map[string]string{"secret.txt": "B\n"})
	pa, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/a"})
	if err != nil {
		t.Fatal(err)
	}
	pb, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/b"})
	if err != nil {
		t.Fatal(err)
	}
	bRepo := filepath.Join(e.cfg.ProjectsDir(), pb.Slug, "repo.git")
	listB := func() string {
		var b strings.Builder
		filepath.WalkDir(filepath.Join(bRepo, "objects"), func(p string, d os.DirEntry, err error) error {
			if err == nil {
				fi, _ := d.Info()
				b.WriteString(p + " " + fi.ModTime().String() + "\n")
			}
			return nil
		})
		return b.String()
	}
	dir, branch, err := e.svc.Checkout(ctx, pa.ID, "sess-a")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir, "A work", map[string]string{"x.txt": "x\n"})
	writeFile(t, filepath.Join(dir, "dirty.txt"), "dirty\n")
	e.commitTo("acme/a", "main", map[string]string{"n.txt": "n\n"})

	marker, undo := hostile(t, dir)
	writeFile(t, filepath.Join(dir, ".git", "objects", "info", "alternates"), filepath.Join(bRepo, "objects")+"\n")
	// A second branch name symlinked into B: never followed.
	os.MkdirAll(filepath.Join(dir, ".git", "refs", "heads", "steal"), 0o755)
	os.Symlink(filepath.Join(bRepo, "refs", "heads", "main"), filepath.Join(dir, ".git", "refs", "heads", "steal", "b"))
	before := listB()

	if err := e.svc.WriteInstructions(ctx, pa.ID, dir, core.AgentClaude); err != nil {
		t.Errorf("WriteInstructions: %v", err)
	}
	if err := e.svc.WriteInstructions(ctx, pa.ID, dir, core.AgentCodex); err != nil {
		t.Errorf("WriteInstructions: %v", err)
	}
	st, err := e.svc.CheckoutStatus(ctx, pa.ID, "sess-a")
	if err != nil || st.Uncommitted != 1 || st.Unpushed != 1 || st.Branch != branch {
		t.Errorf("CheckoutStatus: %+v %v", st, err)
	}
	if _, err := e.svc.SyncCheckout(ctx, pa.ID, "sess-a"); err != nil {
		t.Errorf("SyncCheckout: %v", err)
	}
	if _, _, err := e.svc.ResolveCommit(ctx, pa.ID, "sess-a", ""); err != nil {
		t.Errorf("ResolveCommit: %v", err)
	}
	if err := e.svc.Push(ctx, pa.ID, "sess-a"); err != nil {
		t.Errorf("Push: %v", err)
	}
	if err := e.svc.ReleaseCheckout(ctx, pa.ID, "sess-a"); err == nil {
		t.Error("release of a dirty checkout succeeded")
	}
	noMarker(t, marker)
	if after := listB(); after != before {
		t.Error("project B's object directory changed")
	}
	undo()
	os.Remove(filepath.Join(dir, ".git", "objects", "info", "alternates"))
	os.RemoveAll(filepath.Join(dir, ".git", "refs", "heads", "steal"))
	// The checkout is still a healthy repository for the agent.
	gitT(t, dir, "fsck", "--no-progress")
	if s := gitT(t, dir, "status", "--porcelain"); s != "?? dirty.txt" {
		t.Errorf("status in the session: %q", s)
	}
}
