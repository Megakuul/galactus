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

// AdoptPrivateDirs moves what a session had in <session>/private, which was
// mounted over the account's directory, into its config directory: a copy of
// the settings and the directories for conversations. Interrupted, it goes on
// the next time. The agent wrote all of it, so no link in it is followed.
func AdoptPrivateDirs(oc OldConversations, session string) error {
	root, err := os.OpenRoot(session)
	if err != nil {
		return err
	}
	defer root.Close()
	const old = "private"
	if _, err := root.Lstat(old); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	base, dirs := oc.ConversationDirs()
	config := filepath.Join("config", base)
	move := func(from, to string) error {
		if _, err := root.Lstat(from); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err := root.RemoveAll(to); err != nil {
			return err
		}
		return root.Rename(from, to)
	}
	if err := root.MkdirAll("config", 0o700); err != nil {
		return err
	}
	top, _, _ := strings.Cut(base, string(filepath.Separator))
	if err := move(filepath.Join(old, "settings"), filepath.Join("config", top)); err != nil {
		return err
	}
	// The directories on the way are directories, not links.
	for i, c := range config + "/" {
		if c != filepath.Separator {
			continue
		}
		dir := config[:i]
		if fi, err := root.Lstat(dir); err == nil && fi.IsDir() {
			continue
		} else if err == nil {
			if err := root.Remove(dir); err != nil {
				return err
			}
		}
		if err := root.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	for _, d := range dirs {
		if err := move(filepath.Join(old, d), filepath.Join(config, d)); err != nil {
			return err
		}
	}
	return root.RemoveAll(old)
}

// AdoptConversation copies the conversation ref from the account's directory
// into a session's new config directory. The original goes with its project
// (ForgetConversations).
func AdoptConversation(oc OldConversations, account, config, ref string) error {
	base, _ := oc.ConversationDirs()
	var names []string
	for _, name := range oc.ConversationFiles(ref) {
		names = append(names, filepath.Join(base, name))
	}
	return seedConfig(account, config, names...)
}

// ForgetConversations deletes from an account's directory the conversations
// refs and every other one, with its logs, that mentions one of the paths.
// Agents could write to that directory, so nothing outside of it is touched,
// and nothing is looked for behind a link.
func ForgetConversations(oc OldConversations, account string, refs, paths []string) error {
	base, dirs := oc.ConversationDirs()
	at, err := os.OpenRoot(account)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer at.Close()
	for p := base; p != "."; p = filepath.Dir(p) {
		fi, err := at.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return errors.New("the account's directory " + p + " is not a directory; what conversations left there is not deleted")
		}
	}
	root, err := at.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()

	var errs []error
	remove := func(name string) {
		// The directory itself can be a link to another one in here.
		if fi, err := root.Lstat(filepath.Dir(name)); err != nil || !fi.IsDir() {
			return
		}
		if err := root.RemoveAll(name); err != nil {
			errs = append(errs, err)
		}
	}
	forget := func(ref string) {
		for _, name := range oc.ConversationFiles(ref) {
			remove(name)
		}
	}
	for _, ref := range refs {
		forget(ref)
	}
	for _, d := range dirs {
		if fi, err := root.Lstat(d); err != nil || !fi.IsDir() {
			continue
		}
		names, err := agentfile.Names(root, d, maxSeedNames)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, n := range names {
			name := filepath.Join(d, n)
			found, err := mentions(root, name, paths)
			if err != nil {
				errs = append(errs, err)
			}
			if !found {
				continue
			}
			ref, _, _ := strings.Cut(n, ".")
			forget(ref)
			remove(name)
		}
	}
	return errors.Join(errs...)
}

// mentions reports whether a file at or below name contains one of the texts.
func mentions(root *os.Root, name string, texts []string) (bool, error) {
	if len(name) > maxSeedPath {
		return true, nil // no conversation goes this deep
	}
	fi, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fi.Mode().IsRegular() {
		return contains(root, name, texts)
	}
	if !fi.IsDir() {
		return false, nil
	}
	names, err := agentfile.Names(root, name, maxSeedNames)
	if err != nil {
		return false, err
	}
	var errs []error
	for _, n := range names {
		found, err := mentions(root, filepath.Join(name, n), texts)
		if found {
			return true, nil
		}
		errs = append(errs, err)
	}
	return false, errors.Join(errs...)
}

func contains(root *os.Root, name string, texts []string) (bool, error) {
	f, fi, err := agentfile.Open(root, name)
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
