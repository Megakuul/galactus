// Package filetext finds what can be read in a file somebody attached: its
// text, the text of documents and of the files in archives, and pictures of
// what only shows when it is looked at. The guard judges that
// (internal/session/screenfile.go).
//
// The files are hostile until judged. Everything here is bounded in size,
// depth, number and time, and what Go cannot parse itself is left to programs
// (Tool). That bounds what a good file costs, not a bad one: galactusd has all
// of it done by a process of its own (Command).
package filetext

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// Head and Tail are how much of the beginning and end of a plain file is
	// read, in bytes. A log can be far longer than a model should read.
	Head = 600 << 10
	Tail = 200 << 10
	// minRun is how long a piece of text between other bytes must be to
	// count, in bytes.
	minRun = 24
	// maxDepth is how deep archives in archives are opened.
	maxDepth = 4
	// maxEntries is how many files of an archive are looked at.
	maxEntries = 20000
	// maxText is how much text of all files in an archive is kept to choose
	// from (Select), in bytes.
	maxText = 24 << 20
	// maxPages is how many pages of a PDF are read, and maxShown how many of
	// them are looked at as pictures.
	maxPages = 400
	maxShown = 12
)

// MaxUnpacked is how much is unpacked from one file, over all depths. A
// variable so tests can shrink it.
var MaxUnpacked int64 = 256 << 20

// Tool runs a program on a file and writes what
// it prints to out. "{}" in args stands for the file.
type Tool func(ctx context.Context, out io.Writer, name string, args []string, file string) error

// ErrNoTool: the program is not installed.
var ErrNoTool = errors.New("not installed")

// Part is the text of one file.
type Part struct {
	Name string // "" for the file itself
	Text string
	// Binary: only runs of text between other bytes.
	Binary bool
}

// Content is what can be read in a file.
type Content struct {
	Parts    []Part
	Pictures []Picture
	// Unread says what could not be read, and why.
	Unread []string
	// Repository: it holds a source tree, which its owner need not have
	// written.
	Repository bool
}

// Reader reads files. Dir is an empty directory for what has to be unpacked.
type Reader struct {
	Tool Tool
	Dir  string
}

type walk struct {
	Reader
	Content
	ctx     context.Context
	left    int64 // bytes that may still be unpacked
	entries int
	text    int
	views   int
	more    int // pictures nobody looks at
	files   int // written to Dir
}

var errFull = errors.New("the limit for unpacked files is reached")

// Read returns what can be read in f. It fails only if f itself cannot be
// read; what is broken, locked or too much inside is named in Unread.
func (r Reader) Read(ctx context.Context, name string, f *os.File) (Content, error) {
	w := &walk{Reader: r, ctx: ctx, left: MaxUnpacked}
	if err := w.file("", name, f, 0); err != nil && !errors.Is(err, errFull) && ctx.Err() == nil {
		return w.Content, err
	}
	if ctx.Err() != nil {
		w.unread("the rest", "reading it took too long")
	} else if w.left <= 0 {
		w.unread("the rest", errFull.Error())
	}
	if w.more > 0 {
		w.unread(strconv.Itoa(w.more)+" more pictures", "only "+strconv.Itoa(maxViews)+" are looked at")
	}
	return w.Content, nil
}

func (w *walk) unread(name, why string) {
	if len(w.Unread) < 50 {
		w.Unread = append(w.Unread, strings.ToValidUTF8(cut(name, 200), "?")+": "+why)
	}
}

func (w *walk) add(name, text string, binary bool) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if w.text += len(text); w.text > maxText {
		// What is suspicious still counts.
		if text = Excerpts(text); text == "" || w.text > 2*maxText {
			return
		}
	}
	w.Parts = append(w.Parts, Part{Name: name, Text: text, Binary: binary})
}

type kind int

const (
	plain kind = iota
	zipped
	tarred
	gzipped
	bzipped
	other // an archive or compressed file for bsdtar
	pdf
	picture
)

