package agent

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/agentfile"
)

// PreparePrivateDirs makes the directories below private that are mounted
// over those of the account, and what they are mounted on. If private is new,
// the conversation ref moves there from the account's directory, where it was
// kept before. It returns the mounts as source and target.
func PreparePrivateDirs(pd PrivateDirs, account, private, ref string) ([][2]string, error) {
	base, dirs, links := pd.PrivateDirs(account)
	_, err := os.Stat(private)
	fresh := errors.Is(err, os.ErrNotExist)
	var mounts [][2]string
	for _, d := range dirs {
		src, dst := filepath.Join(private, d), filepath.Join(base, d)
		for _, p := range []string{src, dst} {
			if err := os.MkdirAll(p, 0o700); err != nil {
				return nil, err
			}
		}
		mounts = append(mounts, [2]string{src, dst})
	}
	for name, target := range links {
		if err := replaceWithLink(filepath.Join(base, name), target); err != nil {
			return nil, err
		}
	}
	if !fresh || ref == "" {
		return mounts, nil
	}
	files := pd.ConversationFiles(ref)
	for _, name := range files {
		if err := copyTree(filepath.Join(base, name), filepath.Join(private, name)); err != nil {
			// Not half a conversation, and tried again next time.
			return nil, errors.Join(err, os.RemoveAll(private))
		}
	}
	for _, name := range files {
		if err := os.RemoveAll(filepath.Join(base, name)); err != nil {
			return nil, err
		}
	}
	return mounts, nil
}

// replaceWithLink makes path a link to target. A file that is there is an
// index or a history of what sessions did, which nobody reads any more.
func replaceWithLink(path, target string) error {
	if got, err := os.Readlink(path); err == nil && got == target {
		return nil
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		_ = os.Remove(path + suffix)
	}
	// Several sessions of the account may do this at once.
	tmp, err := os.MkdirTemp(filepath.Dir(path), ".link-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	link := filepath.Join(tmp, "link")
	if err := os.Symlink(target, link); err != nil {
		return err
	}
	return os.Rename(link, path)
}

// ForgetConversations deletes from an account's directory the conversations
// refs and every other one, with its logs, that mentions one of the paths:
// what was written before sessions had private directories.
func ForgetConversations(pd PrivateDirs, account string, refs, paths []string) error {
	base, dirs, _ := pd.PrivateDirs(account)
	var errs []error
	remove := func(name string) {
		if err := os.RemoveAll(filepath.Join(base, name)); err != nil {
			errs = append(errs, err)
		}
	}
	forget := func(ref string) {
		for _, name := range pd.ConversationFiles(ref) {
			remove(name)
		}
	}
	for _, ref := range refs {
		forget(ref)
	}
	for _, d := range dirs {
		entries, err := os.ReadDir(filepath.Join(base, d))
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		for _, e := range entries {
			name := filepath.Join(d, e.Name())
			found, err := mentions(filepath.Join(base, name), paths)
			if err != nil {
				errs = append(errs, err)
			}
			if !found {
				continue
			}
			ref, _, _ := strings.Cut(e.Name(), ".")
			forget(ref)
			remove(name)
		}
	}
	return errors.Join(errs...)
}

// mentions reports whether a file at or below path contains one of the texts.
func mentions(path string, texts []string) (bool, error) {
	found := false
	err := filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if found, err = contains(p, texts); found {
			return filepath.SkipAll
		}
		return err
	})
	return found, err
}

func contains(path string, texts []string) (bool, error) {
	f, fi, err := agentfile.OpenPath(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()
	if agentfile.Hollow(f, fi) {
		// Hours of reading zeros. Whoever made it wanted that, and no
		// conversation looks like it.
		return true, nil
	}
	keep := 0
	for _, t := range texts {
		keep = max(keep, len(t)-1)
	}
	buf := make([]byte, 0, 256<<10+keep)
	for {
		n, err := f.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		for _, t := range texts {
			if t != "" && bytes.Contains(buf, []byte(t)) {
				return true, nil
			}
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		// A text may lie across two reads.
		if len(buf) > keep {
			buf = append(buf[:0], buf[len(buf)-keep:]...)
		}
	}
}
