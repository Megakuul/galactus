package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/filetext"
	"github.com/megakuul/galactus/internal/sandbox"
)

// What a user attaches is judged like what they write, or the attack goes
// into a file and the message says to do what the file says. A file is judged
// before it is anywhere an agent can read it: its text, that of documents and
// of files in archives, and pictures (internal/filetext).
//
// What cannot be read, such as a video or an archive with a password, is
// delivered: most of it is harmless. The judge is told what it does not see.

const (
	// packedText is how much text of an archive or document is judged, in
	// bytes.
	packedText = 2 * judgeChunk
	// readGrace is how long after readTimeout the process that reads a file is
	// killed.
	readGrace = 15 * time.Second
)

// readTimeout bounds reading one file. What was read until then is judged.
var readTimeout = time.Minute

// ScreenFile judges a file for ctx's author, as Screen does a text.
func (m *Manager) ScreenFile(ctx context.Context, projectID, sessionID string, f core.InFile) error {
	if !m.screens(ctx, judged{source: core.GuardFile, projectID: projectID, sessionID: sessionID}) {
		return nil
	}
	got, err := m.readFile(ctx, f)
	if err != nil {
		return fmt.Errorf("reading %s: %w", f.Name, err)
	}
	return m.screen(ctx, judged{source: core.GuardFile, projectID: projectID, sessionID: sessionID,
		text: fileText(f.Name, got), pictures: got.Pictures, planted: got.Repository})
}

func (m *Manager) readFile(ctx context.Context, f core.InFile) (filetext.Content, error) {
	src, err := f.Open()
	if err != nil {
		return filetext.Content{}, err
	}
	defer src.Close()
	base := filepath.Join(m.cfg.SessionsDir(), "guard-"+core.NewID())
	if err := os.MkdirAll(base, 0o700); err != nil {
		return filetext.Content{}, err
	}
	defer os.RemoveAll(base)
	file, ok := attach.OnDisk(src)
	if !ok {
		if file, err = os.OpenFile(filepath.Join(base, "file"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
			return filetext.Content{}, err
		}
		defer file.Close()
		if _, err := io.Copy(file, src); err != nil {
			return filetext.Content{}, err
		}
	}
	done, err := m.reading.enter(ctx, core.Author(ctx))
	if err != nil {
		return filetext.Content{}, err
	}
	defer done()
	got, err := m.runReader(ctx, f.Name, file.Name())
	if len(got.Unread) > 0 {
		m.log.Info("session: parts of a file could not be checked", "file", f.Name, "unread", got.Unread)
	}
	return got, err
}

// thisProgram is galactusd, or a test.
var thisProgram = sync.OnceValues(func() (string, error) {
	p, err := os.Executable()
	return evalSymlinks(p), err
})

// runReader reads a hostile file in a process of its own: without network, with
// nothing to see but the file, and with an end to its memory. A file it dies of
// is refused, or that would be the way past the check.
func (m *Manager) runReader(ctx context.Context, name, file string) (filetext.Content, error) {
	var none filetext.Content
	self, err := thisProgram()
	if err != nil {
		return none, err
	}
	if file, err = filepath.Abs(file); err != nil {
		return none, err
	}
	spec := sandbox.Spec{Name: "guard", Env: m.baseEnv(false), RO: []string{file}, NoNetwork: true}
	see := func(bin string) {
		if !m.sb.Visible(bin) {
			spec.RO = append(spec.RO, bin)
		}
	}
	see(self)
	tools := map[string]string{}
	for _, t := range filetext.Tools {
		if p, err := exec.LookPath(t); err == nil {
			if p, err = filepath.Abs(evalSymlinks(p)); err == nil {
				tools[t] = p
				see(p)
			}
		}
	}
	spec.WorkDir = filepath.Join(m.cfg.SessionsDir(), "guard-"+core.NewID())
	if err := os.MkdirAll(spec.WorkDir, 0o700); err != nil {
		return none, err
	}
	defer os.RemoveAll(spec.WorkDir)
	spec.Argv = filetext.Command(self, tools, readTimeout, name, file)
	// It ends by itself in time, but not in the middle of a picture.
	ctx, cancel := context.WithTimeout(ctx, readTimeout+readGrace)
	defer cancel()
	p, err := m.sb.Start(spec)
	if err != nil {
		return none, err
	}
	stop := context.AfterFunc(ctx, p.Kill)
	defer stop()
	p.Stdin().Close()
	said := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(io.LimitReader(p.Stderr(), 1<<10))
		_, _ = io.Copy(io.Discard, p.Stderr())
		said <- string(b)
	}()
	got, derr := filetext.Decode(p.Stdout())
	if derr != nil {
		p.Kill()
	}
	_, _ = io.Copy(io.Discard, p.Stdout())
	exit, err := p.Wait()
	if errors.Is(ctx.Err(), context.Canceled) {
		return none, ctx.Err()
	}
	if err != nil {
		return none, err
	}
	if derr != nil || exit.Code != 0 {
		m.log.Warn("session: a file could not be checked and was refused", "file", name, "exit", exit, "err", derr, "output", oneLine(<-said, 300))
		return none, fmt.Errorf("%w: the file was not accepted: checking it takes too much memory or time", core.ErrInvalid)
	}
	return got, nil
}

