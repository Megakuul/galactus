package e2e

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const githubToken = "ghp_e2eSECRETtoken0123456789"

// orgToken is the only token the repositories of the organisation "acme"
// accept; it belongs to the user "org-bot".
const orgToken = "ghp_e2eORGtoken9876543210"

func tokenOf(owner string) string {
	if owner == "acme" {
		return orgToken
	}
	return githubToken
}

// fakeGitHub is GitHub as far as Galactus uses it: the REST endpoints for
// repositories and pull requests, and git over smart HTTP on bare
// repositories, both refusing requests without the token. Git goes through
// HTTP (not file://) on purpose: a session that tries to push by itself must
// fail for the reason it fails against the real GitHub, a missing credential.
type fakeGitHub struct {
	t       testing.TB
	root    string // bare repositories: <root>/<owner>/<name>.git
	format  string // their object format
	srv     *httptest.Server
	backend http.Handler

	mu    sync.Mutex
	pulls []map[string]any
	// pushes records every authenticated git-receive-pack request path;
	// denied counts git requests that came without the token.
	pushes []string
	denied []string
	calls  []string
}

func newFakeGitHub(t testing.TB, dir string) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{t: t, root: filepath.Join(dir, "repos"), format: "sha1"}
	if err := os.MkdirAll(g.root, 0o755); err != nil {
		t.Fatal(err)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gitPath, _ = filepath.EvalSymlinks(gitPath)
	backend := filepath.Join(filepath.Dir(gitPath), "..", "libexec", "git-core", "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		if out, err2 := exec.Command("git", "--exec-path").Output(); err2 == nil {
			backend = filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
		}
	}
	if _, err := os.Stat(backend); err != nil {
		t.Fatalf("git-http-backend not found: %v", err)
	}
	g.backend = &cgi.Handler{
		Path: backend,
		Root: "/git",
		Env: []string{
			"GIT_PROJECT_ROOT=" + g.root,
			"GIT_HTTP_EXPORT_ALL=1",
			"REMOTE_USER=galactus", // enables receive-pack
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull,
			"HOME=" + os.DevNull,
		},
		InheritEnv: []string{"PATH"},
	}
	g.srv = httptest.NewServer(g)
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGitHub) apiURL() string { return g.srv.URL + "/api" }
func (g *fakeGitHub) gitURL() string { return g.srv.URL + "/git" }

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/git/"):
		g.serveGit(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		g.serveAPI(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (g *fakeGitHub) serveGit(w http.ResponseWriter, r *http.Request) {
	owner, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/git/"), "/")
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tokenOf(owner)))
	if r.Header.Get("Authorization") != want {
		g.mu.Lock()
		g.denied = append(g.denied, r.Method+" "+r.URL.RequestURI())
		g.mu.Unlock()
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
		g.mu.Lock()
		g.pushes = append(g.pushes, r.URL.Path)
		g.mu.Unlock()
	}
	g.backend.ServeHTTP(w, r)
}

