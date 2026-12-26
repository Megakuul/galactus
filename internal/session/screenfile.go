package session

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	// toolTimeout bounds one program that reads a file.
	toolTimeout = 30 * time.Second
)

// readTimeout bounds reading one file. What was read until then is judged.
var readTimeout = time.Minute

// ScreenFile judges a file for ctx's author, as Screen does a text.
func (m *Manager) ScreenFile(ctx context.Context, projectID, sessionID string, f core.InFile) error {
	if m.deps.Guard == nil || !m.deps.Guard.Checks(ctx, core.Author(ctx)) {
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
	file, ok := src.(*os.File)
	if !ok {
		if file, err = os.OpenFile(filepath.Join(base, "file"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
			return filetext.Content{}, err
		}
		defer file.Close()
		if _, err := io.Copy(file, src); err != nil {
			return filetext.Content{}, err
		}
	}
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	got, err := filetext.Reader{Tool: m.fileTool, Dir: base}.Read(rctx, f.Name, file)
	if err == nil {
		err = ctx.Err()
	}
	if len(got.Unread) > 0 {
		m.log.Info("session: parts of a file could not be checked", "file", f.Name, "unread", got.Unread)
	}
	return got, err
}

// fileTool runs a program that reads a hostile file: without network, and
// with nothing to see but the file.
func (m *Manager) fileTool(ctx context.Context, out io.Writer, name string, args []string, file string) error {
	bin, err := exec.LookPath(name)
	if err != nil {
		return fmt.Errorf("%s: %w", name, filetext.ErrNoTool)
	}
	if bin, err = filepath.Abs(evalSymlinks(bin)); err != nil {
		return err
	}
	if file, err = filepath.Abs(file); err != nil {
		return err
	}
	argv := []string{bin}
	for _, a := range args {
		argv = append(argv, strings.ReplaceAll(a, "{}", file))
	}
	work := filepath.Join(m.cfg.SessionsDir(), "guard-"+core.NewID())
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(work)
	spec := sandbox.Spec{Name: "guard", Argv: argv, Env: m.baseEnv(false), WorkDir: work, ReadOnly: true, RO: []string{file}, NoNetwork: true}
	if !m.sb.Visible(bin) {
		spec.RO = append(spec.RO, bin)
	}
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	p, err := m.sb.Start(spec)
	if err != nil {
		return err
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
	_, cerr := io.Copy(out, p.Stdout())
	if cerr != nil {
		p.Kill()
	}
	exit, err := p.Wait()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case cerr != nil:
		return cerr
	case err != nil:
		return err
	case exit.Code != 0:
		return fmt.Errorf("%s: %s: %s", name, exit, oneLine(<-said, 300))
	}
	return nil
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
	g := r.m.deps.Guard
	if g == nil || !g.Checks(ctx, core.Author(ctx)) {
		return attach.Put(r.uploadsDir(), name, src, uploadLimits)
	}
	held := filepath.Join(r.base, "held-"+core.NewID())
	defer os.RemoveAll(held)
	path, _, err := attach.Put(held, name, src, uploadLimits)
	if err != nil {
		return "", 0, err
	}
	f := core.InFile{Name: filepath.Base(path), Open: func() (io.ReadCloser, error) { return os.Open(path) }}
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

