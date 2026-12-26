package deploy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// ------------------------------------------------------------------ keys

// keyMaterial returns strings that must never leave the key file: the
// base64 body lines of the stored private key.
func keyMaterial(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" && !strings.HasPrefix(l, "-----") {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		t.Fatal("key file has no body")
	}
	return lines
}

func assertNoSecret(t *testing.T, where, haystack string, secrets []string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(haystack, s) {
			t.Errorf("%s contains private key material", where)
			return
		}
	}
}

func TestKeyStorageAndSecrecy(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	ctx := context.Background()
	k := w.key
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil || pk.Type() != ssh.KeyAlgoED25519 {
		t.Fatalf("public key %q: %v", k.PublicKey, err)
	}
	path := filepath.Join(w.cfg.DataDir, "deploy", "keys", k.ID)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("key file mode %o, want 600", fi.Mode().Perm())
	}
	di, _ := os.Stat(filepath.Dir(path))
	if di.Mode().Perm() != 0o700 {
		t.Errorf("keys dir mode %o, want 700", di.Mode().Perm())
	}
	if strings.HasPrefix(path, w.cfg.ProjectsDir()) {
		t.Error("keys live inside the projects directory, which sandboxes mount")
	}
	// The stored key is usable and matches the public half.
	raw, _ := os.ReadFile(path)
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), pk.Marshal()) {
		t.Error("stored private key does not match the returned public key")
	}

	secrets := keyMaterial(t, path)

	// Use the key through everything that produces output.
	if d := w.up("proj1"); d.State != core.DeployLive {
		t.Fatalf("deploy: %s %s", d.State, d.Error)
	}
	keys, _ := w.svc.ListKeys(ctx)
	clusters, _ := w.svc.Clusters(ctx)
	deps, _ := w.svc.List(ctx, "", "", 0)
	audit, _ := w.svc.Audit(ctx, "", 0)
	all, _ := json.Marshal([]any{k, keys, clusters, deps, audit})
	assertNoSecret(t, "returned values", string(all), secrets)
	assertNoSecret(t, "the store", w.kv.dump(), secrets)
	assertNoSecret(t, "the deployment log", w.log(deps[0].ID), secrets)
	w.bus.mu.Lock()
	events, _ := json.Marshal(w.bus.msgs)
	w.bus.mu.Unlock()
	assertNoSecret(t, "bus events", string(events), secrets)
	// No other file under the data dir holds the key.
	filepath.WalkDir(w.cfg.DataDir, func(p string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() || p == path || strings.Contains(p, "/work/") || strings.Contains(p, "/projects/") {
			return nil
		}
		b, _ := os.ReadFile(p)
		assertNoSecret(t, "file "+p, string(b), secrets)
		return nil
	})

	if err := w.svc.DeleteKey(ctx, k.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("deleting a key in use: got %v, want ErrConflict", err)
	}
	for _, v := range w.view().Services {
		if err := w.svc.RemoveService(ctx, v.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.svc.RemoveMachine(ctx, w.machine("a").ID); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.DeleteKey(ctx, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Error("key file survived DeleteKey")
	}
}

func TestImportKey(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	_, edPriv, _ := ed25519.GenerateKey(rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	weak, _ := rsa.GenerateKey(rand.Reader, 1024)

	openssh := func(k any) []byte {
		b, err := ssh.MarshalPrivateKey(k, "c")
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(b)
	}
	pkcs8 := func(k any) []byte {
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	ecDER, _ := x509.MarshalECPrivateKey(ecKey)
	good := map[string][]byte{
		"ed25519-openssh": openssh(edPriv),
		"ed25519-pkcs8":   pkcs8(edPriv),
		"rsa-pkcs1":       pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)}),
		"rsa-openssh":     openssh(rsaKey),
		"ecdsa-sec1":      pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER}),
	}
	for name, data := range good {
		k, err := w.svc.ImportKey(ctx, name, data)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(w.cfg.DataDir, "deploy", "keys", k.ID))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(raw, []byte("-----BEGIN OPENSSH PRIVATE KEY-----")) {
			t.Errorf("%s: not stored in OpenSSH format", name)
		}
		signer, err := ssh.ParsePrivateKey(raw)
		if err != nil {
			t.Errorf("%s: stored key unreadable: %v", name, err)
			continue
		}
		want := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
		if !strings.HasPrefix(k.PublicKey, want) {
			t.Errorf("%s: public key mismatch", name)
		}
	}
	if _, err := w.svc.ImportKey(ctx, "ed25519-openssh", openssh(edPriv)); !errors.Is(err, core.ErrConflict) {
		t.Errorf("duplicate name: %v", err)
	}

	encrypted, err := ssh.MarshalPrivateKeyWithPassphrase(edPriv, "c", []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	bad := map[string][]byte{
		"encrypted": pem.EncodeToMemory(encrypted),
		"garbage":   []byte("this is my password: correct horse battery staple"),
		"public":    []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeFakeFakeFakeFakeFakeFakeFakeFakeFakeFake x"),
		"weak-rsa":  pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(weak)}),
		"empty":     nil,
	}
	for name, data := range bad {
		_, err := w.svc.ImportKey(ctx, "bad-"+name, data)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		// The error must not quote the input back.
		for _, line := range strings.Split(string(data), "\n") {
			if len(line) > 12 && strings.Contains(err.Error(), line) {
				t.Errorf("%s: error echoes the input: %v", name, err)
			}
		}
		if name == "garbage" && strings.Contains(err.Error(), "horse") {
			t.Errorf("error echoes the input: %v", err)
		}
	}
	if _, err := w.svc.ImportKey(ctx, "encrypted", bad["encrypted"]); err == nil || !strings.Contains(err.Error(), "passphrase") {
		t.Errorf("encrypted key: error should say why: %v", err)
	}
	keys, _ := w.svc.ListKeys(ctx)
	if len(keys) != len(good) {
		t.Errorf("%d keys stored, want %d", len(keys), len(good))
	}
}

