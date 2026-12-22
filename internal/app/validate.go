package app

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/settings"
)

// Report is the result of checking a configuration. Errors keep galactusd
// from starting; warnings are logged and it starts anyway.
type Report struct {
	Errors   []string
	Warnings []string
}

// Err joins the errors into one, or returns nil when there are none.
func (r Report) Err() error {
	if len(r.Errors) == 0 {
		return nil
	}
	errs := make([]error, len(r.Errors))
	for i, e := range r.Errors {
		errs[i] = errors.New(e)
	}
	return fmt.Errorf("invalid configuration:\n%w", errors.Join(errs...))
}

func (r *Report) errf(format string, args ...any) {
	r.Errors = append(r.Errors, fmt.Sprintf(format, args...))
}
func (r *Report) warnf(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

// Validate checks cfg and returns every problem that would keep galactusd
// from working, each with what to change. Use Check to also get the
// warnings. It changes nothing on disk except for a probe file that it
// creates and removes in an existing data directory.
func Validate(cfg config.Config) error {
	return Check(cfg).Err()
}

// Check is Validate with the warnings.
func Check(cfg config.Config) Report {
	var r Report
	uiHost := checkPublicURL(&r, cfg)
	checkPreviewDomain(&r, cfg, uiHost)
	checkNodeURL(&r, cfg)
	checkListen(&r, cfg)
	checkSecrets(&r, cfg)
	checkBackups(&r, cfg)
	checkBinaries(&r, cfg)
	checkDataDir(&r, cfg)
	checkEnvironment(&r)
	return r
}

// checkPublicURL returns the lower-case host name of public_url, or "" when
// it has none.
func checkPublicURL(r *Report, cfg config.Config) string {
	if cfg.PublicURL == "" {
		r.errf(`public_url is empty: set it to the address browsers use, e.g. "https://galactus.example.org"`)
		return ""
	}
	u, err := url.Parse(cfg.PublicURL)
	if err != nil {
		r.errf("public_url %q is not a URL: %v", cfg.PublicURL, err)
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		r.errf(`public_url %q: the scheme must be https (or http for localhost), e.g. "https://galactus.example.org"`, cfg.PublicURL)
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		r.errf("public_url %q has no host name", cfg.PublicURL)
		return ""
	}
	// It is the WebAuthn origin and the origin every API request is compared
	// against, and an origin has no path.
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		r.errf("public_url %q must be only scheme://host[:port], without path, query or credentials", cfg.PublicURL)
	}
	if net.ParseIP(host) != nil {
		// WebAuthn binds passkeys to a domain name (the relying party ID).
		r.errf(`public_url %q: the host must be a DNS name, not an IP address, because passkeys are bound to a domain; for a local setup use "http://localhost:<port>"`, cfg.PublicURL)
	}
	if u.Scheme == "http" && !loopbackName(host) {
		r.warnf("public_url %q is not https: browsers refuse passkeys on it and the login cookie travels in clear text", cfg.PublicURL)
	}
	return host
}

func checkPreviewDomain(r *Report, cfg config.Config, uiHost string) {
	raw := cfg.PreviewDomain
	if raw == "" {
		return
	}
	if strings.Contains(raw, "://") || strings.ContainsAny(raw, "/*?# ") {
		r.errf(`preview_domain %q must be a bare DNS name, optionally with :port (e.g. "preview.example.org"); the wildcard is implied`, raw)
		return
	}
	host := strings.ToLower(raw)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" || net.ParseIP(host) != nil {
		r.errf("preview_domain %q must be a DNS name: every preview is served on a subdomain of it", raw)
		return
	}
	if uiHost == "" {
		return
	}
	// Previews run agent-written pages. On the UI's host, or on a host that
	// can set cookies for it (or the other way round), such a page could
	// reach the UI's session.
	switch {
	case host == uiHost:
		r.errf("preview_domain %q is the host of public_url: use a different domain for previews", raw)
	case strings.HasSuffix(host, "."+uiHost):
		r.errf("preview_domain %q is below the host of public_url (%s): use a domain that is neither a parent nor a child of it", raw, uiHost)
	case strings.HasSuffix(uiHost, "."+host):
		r.errf("preview_domain %q is a parent of the host of public_url (%s): use a domain that is neither a parent nor a child of it", raw, uiHost)
	}
}