func kindOf(head []byte) kind {
	has := func(s string) bool { return bytes.HasPrefix(head, []byte(s)) }
	switch {
	case has("PK\x03\x04"), has("PK\x05\x06"):
		return zipped
	case has("\x1f\x8b"):
		return gzipped
	case has("BZh"):
		return bzipped
	case has("\xfd7zXZ\x00"), has("\x28\xb5\x2f\xfd"), has("7z\xbc\xaf\x27\x1c"), has("Rar!\x1a\x07"), has("MSCF"), has("\x04\x22\x4d\x18"):
		return other
	case len(head) > 262 && string(head[257:262]) == "ustar":
		return tarred
	case bytes.Contains(head[:min(len(head), 1024)], []byte("%PDF-")):
		return pdf
	case isPicture(head):
		return picture
	}
	return plain
}

// file reads what f holds. shown is its name in the result, "" for the file
// itself, and name what to call it then.
func (w *walk) file(shown, name string, f *os.File, depth int) error {
	head := make([]byte, 1024)
	n, err := f.ReadAt(head, 0)
	if err != nil && err != io.EOF {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	k := kindOf(head[:n])
	if k != zipped && fi.Size() > 0 && bytes.IndexByte(head[:n], 0) >= 0 {
		// Unpackers find a zip behind anything, such as a picture.
		if z, err := zip.NewReader(f, fi.Size()); err == nil && len(z.File) > 0 && depth < maxDepth {
			if err := w.zip(shown, f, z, depth); err != nil {
				return err
			}
		}
	}
	if k >= zipped && k <= other && depth >= maxDepth {
		w.unread(firstOf(shown, name), "too many archives in each other")
		return nil
	}
	switch k {
	case zipped:
		z, err := zip.NewReader(f, fi.Size())
		if err != nil {
			// Unpackers still get out what is there, and so must this.
			w.unread(firstOf(shown, name), "a broken zip file")
			before := len(w.Parts) + len(w.Pictures)
			if err := w.salvage(shown, f, fi.Size(), depth); err != nil {
				return err
			}
			if len(w.Parts)+len(w.Pictures) > before {
				return nil
			}
			break // its text may be readable all the same
		}
		return w.zip(shown, f, z, depth)
	case tarred:
		return w.tar(shown, io.NewSectionReader(f, 0, fi.Size()), depth)
	case gzipped, bzipped:
		var src io.Reader = bzip2.NewReader(io.NewSectionReader(f, 0, fi.Size()))
		if k == gzipped {
			if src, err = gzip.NewReader(io.NewSectionReader(f, 0, fi.Size())); err != nil {
				w.unread(firstOf(shown, name), "a broken gzip file")
				return nil
			}
		}
		return w.entry(shown, strings.TrimSuffix(strings.TrimSuffix(name, ".gz"), ".bz2"), src, depth, false)
	case other:
		return w.other(shown, name, f, depth)
	case pdf:
		w.pdf(shown, name, f)
		return nil
	case picture:
		w.picture(shown, name, f)
		// A comment in it, such as "description".
		text, _ := plainText(io.LimitReader(io.NewSectionReader(f, 0, fi.Size()), 64<<10))
		w.add(shown, text, true)
		return nil
	}
	text, err := plainText(io.NewSectionReader(f, 0, fi.Size()))
	if err != nil {
		return err
	}
	w.add(shown, text, bytes.IndexByte(head[:n], 0) >= 0)
	return nil
}

// spool writes src to a file of its own. Whoever gets it calls the function.
// If src breaks off, there is both an error and the file with what came.
func (w *walk) spool(src io.Reader) (*os.File, func(), error) {
	w.files++
	p := path.Join(w.Dir, "part-"+strconv.Itoa(w.files))
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, nil, err
	}
	done := func() { f.Close(); os.Remove(p) }
	if n, err := io.Copy(f, src); err != nil {
		if n == 0 {
			done()
			return nil, nil, err
		}
		return f, done, err
	}
	return f, done, nil
}

// bounded reads within what may still be unpacked and while there is time.
type bounded struct {
	w   *walk
	src io.Reader
}

