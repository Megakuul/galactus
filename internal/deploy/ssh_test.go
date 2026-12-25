package deploy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// These tests run the real ssh client against an SSH server in this process
// that executes commands with the local shell.

func TestSSHArguments(t *testing.T) {
	needSSH(t)
	w := newSSHWorld(t)
	tg := w.target
	tg.HostKey = testHostKey(t)
	args, err := w.x.args(sshCall{target: tg})
	if err != nil {
		t.Fatal(err)
	}
	line := " " + strings.Join(args, " ") + " "
	for _, want := range []string{
		" -F none ", " BatchMode=yes ", " StrictHostKeyChecking=yes ", " IdentitiesOnly=yes ", " IdentityAgent=none ",
		" ForwardAgent=no ", " ClearAllForwardings=yes ", " GlobalKnownHostsFile=/dev/null ", " ConnectTimeout=15 ",
		" ControlMaster=auto ", " ControlPersist=60 ", " UserKnownHostsFile=" + filepath.Join(w.x.khDir, tg.ID) + " ",
		" HostKeyAlgorithms=ssh-ed25519 ", " -i " + w.x.keyPath(tg.KeyID) + " ", " -l root ", " -- 127.0.0.1 bash -s ",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("ssh arguments lack %q:\n%s", strings.TrimSpace(want), line)
		}
	}
	if !strings.Contains(line, "ControlPath="+w.x.cmDir+"/") {
		t.Errorf("control sockets are not in the private directory: %s", line)
	}
	if fi, err := os.Stat(w.x.cmDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("control socket directory: %v %v", fi, err)
	}
	args, _ = w.x.args(sshCall{target: tg, fresh: true})
	if l := strings.Join(args, " "); !strings.Contains(l, "ControlPath=none") || strings.Contains(l, "ControlMaster=auto") || !strings.HasSuffix(l, "-- 127.0.0.1 bash -s") {
		t.Errorf("fresh connection: %s", l)
	}
	for _, e := range sshEnv() {
		if strings.HasPrefix(e, "SSH_") || strings.HasPrefix(e, "HOME=") {
			t.Errorf("ssh environment leaks %s", e)
		}
	}
	// Nothing in the argument list is the key itself.
	raw, _ := os.ReadFile(w.x.keyPath(tg.KeyID))
	for _, l := range strings.Split(string(raw), "\n") {
		if len(l) > 20 && strings.Contains(line, l) {
			t.Error("key material on the ssh command line")
		}
	}
}

func TestHostKeyPinning(t *testing.T) {
	w := newSSHWorld(t)
	ctx := context.Background()
	echo := func(tg clusterMachine, out io.Writer) error {
		return w.rem.script(ctx, tg, "echo", "echo hi\n", false, nil, out, io.Discard)
	}

	// Before the first contact nothing is pinned and nothing may run.
	if err := echo(w.target, io.Discard); err == nil {
		t.Fatal("a script ran before the host key was pinned")
	}
	if execs, _ := w.srv.counts(); execs != 0 {
		t.Fatal("the server was contacted before pinning")
	}
	tg := w.pinned(t)
	if !strings.HasPrefix(tg.HostKey, "ssh-ed25519 ") {
		t.Fatalf("host key %q", tg.HostKey)
	}
	// The known_hosts file is generated from the pin.
	var out bytes.Buffer
	if err := echo(tg, &out); err != nil || out.String() != "hi\n" {
		t.Fatalf("after pinning: %v %q", err, out.String())
	}
	kh, err := os.ReadFile(filepath.Join(w.x.khDir, tg.ID))
	if err != nil || string(kh) != "galactus-"+tg.ID+" "+tg.HostKey+"\n" {
		t.Errorf("known_hosts: %q %v", kh, err)
	}

	// The server now presents another key.
	w.x.closeMaster(tg)
	w.srv.rotateHostKey()
	before, _ := w.srv.counts()
	out.Reset()
	err = echo(tg, &out)
	if !errors.Is(err, ErrHostKeyChanged) {
		t.Fatalf("against a changed host key: %v", err)
	}
	for _, part := range []string{"pinned to SHA256:", "presents SHA256:", "remove it from the cluster and add it again"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("mismatch error lacks %q: %v", part, err)
		}
	}
	if after, _ := w.srv.counts(); after != before || out.Len() != 0 {
		t.Error("a command ran on a server with the wrong host key")
	}
}