func checkNodeURL(r *Report, cfg config.Config) {
	if cfg.NodeURL == "" {
		r.errf(`node_url is empty: set it to the address nodes dial, e.g. "https://galactus.example.org:8421"`)
		return
	}
	u, err := url.Parse(cfg.NodeURL)
	if err != nil {
		r.errf("node_url %q is not a URL: %v", cfg.NodeURL, err)
		return
	}
	if u.Scheme != "https" {
		r.errf(`node_url %q: the scheme must be https (the node listener always speaks TLS), e.g. "https://galactus.example.org:8421"`, cfg.NodeURL)
	}
	if u.Hostname() == "" {
		r.errf("node_url %q has no host name: enrolment commands and node certificates need one", cfg.NodeURL)
	}
}

func checkListen(r *Report, cfg config.Config) {
	checkAddr(r, "node_listen", cfg.NodeListen)
	if path, ok := unixSocketPath(cfg.Listen); ok {
		checkSocketPath(r, cfg, path)
		return
	}
	webHost, ok := checkAddr(r, "listen", cfg.Listen)
	if !ok {
		return
	}
	loopback := loopbackName(webHost)
	// The API rate-limits by client address. Behind a proxy on the same
	// machine every client looks like the proxy unless trust_proxy is set;
	// directly on the network, trust_proxy lets any client pick its address.
	if loopback && !cfg.TrustProxy {
		r.warnf("listen %q is loopback, so a reverse proxy is expected in front, but trust_proxy is false: rate limits then treat all clients as one. Set trust_proxy to true if a proxy sets X-Forwarded-For", cfg.Listen)
	}
	if !loopback && cfg.TrustProxy {
		r.warnf("trust_proxy is true but listen %q is reachable without the proxy: clients can then forge X-Forwarded-For. Listen on 127.0.0.1 or firewall the port", cfg.Listen)
	}
}

func checkAddr(r *Report, name, addr string) (host string, ok bool) {
	if addr == "" {
		r.errf(`%s is empty: set it to host:port, e.g. "127.0.0.1:8420"`+unixHint(name), name)
		return "", false
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		r.errf(`%s %q must be host:port (e.g. "127.0.0.1:8420" or ":8421")`+unixHint(name)+`: %v`, name, addr, err)
		return "", false
	}
	if _, err := net.LookupPort("tcp", port); err != nil {
		r.errf("%s %q: %q is not a port", name, addr, port)
		return "", false
	}
	return host, true
}

func checkSecrets(r *Report, cfg config.Config) {
	secret := func(name, path string) {
		if path == "" {
			return
		}
		v, err := config.Secret(path)
		switch {
		case err != nil:
			r.errf("%s: %v. The file must exist and be readable by the user galactusd runs as", name, err)
		case strings.TrimSpace(v) == "":
			r.errf("%s %s is empty", name, path)
		}
	}
	readable := func(name, path string) {
		if path == "" {
			return
		}
		f, err := os.Open(path)
		if err != nil {
			r.errf("%s: %v. The file must exist and be readable by the user galactusd runs as", name, err)
			return
		}
		f.Close()
	}
	secret("github_token_file", cfg.GitHubTokenFile)
	// A credential file of a feature that is not configured otherwise is
	// not an error: the example configuration names such files before they
	// exist, and that must not keep galactusd from starting.
	if discordUnconfigured(cfg) {
		r.warnf("discord.token_file %s cannot be read and discord.guild_id and discord.user_id are not set: the Discord bot is off", cfg.Discord.TokenFile)
	} else {
		secret("discord.token_file", cfg.Discord.TokenFile)
		if cfg.Discord.TokenFile != "" && (cfg.Discord.GuildID == "" || cfg.Discord.UserID == "") {
			r.errf("discord.token_file is set, so discord.guild_id and discord.user_id are required: the bot obeys exactly one user in one guild")
		}
	}
	// Without a repository the backup credentials are not used; checkBackups
	// warns about them.
	if cfg.Backup.Repository != "" {
		secret("backup.password_file", cfg.Backup.PasswordFile)
		readable("backup.env_file", cfg.Backup.EnvFile)
	}
	if cfg.BackupProduction.Repository != "" {
		secret("backup_production.password_file", cfg.BackupProduction.PasswordFile)
		readable("backup_production.env_file", cfg.BackupProduction.EnvFile)
	}

	if cfg.GitHubTokenFile == "" {
		// A token entered in the console lives in the data directory.
		if fi, err := os.Stat(filepath.Join(settings.Dir(cfg), "github-token")); err != nil || fi.Size() == 0 {
			r.warnf("github_token_file is not set: projects cannot be cloned from, pushed to or created on GitHub until a token is set in the console under Settings > Integrations")
		}
	}
}

