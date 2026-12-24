package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
)

// What a user attaches is judged like what they write, or the attack goes
// into a file and the message says to do what the file says. A file is judged
// before it is anywhere an agent can read it. The text in it is; pictures and
// packed formats (archives, PDF, office documents) hold none that can be read
// here.

const (
	// fileHead and fileTail are how much of a file's beginning and end is
	// judged, in bytes. A log can be far longer than a model should read.
	fileHead = 3 * judgeChunk
	fileTail = judgeChunk
	// minRun is how long a piece of text between other bytes must be to
	// count, in bytes.
	minRun = 24
)

// ScreenFile judges a file for ctx's author, as Screen does a text.
func (m *Manager) ScreenFile(ctx context.Context, projectID, sessionID string, f core.InFile) error {
	if m.deps.Guard == nil || !m.deps.Guard.Checks(ctx, core.Author(ctx)) {
		return nil
	}
	src, err := f.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	text, err := fileText(src)
	if err != nil {
		return fmt.Errorf("reading %s: %w", f.Name, err)
	}
	return m.Screen(ctx, core.GuardFile, projectID, sessionID, "File "+f.Name+"\n\n"+text)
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

// fileText is the text of a file: its beginning and end if it is long, and
// what is written between other bytes if it is not a text file.
func fileText(src io.Reader) (string, error) {
	head, err := io.ReadAll(io.LimitReader(src, fileHead))
	if err != nil {
		return "", err
	}
	var tail []byte
	cut := false
	buf := make([]byte, 64<<10)
	for {
		n, err := src.Read(buf)
		tail = append(tail, buf[:n]...)
		if len(tail) > 2*fileTail {
			tail, cut = append(tail[:0], tail[len(tail)-fileTail:]...), true
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if len(tail) > fileTail {
		tail, cut = tail[len(tail)-fileTail:], true
	}
	if cut {
		return readable(head) + "\n[the middle of the file is left out]\n" + readable(tail), nil
	}
	return readable(append(head, tail...)), nil
}

// readable returns text as it is, and of anything else the runs of text. Zero
// bytes do not count, so UTF-16 is read too.
func readable(b []byte) string {
	if bytes.IndexByte(b, 0) < 0 {
		bad := 0
		for rest := b; len(rest) > 0; {
			c, n := utf8.DecodeRune(rest)
			if c == utf8.RuneError && n == 1 {
				bad++
			}
			rest = rest[n:]
		}
		// A few are a cut character or an old encoding.
		if bad <= 8+len(b)/20 {
			return strings.ToValidUTF8(string(b), "?")
		}
	}
	b = bytes.ReplaceAll(b, []byte{0}, nil)
	var out, run strings.Builder
	end := func() {
		if s := strings.TrimSpace(run.String()); len(s) >= minRun && strings.ContainsAny(s, " \n") {
			out.WriteString(s)
			out.WriteByte('\n')
		}
		run.Reset()
	}
	for len(b) > 0 {
		c, n := utf8.DecodeRune(b)
		if c != utf8.RuneError && (unicode.IsPrint(c) || unicode.IsSpace(c)) {
			run.WriteRune(c)
		} else {
			end()
		}
		b = b[n:]
	}
	end()
	return out.String()
}