func TestFirstContactFailures(t *testing.T) {
	w := newSSHWorld(t)
	ctx := context.Background()
	other, err := w.svc.GenerateKey(ctx, "other") // the server does not know it
	if err != nil {
		t.Fatal(err)
	}
	tg := w.target
	tg.KeyID = other.ID
	_, err = w.rem.pin(ctx, tg)
	if !errors.Is(err, errConn) {
		t.Errorf("wrong key: %v", err)
	}
	raw, _ := os.ReadFile(w.x.keyPath(other.ID))
	for _, l := range strings.Split(string(raw), "\n") {
		if err != nil && len(l) > 20 && strings.Contains(err.Error(), l) {
			t.Error("key material in the error")
		}
	}
	w.srv.ln.Close()
	if _, err := w.rem.pin(ctx, w.target); !errors.Is(err, errConn) {
		t.Errorf("closed port: %v", err)
	}
}

func TestScriptRuns(t *testing.T) {
	w := newSSHWorld(t)
	tg := w.pinned(t)
	ctx := context.Background()
	run := func(script string, stdin io.Reader) (int, string, string) {
		t.Helper()
		var out, errb bytes.Buffer
		code, err := w.x.run(ctx, sshCall{target: tg, script: script, stdin: stdin, stdout: &out, stderr: &errb})
		if err != nil {
			t.Fatalf("%q: %v (stderr %q)", script, err, errb.String())
		}
		return code, out.String(), errb.String()
	}
	// Values arrive exactly, whatever they contain.
	for _, v := range []string{"", "two words", "it's", `"dq"`, "$HOME", "`id`", `back\slash`, "a;b&c|d", "new\nline", "*", "~", "-n", "ünïcödé", "'", `'\''`, "\x01\x7f"} {
		if _, out, _ := run("printf %s "+shellQuote(v)+"\n", nil); out != v {
			t.Errorf("%q arrived as %q", v, out)
		}
	}
	// Standard input reaches the command untouched, binary included.
	payload := bytes.Repeat([]byte{0, 1, 2, 0xff, '\n', '\''}, 20000)
	if _, out, _ := run("{ cat; exit 0; }\n", bytes.NewReader(payload)); out != string(payload) {
		t.Errorf("stdin: %d bytes came back, want %d", len(out), len(payload))
	}
	// One that stays open and silent does not keep the call alive.
	silent, silentW := io.Pipe()
	defer silentW.Close()
	start := time.Now()
	if code, out, _ := run("echo done; exit 0\n", silent); code != 0 || out != "done\n" || time.Since(start) > 10*time.Second {
		t.Errorf("open stdin: exit %d, %q after %v", code, out, time.Since(start))
	}
	if code, out, errOut := run("echo out; echo err >&2; exit 7\n", nil); code != 7 || out != "out\n" || errOut != "err\n" {
		t.Errorf("exit %d stdout %q stderr %q", code, out, errOut)
	}
	// The connection is shared, except by a fresh call.
	_, before := w.srv.counts()
	for range 5 {
		run("true\n", nil)
	}
	if _, conns := w.srv.counts(); conns != before {
		t.Errorf("5 commands opened %d new connections; the ControlMaster is not reused", conns-before)
	}
	if _, err := w.x.run(ctx, sshCall{target: tg, script: "true\n", fresh: true}); err != nil {
		t.Fatal(err)
	}
	if _, conns := w.srv.counts(); conns != before+1 {
		t.Errorf("a fresh call must use a new connection (%d new)", conns-before)
	}
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := w.x.run(cctx, sshCall{target: tg, script: "sleep 30\n"}); err == nil || time.Since(start) > 10*time.Second {
		t.Errorf("canceled: %v after %v", err, time.Since(start))
	}
}

