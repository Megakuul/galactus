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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	w := newWorld(t)
	ctx := context.Background()
	k, err := w.svc.GenerateKey(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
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
	tg := w.target("staging", core.TargetTest)
	d := w.deploy(core.DeployRequest{Target: tg.Name})
	if d.State != core.DeployLive {
		t.Fatalf("deploy: %s %s", d.State, d.Error)
	}
	var out bytes.Buffer
	if _, err := w.svc.Exec(ctx, tg.ID, "s1", []string{"true"}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	keys, _ := w.svc.ListKeys(ctx)
	targets, _ := w.svc.ListTargets(ctx)
	deps, _ := w.svc.List(ctx, "", "", 0)
	audit, _ := w.svc.Audit(ctx, "", 0)
	all, _ := json.Marshal([]any{k, keys, targets, deps, audit})
	assertNoSecret(t, "returned values", string(all), secrets)
	assertNoSecret(t, "the store", w.kv.dump(), secrets)
	assertNoSecret(t, "the deployment log", w.log(d.ID), secrets)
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
	if err := w.svc.DeleteTarget(ctx, tg.ID); err != nil {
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

// --------------------------------------------------------------- targets

func TestPutTargetValidation(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	k, _ := w.svc.GenerateKey(ctx, "k")
	ok := core.DeployTarget{Name: "web-1", Kind: core.TargetProduction, Host: "srv.example.org", KeyID: k.ID}
	bad := []func(*core.DeployTarget){
		func(t *core.DeployTarget) { t.Name = "Web 1" },
		func(t *core.DeployTarget) { t.Kind = "staging" },
		func(t *core.DeployTarget) { t.Host = "-oProxyCommand=evil" },
		func(t *core.DeployTarget) { t.Host = "host name" },
		func(t *core.DeployTarget) { t.User = "root; rm -rf /" },
		func(t *core.DeployTarget) { t.Port = 70000 },
		func(t *core.DeployTarget) { t.KeyID = "nope" },
		func(t *core.DeployTarget) { t.HostKey = "not a key" },
		func(t *core.DeployTarget) { t.BuildOn = "workstation" },
	}
	for i, mut := range bad {
		c := ok
		mut(&c)
		if _, err := w.svc.PutTarget(ctx, c); err == nil {
			t.Errorf("case %d accepted: %+v", i, c)
		}
	}
	prod, err := w.svc.PutTarget(ctx, ok)
	if err != nil {
		t.Fatal(err)
	}
	if prod.AllowExec || prod.User != "root" || prod.BuildOn != "target" || prod.ID == "" {
		t.Errorf("production defaults: %+v", prod)
	}
	test := ok
	test.Name, test.Kind = "web-test", core.TargetTest
	test, err = w.svc.PutTarget(ctx, test)
	if err != nil || !test.AllowExec {
		t.Errorf("test target should allow exec by default: %+v %v", test, err)
	}
	test.AllowExec = false
	if test, err = w.svc.PutTarget(ctx, test); err != nil || test.AllowExec {
		t.Errorf("update could not turn allow_exec off: %+v %v", test, err)
	}
	dup := ok
	if _, err := w.svc.PutTarget(ctx, dup); !errors.Is(err, core.ErrConflict) {
		t.Errorf("duplicate name: %v", err)
	}
	if got, err := w.svc.GetTarget(ctx, "web-1"); err != nil || got.ID != prod.ID {
		t.Errorf("GetTarget by name: %+v %v", got, err)
	}
	if _, err := w.svc.GetTarget(ctx, "missing"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("missing target: %v", err)
	}
}

// --------------------------------------------------------------- quoting

func TestShellJoin(t *testing.T) {
	if _, err := shellJoin(nil); err == nil {
		t.Error("empty argv accepted")
	}
	if _, err := shellJoin([]string{"a", "b\x00c"}); err == nil {
		t.Error("NUL accepted")
	}
	got, _ := shellJoin([]string{"echo", "it's", "", "$HOME `id` \\ \n"})
	want := `'echo' 'it'\''s' '' '$HOME ` + "`id`" + ` \ ` + "\n'"
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

// unquote is an independent reading of POSIX single-quote syntax as
// shellJoin uses it.
func unquote(s string) ([]string, bool) {
	var args []string
	i := 0
	for i < len(s) {
		var cur strings.Builder
		for i < len(s) && s[i] != ' ' {
			switch {
			case s[i] == '\'':
				j := strings.IndexByte(s[i+1:], '\'')
				if j < 0 {
					return nil, false
				}
				cur.WriteString(s[i+1 : i+1+j])
				i += j + 2
			case s[i] == '\\' && i+1 < len(s):
				cur.WriteByte(s[i+1])
				i += 2
			default:
				return nil, false
			}
		}
		args = append(args, cur.String())
		i++
	}
	return args, true
}

// roundTrip feeds a command line to bash exactly as Exec does (as a script
// on standard input) and returns the arguments the command received.
func roundTrip(t testing.TB, line string) []string {
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = strings.NewReader("exec printf '%s\\0' " + line + "\n")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bash rejected %q: %v", line, err)
	}
	parts := strings.Split(string(out), "\x00")
	return parts[:len(parts)-1]
}

func FuzzShellJoin(f *testing.F) {
	seeds := []string{
		"plain", "it's", "''", "'\\''", "a b\x00c d", "$(id)\x00`id`\x00$HOME", "\\\x00\\\\'\x00\"",
		"new\nline\x00tab\there", "-n\x00-e\x00--", "*\x00?\x00[a-z]\x00~\x00{a,b}", "\x00", "a\x00\x00b",
		"é\x00\xff\xfe\x00\xc3", "#comment\x00!history\x00&\x00|\x00;\x00<\x00>", "'; rm -rf / #",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	_, bashErr := exec.LookPath("bash")
	f.Fuzz(func(t *testing.T, in string) {
		// NUL separates the arguments of one case, so none contains it.
		args := strings.Split(in, "\x00")
		line, err := shellJoin(append([]string{"x"}, args...))
		if err != nil {
			t.Fatal(err)
		}
		got, ok := unquote(line)
		if !ok || len(got) != len(args)+1 {
			t.Fatalf("%q does not parse back: %q", line, got)
		}
		for i, a := range args {
			if got[i+1] != a {
				t.Fatalf("argument %d: got %q want %q (line %q)", i, got[i+1], a, line)
			}
		}
		if bashErr != nil {
			return
		}
		words := make([]string, len(args))
		for i, a := range args {
			words[i] = shellQuote(a)
		}
		argLine := strings.Join(words, " ")
		real := roundTrip(t, argLine)
		if len(real) != len(args) {
			t.Fatalf("bash saw %d arguments, want %d (line %q)", len(real), len(args), argLine)
		}
		for i, a := range args {
			if real[i] != a {
				t.Fatalf("bash argument %d: got %q want %q", i, real[i], a)
			}
		}
	})
}

// ------------------------------------------------------------ declaration

func TestParseDeclaration(t *testing.T) {
	d, err := ParseDeclaration([]byte(`{
	  "version": 1,
	  "targets": {
	    "prod": {
	      "flake_attr": "web",
	      "state": {
	        "directories": ["/var/lib/app", "/srv/uploads"],
	        "databases": [{"name": "app", "dump": "pg_dump app", "restore": "psql app"}],
	        "services": ["app", "worker.service", "app.socket"]
	      },
	      "backup": {"retention": {"keep_daily": 14}},
	      "health_check": {"url": "https://app.example.org/health", "retries": 3},
	      "pre_activate": ["echo pre"],
	      "post_activate": ["app migrate"],
	      "confirm_timeout_seconds": 120
	    },
	    "staging": {}
	  }
	}`))
	if err != nil {
		t.Fatal(err)
	}
	p := d.Targets["prod"]
	if p.FlakeAttr != "web" || len(p.State.Directories) != 2 || p.State.Databases[0].Name != "app" {
		t.Errorf("prod: %+v", p)
	}
	if got := strings.Join(p.State.Services, ","); got != "app.service,worker.service,app.socket" {
		t.Errorf("services: %s", got)
	}
	if p.Backup.Retention != (Retention{KeepDaily: 14}) {
		t.Errorf("retention: %+v", p.Backup.Retention)
	}
	if h := p.HealthCheck; h == nil || h.Retries != 3 || h.TimeoutSeconds != 10 || h.IntervalSeconds != 3 {
		t.Errorf("health check defaults: %+v", h)
	}
	s := d.Targets["staging"]
	if s.ConfirmTimeoutSeconds != defaultConfirmTimeout || s.Backup.Retention != DefaultRetention || s.HealthCheck != nil || !s.State.empty() {
		t.Errorf("staging defaults: %+v", s)
	}
	if _, ok := d.forTarget("other"); ok {
		t.Error("undeclared target found")
	}
}

func TestParseDeclarationErrors(t *testing.T) {
	target := func(body string) string { return `{"version":1,"targets":{"prod":` + body + `}}` }
	cases := []struct {
		name, in string
		want     []string // substrings of the error
	}{
		{"syntax", "{\n  \"version\": 1,\n  \"targets\": {,}\n}", []string{"line 3", "not valid JSON"}},
		{"not object", `[]`, []string{"must be an object", "a list"}},
		{"no version", `{"targets":{}}`, []string{"version", "required"}},
		{"future version", `{"version":2,"targets":{}}`, []string{"unsupported value 2"}},
		{"no targets", `{"version":1}`, []string{"targets", "required"}},
		{"top typo", `{"version":1,"targets":{},"target":{}}`, []string{`unknown field "target"`, "allowed: cluster, targets, version"}},
		{"bad target name", `{"version":1,"targets":{"Prod Box":{}}}`, []string{"targets.Prod Box", "lowercase"}},
		{"field typo", target(`{"healthcheck":{}}`), []string{"targets.prod", `unknown field "healthcheck"`, "health_check"}},
		{"attr", target(`{"flake_attr":"a b"}`), []string{"targets.prod.flake_attr"}},
		{"attr injection", target(`{"flake_attr":"x\"; rm -rf /"}`), []string{"targets.prod.flake_attr"}},
		{"dir relative", target(`{"state":{"directories":["var/lib/app"]}}`), []string{"directories[0]", "absolute"}},
		{"dir unclean", target(`{"state":{"directories":["/var/lib/../etc/"]}}`), []string{"directories[0]", "clean"}},
		{"dir root", target(`{"state":{"directories":["/"]}}`), []string{"root directory"}},
		{"dir nix", target(`{"state":{"directories":["/nix/store"]}}`), []string{"/nix", "not project data"}},
		{"dir own", target(`{"state":{"directories":["/var/lib/galactus-deploy/x"]}}`), []string{"not project data"}},
		{"dir dup", target(`{"state":{"directories":["/a","/a"]}}`), []string{"listed twice"}},
		{"dir type", target(`{"state":{"directories":"/var/lib/app"}}`), []string{"state.directories", "list of strings", "a string"}},
		{"db missing", target(`{"state":{"databases":[{"name":"app","dump":"pg_dump"}]}}`), []string{"databases[0].restore", "required"}},
		{"db name", target(`{"state":{"databases":[{"name":"../x","dump":"a","restore":"b"}]}}`), []string{"databases[0].name"}},
		{"db dup", target(`{"state":{"databases":[{"name":"a","dump":"a","restore":"b"},{"name":"a","dump":"a","restore":"b"}]}}`), []string{"used twice"}},
		{"db typo", target(`{"state":{"databases":[{"name":"a","dump":"a","restore":"b","user":"pg"}]}}`), []string{`unknown field "user"`}},
		{"service", target(`{"state":{"services":["app; reboot"]}}`), []string{"services[0]", "unit name"}},
		{"health both", target(`{"health_check":{"command":"true","url":"http://x/"}}`), []string{"either command", "not both"}},
		{"health none", target(`{"health_check":{}}`), []string{"needs a command"}},
		{"health url", target(`{"health_check":{"url":"app.example.org/health"}}`), []string{"absolute http"}},
		{"health range", target(`{"health_check":{"command":"true","retries":0}}`), []string{"retries", "between 1 and 60"}},
		{"health type", target(`{"health_check":{"command":"true","timeout_seconds":"10"}}`), []string{"timeout_seconds", "whole number", "a string"}},
		{"health exceeds window", target(`{"health_check":{"command":"true","timeout_seconds":60,"retries":10},"confirm_timeout_seconds":120}`), []string{"confirm_timeout_seconds", "at least"}},
		{"confirm range", target(`{"confirm_timeout_seconds":5}`), []string{"between 30 and 3600"}},
		{"retention zero", target(`{"backup":{"retention":{"keep_last":0}}}`), []string{"keeps nothing"}},
		{"retention negative", target(`{"backup":{"retention":{"keep_last":-1}}}`), []string{"keep_last", "between"}},
		{"hook empty", target(`{"pre_activate":[""]}`), []string{"pre_activate[0]", "empty"}},
		{"hook type", target(`{"post_activate":"app migrate"}`), []string{"post_activate", "list of strings"}},
		{"trailing", `{"version":1,"targets":{}} {}`, []string{"unexpected content"}},
	}
	for _, c := range cases {
		_, err := ParseDeclaration([]byte(c.in))
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: error %q lacks %q", c.name, err, w)
			}
		}
		if !strings.Contains(err.Error(), DeclarationFile) {
			t.Errorf("%s: error does not name the file: %v", c.name, err)
		}
	}
	// Several problems are reported together.
	_, err := ParseDeclaration([]byte(target(`{"flake_attr":"a b","state":{"directories":["x"]},"bogus":1}`)))
	if err == nil || !strings.Contains(err.Error(), "3 problems") {
		t.Errorf("want all three problems in one error, got: %v", err)
	}
}

func FuzzParseDeclaration(f *testing.F) {
	f.Add([]byte(testDecl))
	f.Add([]byte(`{"version":1,"targets":{"a":{"state":{"directories":["/x"],"databases":[{"name":"d","dump":"a","restore":"b"}]}}}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := ParseDeclaration(data)
		if err != nil {
			return
		}
		// Whatever is accepted must be safe to hand to the script builders.
		r := &sshRemote{base: remoteBase, run: remoteRun}
		for name, td := range d.Targets {
			if !targetNameRE.MatchString(name) {
				t.Fatalf("accepted target name %q", name)
			}
			for _, dir := range td.State.Directories {
				if !filepath.IsAbs(dir) || strings.ContainsAny(dir, "\x00\n") {
					t.Fatalf("accepted directory %q", dir)
				}
			}
			if _, err := r.backupScript(backupSpec{ProjectID: "p", TargetID: "t", TargetName: name, State: td.State, Retention: td.Backup.Retention}); err != nil {
				t.Fatalf("backup script: %v", err)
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
	c, err := s.backupCreds(core.TargetProduction)
	if err != nil {
		t.Fatal(err)
	}
	if c.Password != "s3cr3t-pass" || len(c.Env) != 2 || c.Env[1] != [2]string{"AWS_SECRET_ACCESS_KEY", "abc def"} {
		t.Errorf("creds: %+v", c)
	}
	os.WriteFile(env, []byte("AWS_SECRET_ACCESS_KEY topsecretvalue\n"), 0o600)
	if _, err := s.backupCreds(core.TargetProduction); err == nil || strings.Contains(err.Error(), "topsecretvalue") || !strings.Contains(err.Error(), "line 1") {
		t.Errorf("bad env file: %v", err)
	}
	// No fallback between the kinds.
	if _, err := s.backupCreds(core.TargetTest); err == nil || !strings.Contains(err.Error(), "for test targets (backup.repository)") {
		t.Errorf("test kind used the production repository: %v", err)
	}
	s.cfg.BackupProduction.Repository = ""
	if _, err := s.backupCreds(core.TargetProduction); err == nil {
		t.Error("no repository accepted")
	}
	if got := redact("pw s3cr3t-pass and abc def", c.secrets()); strings.Contains(got, "s3cr3t") || strings.Contains(got, "abc def") {
		t.Errorf("redact: %s", got)
	}
}

func TestHTTPHealthCheck(t *testing.T) {
	w := newWorld(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/down", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusServiceUnavailable) })
	mux.HandleFunc("/moved", func(rw http.ResponseWriter, r *http.Request) { http.Redirect(rw, r, "/ok", http.StatusFound) })
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	lg := &deployLog{}
	check := func(path string) error {
		h := &HealthCheck{URL: srv.URL + path, TimeoutSeconds: 20, Retries: 2, IntervalSeconds: 1}
		return w.svc.healthCheck(context.Background(), core.DeployTarget{Host: "127.0.0.1"}, TargetDecl{HealthCheck: h}, time.Time{}, lg)
	}
	if err := check("/ok"); err != nil {
		t.Errorf("healthy URL: %v", err)
	}
	if err := check("/down"); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("unhealthy URL: %v", err)
	}
	// A redirect is not the service answering.
	if err := check("/moved"); err == nil {
		t.Error("a redirect counted as healthy")
	}
	if err := check("/slow"); err == nil {
		t.Error("a hanging URL counted as healthy")
	}
}

// Requests that are wrong in themselves are core.ErrInvalid, so the API can
// answer 400 with the message.
func TestValidationErrorsAreErrInvalid(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	tg := w.target("staging", core.TargetTest)
	k, _ := w.svc.ListKeys(ctx)
	_, declErr := ParseDeclaration([]byte(`{"version":1,"targets":{"a":{"bogus":1}}}`))
	_, syntaxErr := ParseDeclaration([]byte(`{`))
	_, nameErr := w.svc.GenerateKey(ctx, "")
	_, importErr := w.svc.ImportKey(ctx, "x", []byte("nope"))
	_, targetErr := w.svc.PutTarget(ctx, core.DeployTarget{Name: "Bad Name", Kind: core.TargetTest, Host: "h", KeyID: k[0].ID})
	_, keyErr := w.svc.PutTarget(ctx, core.DeployTarget{Name: "x", Kind: core.TargetTest, Host: "h", KeyID: "missing"})
	_, hostKeyErr := w.svc.PutTarget(ctx, core.DeployTarget{Name: "x", Kind: core.TargetTest, Host: "h", KeyID: k[0].ID, HostKey: "junk"})
	_, refErr := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: "staging", Ref: "no-such"})
	_, attrErr := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: "staging", FlakeAttr: "a b"})
	_, execErr := w.svc.Exec(ctx, tg.ID, "", nil, nil, io.Discard, io.Discard)
	snapErr := w.svc.Restore(ctx, "proj1", tg.ID, "../x")
	for name, err := range map[string]error{
		"declaration": declErr, "declaration syntax": syntaxErr, "key name": nameErr, "import": importErr,
		"target name": targetErr, "unknown key": keyErr, "host key": hostKeyErr, "ref": refErr, "flake attr": attrErr, "empty argv": execErr,
	} {
		if !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v is not ErrInvalid", name, err)
		} else if strings.HasPrefix(err.Error(), "invalid:") {
			t.Errorf("%s: message lost its wording: %v", name, err)
		}
	}
	// No deployment yet: not found comes before the snapshot ID is looked at.
	if !errors.Is(snapErr, core.ErrNotFound) {
		t.Errorf("restore without a deployment: %v", snapErr)
	}
	// Not everything is invalid: conflicts and missing things keep their kind.
	if _, err := w.svc.GetTarget(ctx, "nope"); errors.Is(err, core.ErrInvalid) || !errors.Is(err, core.ErrNotFound) {
		t.Errorf("missing target: %v", err)
	}
}

// A URL health check is a request galactusd makes on an agent's word. It
// may reach the target and nothing else.
func TestHealthURLIsConfinedToTheTarget(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":"):]
	tg := core.DeployTarget{Name: "prod", Host: "127.0.0.1"}
	decl := func(url string, names ...string) TargetDecl {
		return TargetDecl{HealthCheck: &HealthCheck{URL: url, TimeoutSeconds: 5, Retries: 1}, PublicHostnames: names}
	}

	// Accepted at deploy time: the target's host, or a declared name.
	for _, d := range []TargetDecl{decl("http://127.0.0.1:8080/health"), decl("https://app.example.org/", "app.example.org"), {}} {
		if err := checkHealthURL(d, tg); err != nil {
			t.Errorf("%+v refused: %v", d.HealthCheck, err)
		}
	}
	for _, url := range []string{
		"http://localhost:8420/api/v1/auth/state", "http://169.254.169.254/latest/meta-data/", "http://10.0.0.5/admin",
		"http://127.0.0.2/", "http://[::1]/", "http://other.example.org/", "http://127.0.0.1.evil.example/", "http://user@evil.example:80@127.0.0.1x/",
	} {
		err := checkHealthURL(decl(url, "app.example.org"), tg)
		if !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "health_check.command") {
			t.Errorf("%s accepted or unhelpful: %v", url, err)
		}
	}

	w := newWorld(t)
	lg := &deployLog{}
	ctx := context.Background()
	if err := w.svc.healthCheck(ctx, tg, decl("http://127.0.0.1"+port+"/"), time.Time{}, lg); err != nil || hits != 1 {
		t.Fatalf("check of the target itself: %v (hits %d)", err, hits)
	}
	// A declared name is not enough: it must resolve to the target. Here the
	// target is elsewhere and "localhost" style names point at this machine.
	elsewhere := core.DeployTarget{Name: "prod", Host: "192.0.2.7"}
	err := w.svc.httpCheck(ctx, elsewhere, TargetDecl{}, "http://192.0.2.7"+port+"/", time.Second)
	if err == nil {
		t.Error("unroutable target answered")
	}
	dial := targetDialer(elsewhere)
	if c, err := dial(ctx, "tcp", "127.0.0.1"+port); err == nil {
		c.Close()
		t.Error("the dialer connected to an address that is not the target's")
	} else if !strings.Contains(err.Error(), "does not resolve to an address of the target") {
		t.Errorf("dialer error: %v", err)
	}
	// A declaration stored before the rule existed is checked when used.
	if err := w.svc.healthCheck(ctx, elsewhere, decl("http://127.0.0.1"+port+"/"), time.Time{}, lg); err == nil || hits != 1 {
		t.Errorf("an old declaration reached %d extra requests: %v", hits-1, err)
	}

	// The declaration field is strict.
	for _, name := range []string{"127.0.0.1", "localhost", "intranet", "App.example.org", "app.example.org:8080", "exa_mple.org", "[::1]", "a..b.org", ""} {
		_, err := ParseDeclaration([]byte(`{"version":1,"targets":{"prod":{"public_hostnames":["` + name + `"]}}}`))
		if err == nil || !strings.Contains(err.Error(), "public_hostnames[0]") {
			t.Errorf("public hostname %q: %v", name, err)
		}
	}
	d, err := ParseDeclaration([]byte(`{"version":1,"targets":{"prod":{"public_hostnames":["app.example.org"]}}}`))
	if err != nil || len(d.Targets["prod"].PublicHostnames) != 1 {
		t.Errorf("valid public hostname: %v", err)
	}
}

func TestHostKeyErrorIsCoreError(t *testing.T) {
	err := hostKeyChangedError(core.DeployTarget{Name: "web", Host: "h", HostKey: testHostKey(t)}, "SHA256:abc")
	if !errors.Is(err, core.ErrHostKeyChanged) || !strings.Contains(err.Error(), "pinned to SHA256:") || !strings.Contains(err.Error(), "presents SHA256:abc") {
		t.Errorf("%v", err)
	}
}
