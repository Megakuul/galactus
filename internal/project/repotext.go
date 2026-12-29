package project

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/filetext"
)

const (
	// maxRepoFile is the largest file RepoText reads, and maxRepoText how
	// much it reads in all, in bytes.
	maxRepoFile = 1 << 20
	maxRepoText = 64 << 20
	// maxRepoDiff bounds what is new since the last time.
	maxRepoDiff = 32 << 20
	// maxTreeList bounds the list of files, and maxOrders how many of
	// those that tell agents what to do are read.
	maxTreeList = 32 << 20
	maxOrders   = 200
	// repoGitTime and repoGitMemory bound one git that reads the repository.
	repoGitTime   = 2 * time.Minute
	repoGitMemory = 1 << 30
)

// RepoTip returns the commit of the project's default branch as the control
// plane has it, "" if there is none.
func (s *Service) RepoTip(ctx context.Context, projectID string) (string, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	return s.revParse(ctx, s.repoDir(p), "refs/heads/"+p.DefaultBranch)
}

// RepoText returns the text of the files at commit, or, if since is a commit
// before it, what was added to them after that. It reads the control plane's
// own copy, which no agent can write.
func (s *Service) RepoText(ctx context.Context, projectID, since, commit string) ([]filetext.Part, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	dir := s.repoDir(p)
	if since != "" {
		if _, err := s.git(ctx, dir, "merge-base", "--is-ancestor", since, commit); err == nil {
			return s.addedText(ctx, dir, since, commit)
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Rewritten history: all of it again.
	}
	return s.treeText(ctx, dir, commit)
}

// RepoFile returns one file at commit; core.ErrNotFound if it is not there.
func (s *Service) RepoFile(ctx context.Context, projectID, commit, name string) (string, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	out, _, err := s.gitFirst(ctx, s.repoDir(p), maxRepoFile, "cat-file", "blob", commit+":"+name)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("%w: %s", core.ErrNotFound, name)
	}
	return filetext.Reveal(strings.ToValidUTF8(string(bytes.ReplaceAll(out, []byte{0}, nil)), "?")), nil
}

func (s *Service) treeText(ctx context.Context, dir, commit string) ([]filetext.Part, error) {
	list, err := s.listTree(ctx, dir, commit)
	if err != nil {
		return nil, err
	}
	type blob struct{ name, id string }
	var first, rest []blob
	var orders []string
	for e := range bytes.SplitSeq(list, []byte{0}) {
		meta, name, ok := strings.Cut(string(e), "\t")
		fs := strings.Fields(meta) // mode, type, id, size
		if !ok || len(fs) != 4 || fs[1] != "blob" || fs[0] == "120000" {
			continue
		}
		if filetext.Instructions(name) {
			orders = append(orders, name)
			continue
		}
		if n, err := strconv.Atoi(fs[3]); err != nil || n == 0 || n > maxRepoFile {
			continue
		}
		if strings.HasSuffix(strings.ToLower(name), ".md") {
			first = append(first, blob{name, fs[2]})
		} else {
			rest = append(rest, blob{name, fs[2]})
		}
	}
	parts, err := s.instructionText(ctx, dir, commit, orders)
	if err != nil {
		return nil, err
	}
	blobs := append(first, rest...)
	if len(blobs) == 0 {
		return parts, nil
	}
	env, _, err := s.gitEnv(ctx, "")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // ends git when there is enough
	defer s.reading(dir)()
	cmd := exec.CommandContext(ctx, s.gitBin, "cat-file", "--batch")
	cmd.Dir, cmd.Env = dir, env
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	go func() {
		defer in.Close()
		for _, b := range blobs {
			if _, err := io.WriteString(in, b.id+"\n"); err != nil {
				return
			}
		}
	}()
	r := bufio.NewReaderSize(out, 64<<10)
	total := 0
	for _, b := range blobs {
		line, err := r.ReadString('\n') // id, type, size
		if err != nil {
			return nil, fmt.Errorf("git cat-file: %w", err)
		}
		fs := strings.Fields(line)
		if len(fs) != 3 {
			return nil, fmt.Errorf("git cat-file: %q", line)
		}
		n, err := strconv.Atoi(fs[2])
		if err != nil || n < 0 || n > maxRepoFile {
			return nil, fmt.Errorf("git cat-file: %q", line)
		}
		data := make([]byte, n+1)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, fmt.Errorf("git cat-file: %w", err)
		}
		data = data[:n]
		if bytes.IndexByte(data[:min(n, 8000)], 0) >= 0 {
			continue // no text, as Git sees it
		}
		if total += n; total > maxRepoText {
			break
		}
		parts = append(parts, filetext.Part{Name: b.name, Text: filetext.Reveal(strings.ToValidUTF8(string(data), "?"))})
	}
	return parts, nil
}

