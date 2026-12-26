package settings

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/config"
)

func newStore(t *testing.T, mut ...func(*config.Config)) (*Store, config.Config) {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	for _, m := range mut {
		m(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, cfg
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestPermissions(t *testing.T) {
	s, cfg := newStore(t)
	if m := mode(t, Dir(cfg)); m != 0o700 {
		t.Errorf("directory mode %04o, want 0700", m)
	}
	if err := s.SetGitHubToken("ghp_secret"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(Values{GitName: "Ada"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{tokenFile, valuesFile} {
		if m := mode(t, filepath.Join(Dir(cfg), f)); m != 0o600 {
			t.Errorf("%s mode %04o, want 0600", f, m)
		}
	}
	// A directory somebody opened up is closed again at start.
	if err := os.Chmod(Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, Dir(cfg)); m != 0o700 {
		t.Errorf("directory mode after reopening %04o, want 0700", m)
	}
}

func TestTokenPrecedence(t *testing.T) {
	cfgToken := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(cfgToken, []byte("from-config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, cfg := newStore(t, func(c *config.Config) { c.GitHubTokenFile = cfgToken })
	want := func(token, source string) {
		t.Helper()
		got, err := s.GitHubToken()
		src, err2 := s.GitHubTokenSource()
		if err != nil || err2 != nil || got != token || src != source {
			t.Fatalf("token %q from %q (%v, %v), want %q from %q", got, src, err, err2, token, source)
		}
	}
	want("from-config", SourceConfig)
	if err := s.SetGitHubToken("  from-console\n"); err != nil {
		t.Fatal(err)
	}
	want("from-console", SourceConsole)

	// It survives a restart.
	s2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s2.GitHubToken(); got != "from-console" {
		t.Fatalf("after reopening: %q", got)
	}

	// Removing it brings the configuration file's token back.
	if err := s.SetGitHubToken(""); err != nil {
		t.Fatal(err)
	}
	want("from-config", SourceConfig)
	if err := s.SetGitHubToken(""); err != nil {
		t.Fatalf("removing twice: %v", err)
	}
	if err := s.SetGitHubToken("a\nb"); err == nil {
		t.Error("a token with a line break was accepted")
	}

	// The configuration file's token is read each time, not captured.
	if err := os.WriteFile(cfgToken, []byte("rotated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want("rotated", SourceConfig)

	bare, _ := newStore(t)
	if got, err := bare.GitHubToken(); got != "" || err != nil {
		t.Fatalf("no token anywhere: %q, %v", got, err)
	}
	if src, _ := bare.GitHubTokenSource(); src != SourceNone {
		t.Fatalf("source %q, want none", src)
	}
}

func TestValuesPrecedence(t *testing.T) {
	s, cfg := newStore(t, func(c *config.Config) {
		c.GitHubOwner, c.GitName, c.GitEmail = "cfg-owner", "Cfg", "cfg@example.org"
	})
	if got := s.Get(); !reflect.DeepEqual(got, Values{GitHubOwner: "cfg-owner", GitName: "Cfg", GitEmail: "cfg@example.org"}) {
		t.Fatalf("unset: %+v", got)
	}
	if err := s.Set(Values{GitName: " Ada ", GitEmail: "ada@example.org"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(); !reflect.DeepEqual(got, Values{GitHubOwner: "cfg-owner", GitName: "Ada", GitEmail: "ada@example.org"}) {
		t.Fatalf("partly set: %+v", got)
	}
	if err := s.Update(func(v *Values) { v.GitHubOwner = "acme" }); err != nil {
		t.Fatal(err)
	}
	s2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := s2.Get(); !reflect.DeepEqual(got, Values{GitHubOwner: "acme", GitName: "Ada", GitEmail: "ada@example.org"}) {
		t.Fatalf("after reopening: %+v", got)
	}
	// Only what the console set is stored; the rest keeps following the file.
	var stored Values
	b, _ := os.ReadFile(filepath.Join(Dir(cfg), valuesFile))
	if err := json.Unmarshal(b, &stored); err != nil || !reflect.DeepEqual(stored, Values{GitHubOwner: "acme", GitName: "Ada", GitEmail: "ada@example.org"}) {
		t.Fatalf("stored %s (%v)", b, err)
	}
	if err := s.Set(Values{}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(); !reflect.DeepEqual(got, Values{GitHubOwner: "cfg-owner", GitName: "Cfg", GitEmail: "cfg@example.org"}) {
		t.Fatalf("after unsetting: %+v", got)
	}
}

func TestAtomicWrites(t *testing.T) {
	s, cfg := newStore(t)
	if err := s.SetGitHubToken("first"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(Values{GitName: "Ada"}); err != nil {
		t.Fatal(err)
	}
	names := func() string {
		es, err := os.ReadDir(Dir(cfg))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range es {
			out = append(out, e.Name())
		}
		return strings.Join(out, " ")
	}
	if got := names(); got != tokenFile+" "+valuesFile {
		t.Fatalf("files %q: temporary files were left behind", got)
	}

	// A write that cannot complete leaves the old content and no debris.
	// (Root ignores directory permissions, so this proves nothing there.)
	if os.Getuid() == 0 {
		t.Skip("running as root: a read-only directory does not stop writes")
	}
	if err := os.Chmod(Dir(cfg), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(Dir(cfg), 0o700) })
	if err := s.SetGitHubToken("second"); err == nil {
		t.Fatal("writing into a read-only directory succeeded")
	}
	if err := s.Set(Values{GitName: "Eve"}); err == nil {
		t.Fatal("writing into a read-only directory succeeded")
	}
	if got, _ := s.GitHubToken(); got != "first" {
		t.Errorf("token after a failed write: %q", got)
	}
	if got := s.Get().GitName; got != "Ada" {
		t.Errorf("name after a failed write: %q", got)
	}
	if got := names(); got != tokenFile+" "+valuesFile {
		t.Errorf("files after failed writes: %q", got)
	}
}

// Run with -race. A reader must only ever see a complete value.
func TestConcurrent(t *testing.T) {
	s, _ := newStore(t)
	valid := map[string]bool{"": true}
	for i := range 8 {
		valid[fmt.Sprintf("token-%d-%s", i, strings.Repeat("x", 200))] = true
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 25 {
				if err := s.SetGitHubToken(fmt.Sprintf("token-%d-%s", i, strings.Repeat("x", 200))); err != nil {
					t.Error(err)
				}
				if err := s.Update(func(v *Values) { v.GitName = fmt.Sprintf("name-%d", i) }); err != nil {
					t.Error(err)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 50 {
				tok, err := s.GitHubToken()
				if err != nil || !valid[tok] {
					t.Errorf("read a torn token %q (%v)", tok, err)
				}
				if n := s.Get().GitName; n != "galactus" && !strings.HasPrefix(n, "name-") {
					t.Errorf("read name %q", n)
				}
			}
		}()
	}
	wg.Wait()
}

func TestModel3DLogin(t *testing.T) {
	s, _ := newStore(t)
	key, login := filepath.Join(s.dir, model3dKeyFile), filepath.Join(s.dir, model3dLoginFile)
	if err := os.WriteFile(key, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := s.Model3DLogin(); err != nil || b != nil {
		t.Errorf("none: %q %v", b, err)
	}
	if err := s.SetModel3DLogin([]byte("secret")); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.Model3DLogin(); string(b) != "secret" || mode(t, login) != 0o600 {
		t.Errorf("%q, mode %v", b, mode(t, login))
	}
	if _, err := os.Stat(key); err == nil {
		t.Error("the key the login replaces is still there")
	}
	for range 2 {
		if err := s.SetModel3DLogin(nil); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(login); err == nil {
		t.Error("the login is still there")
	}
}
