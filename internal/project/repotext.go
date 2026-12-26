package project

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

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
	out := &firstBytes{n: maxRepoFile}
	if _, err := s.gitBytes(ctx, s.repoDir(p), gitOpts{stdout: out}, "cat-file", "blob", commit+":"+name); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("%w: %s", core.ErrNotFound, name)
	}
	return filetext.Reveal(strings.ToValidUTF8(out.String(), "?")), nil
}

func (s *Service) treeText(ctx context.Context, dir, commit string) ([]filetext.Part, error) {
	list, err := s.gitBytes(ctx, dir, gitOpts{}, "ls-tree", "-r", "-l", "-z", commit)
	if err != nil {
		return nil, err
	}
	type blob struct{ name, id string }
	var first, rest []blob
	for e := range bytes.SplitSeq(list, []byte{0}) {
		meta, name, ok := strings.Cut(string(e), "\t")
		fs := strings.Fields(meta) // mode, type, id, size
		if !ok || len(fs) != 4 || fs[1] != "blob" || fs[0] == "120000" {
			continue
		}
		if n, err := strconv.Atoi(fs[3]); err != nil || n == 0 || n > maxRepoFile {
			continue
		}
		if filetext.Instructions(name) || strings.HasSuffix(strings.ToLower(name), ".md") {
			first = append(first, blob{name, fs[2]})
		} else {
			rest = append(rest, blob{name, fs[2]})
		}
	}
	blobs := append(first, rest...)
	if len(blobs) == 0 {
		return nil, nil
	}
	env, _, err := s.gitEnv(ctx, "")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // ends git when there is enough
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
	var parts []filetext.Part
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
	out := &firstBytes{n: maxRepoDiff}
	if _, err := s.gitBytes(ctx, dir, gitOpts{stdout: out}, "-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv",
		"--no-renames", "--diff-filter=d", "--src-prefix=a/", "--dst-prefix=b/", "-U2", since, commit); err != nil {
		return nil, err
	}
	var parts []filetext.Part
	var b strings.Builder
	name, in := "", 0
	end := func() {
		if name != "" && b.Len() > 0 {
			parts = append(parts, filetext.Part{Name: name, Text: filetext.Reveal(strings.ToValidUTF8(b.String(), "?"))})
		}
		b.Reset()
	}
	for line := range strings.Lines(out.String()) {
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

// firstBytes keeps the beginning of what is written to it.
type firstBytes struct {
	bytes.Buffer
	n int
}

func (f *firstBytes) Write(p []byte) (int, error) {
	if room := f.n - f.Len(); room > 0 {
		f.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