// discordUnconfigured reports a Discord section that names a token file
// which cannot be read and nothing else. New starts without the bot then.
func discordUnconfigured(cfg config.Config) bool {
	d := cfg.Discord
	if d.TokenFile == "" || d.GuildID != "" || d.UserID != "" {
		return false
	}
	_, err := config.Secret(d.TokenFile)
	return err != nil
}

func checkBackups(r *Report, cfg config.Config) {
	t, p := cfg.Backup, cfg.BackupProduction
	for _, b := range []struct {
		name string
		b    config.Backup
	}{{"backup", t}, {"backup_production", p}} {
		if b.b.Repository != "" && b.b.PasswordFile == "" {
			r.errf("%s.repository is set but %s.password_file is not: restic repositories are always encrypted", b.name, b.name)
		}
		if b.b.Repository == "" && (b.b.PasswordFile != "" || b.b.EnvFile != "") {
			r.warnf("%s has a password_file or env_file but no repository: the files are not read and backups of these targets are off", b.name)
		}
	}
	if t.Repository == "" || p.Repository == "" {
		return
	}
	// Test servers hold the credentials of the test repository. If that were
	// also where production backups go, root on a test server could read or
	// delete them.
	if sameRepository(t.Repository, p.Repository) {
		r.errf("backup.repository and backup_production.repository are the same (%s): production backups need their own repository with their own credentials", t.Repository)
		return
	}
	if samePath(t.PasswordFile, p.PasswordFile) {
		r.warnf("backup and backup_production use the same password_file: a test server that learns it can decrypt production backups it gets hold of")
	}
	if t.EnvFile != "" && samePath(t.EnvFile, p.EnvFile) {
		r.warnf("backup and backup_production use the same env_file: test servers then hold storage credentials that reach the production repository")
	}
}

func sameRepository(a, b string) bool {
	norm := func(s string) string { return strings.TrimRight(strings.TrimSpace(s), "/") }
	return norm(a) == norm(b)
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

// checkBinaries only warns: an agent CLI that is not installed makes its
// provider unusable, nothing else.
func checkBinaries(r *Report, cfg config.Config) {
	kinds := make([]string, 0, len(cfg.Agents))
	for k := range cfg.Agents {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		bin := cfg.Agents[k]
		if bin == "" {
			continue
		}
		if _, err := exec.LookPath(bin); err != nil {
			r.warnf("agents.%s: %q not found (%v): sessions with this agent will fail to start. Install it, put it on galactusd's PATH or set an absolute path", k, bin, unwrapExec(err))
		}
	}
	if cfg.GalactusBin == "" {
		r.warnf("galactus_bin is empty: agents have no `galactus` command in their sandbox")
	} else if _, err := exec.LookPath(cfg.GalactusBin); err != nil {
		r.warnf("galactus_bin: %q not found (%v): agents will have no `galactus` command (nodes, previews, questions, deployments)", cfg.GalactusBin, unwrapExec(err))
	}
	if cfg.Sandbox.Disabled {
		r.warnf("sandbox.disabled is true: agents run as the galactusd user with access to everything it can read, including its credentials. Development only")
	}
}

func unwrapExec(err error) error {
	var ee *exec.Error
	if errors.As(err, &ee) {
		return ee.Err
	}
	return err
}

func checkDataDir(r *Report, cfg config.Config) {
	dir := cfg.DataDir
	if dir == "" {
		r.errf(`data_dir is empty: set it to the directory that holds all state, e.g. "/var/lib/galactus"`)
		return
	}
	if !filepath.IsAbs(dir) {
		r.warnf("data_dir %q is relative: it depends on the directory galactusd is started in", dir)
	}
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// It is created (0700) at start. Find out now whether that can work.
		parent := filepath.Dir(filepath.Clean(dir))
		for {
			pfi, perr := os.Stat(parent)
			if perr == nil {
				if !pfi.IsDir() {
					r.errf("data_dir %s cannot be created: %s is not a directory", dir, parent)
				}
				return
			}
			if !errors.Is(perr, os.ErrNotExist) || parent == filepath.Dir(parent) {
				r.errf("data_dir %s cannot be created: %v", dir, perr)
				return
			}
			parent = filepath.Dir(parent)
		}
	case err != nil:
		r.errf("data_dir %s cannot be used: %v", dir, err)
	case !fi.IsDir():
		r.errf("data_dir %s is not a directory", dir)
	default:
		if err := probeWritable(dir); err != nil {
			r.errf("data_dir %s is not writable for this user (%v): chown it to the user galactusd runs as", dir, err)
		}
		if perm := fi.Mode().Perm(); perm&0o077 != 0 {
			r.warnf("data_dir %s has mode %04o; it holds keys and logins and is set to 0700 at start", dir, perm)
		}
	}
}