func (s *Service) addedText(ctx context.Context, dir, since, commit string) ([]filetext.Part, error) {
	changed, _, err := s.gitFirst(ctx, dir, maxTreeList, "diff", "--name-only", "-z", "--no-ext-diff", "--no-renames", "--diff-filter=d", since, commit)
	if err != nil {
		return nil, err
	}
	whole := map[string]bool{}
	var orders []string
	for name := range strings.SplitSeq(string(changed), "\x00") {
		if filetext.Instructions(name) {
			orders, whole[name] = append(orders, name), true
		}
	}
	parts, err := s.instructionText(ctx, dir, commit, orders)
	if err != nil {
		return nil, err
	}
	out, more, err := s.gitFirst(ctx, dir, maxRepoDiff, "-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv",
		"--no-renames", "--diff-filter=d", "--src-prefix=a/", "--dst-prefix=b/", "-U2", since, commit)
	if err != nil {
		return nil, err
	}
	if more {
		s.warn("project: more is new in a repository than is looked at", "dir", dir, "commit", commit)
	}
	var b strings.Builder
	name, in := "", 0
	end := func() {
		if name != "" && b.Len() > 0 && !whole[name] {
			parts = append(parts, filetext.Part{Name: name, Text: filetext.Reveal(strings.ToValidUTF8(b.String(), "?"))})
		}
		b.Reset()
	}
	for line := range strings.Lines(string(out)) {
		if in > 0 {
			switch line[0] {
			case '+', ' ':
				b.WriteString(line[1:])
				in--
			case '-', '\\':
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			end()
			name = ""
		case strings.HasPrefix(line, "+++ "):
			name = strings.TrimRight(line[4:], "\t\n")
			if q, err := strconv.Unquote(name); err == nil {
				name = q
			}
			name = strings.TrimPrefix(name, "b/")
		case strings.HasPrefix(line, "@@ "):
			// How many lines of the new file follow: a line in it may look
			// like the beginning of the next file.
			if _, add, ok := strings.Cut(line, " +"); ok {
				add, _, _ = strings.Cut(add, " ")
				in = 1
				if _, n, ok := strings.Cut(add, ","); ok {
					in, _ = strconv.Atoi(n)
				}
			}
			if b.Len() > 0 {
				b.WriteString("[...]\n")
			}
		}
	}
	end()
	return parts, nil
}

// firstBytes keeps the beginning of what is written to it, and then ends who
// writes.
type firstBytes struct {
	// Not embedded: io.Copy would find its ReadFrom, which knows no limit.
	buf  bytes.Buffer
	n    int
	full bool
}

func (f *firstBytes) Write(p []byte) (int, error) {
	room := f.n - f.buf.Len()
	if len(p) <= room {
		return f.buf.Write(p)
	}
	f.buf.Write(p[:room])
	f.full = true
	return room, errors.New("that is enough")
}

// gitFirst returns the first most bytes of what git prints, and whether there
// was more. A repository of a few kilobytes can have git print for hours.
func (s *Service) gitFirst(ctx context.Context, dir string, most int, args ...string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, repoGitTime)
	defer cancel()
	out := &firstBytes{n: most}
	_, err := s.gitBytes(ctx, dir, gitOpts{stdout: out, memory: repoGitMemory, waitDelay: time.Second}, args...)
	if out.full {
		err = nil
	}
	return out.buf.Bytes(), out.full, err
}

// listTree lists the files at commit as `git ls-tree -r -l -z` does, at most
// maxTreeList bytes of it and whole entries only.
func (s *Service) listTree(ctx context.Context, dir, commit string) ([]byte, error) {
	list, more, err := s.gitFirst(ctx, dir, maxTreeList, "ls-tree", "-r", "-l", "-z", commit)
	if more {
		s.warn("project: a repository has more files than are looked at", "dir", dir, "commit", commit)
		list = list[:bytes.LastIndexByte(list, 0)+1]
	}
	return list, err
}

// instructionText returns the files among names that tell agents what to do,
// as they are at commit. They are read whatever their size and content, or a
// zero byte would hide them.
func (s *Service) instructionText(ctx context.Context, dir, commit string, names []string) ([]filetext.Part, error) {
	var parts []filetext.Part
	for _, name := range names {
		if len(parts) == maxOrders {
			s.warn("project: a repository has more instructions for agents than are looked at", "dir", dir, "commit", commit)
			break
		}
		b, more, err := s.gitFirst(ctx, dir, maxRepoFile, "cat-file", "blob", commit+":"+name)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			continue // a submodule
		}
		text := filetext.Reveal(strings.ToValidUTF8(string(bytes.ReplaceAll(b, []byte{0}, nil)), "?"))
		if more {
			text += "\n[the rest of the file is left out]\n"
		}
		if strings.TrimSpace(text) != "" {
			parts = append(parts, filetext.Part{Name: name, Text: text})
		}
	}
	return parts, nil
}
