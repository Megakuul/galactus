package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestConfigObjectFormat(t *testing.T) {
	for cfg, want := range map[string]string{
		"": "sha1",
		"[core]\n\trepositoryformatversion = 0\n":                                        "sha1",
		"[core]\n\trepositoryformatversion = 1\n[extensions]\n\tobjectformat = sha256\n": "sha256",
		"[Extensions]\n\tobjectFormat = \"SHA256\" # x\n":                                "sha256",
		"[extensions] objectformat=sha256\n":                                             "sha256",
		"[extensions]\n\tobjectformat = sha256\n[core]\n\tobjectformat = sha1\n":         "sha256",
		"[extensions]\n\tcompatobjectformat = sha256\n":                                  "sha1",
		"[extensions]\n\tobjectformat = sha256\n[extensions]\n\tobjectformat = sha1":     "sha1",
	} {
		if got := configObjectFormat(cfg); got != want {
			t.Errorf("configObjectFormat(%q) = %q, want %q", cfg, got, want)
		}
	}
}

// TestHelperRepositoriesFollowProject: everything Galactus creates around a
// project (repo.git, the session clone, the snapshot, the pack SyncCheckout
// writes, the commit ResolveCommit names) has the format of the GitHub
// repository, and a project created locally is SHA-1.
func TestHelperRepositoriesFollowProject(t *testing.T) {
	bothFormats(t, tHelperRepositoriesFollowProject)
}

func tHelperRepositoriesFollowProject(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.remote("acme/a", "main", map[string]string{"a.txt": "a\n", "CLAUDE.md": "Rules.\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/a"})
	if err != nil {
		t.Fatal(err)
	}
	hexLen := map[string]int{"sha1": 40, "sha256": 64}[e.format]
	repo := filepath.Join(e.cfg.ProjectsDir(), p.Slug, "repo.git")
	e.wantFormat(repo)
	dir, _, err := e.svc.Checkout(ctx, p.ID, "sess-a")
	if err != nil {
		t.Fatal(err)
	}
	e.wantFormat(dir)
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentClaude); err != nil {
		t.Fatalf("WriteInstructions: %v", err)
	}
	if s := gitT(t, dir, "status", "--porcelain"); s != "" {
		t.Errorf("status after WriteInstructions: %q", s)
	}
	tip := commitIn(t, dir, "work", map[string]string{"x.txt": "x\n"})
	writeFile(t, filepath.Join(dir, "dirty.txt"), "d\n")
	st, err := e.svc.CheckoutStatus(ctx, p.ID, "sess-a")
	if err != nil || st.Uncommitted != 1 || st.Unpushed != 1 || st.Ahead != 1 || st.LastCommitSubject != "work" {
		t.Fatalf("CheckoutStatus: %+v %v", st, err)
	}
	e.wantFormat(filepath.Join(e.cfg.ProjectsDir(), p.Slug, "snapshots", "sess-a.git"))

	// A snapshot left in the other format is replaced, not used.
	snap := filepath.Join(e.cfg.ProjectsDir(), p.Slug, "snapshots", "sess-a.git")
	other := map[string]string{"sha1": "sha256", "sha256": "sha1"}[e.format]
	os.RemoveAll(snap)
	gitT(t, filepath.Dir(snap), "init", "--quiet", "--bare", "--object-format="+other, snap)
	if err := e.svc.Push(ctx, p.ID, "sess-a"); err != nil {
		t.Fatalf("Push: %v", err)
	}
	e.wantFormat(snap)

	gitDir, commit, err := e.svc.ResolveCommit(ctx, p.ID, "sess-a", tip[:12])
	if err != nil || commit != tip || len(commit) != hexLen || gitDir != repo {
		t.Errorf("ResolveCommit = %q %q %v, want %s", gitDir, commit, err, tip)
	}

	e.commitTo("acme/a", "main", map[string]string{"n.txt": "n\n"})
	res, err := e.svc.SyncCheckout(ctx, p.ID, "sess-a")
	if err != nil || res.NewCommits != 1 {
		t.Fatalf("SyncCheckout: %+v %v", res, err)
	}
	packs, _ := filepath.Glob(filepath.Join(dir, ".git", "objects", "pack", "pack-*.idx"))
	if len(packs) == 0 {
		t.Fatal("no pack in the session")
	}
	for _, pk := range packs {
		if n := len(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(pk), "pack-"), ".idx")); n != hexLen {
			t.Errorf("pack %s: name of %d hex digits, want %d", pk, n, hexLen)
		}
	}
	gitT(t, dir, "merge", "--quiet", "origin/main")
	gitT(t, dir, "fsck", "--no-progress")

	// Created here, without GitHub: SHA-1 whatever GitHub would use.
	local, err := e.svc.Create(ctx, core.CreateProject{Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	if f := gitT(t, filepath.Join(e.cfg.ProjectsDir(), local.Slug, "repo.git"), "rev-parse", "--show-object-format"); f != "sha1" {
		t.Errorf("local project is %s", f)
	}
}

// TestCreateRemoteAfterRefusedPush: without the probe of the new
// repository's format, the refused first push alone makes Galactus create
// the local repository again in GitHub's format.
func TestCreateRemoteAfterRefusedPush(t *testing.T) { bothFormats(t, tCreateRemoteAfterRefusedPush) }

func tCreateRemoteAfterRefusedPush(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.svc.skipFormatProbe = true
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Rocket", CreateRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(e.cfg.ProjectsDir(), p.Slug, "repo.git")
	remote := filepath.Join(e.gitRoot, "me", "rocket.git")
	e.wantFormat(repo)
	e.wantFormat(remote)
	if gitT(t, repo, "rev-parse", "refs/heads/main") != gitT(t, remote, "rev-parse", "refs/heads/main") {
		t.Error("the first commit did not reach GitHub")
	}
	// The project works from there on.
	dir, _, err := e.svc.Checkout(ctx, p.ID, "sess-a")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir, "work", map[string]string{"x.txt": "x\n"})
	if _, err := e.svc.OpenPR(ctx, p.ID, "sess-a", "Title", "Body"); err != nil {
		t.Fatalf("OpenPR: %v", err)
	}
}