func (b bounded) Read(p []byte) (int, error) {
	if err := b.w.ctx.Err(); err != nil {
		return 0, err
	}
	if b.w.left <= 0 {
		return 0, errFull
	}
	n, err := b.src.Read(p[:min(int64(len(p)), b.w.left)])
	b.w.left -= int64(n)
	return n, err
}

// entry reads one file of an archive. office: XML of a document, of which
// only the text counts.
func (w *walk) entry(shown, name string, raw io.Reader, depth int, office bool) error {
	var src io.Reader = bounded{w, raw}
	head := make([]byte, 1024)
	n, err := io.ReadFull(src, head)
	head = head[:n]
	stop := func(err error) error {
		if errors.Is(err, errFull) || w.ctx.Err() != nil {
			return errFull
		}
		w.unread(firstOf(shown, name), "it is locked or broken")
		return nil
	}
	if n == 0 {
		if err != nil && !errors.Is(err, io.EOF) {
			return stop(err)
		}
		return nil
	}
	if kindOf(head) == tarred && depth < maxDepth {
		// As it comes: of one that is too long or breaks off, what is before
		// that counts. Its files are bounded, not it.
		return w.tar(shown, io.MultiReader(bytes.NewReader(head), raw), depth+1)
	}
	src = io.MultiReader(bytes.NewReader(head), src)
	if office && strings.HasSuffix(strings.ToLower(name), ".xml") {
		text, err := xmlText(io.LimitReader(src, 32<<20))
		w.add(shown, text, false)
		if err != nil && errors.Is(err, errFull) {
			return errFull
		}
		return nil
	}
	if kindOf(head) == plain && bytes.IndexByte(head, 0) < 0 {
		text, err := plainText(src)
		w.add(shown, text, false)
		if err != nil {
			return stop(err)
		}
		return nil
	}
	f, done, err := w.spool(src)
	if f == nil {
		return stop(err)
	}
	defer done()
	if ferr := w.file(shown, name, f, depth+1); ferr != nil {
		return ferr
	}
	if err != nil {
		return stop(err)
	}
	return nil
}

func within(shown, name string) string {
	if shown == "" {
		return name
	}
	return shown + " > " + name
}

// source names files that say that a directory is a source tree.
var source = []string{".git", ".gitignore", ".gitattributes", ".github", "go.mod", "package.json", "Cargo.toml", "pyproject.toml", "setup.py",
	"pom.xml", "build.gradle", "CMakeLists.txt", "Makefile", "flake.nix", "composer.json", "Gemfile", "LICENSE", "LICENSE.md", "LICENSE.txt"}

func (w *walk) named(name string, office bool) (ok bool) {
	if w.entries++; w.entries > maxEntries {
		if w.entries == maxEntries+1 {
			w.unread("the files after the first "+strconv.Itoa(maxEntries), "too many")
		}
		return false
	}
	if !office {
		// At its top, or in the one directory it was packed as.
		for i, p := range strings.Split(strings.TrimPrefix(path.Clean(name), "/"), "/") {
			if i < 2 && slices.Contains(source, p) {
				w.Repository = true
			}
		}
	}
	return true
}

func (w *walk) zip(shown string, f *os.File, z *zip.Reader, depth int) error {
	office, locked := false, 0
	for _, e := range z.File {
		if e.Name == "[Content_Types].xml" || e.Name == "mimetype" && e.UncompressedSize64 < 200 {
			office = true
		}
		if e.Flags&1 == 0 && e.Method != zip.Store && e.Method != zip.Deflate && w.Tool != nil {
			return w.other(shown, "", f, depth) // packed in a way Go does not know
		}
	}
	for _, e := range z.File {
		if !w.named(e.Name, office) {
			return nil
		}
		if e.FileInfo().IsDir() {
			continue
		}
		if e.Flags&1 != 0 {
			locked++
			continue
		}
		src, err := e.Open()
		if err != nil {
			w.unread(within(shown, e.Name), "it is broken")
			continue
		}
		err = w.entry(within(shown, e.Name), path.Base(e.Name), src, depth, office)
		src.Close()
		if err != nil {
			return err
		}
	}
	if locked > 0 {
		w.unread(firstOf(shown, "the archive"), strconv.Itoa(locked)+" files in it are locked with a password")
	}
	return nil
}

