package agent

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// privateSettings is the session's copy of PrivateDirs.PrivateSettings,
	// below its private directory.
	privateSettings = "settings"
	// privateFrom names the account the copy was made from, and
	// privateLogin holds the login as it was copied last.
	privateFrom  = "settings.from"
	privateLogin = "settings.login"
)

// PreparePrivateDirs makes the directories below private that are mounted
// over those of the account, and what they are mounted on: first a copy of all
// the account's settings, then the directories for conversations. If private
// is new, the conversation ref moves there from the account's directory, where
// it was kept before. It returns the mounts as source and target, in order.
func PreparePrivateDirs(pd PrivateDirs, account, private, ref string) (mounts [][2]string, err error) {
	base, dirs, links := pd.PrivateDirs(account)
	_, serr := os.Stat(private)
	fresh := errors.Is(serr, os.ErrNotExist)
	defer func() {
		if err != nil && fresh { // half made, it must not pass for a session's
			err = errors.Join(err, os.RemoveAll(private))
		}
	}()
	root, login := pd.PrivateSettings(account)
	inRoot, err := filepath.Rel(root, base)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	own := filepath.Join(private, privateSettings)
	mounts = [][2]string{{own, root}}
	if from, err := os.ReadFile(filepath.Join(private, privateFrom)); err != nil || string(from) != account {
		if err := copySettings(root, own, login, inRoot, dirs, links); err != nil {
			return nil, err
		}
		_ = os.Remove(filepath.Join(private, privateLogin))
		if err := os.WriteFile(filepath.Join(private, privateFrom), []byte(account), 0o600); err != nil {
			return nil, err
		}
	}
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
			return nil, err // tried again next time
		}
	}
	for _, name := range files {
		if err := os.RemoveAll(filepath.Join(base, name)); err != nil {
			return nil, err
		}
	}
	return mounts, nil
}

// copySettings makes own a copy of root without the login (and its backup) and without what the
// session has directories for. These are made as something to mount on.
func copySettings(root, own, login, inRoot string, dirs []string, links map[string]string) error {
	tmp := own + ".new"
	if err := errors.Join(os.RemoveAll(tmp), os.MkdirAll(filepath.Join(tmp, inRoot), 0o700)); err != nil {
		return err
	}
	skip := map[string]bool{login: true, login + PreviousSuffix: true}
	for _, d := range dirs {
		skip[filepath.Join(inRoot, d)] = true
	}
	for name := range links {
		skip[filepath.Join(inRoot, name)] = true
	}
	var walk func(dir string) error
	walk = func(dir string) error {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := filepath.Join(dir, e.Name())
			switch {
			case skip[name] || strings.HasPrefix(e.Name(), ".link-"):
			case name == inRoot:
				err = walk(name)
			default:
				err = copyTree(filepath.Join(root, name), filepath.Join(tmp, name))
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return err
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(tmp, inRoot, d), 0o700); err != nil {
			return err
		}
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(tmp, inRoot, name)); err != nil {
			return err
		}
	}
	return errors.Join(os.RemoveAll(own), os.Rename(tmp, own))
}

// SyncPrivateLogin gives the session's copy of the settings the account's
// login when that has changed, or when the copy holds none any more. In between
// the session's CLI renews its own.
func SyncPrivateLogin(pd PrivateDirs, account, private string) error {
	_, err := syncPrivateLogin(pd, account, private, false)
	return err
}

// ResetPrivateLogin gives the session's copy the account's login even if the
// copy holds one of its own. It reports whether there was a difference.
func ResetPrivateLogin(pd PrivateDirs, account, private string) (changed bool, err error) {
	return syncPrivateLogin(pd, account, private, true)
}

func syncPrivateLogin(pd PrivateDirs, account, private string, reset bool) (changed bool, err error) {
	settings, login := pd.PrivateSettings(account)
	data, err := os.ReadFile(filepath.Join(settings, login))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	// Through a root: the agent writes there and could have put a link where
	// the login goes.
	own, err := os.OpenRoot(filepath.Join(private, privateSettings))
	if err != nil {
		return false, err
	}
	defer own.Close()
	valid := func(b []byte) bool { return len(b) > 0 }
	if lf, ok := pd.(LoginFile); ok {
		valid = lf.ValidCredential
	}
	last := filepath.Join(private, privateLogin)
	had, herr := os.ReadFile(last)
	if herr == nil && bytes.Equal(had, data) {
		if !valid(data) {
			return false, nil // nothing better to give
		}
		var now []byte
		if fi, err := own.Lstat(login); err == nil && fi.Mode().IsRegular() && fi.Size() <= MaxCredentialSize {
			now, _ = own.ReadFile(login)
		}
		if bytes.Equal(now, data) || !reset && valid(now) {
			return false, nil
		}
	}
	return true, writePrivateLogin(own, login, last, data)
}

func writePrivateLogin(own *os.Root, login, last string, data []byte) error {
	if len(data) == 0 { // logged out
		if err := own.Remove(login); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		if err := own.MkdirAll(filepath.Dir(login), 0o700); err != nil {
			return err
		}
		tmp := login + ".new"
		_ = own.Remove(tmp)
		if err := own.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		if err := own.Rename(tmp, login); err != nil {
			return err
		}
	}
	return os.WriteFile(last, data, 0o600)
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
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()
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