func TestUploadAndScripts(t *testing.T) {
	needGit(t)
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar is not installed")
	}
	w := newSSHWorld(t)
	tg := w.pinned(t)
	ctx := context.Background()

	work := t.TempDir()
	git(t, work, "init", "--quiet", "-b", "main")
	os.Symlink("flake.nix", filepath.Join(work, "link"))
	commit := commitFiles(t, work, map[string]string{"flake.nix": "{ }", "sub/dir/file.txt": "content\n", "run.sh": "#!/bin/sh\n"}, "c")
	os.WriteFile(filepath.Join(work, "untracked"), []byte("x"), 0o644)
	src := source{objects: filepath.Join(work, ".git", "objects"), commit: commit}

	tar, wait, err := w.svc.archive(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	dir, err := w.rem.upload(ctx, tg, "proj1", commit, tar, &log)
	if err != nil {
		t.Fatalf("upload: %v\n%s", err, log.String())
	}
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(w.rem.base, "projects", "proj1", "src", commit); dir != want {
		t.Errorf("dir %s, want %s", dir, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "sub/dir/file.txt")); string(b) != "content\n" {
		t.Errorf("file content %q", b)
	}
	if l, _ := os.Readlink(filepath.Join(dir, "link")); l != "flake.nix" {
		t.Errorf("symlink %q", l)
	}
	if _, err := os.Stat(filepath.Join(dir, "untracked")); err == nil {
		t.Error("an untracked file was uploaded")
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Error(".git was uploaded")
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("source dir is readable by others: %o", fi.Mode().Perm())
	}
	// A broken stream leaves no half tree behind and reports failure.
	if _, err := w.rem.upload(ctx, tg, "proj1", strings.Repeat("a", 40), strings.NewReader("this is not a tar archive"), io.Discard); err == nil {
		t.Error("garbage accepted as a source tree")
	}
	if entries, _ := os.ReadDir(filepath.Dir(dir)); len(entries) != 1 {
		t.Errorf("leftovers after a failed upload: %v", entries)
	}
	// readFile through the neutral repository.
	if b, ok, err := w.svc.readFile(ctx, src, "flake.nix"); err != nil || !ok || string(b) != "{ }" {
		t.Errorf("readFile: %q %v %v", b, ok, err)
	}
	if _, ok, err := w.svc.readFile(ctx, src, DeclarationFile); err != nil || ok {
		t.Errorf("missing file: %v %v", ok, err)
	}

	// cleanup keeps only the named commit.
	os.MkdirAll(filepath.Join(filepath.Dir(dir), strings.Repeat("b", 40)), 0o700)
	w.rem.cleanup(ctx, tg, "proj1", commit)
	if entries, _ := os.ReadDir(filepath.Dir(dir)); len(entries) != 1 || entries[0].Name() != commit {
		t.Errorf("after cleanup: %v", entries)
	}
}

// ------------------------------------------------------------------ restic

func needRestic(t testing.TB) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic is not installed (run the tests inside `nix shell nixpkgs#restic`)")
	}
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock is not installed")
	}
}

