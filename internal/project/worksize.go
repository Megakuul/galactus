package project

import (
	"context"
	"path"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// WorkSize measures what the session's branch has that the default branch
// has not. since, if not empty, is an earlier commit of the session: lines it
// already had against the default branch of its time are not in Since, so
// merging, rebasing and rewording change nothing.
func (s *Service) WorkSize(ctx context.Context, projectID, sessionID, since string) (core.WorkSize, error) {
	var u core.WorkSize
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return u, err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	branch, err := s.sessionBranch(ctx, p, sessionID)
	if err != nil {
		return u, err
	}
	dir, err := s.existingCheckout(p, sessionID)
	if err != nil {
		return u, err
	}
	in, err := s.inspect(ctx, p, dir)
	if err != nil {
		return u, err
	}
	u.Uncommitted = in.Uncommitted
	// Into the bare repository: git is not run on the agent's.
	if u.Head, err = s.collect(ctx, p, dir, branch); err != nil || u.Head == "" {
		return u, err
	}
	now, files, err := s.ownLines(ctx, p, u.Head)
	if err != nil {
		return u, err
	}
	u.Files = files
	for _, n := range now {
		u.Lines += n
	}
	u.Since = u.Lines
	if since == "" {
		return u, nil
	}
	if known, err := s.revParse(ctx, s.repoDir(p), since); err != nil || known == "" {
		return u, err
	}
	before, _, err := s.ownLines(ctx, p, since)
	if err != nil {
		return u, err
	}
	u.Since = 0
	for line, n := range now {
		u.Since += max(0, n-before[line])
	}
	return u, nil
}

// ownLines counts the lines, by file and content, that commit changes against
// where it left the default branch, and the files.
func (s *Service) ownLines(ctx context.Context, p core.Project, commit string) (map[string]int, int, error) {
	repo := s.repoDir(p)
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--unified=0"}
	def, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
	if err != nil {
		return nil, 0, err
	}
	if def == "" {
		def = emptyTree
		args = append(args, def, commit)
	} else {
		args = append(args, def+"..."+commit)
	}
	out, err := s.gitBytes(ctx, repo, gitOpts{}, append(args, "--")...)
	if err != nil {
		return nil, 0, err
	}
	lines, files := diffLines(string(out))
	return lines, files, nil
}

// emptyTree is git's name for a tree without files.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

func diffLines(diff string) (lines map[string]int, files int) {
	lines = map[string]int{}
	file, header, counts := "", false, false
	for line := range strings.Lines(diff) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			files++
			// Without renames both names are the same.
			names := strings.TrimPrefix(line, "diff --git ")
			file = strings.Trim(names[len(names)/2+1:], `"`)
			file = strings.TrimPrefix(file, "b/")
			header, counts = true, countsAsWork(file)
		case strings.HasPrefix(line, "@@"):
			header = false
		case header:
			if counts && strings.HasPrefix(line, "Binary files ") {
				lines[file+"\x00"+line]++
			}
		case counts && line != "" && (line[0] == '+' || line[0] == '-') && strings.TrimSpace(line[1:]) != "":
			lines[file+"\x00"+line]++
		}
	}
	return lines, files
}

// countsAsWork leaves out what follows from other changes: tests, lock files
// and the project memory.
func countsAsWork(file string) bool {
	switch file {
	case "docs/IDEA.md", "docs/REQUIREMENTS.md", "docs/STATUS.md", "docs/DECISIONS.md", "docs/REQUESTS.md":
		return false
	}
	base := strings.ToLower(path.Base(file))
	if strings.HasSuffix(base, ".lock") || strings.HasSuffix(base, "-lock.json") || strings.HasSuffix(base, "-lock.yaml") || base == "go.sum" {
		return false
	}
	for _, mark := range []string{"_test.", ".test.", ".spec."} {
		if strings.Contains(base, mark) {
			return false
		}
	}
	for dir := range strings.SplitSeq(strings.ToLower(path.Dir(file)), "/") {
		switch dir {
		case "test", "tests", "__tests__", "testdata":
			return false
		}
	}
	return !strings.HasPrefix(base, "test_")
}
