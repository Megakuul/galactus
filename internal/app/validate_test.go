package app

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/settings"
)

func validConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PublicURL = "https://galactus.example.org"
	cfg.NodeURL = "https://galactus.example.org:8421"
	cfg.TrustProxy = true
	return cfg
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestValidate(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	pw1, pw2 := writeFile(t, "one\n"), writeFile(t, "two\n")
	empty := writeFile(t, "\n")
	notDir := writeFile(t, "x")

	tests := []struct {
		name string
		edit func(*config.Config)
		// want is a substring of one error; "" means valid.
		want string
	}{
		{"valid", func(c *config.Config) {}, ""},
		{"defaults with a temp dir", func(c *config.Config) { d := c.DataDir; *c = config.Default(); c.DataDir = d }, ""},

		{"public_url empty", func(c *config.Config) { c.PublicURL = "" }, "public_url is empty"},
		{"public_url without scheme", func(c *config.Config) { c.PublicURL = "galactus.example.org" }, "public_url"},
		{"public_url other scheme", func(c *config.Config) { c.PublicURL = "ftp://galactus.example.org" }, "scheme must be https"},
		{"public_url with path", func(c *config.Config) { c.PublicURL = "https://example.org/galactus" }, "without path"},
		{"public_url with credentials", func(c *config.Config) { c.PublicURL = "https://u:p@example.org" }, "without path"},
		{"public_url no host", func(c *config.Config) { c.PublicURL = "https://:8420" }, "no host name"},
		{"public_url ip", func(c *config.Config) { c.PublicURL = "http://127.0.0.1:8420" }, "must be a DNS name"},
		{"public_url trailing slash", func(c *config.Config) { c.PublicURL = "https://example.org/" }, ""},

		{"preview ok", func(c *config.Config) { c.PreviewDomain = "galactus-preview.example.net" }, ""},
		{"preview sibling", func(c *config.Config) { c.PreviewDomain = "preview.example.org:8443" }, ""},
		{"preview same host", func(c *config.Config) { c.PreviewDomain = "Galactus.Example.org" }, "is the host of public_url"},
		{"preview child", func(c *config.Config) { c.PreviewDomain = "preview.galactus.example.org" }, "is below the host"},
		{"preview parent", func(c *config.Config) { c.PreviewDomain = "example.org" }, "is a parent of the host"},
		{"preview parent with port", func(c *config.Config) { c.PreviewDomain = "example.org:8443" }, "is a parent of the host"},
		{"preview with scheme", func(c *config.Config) { c.PreviewDomain = "https://preview.example.net" }, "bare DNS name"},
		{"preview wildcard", func(c *config.Config) { c.PreviewDomain = "*.preview.example.net" }, "bare DNS name"},
		{"preview ip", func(c *config.Config) { c.PreviewDomain = "192.0.2.1" }, "must be a DNS name"},

		{"node_url empty", func(c *config.Config) { c.NodeURL = "" }, "node_url is empty"},
		{"node_url no host", func(c *config.Config) { c.NodeURL = "https://:8421" }, "node_url \"https://:8421\" has no host"},
		{"node_url http", func(c *config.Config) { c.NodeURL = "http://example.org:8421" }, "scheme must be https"},
		{"node_url bare", func(c *config.Config) { c.NodeURL = "example.org:8421" }, "node_url"},

		{"listen without port", func(c *config.Config) { c.Listen = "127.0.0.1" }, "listen \"127.0.0.1\" must be host:port"},
		{"node_listen bad port", func(c *config.Config) { c.NodeListen = ":nope" }, "node_listen"},

		{"github token missing file", func(c *config.Config) { c.GitHubTokenFile = missing }, "github_token_file"},
		{"github token empty file", func(c *config.Config) { c.GitHubTokenFile = empty }, "is empty"},
		{"github token ok", func(c *config.Config) { c.GitHubTokenFile = pw1 }, ""},
		{"discord token missing file", func(c *config.Config) {
			c.Discord = config.Discord{TokenFile: missing, GuildID: "1", UserID: "2"}
		}, "discord.token_file"},
		{"discord without user", func(c *config.Config) { c.Discord = config.Discord{TokenFile: pw1, GuildID: "1"} }, "discord.user_id are required"},
		{"backup env file missing", func(c *config.Config) {
			c.Backup = config.Backup{Repository: "s3:https://h/test", PasswordFile: pw1, EnvFile: missing}
		}, "backup.env_file"},
		{"backup without password", func(c *config.Config) { c.Backup = config.Backup{Repository: "s3:https://h/test"} }, "backup.password_file is not"},
		{"production password missing", func(c *config.Config) {
			c.BackupProduction = config.Backup{Repository: "s3:https://h/prod", PasswordFile: missing}
		}, "backup_production.password_file"},

		{"backups differ", func(c *config.Config) {
			c.Backup = config.Backup{Repository: "s3:https://h/test", PasswordFile: pw1}
			c.BackupProduction = config.Backup{Repository: "s3:https://h/prod", PasswordFile: pw2}
		}, ""},
		{"backups same repository", func(c *config.Config) {
			c.Backup = config.Backup{Repository: "s3:https://h/bucket", PasswordFile: pw1}
			c.BackupProduction = config.Backup{Repository: "s3:https://h/bucket/", PasswordFile: pw2}
		}, "are the same"},
		{"only production backup", func(c *config.Config) {
			c.BackupProduction = config.Backup{Repository: "s3:https://h/prod", PasswordFile: pw2}
		}, ""},

		{"data dir empty", func(c *config.Config) { c.DataDir = "" }, "data_dir is empty"},
		{"data dir is a file", func(c *config.Config) { c.DataDir = notDir }, "is not a directory"},
		{"data dir below a file", func(c *config.Config) { c.DataDir = filepath.Join(notDir, "x", "y") }, "cannot be used"},
		{"data dir to be created", func(c *config.Config) { c.DataDir = filepath.Join(c.DataDir, "new", "deeper") }, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig(t)
			tc.edit(&cfg)
			err := Validate(cfg)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.want != "" && err == nil:
				t.Fatalf("no error, want one containing %q", tc.want)
			case tc.want != "" && !strings.Contains(err.Error(), tc.want):
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	cfg := validConfig(t)
	cfg.PublicURL = "nope"
	cfg.NodeURL = ""
	cfg.Listen = "x"
	err := Validate(cfg)
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"public_url", "node_url", "listen"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s:\n%v", want, err)
		}
	}
}