// probeWritable creates and removes a file in dir. Permission bits alone do
// not tell: read-only mounts, ACLs and systemd's ProtectSystem decide too.
func probeWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".galactus-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

func loopbackName(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func unixHint(name string) string {
	if name != "listen" {
		return ""
	}
	return ` or "unix:/run/galactus/web.sock"`
}

func checkSocketPath(r *Report, cfg config.Config, path string) {
	switch {
	case path == "":
		r.errf(`listen %q names no socket path: use e.g. "unix:/run/galactus/web.sock"`, cfg.Listen)
		return
	case !filepath.IsAbs(path):
		r.errf("listen %q: the socket path must be absolute", cfg.Listen)
		return
	// sun_path holds 108 bytes on Linux including the terminating NUL.
	case len(path) > 107:
		r.errf("listen %q: the socket path is %d bytes long, the limit is 107", cfg.Listen, len(path))
		return
	}
	dir := filepath.Dir(path)
	if fi, err := os.Stat(dir); err != nil {
		r.errf("listen %q: the directory of the socket must exist (with systemd: RuntimeDirectory=): %v", cfg.Listen, err)
	} else if !fi.IsDir() {
		r.errf("listen %q: %s is not a directory", cfg.Listen, dir)
	}
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket == 0 {
		r.errf("listen %q: %s exists and is not a socket; galactusd does not replace it", cfg.Listen, path)
	}
	// Only a reverse proxy connects to a socket, so every client address
	// comes from its X-Forwarded-For.
	if !cfg.TrustProxy {
		r.warnf("listen %q is a unix socket, so a reverse proxy is in front, but trust_proxy is false: rate limits then treat all clients as one. Set trust_proxy to true", cfg.Listen)
	}
}

// checkEnvironment looks at the switches that are read from the environment
// by internal/session and internal/sandbox (the NixOS module always sets
// them). They are those packages' to interpret and to refuse; a value that
// is not known here is only pointed out, so that a typo does not go unseen
// where the reading package falls back to a default.
func checkEnvironment(r *Report) {
	for _, sw := range []struct {
		name  string
		known []string
	}{
		{"GALACTUS_SANDBOX_EGRESS", []string{"open", "allowlist", "shared"}},
		{"GALACTUS_SANDBOX_NIX", []string{"on", "off"}},
	} {
		v, set := os.LookupEnv(sw.name)
		if !set || v == "" {
			continue
		}
		known := false
		for _, k := range sw.known {
			known = known || v == k
		}
		if !known {
			r.warnf("environment: %s=%q is not one of %s", sw.name, v, strings.Join(sw.known, ", "))
		}
	}
}
