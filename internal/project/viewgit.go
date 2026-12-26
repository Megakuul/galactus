package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agentfile"
)

// Git on a session's working tree opens files that the agent can replace, and
// it opens them so that a FIFO blocks it. Whoever waits for it holds the
// project's lock, so every run ends at some time, and a FIFO that explains
// the waiting is looked for as soon as a run takes long.

// Variables so that tests need not wait.
var (
	// viewTimeout is for one run of git. A large repository on a cold disk
	// takes a minute or two.
	viewTimeout = 5 * time.Minute
	// fifoSearchAfter is when the working tree is searched.
	fifoSearchAfter = 5 * time.Second
	// inspectTimeout is for all that inspect does.
	inspectTimeout = 10 * time.Minute
	// collectTimeout is for copying a session's objects, which can be many
	// gigabytes the first time.
	collectTimeout = 30 * time.Minute
)

// viewMemory is what git may allocate on a working tree: it reads a .gitignore
// whole, whatever its size, and would take the memory of all sessions. The
// index of ten million files fits.
const viewMemory = 4 << 30

// maxPatterns is the size from which on git leaves out a .gitattributes, and
// should a .gitignore.
const maxPatterns = 100 << 20

var errViewTimeout = errors.New("git took too long on the session's working tree and was stopped")

func (v *indexView) gitBytes(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	ctx, stop := context.WithCancelCause(ctx)
	var search sync.WaitGroup
	defer search.Wait()
	defer stop(nil)
	limit := time.AfterFunc(viewTimeout, func() { stop(errViewTimeout) })
	defer limit.Stop()
	search.Go(func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(fifoSearchAfter):
		}
		if name := planted(ctx, v.root, "."); name != "" {
			stop(errPlanted(name))
		}
	})
	out, err := v.s.gitBytes(ctx, v.dir, gitOpts{env: v.env, stdin: stdin, waitDelay: 5 * time.Second, memory: viewMemory}, args...)
	if err != nil && ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "out of memory") {
		if name := planted(ctx, v.root, "."); name != "" {
			return nil, errPlanted(name)
		}
	}
	return out, err
}

func errPlanted(name string) error {
	return fmt.Errorf("git cannot work with %s in the session's working tree: it is no regular file, or has more than %d MiB; delete it", name, maxPatterns>>20)
}

// opens reports whether git opens a file of this name in dir while it looks
// for changes. A directory with a .git of its own is asked whether it is a
// repository.
func opens(dir, name string) bool {
	switch name {
	case ".gitignore", ".gitattributes", ".gitmodules":
		return true
	case "HEAD", "commondir", "config":
		return path.Base(dir) == ".git"
	}
	return false
}

// planted finds a file that would block git, "" if there is none.
func planted(ctx context.Context, root *os.Root, dir string) string {
	// Deeper than any project, and the names add up.
	if ctx.Err() != nil || len(dir) > 4096 {
		return ""
	}
	names, err := agentfile.Names(root, dir, maxDirEntries)
	if err != nil {
		return ""
	}
	for _, n := range names {
		name := path.Join(dir, n)
		fi, err := root.Lstat(name)
		if err != nil {
			continue
		}
		switch {
		case fi.IsDir():
			if name == ".git" {
				continue
			}
			if found := planted(ctx, root, name); found != "" {
				return found
			}
		case opens(dir, n):
			if fi.Mode()&os.ModeSymlink != 0 {
				if fi, err = root.Stat(name); err != nil {
					continue
				}
			}
			if !fi.IsDir() && (!fi.Mode().IsRegular() || fi.Size() > maxPatterns) {
				return name
			}
		}
	}
	return ""
}
