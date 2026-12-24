package settings

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// Each further token serves the owners it was given to, every other
// repository the main one.
func TestGitHubAccounts(t *testing.T) {
	s, cfg := newStore(t)
	if err := s.SetGitHubToken("main"); err != nil {
		t.Fatal(err)
	}
	a, err := s.AddGitHubAccount("org-token", "ada", []string{" Acme ", "acme", "widgets"})
	if err != nil || strings.Join(a.Owners, ",") != "Acme,widgets" {
		t.Fatalf("added %+v, %v", a, err)
	}
	if _, err := s.AddGitHubAccount("x", "bob", []string{"ACME"}); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("an owner with two tokens: %v", err)
	}
	for _, owners := range [][]string{nil, {""}, {"a/b"}, {"a b"}} {
		if _, err := s.AddGitHubAccount("x", "bob", owners); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("owners %q: %v", owners, err)
		}
	}
	want := func(s *Store, owner, token string) {
		t.Helper()
		if got, err := s.GitHubTokenFor(owner); err != nil || got != token {
			t.Fatalf("token for %s: %q, %v; want %q", owner, got, err, token)
		}
	}
	want(s, "acme", "org-token")
	want(s, "Widgets", "org-token")
	want(s, "ada", "main")
	if m := mode(t, filepath.Join(Dir(cfg), tokenFile+"-"+a.ID)); m != 0o600 {
		t.Errorf("token file mode %04o", m)
	}
	if b, _ := os.ReadFile(filepath.Join(Dir(cfg), accountsFile)); strings.Contains(string(b), "org-token") {
		t.Error("the token is in the list of accounts")
	}

	// New owners keep the token; a new token brings its login.
	if err := s.UpdateGitHubAccount(a.ID, "", "", []string{"widgets"}); err != nil {
		t.Fatal(err)
	}
	want(s, "widgets", "org-token")
	want(s, "acme", "main")
	if err := s.UpdateGitHubAccount(a.ID, "second", "eve", []string{"widgets"}); err != nil {
		t.Fatal(err)
	}
	s, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want(s, "widgets", "second")
	if got := s.GitHubAccounts(); len(got) != 1 || got[0].Login != "eve" {
		t.Fatalf("after reopening: %+v", got)
	}

	if err := s.RemoveGitHubAccount(a.ID); err != nil {
		t.Fatal(err)
	}
	want(s, "widgets", "main")
	if _, err := os.Stat(filepath.Join(Dir(cfg), tokenFile+"-"+a.ID)); !os.IsNotExist(err) {
		t.Errorf("the token file is still there: %v", err)
	}
	if err := s.RemoveGitHubAccount(a.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("removing twice: %v", err)
	}
}

const commitText = "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nauthor X <x@example.org> 1 +0000\ncommitter Ada <ada@example.org> 1 +0000\n\nfeat: x\n"