// TestConvertedCloneRefused: an agent replaces its clone's .git with a
// repository of the other object format (and, second, makes its config
// claim the project's format anyway). Every operation refuses; nothing of
// it reaches repo.git or GitHub.
func TestConvertedCloneRefused(t *testing.T) { bothFormats(t, tConvertedCloneRefused) }

func tConvertedCloneRefused(t *testing.T) {
	ctx := context.Background()
	other := map[string]string{"sha1": "sha256", "sha256": "sha1"}[testFormat(t)]
	for _, lie := range []bool{false, true} {
		name := "honest config"
		if lie {
			name = "config claims the project's format"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			remote := e.remote("acme/a", "main", map[string]string{"a.txt": "a\n"})
			p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/a"})
			if err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(e.cfg.ProjectsDir(), p.Slug, "repo.git")
			dir, branch, err := e.svc.Checkout(ctx, p.ID, "sess-a")
			if err != nil {
				t.Fatal(err)
			}
			origCfg := mustRead(t, filepath.Join(dir, ".git", "config"))
			if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
				t.Fatal(err)
			}
			gitT(t, dir, "init", "--quiet", "--object-format="+other, "-b", branch)
			evil := commitIn(t, dir, "converted", map[string]string{"x.txt": "x\n"})
			if lie {
				writeFile(t, filepath.Join(dir, ".git", "config"), origCfg)
			}
			refsBefore := gitT(t, repo, "for-each-ref")

			check := func(what string, err error) {
				t.Helper()
				if err == nil {
					t.Errorf("%s succeeded on a converted clone", what)
				} else if !lie && (!errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "object format")) {
					t.Errorf("%s: %v, want a conflict that names the object format", what, err)
				}
			}
			check("Push", e.svc.Push(ctx, p.ID, "sess-a"))
			_, err = e.svc.OpenPR(ctx, p.ID, "sess-a", "T", "B")
			check("OpenPR", err)
			_, _, err = e.svc.ResolveCommit(ctx, p.ID, "sess-a", "")
			check("ResolveCommit", err)
			if !lie {
				// With a lying config these read garbage or damage the agent's
				// own clone at most (object names of the wrong length are no
				// refs, so nothing is collected); the honest one is refused
				// before anything is read or written.
				_, err = e.svc.CheckoutStatus(ctx, p.ID, "sess-a")
				check("CheckoutStatus", err)
				check("ReleaseCheckout", e.svc.ReleaseCheckout(ctx, p.ID, "sess-a"))
				_, err = e.svc.SyncCheckout(ctx, p.ID, "sess-a")
				check("SyncCheckout", err)
				check("WriteInstructions", e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentClaude))
				if m, _ := filepath.Glob(filepath.Join(dir, ".git", "objects", "pack", "*")); len(m) != 0 {
					t.Errorf("sync wrote %v into the converted clone", m)
				}
			}
			if after := gitT(t, repo, "for-each-ref"); after != refsBefore {
				t.Errorf("repo.git changed:\n%s\nwas\n%s", after, refsBefore)
			}
			for _, r := range []string{repo, remote} {
				if out, _ := gitTErr(r, "log", "--all", "--format=%s"); strings.Contains(out, "converted") {
					t.Errorf("the converted commit %s reached %s", evil[:10], r)
				}
			}
			if len(e.gh.pulls) != 0 {
				t.Error("a pull request was opened")
			}
		})
	}
}
