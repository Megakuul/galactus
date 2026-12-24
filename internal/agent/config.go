package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// PrivateConfig is implemented by adapters whose CLI runs on a config
// directory that belongs to one session instead of the account's.
//
// The account's directory holds the login and whatever the owner set up
// through the login terminal. If every session of every project mounted it,
// one prompt-injected session could read the conversations of the others
// and leave settings, hooks or instructions behind that load in all later
// ones. So a session gets a directory of its own: seeded once with a copy
// of the owner's settings, holding its own conversations, and sharing
// nothing with the account but the credential files, which the session
// manager carries back and forth (a CLI rewrites them when it refreshes its
// token, and the other sessions of the account need the new one).
type PrivateConfig interface {
	// SeedConfig copies the owner's settings from the account's config
	// directory into a new private one. It copies no conversations and no
	// credentials.
	SeedConfig(account, private string) error
	// CredentialFiles names the files that hold the login, relative to the
	// config directory.
	CredentialFiles() []string
	// ValidCredential reports whether data is what the CLI keeps in the
	// named credential file. Only such content is ever copied from a
	// session back to the account.
	ValidCredential(name string, data []byte) bool
}

// AccountState is implemented by adapters whose private config directory
// says more about the account than the credential files do.
type AccountState interface {
	// ChangeAccount brings a private directory in line with another account.
	// The private directory is the agent's to write: nothing outside it may
	// be touched, whatever links it holds.
	ChangeAccount(account, private string) error
}

// MaxCredentialSize bounds a credential file; the real ones are a few
// kilobytes.
const MaxCredentialSize = 256 << 10

// seedConfig copies the named files and directories from account to
// private. What does not exist is skipped. Symbolic links are recreated as
// they are, not followed; anything that is neither file, directory nor link
// is left out.
func seedConfig(account, private string, names ...string) error {
	for _, name := range names {
		if err := copyTree(filepath.Join(account, name), filepath.Join(private, name)); err != nil {
			return fmt.Errorf("agent: seeding the session's config with %s: %w", name, err)
		}
	}
	return nil
}

func copyTree(src, dst string) error {
	fi, err := os.Lstat(src)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		return os.Symlink(target, dst)
	case fi.IsDir():
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	case fi.Mode().IsRegular():
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		mode := fs.FileMode(0o600)
		if fi.Mode()&0o100 != 0 {
			mode = 0o700 // scripts of skills and plugins stay executable
		}
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	}
	return nil
}

// jsonHasStrings reports whether data is a JSON object in which, under the
// given path of keys, at least one of the named fields is a non-empty
// string.
func jsonHasStrings(data []byte, path []string, fields ...string) bool {
	var v map[string]json.RawMessage
	if json.Unmarshal(data, &v) != nil {
		return false
	}
	for _, key := range path {
		var next map[string]json.RawMessage
		if json.Unmarshal(v[key], &next) != nil || next == nil {
			return false
		}
		v = next
	}
	for _, f := range fields {
		var s string
		if json.Unmarshal(v[f], &s) == nil && s != "" {
			return true
		}
	}
	return false
}