func (g *fakeGitHub) serveAPI(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api")
	g.calls = append(g.calls, r.Method+" "+path)
	parts := strings.Split(strings.Trim(path, "/"), "/")
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	ok := got == githubToken
	if parts[0] == "app" {
		ok = strings.Count(got, ".") == 2 // a JWT; internal/project checks its signature
	} else if path == "/user" {
		ok = ok || got == orgToken
	} else if len(parts) > 1 {
		ok = got == tokenOf(parts[1])
	}
	if !ok {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"message":"Bad credentials"}`)
		return
	}
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	switch {
	case path == "/app":
		fmt.Fprint(w, `{"name":"my-galactus","html_url":"https://github.test/apps/my-galactus"}`)
	case path == "/app/installations":
		fmt.Fprint(w, `[{"id":7,"account":{"login":"acme","type":"Organization"},"permissions":{"contents":"write","pull_requests":"write"},"suspended_at":null,"updated_at":"2026-01-01T00:00:00Z"}]`)
	case r.Method == "POST" && path == "/app/installations/7/access_tokens":
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"token": orgToken, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	case r.Method == "GET" && path == "/user" && got == orgToken:
		fmt.Fprint(w, `{"login":"org-bot"}`)
	case r.Method == "GET" && path == "/user":
		fmt.Fprint(w, `{"login":"me"}`)
	case r.Method == "POST" && (path == "/user/repos" || len(parts) == 3 && parts[0] == "orgs"):
		owner := "me"
		if parts[0] == "orgs" {
			owner = parts[1]
		}
		name, _ := in["name"].(string)
		bare := filepath.Join(g.root, owner, name+".git")
		if _, err := os.Stat(bare); err == nil {
			w.WriteHeader(422)
			fmt.Fprint(w, `{"message":"Repository creation failed.","errors":[{"message":"name already exists on this account"}]}`)
			return
		}
		if out, err := hostGit("", "init", "--quiet", "--bare", "--object-format="+g.format, "-b", "main", bare); err != nil {
			w.WriteHeader(500)
			fmt.Fprintf(w, `{"message":%q}`, out)
			return
		}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"full_name": owner + "/" + name, "private": in["private"], "default_branch": "main"})
	case len(parts) == 4 && parts[0] == "repos" && parts[3] == "pulls" && r.Method == "GET":
		head := r.URL.Query().Get("head")
		out := []map[string]any{}
		for _, p := range g.pulls {
			if p["_repo"] == parts[1]+"/"+parts[2] && (head == "" || p["_head"] == head) && p["state"] == "open" {
				out = append(out, p)
			}
		}
		json.NewEncoder(w).Encode(out)
	case len(parts) == 4 && parts[0] == "repos" && parts[3] == "pulls" && r.Method == "POST":
		n := len(g.pulls) + 1
		head, _ := in["head"].(string)
		pr := map[string]any{
			"number": n, "state": "open", "title": in["title"], "body": in["body"],
			"html_url": fmt.Sprintf("https://github.test/%s/%s/pull/%d", parts[1], parts[2], n),
			"head":     map[string]any{"ref": head}, "base": map[string]any{"ref": in["base"]},
			"_head": parts[1] + ":" + head, "_repo": parts[1] + "/" + parts[2],
		}
		g.pulls = append(g.pulls, pr)
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(pr)
	case len(parts) == 5 && parts[0] == "repos" && parts[3] == "pulls" && r.Method == "PATCH":
		n, _ := strconv.Atoi(parts[4])
		if n < 1 || n > len(g.pulls) {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		pr := g.pulls[n-1]
		if v, ok := in["title"]; ok {
			pr["title"] = v
		}
		if v, ok := in["body"]; ok {
			pr["body"] = v
		}
		json.NewEncoder(w).Encode(pr)
	default:
		w.WriteHeader(404)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

// pullRequests returns a copy of the pull requests opened so far.
func (g *fakeGitHub) pullRequests() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]map[string]any, len(g.pulls))
	for i, p := range g.pulls {
		c := map[string]any{}
		for k, v := range p {
			c[k] = v
		}
		out[i] = c
	}
	return out
}

func (g *fakeGitHub) deniedGit() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.denied...)
}

func (g *fakeGitHub) bare(repo string) string { return filepath.Join(g.root, repo+".git") }

// seed creates an existing repository "owner/name" with the given files on
// its default branch, as if the user had made it on GitHub before.
func (g *fakeGitHub) seed(repo, branch string, files map[string]string) {
	g.t.Helper()
	bare := g.bare(repo)
	if out, err := hostGit("", "init", "--quiet", "--bare", "--object-format="+g.format, "-b", branch, bare); err != nil {
		g.t.Fatalf("git init: %v\n%s", err, out)
	}
	work, err := os.MkdirTemp(filepath.Dir(g.root), "seed")
	if err != nil {
		g.t.Fatal(err)
	}
	defer os.RemoveAll(work)
	steps := [][]string{{"init", "--quiet", "--object-format=" + g.format, "-b", branch, "."}}
	for p, c := range files {
		full := filepath.Join(work, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			g.t.Fatal(err)
		}
	}
	steps = append(steps, []string{"add", "-A"}, []string{"commit", "--quiet", "-m", "initial"}, []string{"push", "--quiet", bare, branch})
	for _, s := range steps {
		if out, err := hostGit(work, s...); err != nil {
			g.t.Fatalf("git %v: %v\n%s", s, err, out)
		}
	}
}

// branches lists the branches of a repository on the fake GitHub.
func (g *fakeGitHub) branches(repo string) []string {
	g.t.Helper()
	out, err := hostGit(g.bare(repo), "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		g.t.Fatalf("for-each-ref: %v\n%s", err, out)
	}
	return strings.Fields(out)
}

// show returns the content of path at ref of a repository on the fake GitHub.
func (g *fakeGitHub) show(repo, ref, path string) (string, error) {
	return hostGit(g.bare(repo), "show", ref+":"+path)
}

func (g *fakeGitHub) rev(repo, ref string) string {
	out, _ := hostGit(g.bare(repo), "rev-parse", "--verify", "--quiet", ref)
	return strings.TrimSpace(out)
}

// hostGit runs git as someone outside Galactus would, with no user config.
func hostGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"LC_ALL=C",
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// commit adds a commit with one file to a branch of a repository on the
// fake GitHub, as someone else pushing there would, and returns it.
func (g *fakeGitHub) commit(repo, branch, path, content string) string {
	g.t.Helper()
	work, err := os.MkdirTemp(filepath.Dir(g.root), "commit")
	if err != nil {
		g.t.Fatal(err)
	}
	defer os.RemoveAll(work)
	if out, err := hostGit("", "clone", "--quiet", "--branch", branch, g.bare(repo), work); err != nil {
		g.t.Fatalf("git clone: %v\n%s", err, out)
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Join(work, path)), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, path), []byte(content), 0o644); err != nil {
		g.t.Fatal(err)
	}
	for _, s := range [][]string{{"add", "-A"}, {"commit", "--quiet", "--allow-empty", "-m", "someone else"}, {"push", "--quiet", "origin", branch}} {
		if out, err := hostGit(work, s...); err != nil {
			g.t.Fatalf("git %v: %v\n%s", s, err, out)
		}
	}
	return g.rev(repo, branch)
}

// appKeyPEM makes a private key like the one GitHub gives an app.
func appKeyPEM(t testing.TB) string {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}