func TestResticBackupAndRestore(t *testing.T) {
	needRestic(t)
	w := newSSHWorld(t)
	tg := w.pinned(t)
	ctx := context.Background()
	// The scripts are run by the server, which is this process.
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir())

	root := t.TempDir()
	data := filepath.Join(root, "data dir with 'quote")
	os.MkdirAll(filepath.Join(data, "sub"), 0o755)
	os.WriteFile(filepath.Join(data, "a.txt"), []byte("version 1"), 0o644)
	os.WriteFile(filepath.Join(data, "sub", "b.txt"), []byte("keep"), 0o600)

	creds := backupCreds{Repository: filepath.Join(root, "repo"), Password: "pw with 'quotes' $HOME", Env: [][2]string{{"GALACTUS_TEST_CRED", "cred-value"}}}
	spec := backupSpec{ServiceID: "svc1", ClusterID: "c1", Commit: strings.Repeat("1", 40), Reason: "manual", Dir: data, Creds: creds}
	var log bytes.Buffer
	id1, size, err := w.rem.backup(ctx, tg, spec, &log)
	if err != nil {
		t.Fatalf("backup: %v\n%s", err, log.String())
	}
	if want := uint64(len("version 1") + len("keep")); size != want {
		t.Errorf("the backup says it has %d bytes, want %d", size, want)
	}
	if strings.Contains(log.String(), creds.Password) || strings.Contains(log.String(), "cred-value") {
		t.Errorf("credentials in the backup output:\n%s", log.String())
	}
	// Nothing of the credentials stays on the machine.
	filepath.WalkDir(w.rem.base, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			if bytes.Contains(b, []byte(creds.Password)) || bytes.Contains(b, []byte("cred-value")) {
				t.Errorf("credentials stored on the machine in %s", p)
			}
		}
		return nil
	})

	snaps, err := w.rem.snapshots(ctx, tg, creds, "svc1", "c1")
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots: %+v %v", snaps, err)
	}
	s := snaps[0]
	// These tags are how the snapshots of earlier versions are found again.
	if s.ID != id1 || s.tag("commit") != spec.Commit || s.tag("project") != "svc1" || s.tag("target") != "c1" || s.tag("reason") != "manual" || s.Size == 0 || s.Time.IsZero() {
		t.Errorf("snapshot: %+v", s)
	}
	if exists, err := w.rem.openRepository(ctx, tg, creds); err != nil || !exists {
		t.Errorf("opening the repository: %v %v", exists, err)
	}
	wrong := creds
	wrong.Password = "wrong"
	if _, err := w.rem.openRepository(ctx, tg, wrong); err == nil || !strings.Contains(err.Error(), "password does not open it") {
		t.Errorf("opening it with a wrong password: %v", err)
	}
	if _, err := w.rem.snapshots(ctx, tg, wrong, "svc1", "c1"); err == nil {
		t.Error("the repository opened with a wrong password")
	}
	for _, o := range [][2]string{{"other", "c1"}, {"svc1", "c2"}} {
		if l, err := w.rem.snapshots(ctx, tg, creds, o[0], o[1]); err != nil || len(l) != 0 {
			t.Errorf("snapshots of %v: %+v %v", o, l, err)
		}
	}
	fresh := creds
	fresh.Repository = filepath.Join(root, "no-repo-yet")
	if l, err := w.rem.snapshots(ctx, tg, fresh, "svc1", "c1"); err != nil || len(l) != 0 {
		t.Errorf("snapshots of a repository that does not exist yet: %+v %v", l, err)
	}
	if exists, err := w.rem.openRepository(ctx, tg, fresh); err != nil || exists {
		t.Errorf("opening a repository that does not exist yet: %v %v", exists, err)
	}
	if st, err := w.rem.backupState(ctx, tg, "svc1"); err != nil || time.Since(st.LastSuccess) > time.Minute || st.LastError != "" {
		t.Errorf("backup state: %+v %v", st, err)
	}

	// Change everything, then restore.
	os.WriteFile(filepath.Join(data, "a.txt"), []byte("version 2 corrupted"), 0o644)
	os.Remove(filepath.Join(data, "sub", "b.txt"))
	os.WriteFile(filepath.Join(data, "created-later.txt"), []byte("x"), 0o644)
	log.Reset()
	if err := w.rem.restore(ctx, tg, spec, id1, "", nil, &log); err != nil {
		t.Fatalf("restore: %v\n%s", err, log.String())
	}
	if b, _ := os.ReadFile(filepath.Join(data, "a.txt")); string(b) != "version 1" {
		t.Errorf("a.txt = %q", b)
	}
	if fi, err := os.Stat(filepath.Join(data, "sub", "b.txt")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("deleted file: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(data, "created-later.txt")); err == nil {
		t.Error("a file created after the snapshot survived the restore")
	}

	// A failure is recorded on the machine.
	missing := spec
	missing.Dir = filepath.Join(root, "nope")
	if _, _, err := w.rem.backup(ctx, tg, missing, io.Discard); err == nil {
		t.Error("a missing directory was silently skipped")
	}
	if st, _ := w.rem.backupState(ctx, tg, "svc1"); !strings.Contains(st.LastError, "does not exist") {
		t.Errorf("last error: %q", st.LastError)
	}

	// The latest five are kept, and the oldest, which restic counts as the
	// monthly one while there are few.
	for i := range 6 {
		os.WriteFile(filepath.Join(data, "a.txt"), []byte{byte('a' + i)}, 0o644)
		if _, _, err := w.rem.backup(ctx, tg, spec, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if l, _ := w.rem.snapshots(ctx, tg, creds, "svc1", "c1"); len(l) < 5 || len(l) > 6 {
		t.Errorf("%d of 7 snapshots kept, want 5 or 6", len(l))
	}

	// What the scheduled job gets: a script and a root-only credentials file.
	if _, err := w.rem.installBackup(ctx, tg, spec, "daily", io.Discard); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(w.rem.base, "projects", "svc1")
	for name, mode := range map[string]os.FileMode{"backup.env": 0o600, "backup.sh": 0o700} {
		if fi, err := os.Stat(filepath.Join(p, name)); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", name, fi, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(p, "backup.sh")); bytes.Contains(b, []byte(creds.Password)) {
		t.Error("the password is in backup.sh; it belongs in backup.env only")
	}
	// Run it the way the timer does: no credentials in the environment.
	cmd := exec.Command("bash", filepath.Join(p, "backup.sh"), "scheduled")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "RESTIC_CACHE_DIR=" + os.Getenv("RESTIC_CACHE_DIR")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("scheduled run: %v\n%s", err, out)
	}
	l, _ := w.rem.snapshots(ctx, tg, creds, "svc1", "c1")
	if !slices.ContainsFunc(l, func(s snapshotInfo) bool { return s.tag("reason") == "scheduled" && s.tag("commit") == spec.Commit }) {
		t.Errorf("after the scheduled run: %+v", l)
	}
	for range 2 { // the second time there is nothing to remove
		if err := w.rem.removeBackup(ctx, tg, "svc1", io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"backup.env", "backup.sh"} {
		if _, err := os.Stat(filepath.Join(p, f)); err == nil {
			t.Errorf("%s is still on the machine after removeBackup", f)
		}
	}
}
