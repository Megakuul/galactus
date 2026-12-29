package project

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// passEnv are the only variables of galactusd's environment that reach git.
// Everything else (including anything a parent process might have set, such as
// GIT_DIR or credential helpers) is dropped.
var passEnv = []string{
	"PATH", "TMPDIR",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "NIX_SSL_CERT_FILE", "GIT_SSL_CAINFO",
	"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy",
}

// gitOpts tunes one git invocation.
type gitOpts struct {
	// auth is the GitHub repository ("owner/name") the command talks to; its
	// token is added for this one command. Only ever set for commands that
	// run in repositories the control plane owns (repo.git, the global
	// config clone), never in a session checkout.
	auth  string
	stdin []byte
	env   []string // extra variables
	// stdout, if set, receives the output instead of the returned buffer
	// (packs, which can be large).
	stdout io.Writer
	// waitDelay is how long after its end, or that of the context, git's
	// children may hold on to its output; 0 is for ever.
	waitDelay time.Duration
	// memory bounds what git allocates; 0 is no bound.
	memory uint64
}

// git runs the git binary in dir with a scrubbed environment and returns
// trimmed stdout.
func (s *Service) git(ctx context.Context, dir string, args ...string) (string, error) {
	return s.gitWith(ctx, dir, gitOpts{}, args...)
}

// gitAuth is git with the token for ghRepo ("owner/name").
func (s *Service) gitAuth(ctx context.Context, dir, ghRepo string, args ...string) (string, error) {
	return s.gitWith(ctx, dir, gitOpts{auth: ghRepo}, args...)
}

func (s *Service) gitWith(ctx context.Context, dir string, o gitOpts, args ...string) (string, error) {
	out, err := s.gitBytes(ctx, dir, o, args...)
	return strings.TrimRight(string(out), "\n"), err
}

// gitBytes returns stdout unmodified, for file contents.
func (s *Service) gitBytes(ctx context.Context, dir string, o gitOpts, args ...string) ([]byte, error) {
	env, token, err := s.gitEnv(ctx, o.auth)
	if err != nil {
		return nil, err
	}
	defer s.reading(dir)()
	cmd := exec.CommandContext(ctx, s.gitBin, args...)
	cmd.Dir = dir
	cmd.Env = append(env, o.env...)
	cmd.WaitDelay = o.waitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	if o.stdout != nil {
		cmd.Stdout = o.stdout
	}
	cmd.Stderr = &stderr
	if o.stdin != nil {
		cmd.Stdin = bytes.NewReader(o.stdin)
	}
	err = cmd.Start()
	if err == nil {
		if o.memory > 0 {
			// It has just started and read nothing of the agent's yet.
			if lerr := limitMemory(cmd.Process.Pid, o.memory); lerr != nil {
				s.warn("project: git runs without a memory limit", "err", lerr)
			}
		}
		err = cmd.Wait()
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		msg = scrubToken(msg, token)
		return nil, &gitError{args: args, msg: msg, err: err}
	}
	return stdout.Bytes(), nil
}

type gitError struct {
	args []string
	msg  string
	err  error
}

func (e *gitError) Error() string {
	sub := ""
	if len(e.args) > 0 {
		sub = e.args[0]
	}
	if e.msg == "" {
		return fmt.Sprintf("git %s: %v", sub, e.err)
	}
	return fmt.Sprintf("git %s: %v: %s", sub, e.err, e.msg)
}

func (e *gitError) Unwrap() error { return e.err }

// gitEnv builds the environment of a git process. Configuration is pinned:
// no system or global config, no hooks, no prompts, no ext:: transport.
//
// The token, when requested, travels as command-scoped configuration through
// GIT_CONFIG_COUNT (not argv, which /proc exposes to everyone), as an
// http.extraHeader scoped to the GitHub git URL. Git never writes it to any
// config file, remote URL or credential store.
func (s *Service) gitEnv(ctx context.Context, auth string) (env []string, token string, err error) {
	env = []string{
		"HOME=" + os.DevNull,
		"XDG_CONFIG_HOME=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"SSH_ASKPASS=",
		"LC_ALL=C",
	}
	name, email := s.committer(ctx)
	env = append(env,
		"GIT_AUTHOR_NAME="+name,
		"GIT_AUTHOR_EMAIL="+email,
		"GIT_COMMITTER_NAME="+name,
		"GIT_COMMITTER_EMAIL="+email,
	)
	for _, k := range passEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	cfg := [][2]string{
		{"core.hooksPath", os.DevNull},
		{"protocol.ext.allow", "never"},
		{"credential.helper", ""},
		{"init.defaultBranch", "main"},
		// Snapshots rely on what is in repo.git (share.go), so what nothing
		// refers to any more is kept, in one pack.
		{"gc.pruneExpire", "never"},
		// A stalled transfer on a poor connection is abandoned instead of
		// holding the project lock for curl's default of forever.
		{"http.lowSpeedLimit", "1000"},
		{"http.lowSpeedTime", "60"},
	}
	if auth != "" {
		token, err = s.token(ctx, auth)
		if err != nil {
			return nil, "", err
		}
		if token != "" {
			basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
			cfg = append(cfg, [2]string{
				"http." + strings.TrimRight(s.GitHubGit, "/") + "/.extraHeader",
				"Authorization: Basic " + basic,
			})
		}
	}
	env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(len(cfg)))
	for i, kv := range cfg {
		n := strconv.Itoa(i)
		env = append(env, "GIT_CONFIG_KEY_"+n+"="+kv[0], "GIT_CONFIG_VALUE_"+n+"="+kv[1])
	}
	return env, token, nil
}