func TestDataDirNotWritable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	cfg := validConfig(t)
	if err := os.Chmod(cfg.DataDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(cfg.DataDir, 0o700) })
	err := Validate(cfg)
	if err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Fatalf("Validate = %v, want a not-writable error", err)
	}
}

func TestSecretFileNotReadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read anything")
	}
	cfg := validConfig(t)
	cfg.GitHubTokenFile = writeFile(t, "token\n")
	if err := os.Chmod(cfg.GitHubTokenFile, 0); err != nil {
		t.Fatal(err)
	}
	err := Validate(cfg)
	if err == nil || !strings.Contains(err.Error(), "github_token_file") || !strings.Contains(err.Error(), "readable") {
		t.Fatalf("Validate = %v, want a github_token_file error", err)
	}
}

func TestWarnings(t *testing.T) {
	has := func(r Report, sub string) bool {
		for _, w := range r.Warnings {
			if strings.Contains(w, sub) {
				return true
			}
		}
		return false
	}

	cfg := validConfig(t)
	cfg.Agents = map[string]string{"claude": "galactus-test-no-such-binary", "codex": ""}
	cfg.GalactusBin = "/nonexistent/galactus"
	cfg.TrustProxy = false // listen is loopback by default
	cfg.Sandbox.Disabled = true
	if err := os.Chmod(cfg.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	r := Check(cfg)
	if err := r.Err(); err != nil {
		t.Fatalf("warnings must not fail the check: %v", err)
	}
	for _, want := range []string{
		"agents.claude", "galactus_bin", "trust_proxy is false", "sandbox.disabled", "set to 0700 at start", "github_token_file is not set",
	} {
		if !has(r, want) {
			t.Errorf("no warning containing %q in:\n%s", want, strings.Join(r.Warnings, "\n"))
		}
	}
	if !has(r, "Settings > Integrations") {
		t.Error("the token warning does not say where the token can be set")
	}
	// A token entered in the console is a token.
	st, err := settings.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetGitHubToken("ghp_console"); err != nil {
		t.Fatal(err)
	}
	if has(Check(cfg), "github_token_file is not set") {
		t.Error("warned about a missing token although one is set in the console")
	}
	if has(r, "agents.codex") {
		t.Error("an agent without a configured binary is warned about")
	}

	cfg = validConfig(t)
	cfg.Listen = "0.0.0.0:8420"
	if r := Check(cfg); !has(r, "forge X-Forwarded-For") {
		t.Errorf("no warning for trust_proxy on a public listener:\n%s", strings.Join(r.Warnings, "\n"))
	}
	cfg.TrustProxy = false
	cfg.PublicURL = "http://galactus.example.org"
	if r := Check(cfg); !has(r, "is not https") || has(r, "trust_proxy") {
		t.Errorf("warnings for a plain http public listener:\n%s", strings.Join(r.Warnings, "\n"))
	}

	pw := writeFile(t, "pw\n")
	cfg = validConfig(t)
	cfg.Backup = config.Backup{Repository: "s3:https://h/test", PasswordFile: pw}
	cfg.BackupProduction = config.Backup{Repository: "s3:https://h/prod", PasswordFile: pw}
	if r := Check(cfg); r.Err() != nil || !has(r, "same password_file") {
		t.Errorf("shared backup password: err %v, warnings:\n%s", r.Err(), strings.Join(r.Warnings, "\n"))
	}
}

func TestSdNotify(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify.sock")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := notifyTo(path, "READY=1"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := conn.Read(buf)
	if err != nil || string(buf[:n]) != "READY=1" {
		t.Fatalf("read %q, %v", buf[:n], err)
	}
	if err := notifyTo("", "READY=1"); err != nil {
		t.Errorf("without a socket: %v, want nil", err)
	}
	if err := notifyTo(filepath.Join(t.TempDir(), "gone"), "READY=1"); err == nil {
		t.Error("a socket that does not exist gave no error")
	}
}

func TestJitter(t *testing.T) {
	d := 24 * time.Hour
	var differs bool
	first := jitter(d)
	for range 200 {
		j := jitter(d)
		if j < d-d/10 || j > d+d/10 {
			t.Fatalf("jitter(%v) = %v, outside 10%%", d, j)
		}
		differs = differs || j != first
	}
	if !differs {
		t.Error("jitter is constant")
	}
	if jitter(0) != 0 || jitter(-time.Second) != 0 {
		t.Error("jitter of nothing is not zero")
	}
}

func TestValidateUnixListen(t *testing.T) {
	dir := t.TempDir()
	file := writeFile(t, "x")
	for _, tc := range []struct{ listen, want string }{
		{"unix:" + filepath.Join(dir, "web.sock"), ""},
		{"unix:", "names no socket path"},
		{"unix:web.sock", "must be absolute"},
		{"unix:" + filepath.Join(dir, "missing", "web.sock"), "must exist"},
		{"unix:" + file, "is not a socket"},
		{"unix:/" + strings.Repeat("a", 120), "limit is 107"},
	} {
		cfg := validConfig(t)
		cfg.Listen = tc.listen
		err := Validate(cfg)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("listen %q: %v, want %q", tc.listen, err, tc.want)
		}
	}
	cfg := validConfig(t)
	cfg.Listen = "unix:" + filepath.Join(dir, "web.sock")
	cfg.TrustProxy = false
	if r := Check(cfg); len(r.Errors) != 0 || !strings.Contains(strings.Join(r.Warnings, "\n"), "is a unix socket") {
		t.Errorf("unix socket without trust_proxy: %+v", r)
	}
}

