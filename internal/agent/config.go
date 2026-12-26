package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/megakuul/galactus/internal/agentfile"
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
// nothing with the account but the access token of its login. The refresh
// token, which works only once, stays with the session manager.
type PrivateConfig interface {
	// SeedConfig copies the owner's settings from the account's config
	// directory into a new private one. It copies no conversations and no
	// credentials.
	SeedConfig(account, private string) error
	// CredentialFile names the file that holds the login, relative to the
	// config directory.
	CredentialFile() string
	// ValidCredential reports whether data is what the CLI keeps in the
	// credential file while it is signed in. Only such content ever becomes
	// an account's login.
	ValidCredential(data []byte) bool
	// ReadCredential tells what there is to know about a login; what it
	// cannot read is left zero.
	ReadCredential(data []byte) Credential
	// SessionCredential is the credential file of a session: the account's
	// without its refresh token, keeping what else the session's CLI has
	// stored in its own file (nil if there is none).
	SessionCredential(account, own []byte) []byte
	// DueCredential is the login in a form that makes the CLI renew it
	// before it does anything else, where the file can say that.
	DueCredential(data []byte) []byte
}

// OpaqueLogin is implemented by a PrivateConfig whose credential file has no
// documented layout. Its login is told from another by the whole file, a file
// that a check left without a login does not mean that the provider refused it,
// and sessions get the login whole and renew their own copy.
type OpaqueLogin interface{ OpaqueLogin() }

// Credential is what a credential file says about a login.
type Credential struct {
	Access  string
	Refresh string    // "" if the login cannot be renewed
	Expires time.Time // of the access token; zero if unknown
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
// is left out. Nothing outside of account is read: agents could once write to
// some accounts' directories, and what they left may still be there.
func seedConfig(account, private string, names ...string) error {
	root, err := os.OpenRoot(account)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range names {
		if err := copyTree(root, name, filepath.Join(private, name)); err != nil {
			return fmt.Errorf("agent: seeding the session's config with %s: %w", name, err)
		}
	}
	return nil
}

const (
	// maxSeedFile bounds one file, which can claim any size.
	maxSeedFile = 2 << 30
	// maxSeedNames bounds one directory, and maxSeedPath how deep they go.
	maxSeedNames = 1 << 20
	maxSeedPath  = 4096
)

// copyTree copies name in root to dst, which nobody else can write to.
func copyTree(root *os.Root, name, dst string) error {
	if len(name) > maxSeedPath {
		return fmt.Errorf("a path of more than %d bytes: %w", maxSeedPath, agentfile.ErrTooLarge)
	}
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		target, err := root.Readlink(name)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	case fi.IsDir():
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return err
		}
		names, err := agentfile.Names(root, name, maxSeedNames)
		if err != nil {
			return err
		}
		for _, n := range names {
			if err := copyTree(root, filepath.Join(name, n), filepath.Join(dst, n)); err != nil {
				return err
			}
		}
		return nil
	case fi.Mode().IsRegular():
		in, fi, err := agentfile.Open(root, name)
		if err != nil {
			return err
		}
		defer in.Close()
		if fi.Size() > maxSeedFile {
			return fmt.Errorf("%s has %d MiB, and at most %d are copied: %w", name, fi.Size()>>20, maxSeedFile>>20, agentfile.ErrTooLarge)
		}
		mode := fs.FileMode(0o600)
		if fi.Mode()&0o100 != 0 {
			mode = 0o700 // scripts of skills and plugins stay executable
		}
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, io.LimitReader(in, maxSeedFile)); err != nil {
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

// jsonObject reads data as a JSON object, an empty one if it is none.
func jsonObject(data []byte) map[string]json.RawMessage {
	var v map[string]json.RawMessage
	if json.Unmarshal(data, &v) != nil || v == nil {
		v = map[string]json.RawMessage{}
	}
	return v
}

// setIn returns the JSON object data with key set to value in the object
// under parent. Data that is no such object comes back as it is.
func setIn(data []byte, parent, key string, value any) []byte {
	top := jsonObject(data)
	in := jsonObject(top[parent])
	if len(in) == 0 {
		return data
	}
	in[key], _ = json.Marshal(value)
	top[parent], _ = json.Marshal(in)
	b, err := json.Marshal(top)
	if err != nil {
		return data
	}
	return b
}
