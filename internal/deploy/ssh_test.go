package deploy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// These tests run the real ssh client against an SSH server in this process
// that executes commands with the local shell.

func TestSSHArguments(t *testing.T) {
	needSSH(t)
	w := newSSHWorld(t)
	tg := w.target
	tg.HostKey = testHostKey(t)
	args, err := w.x.args(sshCall{target: tg, root: true})
	if err != nil {
		t.Fatal(err)
	}
	line := " " + strings.Join(args, " ") + " "
	for _, want := range []string{
		" -F none ", " BatchMode=yes ", " StrictHostKeyChecking=yes ", " IdentitiesOnly=yes ", " IdentityAgent=none ",
		" ForwardAgent=no ", " ClearAllForwardings=yes ", " GlobalKnownHostsFile=/dev/null ", " ConnectTimeout=15 ",
		" ControlMaster=auto ", " ControlPersist=60 ", " UserKnownHostsFile=" + filepath.Join(w.x.khDir, tg.ID) + " ",
		" HostKeyAlgorithms=ssh-ed25519 ", " -i " + w.x.keyPath(tg.KeyID) + " ", " -- 127.0.0.1 bash -s ",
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
	// A login that is not root activates through sudo, without a password
	// prompt that could hang.
	tg.User = "deploy"
	args, _ = w.x.args(sshCall{target: tg, root: true})
	if !strings.HasSuffix(strings.Join(args, " "), "-- 127.0.0.1 sudo -n -- bash -s") {
		t.Errorf("sudo form: %v", args[len(args)-6:])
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

	// Before the first check nothing is pinned and nothing may run.
	if _, err := w.svc.Exec(ctx, w.target.ID, "", []string{"true"}, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("exec before the host key was pinned")
	}
	if execs, _ := w.srv.counts(); execs != 0 {
		t.Fatal("the server was contacted before pinning")
	}

	info, err := w.svc.CheckTarget(ctx, w.target.ID)
	if err != nil || !info.Reachable {
		t.Fatalf("first check: %+v %v", info, err)
	}
	tg, _ := w.svc.GetTarget(ctx, w.target.ID)
	if tg.HostKey == "" || tg.HostKey != info.HostKey || !strings.HasPrefix(tg.HostKey, "ssh-ed25519 ") {
		t.Fatalf("host key not pinned: %q / %q", tg.HostKey, info.HostKey)
	}
	if info.System == "" && info.NixOSVersion == "" && info.Error == "" {
		t.Errorf("probe returned nothing: %+v", info)
	}
	t.Logf("probe of this machine: %+v", info)

	// The known_hosts file is generated from the pin.
	var out bytes.Buffer
	if code, err := w.svc.Exec(ctx, tg.ID, "", []string{"echo", "hi"}, nil, &out, io.Discard); err != nil || code != 0 || out.String() != "hi\n" {
		t.Fatalf("exec after pinning: %d %v %q", code, err, out.String())
	}
	kh, err := os.ReadFile(filepath.Join(w.x.khDir, tg.ID))
	if err != nil || string(kh) != "galactus-"+tg.ID+" "+tg.HostKey+"\n" {
		t.Errorf("known_hosts: %q %v", kh, err)
	}
	// A second check keeps the pin.
	if info, err := w.svc.CheckTarget(ctx, tg.ID); err != nil || info.HostKey != tg.HostKey {
		t.Errorf("second check: %+v %v", info, err)
	}

	// The server now presents another key.
	w.x.closeMaster(tg)
	w.srv.rotateHostKey()
	execsBefore, _ := w.srv.counts()
	out.Reset()
	_, err = w.svc.Exec(ctx, tg.ID, "", []string{"echo", "leak"}, nil, &out, io.Discard)
	if !errors.Is(err, ErrHostKeyChanged) {
		t.Fatalf("exec against a changed host key: %v", err)
	}
	for _, part := range []string{"pinned to SHA256:", "presents SHA256:", "empty host_key", "check again"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("mismatch error lacks %q: %v", part, err)
		}
	}
	if execsAfter, _ := w.srv.counts(); execsAfter != execsBefore || out.Len() != 0 {
		t.Error("a command ran on a server with the wrong host key")
	}
	info, err = w.svc.CheckTarget(ctx, tg.ID)
	if !errors.Is(err, ErrHostKeyChanged) || info.Reachable {
		t.Errorf("check against a changed host key: %+v %v", info, err)
	}
	if again, _ := w.svc.GetTarget(ctx, tg.ID); again.HostKey != tg.HostKey {
		t.Error("the pin was replaced without the user asking")
	}

	// Deliberate re-pin: clear the key, check again.
	old := tg.HostKey
	tg.HostKey = ""
	if _, err := w.svc.PutTarget(ctx, tg); err != nil {
		t.Fatal(err)
	}
	info, err = w.svc.CheckTarget(ctx, tg.ID)
	if err != nil || !info.Reachable || info.HostKey == old || info.HostKey == "" {
		t.Fatalf("re-pin: %+v %v", info, err)
	}
	if code, err := w.svc.Exec(ctx, tg.ID, "", []string{"true"}, nil, io.Discard, io.Discard); err != nil || code != 0 {
		t.Errorf("exec after re-pin: %d %v", code, err)
	}
}

func TestCheckTargetFailures(t *testing.T) {
	w := newSSHWorld(t)
	ctx := context.Background()
	// A key the server does not know.
	other, err := w.svc.GenerateKey(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	tg := w.target
	tg.KeyID = other.ID
	if _, err := w.svc.PutTarget(ctx, tg); err != nil {
		t.Fatal(err)
	}
	info, err := w.svc.CheckTarget(ctx, tg.ID)
	if err != nil || info.Reachable || !strings.Contains(info.Error, "first contact failed") {
		t.Errorf("wrong key: %+v %v", info, err)
	}
	if got, _ := w.svc.GetTarget(ctx, tg.ID); got.HostKey != "" {
		t.Error("a host key was pinned although the login failed")
	}
	raw, _ := os.ReadFile(w.x.keyPath(other.ID))
	for _, l := range strings.Split(string(raw), "\n") {
		if len(l) > 20 && strings.Contains(info.Error, l) {
			t.Error("key material in the error")
		}
	}
	// Nothing listens there.
	w.srv.ln.Close()
	tg.KeyID = w.target.KeyID
	w.svc.PutTarget(ctx, tg)
	info, err = w.svc.CheckTarget(ctx, tg.ID)
	if err != nil || info.Reachable || info.Error == "" {
		t.Errorf("closed port: %+v %v", info, err)
	}
}

func TestExecEndToEnd(t *testing.T) {
	w := newSSHWorld(t)
	tg := w.pinned(t)
	ctx := context.Background()
	run := func(argv []string, stdin io.Reader) (int, string, string) {
		t.Helper()
		var out, errb bytes.Buffer
		code, err := w.svc.Exec(ctx, tg.ID, "sess", argv, stdin, &out, &errb)
		if err != nil {
			t.Fatalf("%q: %v (stderr %q)", argv, err, errb.String())
		}
		return code, out.String(), errb.String()
	}

	// Arguments arrive exactly, whatever they contain.
	nasty := []string{"plain", "", "two words", "it's", `"dq"`, "$HOME", "`id`", "$(id)", `back\slash`, "semi;colon", "amp&", "pipe|",
		"new\nline", "tab\t", "*", "~", "#hash", "!bang", "-n", "--", "ünïcödé", "trailing\\", "'", "''", `'\''`, "\x01\x7f"}
	code, out, _ := run(append([]string{"printf", `%s\0`}, nasty...), nil)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	got := strings.Split(out, "\x00")
	got = got[:len(got)-1]
	if len(got) != len(nasty) {
		t.Fatalf("%d arguments arrived, want %d: %q", len(got), len(nasty), got)
	}
	for i := range nasty {
		if got[i] != nasty[i] {
			t.Errorf("argument %d: got %q want %q", i, got[i], nasty[i])
		}
	}
	// Nothing was expanded on either side.
	if _, out, _ := run([]string{"echo", "$USER", "*"}, nil); out != "$USER *\n" {
		t.Errorf("expansion happened: %q", out)
	}
	// Standard input reaches the command untouched, binary included.
	payload := bytes.Repeat([]byte{0, 1, 2, 0xff, '\n', '\''}, 20000)
	if _, out, _ := run([]string{"cat"}, bytes.NewReader(payload)); out != string(payload) {
		t.Errorf("stdin: %d bytes came back, want %d", len(out), len(payload))
	}
	// Without stdin the command sees end of file instead of hanging.
	if code, out, _ := run([]string{"wc", "-c"}, nil); code != 0 || strings.TrimSpace(out) != "0" {
		t.Errorf("no stdin: %d %q", code, out)
	}
	// A stdin that stays open and silent (a terminal, a stream from an agent)
	// must not keep the call alive after the command has ended.
	silent, silentW := io.Pipe()
	defer silentW.Close()
	start := time.Now()
	if code, out, _ := run([]string{"echo", "done"}, silent); code != 0 || out != "done\n" || time.Since(start) > 10*time.Second {
		t.Errorf("open stdin: exit %d, %q after %v", code, out, time.Since(start))
	}
	// Exit status and stderr are passed through separately.
	code, out, errOut := run([]string{"sh", "-c", "echo out; echo err >&2; exit 7"}, nil)
	if code != 7 || out != "out\n" || errOut != "err\n" {
		t.Errorf("exit %d stdout %q stderr %q", code, out, errOut)
	}
	// A command that does not exist is an exit status, not a broken call.
	if code, _, _ := run([]string{"/no/such/command"}, nil); code != 127 && code != 126 {
		t.Errorf("missing command: exit %d", code)
	}
	// The connection is shared: many commands, one TCP connection.
	_, connsBefore := w.srv.counts()
	for i := 0; i < 5; i++ {
		run([]string{"true"}, nil)
	}
	if _, conns := w.srv.counts(); conns != connsBefore {
		t.Errorf("5 commands opened %d new connections; the ControlMaster is not reused", conns-connsBefore)
	}
	// A fresh call does open one.
	if _, err := w.x.run(ctx, sshCall{target: tg, script: "true\n", fresh: true}); err != nil {
		t.Fatal(err)
	}
	if _, conns := w.srv.counts(); conns != connsBefore+1 {
		t.Errorf("a fresh call must use a new connection (%d new)", conns-connsBefore)
	}
	// Cancelling ends the call.
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := w.svc.Exec(cctx, tg.ID, "", []string{"sleep", "30"}, nil, io.Discard, io.Discard); err == nil || time.Since(start) > 10*time.Second {
		t.Errorf("cancelled exec: %v after %v", err, time.Since(start))
	}

	audit, _ := w.svc.Audit(ctx, tg.ID, 0)
	for _, e := range audit {
		if strings.Contains(e.Detail+e.Result, "out\n") || len(e.Detail) > 4096 && strings.Contains(e.Detail, string(payload[:64])) {
			t.Errorf("output or input in the audit log: %.200q", e.Detail)
		}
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

	// hook: exit status, output, timeout enforced on the remote side.
	log.Reset()
	if err := w.rem.hook(ctx, tg, "echo hello from hook; exit 0", 5*time.Second, true, &log); err != nil || !strings.Contains(log.String(), "hello from hook") {
		t.Errorf("hook: %v %q", err, log.String())
	}
	if err := w.rem.hook(ctx, tg, "exit 3", 5*time.Second, false, io.Discard); exitCode(err) != 3 {
		t.Errorf("failing hook: %v", err)
	}
	start := time.Now()
	if err := w.rem.hook(ctx, tg, "sleep 30", time.Second, true, io.Discard); err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(start) > 15*time.Second {
		t.Errorf("hook timeout: %v after %v", err, time.Since(start))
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
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir())
	// The server was started before Setenv; restart-free: scripts honour the
	// variable from the server process environment, which is this process.

	root := t.TempDir()
	data := filepath.Join(root, "data dir with 'quote")
	db := filepath.Join(root, "db.sqlite")
	os.MkdirAll(filepath.Join(data, "sub"), 0o755)
	os.WriteFile(filepath.Join(data, "a.txt"), []byte("version 1"), 0o644)
	os.WriteFile(filepath.Join(data, "sub", "b.txt"), []byte("keep"), 0o600)
	os.WriteFile(db, []byte("db version 1"), 0o644)

	creds := backupCreds{Repository: filepath.Join(root, "repo"), Password: "pw with 'quotes' $HOME", Env: [][2]string{{"GALACTUS_TEST_CRED", "cred-value"}}}
	spec := backupSpec{
		ProjectID: "proj1", TargetID: tg.ID, TargetName: tg.Name, Commit: strings.Repeat("1", 40), Reason: "manual",
		State: StateDecl{
			Directories: []string{data},
			Databases:   []Database{{Name: "main", Dump: "cat " + shellQuote(db), Restore: "cat > " + shellQuote(db)}},
		},
		Retention: Retention{KeepLast: 2}, Creds: creds,
	}
	var log bytes.Buffer
	id1, err := w.rem.backup(ctx, tg, spec, &log)
	if err != nil {
		t.Fatalf("backup: %v\n%s", err, log.String())
	}
	if strings.Contains(log.String(), creds.Password) || strings.Contains(log.String(), "cred-value") {
		t.Errorf("credentials in the backup output:\n%s", log.String())
	}
	// Nothing of the credentials stays on the "target".
	filepath.WalkDir(w.rem.base, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			if bytes.Contains(b, []byte(creds.Password)) || bytes.Contains(b, []byte("cred-value")) {
				t.Errorf("credentials stored on the target in %s", p)
			}
		}
		return nil
	})
	if _, err := os.Stat(filepath.Join(w.rem.base, "projects", "proj1", "dumps")); err == nil {
		t.Error("database dumps left on disk after the backup")
	}

	snaps, err := w.rem.snapshots(ctx, tg, creds, "proj1", tg.ID)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots: %+v %v", snaps, err)
	}
	s := snaps[0]
	if s.ID != id1 || s.tag("commit") != spec.Commit || s.tag("project") != "proj1" || s.tag("target") != tg.ID || s.tag("reason") != "manual" || s.Size == 0 || s.Time.IsZero() {
		t.Errorf("snapshot: %+v", s)
	}
	// The encryption is real: the wrong password opens nothing.
	wrong := creds
	wrong.Password = "wrong"
	if _, err := w.rem.snapshots(ctx, tg, wrong, "proj1", tg.ID); err == nil {
		t.Error("the repository opened with a wrong password")
	}
	if l, err := w.rem.snapshots(ctx, tg, creds, "otherproject", tg.ID); err != nil || len(l) != 0 {
		t.Errorf("snapshots of another project: %+v %v", l, err)
	}
	fresh := creds
	fresh.Repository = filepath.Join(root, "no-repo-yet")
	if l, err := w.rem.snapshots(ctx, tg, fresh, "proj1", tg.ID); err != nil || len(l) != 0 {
		t.Errorf("snapshots of a repository that does not exist yet: %+v %v", l, err)
	}
	st, err := w.rem.backupState(ctx, tg, "proj1")
	if err != nil || time.Since(st.LastSuccess) > time.Minute || st.LastError != "" {
		t.Errorf("backup state: %+v %v", st, err)
	}

	// Change everything, then restore.
	os.WriteFile(filepath.Join(data, "a.txt"), []byte("version 2 corrupted"), 0o644)
	os.Remove(filepath.Join(data, "sub", "b.txt"))
	os.WriteFile(filepath.Join(data, "created-later.txt"), []byte("x"), 0o644)
	os.WriteFile(db, []byte("db version 2 corrupted"), 0o644)
	log.Reset()
	if err := w.rem.restore(ctx, tg, spec, id1, &log); err != nil {
		t.Fatalf("restore: %v\n%s", err, log.String())
	}
	if b, _ := os.ReadFile(filepath.Join(data, "a.txt")); string(b) != "version 1" {
		t.Errorf("a.txt = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "sub", "b.txt")); string(b) != "keep" {
		t.Errorf("deleted file not restored: %q", b)
	}
	if _, err := os.Stat(filepath.Join(data, "created-later.txt")); err == nil {
		t.Error("a file created after the snapshot survived the restore")
	}
	if b, _ := os.ReadFile(db); string(b) != "db version 1" {
		t.Errorf("database = %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(data, "sub", "b.txt")); fi != nil && fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode not restored: %o", fi.Mode().Perm())
	}

	// A failing dump fails the backup and is recorded on the target.
	bad := spec
	bad.State.Databases = []Database{{Name: "main", Dump: "echo partial; exit 1", Restore: "cat"}}
	if _, err := w.rem.backup(ctx, tg, bad, io.Discard); err == nil {
		t.Error("a failed dump produced a backup")
	}
	bad.State.Databases = []Database{{Name: "main", Dump: "true", Restore: "cat"}}
	if _, err := w.rem.backup(ctx, tg, bad, io.Discard); err == nil {
		t.Error("an empty dump produced a backup")
	}
	st, _ = w.rem.backupState(ctx, tg, "proj1")
	if !strings.Contains(st.LastError, "produced no output") {
		t.Errorf("last error: %q", st.LastError)
	}
	if l, _ := w.rem.snapshots(ctx, tg, creds, "proj1", tg.ID); len(l) != 1 {
		t.Errorf("%d snapshots after two failed backups", len(l))
	}
	// A missing directory is an error, except where a first deploy allows it.
	missing := spec
	missing.State = StateDecl{Directories: []string{filepath.Join(root, "nope")}}
	if _, err := w.rem.backup(ctx, tg, missing, io.Discard); err == nil {
		t.Error("a missing directory was silently skipped")
	}
	missing.AllowMissing = true
	if _, err := w.rem.backup(ctx, tg, missing, io.Discard); !errors.Is(err, errSkipped) {
		t.Errorf("first-deploy backup of nothing: %v", err)
	}

	// Retention: keep_last 2 of this project and target.
	for i := 0; i < 3; i++ {
		os.WriteFile(filepath.Join(data, "a.txt"), []byte{byte('a' + i)}, 0o644)
		if _, err := w.rem.backup(ctx, tg, spec, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if l, _ := w.rem.snapshots(ctx, tg, creds, "proj1", tg.ID); len(l) != 2 {
		t.Errorf("%d snapshots kept, want 2 (keep_last)", len(l))
	}

	// What the scheduled job gets: a script and a root-only credentials file.
	timer, err := w.rem.installBackup(ctx, tg, spec, "daily", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if timer {
		t.Log("this machine has a galactus-backup.timer")
	}
	p := filepath.Join(w.rem.base, "projects", "proj1")
	if fi, err := os.Stat(filepath.Join(p, "backup.env")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("backup.env: %v %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(p, "backup.sh")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("backup.sh: %v %v", fi, err)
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
	l, _ := w.rem.snapshots(ctx, tg, creds, "proj1", tg.ID)
	sortSnaps(l)
	if len(l) != 2 || l[0].tag("reason") != "scheduled" || l[0].tag("commit") != spec.Commit {
		t.Errorf("after the scheduled run: %+v", l)
	}
	// And taken away again, as after a change of the target's kind.
	if err := w.rem.removeBackup(ctx, tg, "proj1", io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"backup.env", "backup.sh"} {
		if _, err := os.Stat(filepath.Join(p, f)); err == nil {
			t.Errorf("%s is still on the target after removeBackup", f)
		}
	}
	if err := w.rem.removeBackup(ctx, tg, "proj1", io.Discard); err != nil {
		t.Errorf("removing nothing: %v", err)
	}
}

func sortSnaps(l []snapshotInfo) {
	for i := 1; i < len(l); i++ {
		for j := i; j > 0 && l[j].Time.After(l[j-1].Time); j-- {
			l[j], l[j-1] = l[j-1], l[j]
		}
	}
}

// The service's own Backup, Snapshots, Restore and BackupStatus against a
// real repository: a remote that is real for backups and faked for the
// parts that need root on a NixOS target.
type hybridRemote struct {
	*fakeRemote
	real *sshRemote
}

func (h *hybridRemote) backup(ctx context.Context, t core.DeployTarget, spec backupSpec, log io.Writer) (string, error) {
	return h.real.backup(ctx, t, spec, log)
}
func (h *hybridRemote) snapshots(ctx context.Context, t core.DeployTarget, c backupCreds, p, target string) ([]snapshotInfo, error) {
	return h.real.snapshots(ctx, t, c, p, target)
}
func (h *hybridRemote) restore(ctx context.Context, t core.DeployTarget, spec backupSpec, id string, log io.Writer) error {
	return h.real.restore(ctx, t, spec, id, log)
}
func (h *hybridRemote) backupState(ctx context.Context, t core.DeployTarget, p string) (remoteBackupState, error) {
	return h.real.backupState(ctx, t, p)
}
func (h *hybridRemote) installBackup(ctx context.Context, t core.DeployTarget, spec backupSpec, sched string, log io.Writer) (bool, error) {
	return h.real.installBackup(ctx, t, spec, sched, log)
}

func TestServiceBackupCycleWithRestic(t *testing.T) {
	needRestic(t)
	needGit(t)
	sw := newSSHWorld(t)
	tg := sw.pinned(t)
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir())
	ctx := context.Background()

	root := t.TempDir()
	data := filepath.Join(root, "appdata")
	os.MkdirAll(data, 0o755)
	os.WriteFile(filepath.Join(data, "state.txt"), []byte("before deploy 2"), 0o644)
	pw := filepath.Join(root, "pw")
	os.WriteFile(pw, []byte("repo-password-123\n"), 0o600)

	// A second service over the same store and data dir, with the hybrid
	// remote and a project whose declared state is the directory above.
	cfg := sw.svc.cfg
	cfg.BackupProduction = config.Backup{Repository: filepath.Join(root, "repo"), PasswordFile: pw}
	work := filepath.Join(root, "work")
	os.MkdirAll(work, 0o755)
	git(t, work, "init", "--quiet", "-b", "main")
	commitFiles(t, work, map[string]string{"flake.nix": "{}"}, "c1")
	repo := filepath.Join(cfg.ProjectsDir(), "demo", "repo.git")
	os.MkdirAll(filepath.Dir(repo), 0o755)
	git(t, work, "clone", "--quiet", "--bare", work, repo)
	projects := &fakeProjects{projects: map[string]core.Project{"proj1": {ID: "proj1", Slug: "demo", DefaultBranch: "main"}}, root: cfg.ProjectsDir()}
	fake := newFakeRemote()
	sw.svc.Close()
	svc, err := newService(cfg, sw.kv, projects, nil, &fakeBus{}, &hybridRemote{fakeRemote: fake, real: sw.rem}, testTimings())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	// The declaration validator refuses /tmp, where test directories live,
	// so the record's declared state is set directly after the deploy.
	tg.Kind = core.TargetProduction
	if tg, err = svc.PutTarget(ctx, tg); err != nil {
		t.Fatal(err)
	}
	waitFor := func(id string) core.Deployment {
		for {
			d, _ := svc.Get(ctx, id)
			svc.mu.Lock()
			_, running := svc.active[id]
			svc.mu.Unlock()
			if terminal(d.State) && !running {
				return d
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	d, err := svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: tg.ID})
	if err != nil {
		t.Fatal(err)
	}
	d1 := waitFor(d.ID)
	if d1.State != core.DeployLive {
		t.Fatalf("%+v", d1)
	}
	var rec record
	kvGetJSON(ctx, sw.kv, nsDeployments, d1.ID, &rec)
	rec.Decl.State = StateDecl{Directories: []string{data}}
	kvPutJSON(ctx, sw.kv, nsDeployments, rec.ID, rec)

	// Second production deploy: the real pre-deploy backup runs first.
	commitFiles(t, work, map[string]string{"flake.nix": "{ }"}, "c2")
	git(t, work, "push", "--quiet", repo, "main:main")
	d, err = svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: tg.ID})
	if err != nil {
		t.Fatal(err)
	}
	d2 := waitFor(d.ID)
	var logb bytes.Buffer
	svc.Logs(ctx, d2.ID, &logb, false)
	if d2.State != core.DeployLive {
		t.Fatalf("%+v\n%s", d2, logb.String())
	}
	if strings.Contains(logb.String(), "repo-password-123") {
		t.Error("repository password in the deployment log")
	}
	snaps, err := svc.Snapshots(ctx, "proj1", tg.ID)
	if err != nil || len(snaps) != 1 || snaps[0].Commit != d1.Commit || snaps[0].SizeBytes == 0 {
		t.Fatalf("pre-deploy snapshot: %+v %v\n%s", snaps, err, logb.String())
	}
	pre := snaps[0]

	// The second deployment has no declared state (no galactus.json), so
	// give it the same one for the manual backup and the restore.
	kvGetJSON(ctx, sw.kv, nsDeployments, d2.ID, &rec)
	rec.Decl.State = StateDecl{Directories: []string{data}}
	kvPutJSON(ctx, sw.kv, nsDeployments, rec.ID, rec)

	os.WriteFile(filepath.Join(data, "state.txt"), []byte("after deploy 2"), 0o644)
	manual, err := svc.Backup(ctx, "proj1", tg.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if manual.Commit != d2.Commit || manual.SizeBytes == 0 || manual.ID == pre.ID {
		t.Errorf("manual snapshot: %+v", manual)
	}
	os.WriteFile(filepath.Join(data, "state.txt"), []byte("broken by the new version"), 0o644)

	if err := svc.Restore(ctx, "proj1", tg.ID, pre.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "state.txt")); string(b) != "before deploy 2" {
		t.Errorf("after restore: %q", b)
	}
	// The data that was replaced is itself in a snapshot.
	snaps, _ = svc.Snapshots(ctx, "proj1", tg.ID)
	if len(snaps) != 3 {
		t.Fatalf("%d snapshots, want pre-deploy, manual and pre-restore", len(snaps))
	}
	if !snaps[0].Time.After(snaps[2].Time) && snaps[0].Time != snaps[2].Time {
		t.Error("snapshots are not newest first")
	}
	if err := svc.Restore(ctx, "proj1", tg.ID, snaps[0].ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "state.txt")); string(b) != "broken by the new version" {
		t.Errorf("the pre-restore snapshot does not hold the replaced data: %q", b)
	}
	st, err := svc.BackupStatus(ctx, "proj1", tg.ID)
	if err != nil || !st.Configured || st.Snapshots != 4 || time.Since(st.LastSuccess) > time.Minute {
		t.Errorf("status: %+v %v", st, err)
	}
	audit, _ := svc.Audit(ctx, tg.ID, 0)
	for _, e := range audit {
		if strings.Contains(e.Detail+e.Result, "repo-password-123") {
			t.Errorf("password in audit: %+v", e)
		}
	}
}