// salvage reads the files of a zip whose end, with the list of them, is
// missing: each also has its name before it.
func (w *walk) salvage(shown string, f *os.File, size int64, depth int) error {
	const fixed = 30 // bytes before the name
	buf := make([]byte, 64<<10)
	for at := int64(0); at < size; {
		n, err := f.ReadAt(buf, at)
		if err != nil && err != io.EOF {
			return err
		}
		i := bytes.Index(buf[:n], []byte("PK\x03\x04"))
		if i < 0 {
			at += int64(max(1, n-3))
			continue
		}
		at += int64(i)
		head := make([]byte, fixed)
		if _, err := f.ReadAt(head, at); err != nil {
			return nil
		}
		u16 := func(i int) int64 { return int64(binary.LittleEndian.Uint16(head[i:])) }
		name := make([]byte, u16(26))
		if _, err := f.ReadAt(name, at+fixed); err != nil {
			return nil
		}
		data := at + fixed + u16(26) + u16(28)
		at += 4
		// What is not packed can be read in the file as it is.
		if u16(6)&1 != 0 || u16(8) != int64(zip.Deflate) || data >= size {
			continue
		}
		if !w.named(string(name), false) {
			return nil
		}
		if err := w.entry(within(shown, string(name)), path.Base(string(name)), flate.NewReader(io.NewSectionReader(f, data, size-data)), depth, false); err != nil {
			return err
		}
	}
	return nil
}

func (w *walk) tar(shown string, src io.Reader, depth int) error {
	t := tar.NewReader(src) // entry counts what is unpacked
	for {
		if w.ctx.Err() != nil {
			return errFull
		}
		e, err := t.Next()
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			w.unread(firstOf(shown, "the archive"), "it is broken")
			return nil
		}
		if !w.named(e.Name, false) {
			return nil
		}
		if e.Typeflag != tar.TypeReg {
			continue
		}
		if err := w.entry(within(shown, e.Name), path.Base(e.Name), t, depth, false); err != nil {
			return err
		}
	}
}

// other has bsdtar turn an archive into a tar file, or unpack a single
// compressed one.
func (w *walk) other(shown, name string, f *os.File, depth int) error {
	what := firstOf(shown, name, "the archive")
	if w.Tool == nil {
		w.unread(what, "nothing here opens this kind of archive")
		return nil
	}
	// Read while it is unpacked: of what is too long or breaks off, that which
	// is before counts.
	run := func(read func(src io.Reader) error, tool string, args ...string) (some bool, err error) {
		pr, pw := io.Pipe()
		defer pr.Close()
		ended := make(chan error, 1)
		go func() {
			err := w.Tool(w.ctx, pw, tool, args, f.Name())
			ended <- err
			pw.CloseWithError(err)
		}()
		src := bufio.NewReader(pr)
		if head, err := src.Peek(512); len(head) == 0 || bytes.Count(head, []byte{0}) == len(head) && tool == "bsdtar" {
			pr.Close()
			return false, errors.Join(<-ended, err)
		}
		return true, read(src)
	}
	some, err := run(func(src io.Reader) error { return w.tar(shown, src, depth+1) }, "bsdtar", "-cf", "-", "--format", "pax", "@{}")
	if some {
		return err
	}
	if w.ctx.Err() != nil {
		return errFull
	}
	if some, err = run(func(src io.Reader) error { return w.entry(shown, name, src, depth+1, false) }, "bsdcat", "{}"); some {
		return err
	}
	if w.ctx.Err() != nil {
		return errFull
	}
	why := "it is locked with a password or broken"
	if errors.Is(err, ErrNoTool) {
		why = "nothing here opens this kind of archive"
	}
	w.unread(what, why)
	return nil
}