// ------------------------------------------------------------ declaration

func TestParseDeclarationErrors(t *testing.T) {
	cases := []struct {
		name, in string
		want     []string // substrings of the error
	}{
		{"syntax", "{\n  \"version\": 1,\n  \"cluster\": {,}\n}", []string{"line 3", "not valid JSON"}},
		{"not object", `[]`, []string{"must be an object", "a list"}},
		{"no version", `{"cluster":{"services":{"a":{}}}}`, []string{"version", "required"}},
		{"future version", `{"version":2,"cluster":{"services":{"a":{}}}}`, []string{"unsupported value 2"}},
		{"nothing to run", `{"version":1}`, []string{"cluster", "required"}},
		{"top typo", `{"version":1,"clusters":{}}`, []string{`unknown field "clusters"`}},
		{"targets", `{"version":1,"targets":{"prod":{}}}`, []string{"targets: servers for a single project are not supported any more", "docs/cluster.md"}},
		{"number", `{"version":1,"cluster":{"services":{"a":{"memory_mb":"5"}}}}`, []string{"cluster.services.a.memory_mb", "whole number", "a string"}},
		{"trailing", `{"version":1} {}`, []string{"unexpected content"}},
		{"several", `{"version":1,"cluster":{"services":{"a":{"package":"a b","bogus":1},"b":{"command":[""]}}}}`, []string{"5 problems", "bogus", "package", "b.command[0]"}},
	}
	for _, c := range cases {
		_, err := ParseDeclaration([]byte(c.in))
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		for _, w := range append(c.want, DeclarationFile) {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: error %q lacks %q", c.name, err, w)
			}
		}
	}
}

// Whatever is accepted must stay one line where it is put into a unit.
func FuzzParseDeclaration(f *testing.F) {
	f.Add([]byte(testDecl))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := ParseDeclaration(data)
		if err != nil {
			return
		}
		m := clusterMachine{ID: "m", Name: "m", Address: "10.87.0.1"}
		for name, spec := range d.Services {
			if !nameRE.MatchString(name) {
				t.Fatalf("accepted name %q", name)
			}
			v := clusterService{ID: "s", Name: name, MachineID: "m", Port: 20000, StorePath: "/nix/store/x", Spec: spec}
			plain := v
			plain.Spec.Command, plain.Spec.Env = []string{"bin/x"}, nil
			svcs := []clusterService{v}
			got := strings.Count(serviceUnit(v, m, []clusterMachine{m}, svcs, false), "\n")
			want := strings.Count(serviceUnit(plain, m, []clusterMachine{m}, svcs, false), "\n") + len(spec.Env)
			if got != want {
				t.Fatalf("%+v adds lines to its unit: %d, want %d", spec, got, want)
			}
		}
	})
}

