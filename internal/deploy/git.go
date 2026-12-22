package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// source is one commit of a project, readable without trusting the
// repository it lives in.
type source struct {
	objects string // object directory holding the commit
	commit  string
	// format is the object format of the repository the objects are in
	// ("sha1" or "sha256"; "" means sha1).
	format string
}

func gitEnv(extra ...string) []string {
	return append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=/nonexistent",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}, extra...)
}

func runGit(ctx context.Context, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("git %s: %s", args[len(args)-1], lastLine(errb.String()))
	}
	return out.Bytes(), nil
}

// neutralRepo is an empty bare repository owned by this package. Commits are
// read through it with the project's object directory as an alternate, so
// the configuration that applies is ours: a session's repository can define
// filters and other commands in its own .git/config, and those would
// otherwise run here, outside the sandbox, when the tree is exported.
//
// It borrows the project's objects, so it must have the project's object
// format: there is one neutral repository per format.
func (s *Service) neutralRepo(ctx context.Context, format string) (string, error) {
	dir := filepath.Join(s.dir, "git")
	switch format {
	case "", "sha1":
		format = "sha1"
	case "sha256":
		dir += "-sha256"
	default:
		return "", fmt.Errorf("unsupported git object format %q", format)
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err == nil {
		return dir, nil
	}
	if _, err := runGit(ctx, gitEnv(), "init", "--quiet", "--bare", "--object-format="+format, dir); err != nil {
		return "", err
	}
	return dir, nil
}

// objectFormat is the object format of the project repository at gitDir
// (repo.git, which the projects service owns; sessions cannot write it).
func objectFormat(ctx context.Context, gitDir string) (string, error) {
	out, err := runGit(ctx, gitEnv(), "--git-dir="+gitDir, "rev-parse", "--show-object-format")
	if err != nil {
		return "", err
	}
	switch f := strings.TrimSpace(string(out)); f {
	case "sha1", "sha256":
		return f, nil
	default:
		return "", fmt.Errorf("unsupported git object format %q", f)
	}
}

// commitResolver is implemented by the projects service (internal/project).
// It is not part of core.Projects, so it is asked for at run time: this
// package does not know where repositories live and does not guess.
type commitResolver interface {
	// ResolveCommit returns the git directory that holds the commit and the
	// commit itself. sessionID "" means the default branch, ref "" the tip
	// of the branch.
	ResolveCommit(ctx context.Context, projectID, sessionID, ref string) (gitDir string, commit string, err error)
}

// resolveSource finds the commit to deploy: ref if given, else the tip of
// the session's branch, else the tip of the default branch. Only committed
// content can be deployed.
func (s *Service) resolveSource(ctx context.Context, p core.Project, sessionID, ref string) (source, error) {
	if strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " \t\n\r\x00") {
		return source{}, invalidf("invalid ref %q", ref)
	}
	resolver, ok := s.projects.(commitResolver)
	if !ok {
		return source{}, errors.New("deployments are not available: the projects service cannot resolve commits (it has no ResolveCommit method)")
	}
	checkout := ""
	if sessionID != "" {
		// After a handoff a session works in an earlier session's checkout;
		// Projects knows working trees by Session.Checkout(), not by ID.
		sess, err := s.store.GetSession(ctx, sessionID)
		if err != nil {
			return source{}, fmt.Errorf("session %q: %w", sessionID, err)
		}
		if sess.ProjectID != p.ID {
			return source{}, fmt.Errorf("%w: session %s belongs to another project", core.ErrForbidden, sessionID)
		}
		checkout = sess.Checkout()
	}
	gitDir, commit, err := resolver.ResolveCommit(ctx, p.ID, checkout, ref)
	if err != nil {
		return source{}, fmt.Errorf("cannot resolve the commit to deploy (only committed work can be deployed): %w", err)
	}
	if !commitRE.MatchString(commit) {
		return source{}, fmt.Errorf("the projects service returned %q, which is not a commit ID", commit)
	}
	// Only the object directory is used, as data, and the repository is
	// asked for its object format; nothing else of its configuration applies.
	for _, dir := range []string{gitDir, filepath.Join(gitDir, ".git")} {
		objects := filepath.Join(dir, "objects")
		if fi, err := os.Stat(objects); err == nil && fi.IsDir() && filepath.IsAbs(objects) {
			format, err := objectFormat(ctx, dir)
			if err != nil {
				return source{}, fmt.Errorf("object format of the project repository: %w", err)
			}
			if want := map[string]int{"sha1": 40, "sha256": 64}[format]; len(commit) != want {
				return source{}, fmt.Errorf("the projects service returned commit %q for a %s repository", commit, format)
			}
			return source{objects: objects, commit: commit, format: format}, nil
		}
	}
	return source{}, fmt.Errorf("the projects service returned %q, which is not a git directory", gitDir)
}

func (s *Service) sourceGit(ctx context.Context, src source, args ...string) (*exec.Cmd, error) {
	neutral, err := s.neutralRepo(ctx, src.format)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir=" + neutral}, args...)...)
	cmd.Env = gitEnv("GIT_ALTERNATE_OBJECT_DIRECTORIES=" + src.objects)
	return cmd, nil
}

// readFile returns a file of the commit. ok is false if it does not exist.
func (s *Service) readFile(ctx context.Context, src source, path string) (data []byte, ok bool, err error) {
	cmd, err := s.sourceGit(ctx, src, "ls-tree", "-z", src.commit, "--", path)
	if err != nil {
		return nil, false, err
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		return nil, false, fmt.Errorf("reading the commit: %s", lastLine(errb.String()))
	}
	if len(out) == 0 {
		return nil, false, nil
	}
	if !bytes.Contains(out, []byte(" blob ")) {
		return nil, false, fmt.Errorf("%s is not a regular file in commit %s", path, src.commit[:12])
	}
	cmd, err = s.sourceGit(ctx, src, "cat-file", "blob", src.commit+":"+path)
	if err != nil {
		return nil, false, err
	}
	cmd.Stderr = &errb
	data, err = cmd.Output()
	if err != nil {
		return nil, false, fmt.Errorf("reading %s: %s", path, lastLine(errb.String()))
	}
	return data, true, nil
}

// archive streams the commit's tree as tar. wait reports git's result and
// must be called after the stream was consumed.
func (s *Service) archive(ctx context.Context, src source) (tar io.ReadCloser, wait func() error, err error) {
	cmd, err := s.sourceGit(ctx, src, "archive", "--format=tar", src.commit)
	if err != nil {
		return nil, nil, err
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	tar, err = cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return tar, func() error {
		if err := cmd.Wait(); err != nil {
			return fmt.Errorf("exporting commit %s: %s", src.commit[:12], lastLine(errb.String()))
		}
		return nil
	}, nil
}