// limited keeps the first n bytes.
type limited struct {
	// Not embedded: io.Copy would find its ReadFrom, which knows no limit.
	buf bytes.Buffer
	n   int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.n - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (w *walk) pdf(shown, name string, f *os.File) {
	what := firstOf(shown, name)
	if w.Tool == nil {
		w.unread(what, "nothing here reads PDF files")
		return
	}
	text := limited{n: 4 << 20}
	last := strconv.Itoa(maxPages)
	if err := w.Tool(w.ctx, &text, "pdftotext", []string{"-q", "-l", last, "-enc", "UTF-8", "{}", "-"}, f.Name()); err != nil {
		why := "it is locked with a password or broken"
		if errors.Is(err, ErrNoTool) {
			why = "nothing here reads PDF files"
		}
		w.add(shown, text.buf.String(), false)
		w.unread(what, why)
		return
	}
	w.add(shown, strings.ReplaceAll(text.buf.String(), "\f", "\n\n"), false)
	pages := strings.Split(strings.TrimSuffix(text.buf.String(), "\f"), "\f")

	// Text can also be drawn: on pages with pictures, or without text.
	list := limited{n: 1 << 20}
	_ = w.Tool(w.ctx, &list, "pdfimages", []string{"-q", "-list", "-l", last, "{}"}, f.Name())
	drawn := map[int]bool{}
	for line := range strings.Lines(list.buf.String()) {
		if fs := strings.Fields(line); len(fs) > 4 {
			if n, err := strconv.Atoi(fs[0]); err == nil {
				drawn[n] = true
			}
		}
	}
	var show []int
	for i, p := range pages {
		if len(pages) <= 4 || drawn[i+1] || len(strings.TrimSpace(p)) < 40 {
			show = append(show, i+1)
		}
	}
	if len(show) > maxShown {
		w.unread(what, fmt.Sprintf("%d of its pages were not looked at as pictures", len(show)-maxShown))
		show = show[:maxShown]
	}
	for _, n := range show {
		if w.ctx.Err() != nil || w.views >= maxViews {
			w.more++
			continue
		}
		page := limited{n: 32 << 20}
		no := strconv.Itoa(n)
		if err := w.Tool(w.ctx, &page, "pdftoppm", []string{"-q", "-png", "-f", no, "-l", no, "-scale-to", strconv.Itoa(viewSide), "-singlefile", "{}"}, f.Name()); err != nil {
			w.unread(what+", page "+no, "it cannot be drawn")
			continue
		}
		w.look(firstOf(shown, name)+", page "+no, bytes.NewReader(page.buf.Bytes()), int64(page.buf.Len()))
	}
}

// xmlText is the text of an office document, a line per paragraph, cell or
// comment.
func xmlText(src io.Reader) (string, error) {
	d := xml.NewDecoder(src)
	d.Strict = false
	var b strings.Builder
	for b.Len() < 4<<20 {
		t, err := d.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return b.String(), err
		}
		switch t := t.(type) {
		case xml.CharData:
			b.Write(t)
		case xml.EndElement:
			switch t.Name.Local {
			case "p", "h", "si", "tr", "br", "text", "comment", "c":
				b.WriteByte('\n')
			}
		}
	}
	return b.String(), nil
}

// plainText is the text of a file: its beginning and end if it is long, and
// what is written between other bytes if it is not a text file. With an error
// there is the text before it.
func plainText(src io.Reader) (string, error) {
	head, err := io.ReadAll(io.LimitReader(src, Head))
	if err != nil {
		return Reveal(readable(head)), err
	}
	var tail []byte
	cut := false
	buf := make([]byte, 64<<10)
	for {
		n, err := src.Read(buf)
		tail = append(tail, buf[:n]...)
		if len(tail) > 2*Tail {
			tail, cut = append(tail[:0], tail[len(tail)-Tail:]...), true
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Reveal(readable(head)) + "\n[the file breaks off]\n" + Reveal(readable(tail[max(0, len(tail)-Tail):])), err
		}
	}
	if len(tail) > Tail {
		tail, cut = tail[len(tail)-Tail:], true
	}
	if cut {
		return Reveal(readable(head) + "\n[the middle of the file is left out]\n" + readable(tail)), nil
	}
	return Reveal(readable(append(head, tail...))), nil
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

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func cut(s string, n int) string {
	n = max(n, 0)
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