func TestEnvironmentSwitches(t *testing.T) {
	warned := func() string { return strings.Join(Check(validConfig(t)).Warnings, "\n") }
	for _, v := range []string{"", "open", "allowlist", "shared"} {
		t.Setenv("GALACTUS_SANDBOX_EGRESS", v)
		if w := warned(); strings.Contains(w, "GALACTUS_SANDBOX_EGRESS") {
			t.Errorf("EGRESS=%q warned: %s", v, w)
		}
	}
	t.Setenv("GALACTUS_SANDBOX_EGRESS", "allow-list")
	t.Setenv("GALACTUS_SANDBOX_NIX", "yes")
	w := warned()
	if !strings.Contains(w, `GALACTUS_SANDBOX_EGRESS="allow-list"`) || !strings.Contains(w, `GALACTUS_SANDBOX_NIX="yes"`) {
		t.Errorf("unknown values not warned about: %s", w)
	}
	if err := Validate(validConfig(t)); err != nil {
		t.Errorf("unknown switch values must only warn: %v", err)
	}
	t.Setenv("GALACTUS_SANDBOX_NIX", "off")
	if w := warned(); strings.Contains(w, "GALACTUS_SANDBOX_NIX") {
		t.Errorf("NIX=off warned: %s", w)
	}
}

// Credential files of a feature that is not configured otherwise do not keep
// galactusd from starting; the same files with the feature configured do.
func TestUnusedCredentialFilesOnlyWarn(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	cfg := validConfig(t)
	cfg.Backup = config.Backup{PasswordFile: missing, EnvFile: missing}
	cfg.BackupProduction = config.Backup{PasswordFile: missing, EnvFile: missing}
	cfg.Discord = config.Discord{TokenFile: missing}
	r := Check(cfg)
	if err := r.Err(); err != nil {
		t.Fatalf("credential files of unconfigured features fail the check: %v", err)
	}
	for _, want := range []string{"backup has a password_file", "backup_production has a password_file", "the Discord bot is off"} {
		found := false
		for _, w := range r.Warnings {
			found = found || strings.Contains(w, want)
		}
		if !found {
			t.Errorf("no warning containing %q in:\n%s", want, strings.Join(r.Warnings, "\n"))
		}
	}

	cfg.Backup.Repository = "s3:https://h/test"
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "backup.password_file") || strings.Contains(err.Error(), "backup_production") {
		t.Fatalf("a repository with an unreadable password file: %v", err)
	}
	cfg.Backup = config.Backup{}
	cfg.Discord.GuildID = "1"
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "discord.token_file") {
		t.Fatalf("a configured Discord bot with an unreadable token file: %v", err)
	}
}