func TestUserIdentity(t *testing.T) {
	s, cfg := newStore(t)
	if err := s.Set(Values{GitName: "Inst", GitEmail: "inst@example.org"}); err != nil {
		t.Fatal(err)
	}
	inst := core.GitIdentity{Name: "Inst", Email: "inst@example.org"}
	if got := s.IdentityFor("ada"); got != inst {
		t.Fatalf("nothing set: %+v", got)
	}
	if err := s.SetUserGit("ada", "Ada", "ada@example.org", true); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("signing without a key: %v", err)
	}
	if err := s.SetUserGit("ada", "Ada", "", false); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("half an identity: %v", err)
	}
	if err := s.SetUserGit("ada", "Ada", "ada@example.org", false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserGit("eve", "Eve", "ADA@example.org", false); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("the address of another user: %v", err)
	}
	if _, err := s.SignCommit("ada", []byte(commitText)); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("a signature nobody switched on: %v", err)
	}
	if err := s.NewSigningKey("../x"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("a user ID that is a path: %v", err)
	}
	if err := s.NewSigningKey("ada"); err != nil {
		t.Fatal(err)
	}
	if got := s.IdentityFor("ada"); got != (core.GitIdentity{Name: "Ada", Email: "ada@example.org"}) {
		t.Fatalf("a key alone signs: %+v", got)
	}
	if err := s.SetUserGit("ada", "Ada", "ada@example.org", true); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pub := s.IdentityFor("ada").SigningKey
	if !strings.HasPrefix(pub, "ssh-ed25519 ") {
		t.Fatalf("public key %q", pub)
	}
	if m := mode(t, s.keyPath("ada")); m != 0o600 {
		t.Errorf("key file mode %04o", m)
	}

	sig, err := s.SignCommit("ada", []byte(commitText))
	if err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{
		"another committer": strings.Replace(commitText, "ada@", "eve@", 1),
		"two committers":    strings.Replace(commitText, "\n\n", "\ncommitter Ada <ada@example.org> 1 +0000\n\n", 1),
		"no commit":         "hello\n\nworld",
		"a tag":             "object 1\ntype commit\ntag v1\ntagger Ada <ada@example.org> 1 +0000\n\nv1\n",
		"committer in body": "tree 1\n\ncommitter Ada <ada@example.org> 1 +0000\n\n",
	} {
		if _, err := s.SignCommit("ada", []byte(bad)); !errors.Is(err, core.ErrForbidden) && !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.SignCommit("eve", []byte(commitText)); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("a user without a key: %v", err)
	}

	// OpenSSH itself accepts the signature, for this text only.
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Log("no ssh-keygen: the signature is not checked against OpenSSH")
	} else {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "allowed"), []byte("ada@example.org "+pub+"\n"), 0o600)
		os.WriteFile(filepath.Join(dir, "sig"), []byte(sig), 0o600)
		verify := func(text string) error {
			cmd := exec.Command("ssh-keygen", "-Y", "verify", "-f", "allowed", "-I", "ada@example.org", "-n", "git", "-s", "sig")
			cmd.Dir, cmd.Stdin = dir, strings.NewReader(text)
			out, err := cmd.CombinedOutput()
			t.Logf("%s", out)
			return err
		}
		if err := verify(commitText); err != nil {
			t.Errorf("ssh-keygen refuses the signature: %v", err)
		}
		if err := verify(commitText + "x"); err == nil {
			t.Error("the signature is good for another text")
		}
	}

	if err := s.RemoveSigningKey("ada"); err != nil {
		t.Fatal(err)
	}
	if got := s.UserGit("ada"); got.Sign || got.PublicKey != "" || got.Email == "" {
		t.Fatalf("after removing the key: %+v", got)
	}
	if err := s.NewSigningKey("ada"); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetUser("ada"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.keyPath("ada")); !os.IsNotExist(err) || s.IdentityFor("ada") != inst {
		t.Fatalf("a removed user left %+v, %v", s.UserGit("ada"), err)
	}
}

func TestGitHubApps(t *testing.T) {
	s, cfg := newStore(t)
	app := core.GitHubApp{AppID: "1", URL: "https://github.test/apps/g", Installations: []core.GitHubInstallation{
		{ID: 1, Owner: "acme", Missing: []string{}}, {ID: 2, Owner: "gone", Suspended: true, Missing: []string{}},
	}}
	if HasGitHubAccess(cfg) {
		t.Error("access without a token or an app")
	}
	a, err := s.AddGitHubApp("g", "KEY\nLINES", app)
	if err != nil || strings.Join(a.Owners, ",") != "acme" {
		t.Fatalf("added %+v, %v", a, err)
	}
	if !HasGitHubAccess(cfg) {
		t.Error("an app does not count as access")
	}
	keyFile := s.appKey(a.ID)
	if m := mode(t, keyFile); m != 0o600 {
		t.Errorf("key file mode %04o", m)
	}
	if b, _ := os.ReadFile(filepath.Join(Dir(cfg), accountsFile)); strings.Contains(string(b), "KEY") {
		t.Error("the key is in the list of accounts")
	}
	if s, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	if k, err := s.GitHubAppKey(a.ID); err != nil || k != "KEY\nLINES" {
		t.Errorf("key %q, %v", k, err)
	}
	if got := s.GitHubAccounts(); len(got) != 1 || got[0].App == nil || len(got[0].App.Installations) != 2 {
		t.Errorf("after a restart: %+v", got)
	}
	// Neither can be used as the other.
	if _, err := s.GitHubAccountToken(a.ID); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("token of an app: %v", err)
	}
	if err := s.UpdateGitHubAccount(a.ID, "t", "x", []string{"acme"}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("owners of an app: %v", err)
	}
	tok, err := s.AddGitHubAccount("t", "ada", []string{"acme"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetGitHubAppKey(tok.ID, "K"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("key of a token: %v", err)
	}
	if err := s.RemoveGitHubAccount(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keyFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("key file after removing: %v", err)
	}
}