// token is the GitHub token in force now for repo ("owner/name"), or the main
// one for "". It is read at every use and never kept, so one that is replaced
// or removed takes effect at once. The exception are the tokens of a GitHub
// App, which GitHub makes for an hour (githubapp.go).
func (s *Service) token(ctx context.Context, repo string) (string, error) {
	owner, _, _ := strings.Cut(repo, "/")
	inst, appErr := s.installationFor(ctx, owner)
	if inst != nil {
		return s.installationToken(ctx, owner, *inst)
	}
	t, err := s.ownToken(owner)
	if err == nil && t == "" && appErr != nil {
		return "", appErr
	}
	return t, err
}

// ownToken is the token somebody entered for the repositories of owner, or
// the main one.
func (s *Service) ownToken(owner string) (string, error) {
	if owner != "" && s.TokenFor != nil {
		t, err := s.TokenFor(owner)
		if err != nil {
			return "", fmt.Errorf("read GitHub token: %w", err)
		}
		return t, nil
	}
	if s.TokenSource != nil {
		t, err := s.TokenSource()
		if err != nil {
			return "", fmt.Errorf("read GitHub token: %w", err)
		}
		return t, nil
	}
	if s.cfg.GitHubTokenFile == "" {
		return "", nil
	}
	t, err := secretFile(s.cfg.GitHubTokenFile)
	if err != nil {
		return "", fmt.Errorf("read GitHub token: %w", err)
	}
	return t, nil
}

// identity is the repository owner and the commit identity in force now.
func (s *Service) identity() (owner, name, email string) {
	owner, name, email = s.cfg.GitHubOwner, s.cfg.GitName, s.cfg.GitEmail
	if s.Identity == nil {
		return owner, name, email
	}
	o, n, e := s.Identity()
	if n != "" {
		name = n
	}
	if e != "" {
		email = e
	}
	return o, name, email
}

// committer is who a commit made under ctx is made as: the user ctx acts for,
// if they set an identity of their own, otherwise the installation.
func (s *Service) committer(ctx context.Context) (name, email string) {
	_, name, email = s.identity()
	if s.UserIdentity != nil {
		if n, e := s.UserIdentity(core.Actor(ctx)); n != "" && e != "" {
			return n, e
		}
	}
	return name, email
}

// revParse resolves ref in the repository at dir; "" if it does not exist.
func (s *Service) revParse(ctx context.Context, dir, ref string) (string, error) {
	out, err := s.git(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		var ge *gitError
		if errors.As(err, &ge) {
			var ee *exec.ExitError
			if errors.As(ge.err, &ee) && ee.ExitCode() == 1 {
				return "", nil
			}
		}
		return "", err
	}
	return out, nil
}

// remoteURL is the URL of a GitHub repository ("owner/name"). It never
// contains credentials.
func (s *Service) remoteURL(repo string) string {
	return strings.TrimRight(s.GitHubGit, "/") + "/" + repo + ".git"
}

// scrubToken removes the token from text git or a remote printed: as it is,
// with any of its bytes percent-encoded (URLs), and in the base64 forms git
// is handed (the Basic header value) or a server might echo.
func scrubToken(msg, token string) string {
	if token == "" {
		return msg
	}
	for _, form := range []string{
		base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token)),
		base64.RawStdEncoding.EncodeToString([]byte("x-access-token:" + token)),
		base64.StdEncoding.EncodeToString([]byte(token)),
		base64.RawStdEncoding.EncodeToString([]byte(token)),
		url.QueryEscape(token),
	} {
		msg = strings.ReplaceAll(msg, form, "***")
	}
	var re strings.Builder
	for _, c := range []byte(token) {
		fmt.Fprintf(&re, "(?:%s|%%(?i:%02x))", regexp.QuoteMeta(string([]byte{c})), c)
	}
	if r, err := regexp.Compile(re.String()); err == nil {
		msg = r.ReplaceAllString(msg, "***")
	} else {
		msg = strings.ReplaceAll(msg, token, "***")
	}
	return msg
}