// ---------------------------------------------------------------- config

func TestBackupCreds(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "pw")
	env := filepath.Join(dir, "env")
	os.WriteFile(pw, []byte("s3cr3t-pass\n"), 0o600)
	os.WriteFile(env, []byte("# storage\nAWS_ACCESS_KEY_ID=AKIA123\nexport AWS_SECRET_ACCESS_KEY=\"abc def\"\n\n"), 0o600)
	s := &Service{cfg: config.Config{BackupProduction: config.Backup{Repository: "s3:https://h/b", PasswordFile: pw, EnvFile: env}}}
	c, err := s.backupCreds()
	if err != nil {
		t.Fatal(err)
	}
	if c.Password != "s3cr3t-pass" || len(c.Env) != 2 || c.Env[1] != [2]string{"AWS_SECRET_ACCESS_KEY", "abc def"} {
		t.Errorf("creds: %+v", c)
	}
	os.WriteFile(env, []byte("AWS_SECRET_ACCESS_KEY topsecretvalue\n"), 0o600)
	if _, err := s.backupCreds(); err == nil || strings.Contains(err.Error(), "topsecretvalue") || !strings.Contains(err.Error(), "line 1") {
		t.Errorf("bad env file: %v", err)
	}
	s.cfg.BackupProduction.Repository = ""
	if _, err := s.backupCreds(); err == nil {
		t.Error("no repository accepted")
	}
	if got := redact("pw s3cr3t-pass and abc def", c.secrets()); strings.Contains(got, "s3cr3t") || strings.Contains(got, "abc def") {
		t.Errorf("redact: %s", got)
	}
}

// Requests that are wrong in themselves are core.ErrInvalid, so the API can
// answer 400 with the message.
func TestValidationErrorsAreErrInvalid(t *testing.T) {
	w := newClusterWorld(t, 0)
	ctx := context.Background()
	join := func(change func(*core.ClusterJoin)) error {
		r := core.ClusterJoin{ClusterID: w.id, Name: "x", MachineLogin: core.MachineLogin{Host: "h", KeyID: w.key.ID}}
		change(&r)
		_, err := w.svc.JoinCluster(ctx, r)
		return err
	}
	_, declErr := ParseDeclaration([]byte(`{"version":1,"bogus":1}`))
	_, syntaxErr := ParseDeclaration([]byte(`{`))
	_, nameErr := w.svc.GenerateKey(ctx, "")
	_, importErr := w.svc.ImportKey(ctx, "x", []byte("nope"))
	_, clusterErr := w.svc.CreateCluster(ctx, "Bad Name")
	_, renameErr := w.svc.RenameCluster(ctx, w.id, "")
	_, refErr := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main", Ref: "no-such"})
	for name, err := range map[string]error{
		"declaration": declErr, "declaration syntax": syntaxErr, "key name": nameErr, "import": importErr,
		"cluster name": clusterErr, "new name": renameErr, "ref": refErr,
		"machine name": join(func(r *core.ClusterJoin) { r.Name = "Bad Name" }),
		"host":         join(func(r *core.ClusterJoin) { r.Host = "-oProxyCommand=evil" }),
		"port":         join(func(r *core.ClusterJoin) { r.Port = 70000 }),
		"user":         join(func(r *core.ClusterJoin) { r.User = "deploy" }),
		"key":          join(func(r *core.ClusterJoin) { r.KeyID = "../x" }),
	} {
		if !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v is not ErrInvalid", name, err)
		} else if strings.HasPrefix(err.Error(), "invalid:") {
			t.Errorf("%s: message lost its wording: %v", name, err)
		}
	}
	if err := join(func(r *core.ClusterJoin) { r.ClusterID = "nope" }); errors.Is(err, core.ErrInvalid) || !errors.Is(err, core.ErrNotFound) {
		t.Errorf("missing cluster: %v", err)
	}
}

func TestHostKeyErrorIsCoreError(t *testing.T) {
	err := hostKeyChangedError(clusterMachine{Name: "web", Host: "h", HostKey: testHostKey(t)}, "SHA256:abc")
	if !errors.Is(err, core.ErrHostKeyChanged) || !strings.Contains(err.Error(), "pinned to SHA256:") || !strings.Contains(err.Error(), "presents SHA256:abc") {
		t.Errorf("%v", err)
	}
}