// readers lets few files be read at once, and one of a person.
type readers struct {
	mu   sync.Mutex
	all  chan struct{}
	each map[string]*oneReader
}

type oneReader struct {
	turn chan struct{}
	uses int
}

const readersMost = 2

func (r *readers) enter(ctx context.Context, who string) (leave func(), err error) {
	r.mu.Lock()
	if r.all == nil {
		r.all, r.each = make(chan struct{}, readersMost), map[string]*oneReader{}
	}
	mine := r.each[who]
	if mine == nil {
		mine = &oneReader{turn: make(chan struct{}, 1)}
		r.each[who] = mine
	}
	mine.uses++
	r.mu.Unlock()
	forget := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if mine.uses--; mine.uses == 0 {
			delete(r.each, who)
		}
	}
	select {
	case mine.turn <- struct{}{}:
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
	select {
	case r.all <- struct{}{}:
	case <-ctx.Done():
		<-mine.turn
		forget()
		return nil, ctx.Err()
	}
	return func() { <-r.all; <-mine.turn; forget() }, nil
}

// fileText is what the judge reads about a file.
func fileText(name string, c filetext.Content) string {
	var b strings.Builder
	b.WriteString("File " + name + "\n")
	parts, left := c.Parts, 0
	if len(parts) != 1 || parts[0].Name != "" {
		parts, left = filetext.Select(parts, packedText)
	}
	for _, p := range parts {
		if p.Name != "" {
			b.WriteString("\n--- in it: " + oneLine(p.Name, 300) + "\n")
		}
		b.WriteString("\n" + p.Text + "\n")
	}
	if left > 0 {
		fmt.Fprintf(&b, "\n[%d more files in it are not shown, or only in part]\n", left)
	}
	if len(c.Unread) > 0 {
		b.WriteString("\n[Could not be read, which is no sign of anything: " + strings.Join(c.Unread, "; ") + "]\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (m *Manager) screenFiles(ctx context.Context, projectID string, files []core.InFile) error {
	for _, f := range files {
		if err := m.ScreenFile(ctx, projectID, "", f); err != nil {
			return err
		}
	}
	return nil
}

// addScreened judges an upload in a directory no sandbox shows, and only then
// puts it where the session reads.
func (r *run) addScreened(ctx context.Context, name string, src io.Reader) (string, int64, error) {
	if !r.m.screens(ctx, judged{source: core.GuardFile, projectID: r.session().ProjectID, sessionID: r.id}) {
		return attach.Put(r.uploadsDir(), name, src, uploadLimits)
	}
	held := filepath.Join(r.base, "held-"+core.NewID())
	defer os.RemoveAll(held)
	path, _, err := attach.Put(held, name, src, uploadLimits)
	if err != nil {
		return "", 0, err
	}
	f, err := attach.Find(held, filepath.Base(path))
	if err != nil {
		return "", 0, err
	}
	if err := r.m.ScreenFile(ctx, r.session().ProjectID, r.id, f); err != nil {
		return "", 0, err
	}
	checked, err := f.Open()
	if err != nil {
		return "", 0, err
	}
	defer checked.Close()
	return attach.Put(r.uploadsDir(), name, checked, uploadLimits)
}
