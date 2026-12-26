package project

// Object formats (SHA-1 and SHA-256 repositories).
//
// A project's format is that of its repo.git, which Galactus owns: a clone
// has whatever GitHub has, a project created here starts as SHA-1. Every
// helper repository (snapshots), every private git directory (indexView)
// and every check of an object name uses that format and no other. The
// session clone is never asked: its .git is the agent's, and a clone
// converted to the other format is refused (checkCloneFormat) instead of
// being given a chance to confuse the checks.

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// objectFormat is git's name of a hash algorithm: "sha1" or "sha256".
type objectFormat string

const (
	formatSHA1   objectFormat = "sha1"
	formatSHA256 objectFormat = "sha256"
)

// hexLen is the length of a full object name.
func (f objectFormat) hexLen() int {
	if f == formatSHA256 {
		return 64
	}
	return 40
}

// isOID reports whether s is a full, lower-case object name of this format.
func (f objectFormat) isOID(s string) bool {
	return len(s) == f.hexLen() && isHexStr(s)
}

// initArg is the `git init` option that creates a repository of this format.
func (f objectFormat) initArg() string { return "--object-format=" + string(f) }

// config is the start of a hand-written git config for this format. SHA-256
// needs repository format 1 and the objectformat extension; without them git
// reads everything (the index first) as SHA-1.
func (f objectFormat) config() string {
	if f == formatSHA256 {
		return "[core]\n\trepositoryformatversion = 1\n[extensions]\n\tobjectformat = sha256\n"
	}
	return "[core]\n\trepositoryformatversion = 0\n"
}

func parseObjectFormat(s string) (objectFormat, error) {
	switch f := objectFormat(strings.TrimSpace(s)); f {
	case formatSHA1, formatSHA256:
		return f, nil
	}
	return "", fmt.Errorf("unsupported git object format %q", strings.TrimSpace(s))
}

// repoFormat asks git for the object format of a repository Galactus owns.
func (s *Service) repoFormat(ctx context.Context, gitDir string) (objectFormat, error) {
	out, err := s.git(ctx, gitDir, "rev-parse", "--show-object-format")
	if err != nil {
		return "", fmt.Errorf("object format of %s: %w", gitDir, err)
	}
	return parseObjectFormat(out)
}

// objectFormat is the project's object format: that of its repo.git, never
// of a session clone. Cached per repository; forgetFormat drops the entry
// when repo.git is created anew.
func (s *Service) objectFormat(ctx context.Context, p core.Project) (objectFormat, error) {
	repo := s.repoDir(p)
	s.mu.Lock()
	f, ok := s.formats[repo]
	s.mu.Unlock()
	if ok {
		return f, nil
	}
	f, err := s.repoFormat(ctx, repo)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.formats[repo] = f
	s.mu.Unlock()
	return f, nil
}

func (s *Service) forgetFormat(p core.Project) {
	s.mu.Lock()
	delete(s.formats, s.repoDir(p))
	s.mu.Unlock()
}

// checkCloneFormat refuses a session checkout whose own repository format
// is not the project's. The checkout's config is read as text (no git runs
// there); it only decides whether to refuse with a clear message. What
// keeps a lying config harmless is that every object name is checked
// against the project's format and that git only ever reads the copied
// object files in repositories of that format.
func checkCloneFormat(root *os.Root, want objectFormat) error {
	cfg, err := readRootFile(root, ".git/config", maxGitConfig)
	if err != nil {
		return fmt.Errorf("session checkout: read .git/config: %w", err)
	}
	if got := configObjectFormat(cfg); got != string(want) {
		return fmt.Errorf("%w: the session checkout is a %s repository, but the project is %s; Galactus does not work with a checkout converted to another object format (start a new session)",
			core.ErrConflict, got, want)
	}
	return nil
}

// configObjectFormat reads extensions.objectformat from git config text;
// "sha1" when it is not set.
func configObjectFormat(cfg string) string {
	format, section := string(formatSHA1), ""
	for line := range strings.SplitSeq(cfg, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				section = ""
				continue
			}
			section = strings.ToLower(strings.TrimSpace(line[1:end]))
			// "[section] key = value" on one line.
			line = strings.TrimSpace(line[end+1:])
		}
		if section != "extensions" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.ToLower(strings.TrimSpace(k)) != "objectformat" {
			continue
		}
		if i := strings.IndexAny(v, "#;"); i >= 0 {
			v = v[:i]
		}
		format = strings.ToLower(strings.Trim(strings.TrimSpace(v), `"`))
	}
	return format
}
