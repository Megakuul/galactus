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
	if u.Tree, err = s.git(ctx, s.repoDir(p), "rev-parse", "--verify", "--quiet", u.Head+"^{tree}"); err != nil {
		return u, err
	}
	now, side, files, err := s.ownLines(ctx, p, u.Head)
	if err != nil {
		return u, err
	}
	u.Files = files
	for _, n := range now {
		u.Lines += n
	}
	u.Since = u.Lines
	for _, n := range side {
		u.Side += n
	}
	if since == "" {
		return u, nil
	}
	if known, err := s.revParse(ctx, s.repoDir(p), since); err != nil || known == "" {
		return u, err
	}
	before, sideBefore, _, err := s.ownLines(ctx, p, since)
	if err != nil {
		return u, err
	}
	u.Since, u.Side = added(now, before), added(side, sideBefore)
	return u, nil
}

func added(now, before map[string]int) (n int) {
	for line, count := range now {
		n += max(0, count-before[line])
	}
	return n
}

// ownLines counts the lines, by file and content, that commit changes against
// where it left the default branch, those that core.WorkSize counts on the side,
// and the files.
func (s *Service) ownLines(ctx context.Context, p core.Project, commit string) (lines, side map[string]int, files int, err error) {
	repo := s.repoDir(p)
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--unified=0"}
	def, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
	if err != nil {
		return nil, nil, 0, err
	}
	if def == "" {
		def = emptyTree
		args = append(args, def, commit)
	} else {
		args = append(args, def+"..."+commit)
	}
	out, err := s.gitBytes(ctx, repo, gitOpts{}, append(args, "--")...)
	if err != nil {
		return nil, nil, 0, err
	}
	lines, side, files = diffLines(string(out))
	return lines, side, files, nil
}

// emptyTree is git's name for a tree without files.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

const (
	// longLine is how many changed characters within a line count as one more
	// line: a paragraph of a document is often one line.
	longLine = 200
	// officeFile is what a changed document counts whose text git cannot
	// compare. Other binary files, such as pictures, count as one line.
	officeFile = 100
)

func diffLines(diff string) (lines, side map[string]int, files int) {
	lines, side = map[string]int{}, map[string]int{}
	file, header := "", false
	var into map[string]int // nil: not counted at all
	var removed, added []string
	flush := func() {
		for i, line := range removed {
			other := ""
			if len(removed) == len(added) {
				other = added[i]
				into[file+"\x00+"+other] += 1 + differs(other, line)/longLine
			}
			into[file+"\x00-"+line] += 1 + differs(line, other)/longLine
		}
		if len(removed) != len(added) {
			for _, line := range added {
				into[file+"\x00+"+line] += 1 + len(line)/longLine
			}
		}
		removed, added = nil, nil
	}
	for line := range strings.Lines(diff) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flush()
			files++
			// Without renames both names are the same.
			names := strings.TrimPrefix(line, "diff --git ")
			file = strings.Trim(names[len(names)/2+1:], `"`)
			file = strings.TrimPrefix(file, "b/")
			header = true
			switch {
			case countsAsWork(file):
				into = lines
			case isLockFile(file) || file == "docs/STATUS.md":
				into = nil
			default:
				into = side
			}
		case strings.HasPrefix(line, "@@"):
			flush()
			header = false
		case header:
			if into != nil && strings.HasPrefix(line, "Binary files ") {
				into[file+"\x00"+line]++
				switch strings.ToLower(path.Ext(file)) {
				case ".docx", ".xlsx", ".pptx", ".doc", ".xls", ".ppt", ".odt", ".ods", ".odp":
					into[file+"\x00"+line] = officeFile
				}
			}
		case into == nil || line == "" || strings.TrimSpace(line[1:]) == "":
		case line[0] == '-':
			removed = append(removed, line[1:])
		case line[0] == '+':
			added = append(added, line[1:])
		}
	}
	flush()
	return lines, side, files
}

// differs returns the length of what is left of line without what it begins
// and ends with in common with other.
func differs(line, other string) int {
	n := min(len(line), len(other))
	i := 0
	for i < n && line[i] == other[i] {
		i++
	}
	j := 0
	for j < n-i && line[len(line)-1-j] == other[len(other)-1-j] {
		j++
	}
	return len(line) - i - j
}

func isLockFile(file string) bool {
	base := strings.ToLower(path.Base(file))
	return strings.HasSuffix(base, ".lock") || strings.HasSuffix(base, "-lock.json") || strings.HasSuffix(base, "-lock.yaml") || base == "go.sum"
}

// countsAsWork leaves out what follows from other changes: tests, lock files
// and the project memory.
func countsAsWork(file string) bool {
	switch file {
	case "docs/IDEA.md", "docs/REQUIREMENTS.md", "docs/STATUS.md", "docs/DECISIONS.md", "docs/REQUESTS.md":
		return false
	}
	if isLockFile(file) {
		return false
	}
	base := strings.ToLower(path.Base(file))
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
