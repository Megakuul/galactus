//go:build !windows

package wsync

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A job that still runs in the tree while the next sync comes can put
// anything where the sync keeps its own files.
func TestPlantedStateDoesNotStopApply(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := BuildManifest(context.Background(), src, "w")
	if err != nil {
		t.Fatal(err)
	}
	blob := func(_ context.Context, sum string) (io.ReadCloser, error) { return OpenBlob(src, m, sum) }
	fifo := func(p string) error { return syscall.Mkfifo(p, 0o600) }
	text := func(b string) func(string) error {
		return func(p string) error { return os.WriteFile(p, []byte(b), 0o600) }
	}
	for name, c := range map[string]struct {
		at    string
		plant func(string) error
	}{
		"fifo as state":       {stateRel, fifo},
		"fifo as temporary":   {stateRel + ".tmp", fifo},
		"folder as temporary": {stateRel + ".tmp", func(p string) error { return os.MkdirAll(filepath.Join(p, "x"), 0o700) }},
		"fifo as a file":      {"a", fifo},
		"huge state": {stateRel, func(p string) error {
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				return err
			}
			return os.Truncate(p, 1<<40)
		}},
		"very many files": {stateRel, text(`{"version":1,"files":{` + strings.Repeat(`"b":{},`, 10) + `"c":{}}`)},
		"files is null":   {stateRel, text(`{"version":1,"files":null}`)},
		"cut off":         {stateRel, text(`{"version":1,"files":{"a":`)},
	} {
		t.Run(name, func(t *testing.T) {
			dst := t.TempDir()
			apply := func() error { _, err := Apply(context.Background(), dst, m, blob); return err }
			if err := apply(); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(dst, filepath.FromSlash(c.at))
			os.Remove(p)
			if err := c.plant(p); err != nil {
				t.Skip(err)
			}
			done := make(chan error, 1)
			go func() { done <- apply() }()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("it waits for ever")
			}
			if b, err := os.ReadFile(filepath.Join(dst, "a")); err != nil || string(b) != "one" {
				t.Errorf("the file: %q %v", b, err)
			}
			f, err := os.Open(filepath.Join(dst, filepath.FromSlash(stateRel)))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if s, err := readState(f); err != nil || s.Files["a"].SHA256 == "" {
				t.Errorf("the state afterwards: %+v %v", s, err)
			}
		})
	}
}

func TestStateHasALimit(t *testing.T) {
	r := io.MultiReader(strings.NewReader(`{"version":1,"files":{`), &names{left: maxStateFiles + 1}, strings.NewReader(`"x":{}}}`))
	if s, err := readState(r); err != errOverLimit || len(s.Files) > maxStateFiles {
		t.Errorf("%d files, %v", len(s.Files), err)
	}
}

// names yields as many different entries as it is told to.
type names struct {
	left int
	buf  []byte
}

func (n *names) Read(p []byte) (int, error) {
	if len(n.buf) == 0 {
		if n.left == 0 {
			return 0, io.EOF
		}
		n.left--
		n.buf = []byte(`"` + strconv.Itoa(n.left) + `":{},`)
	}
	c := copy(p, n.buf)
	n.buf = n.buf[c:]
	return c, nil
}
