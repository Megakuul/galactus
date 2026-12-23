package settings

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/megakuul/galactus/internal/core"
)

// The commit identities of the users: users.json, and one private key per
// user who made one in signing-key-<user>. A key is made here and never
// leaves galactusd: a sandbox asks for signatures (SignCommit).
const (
	usersFile = "users.json"
	keyFile   = "signing-key-"
)

// A user's ID is part of a file name.
var userIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (s *Store) loadUsers() error {
	s.users = map[string]core.UserGit{}
	return readJSON(filepath.Join(s.dir, usersFile), &s.users)
}

func (s *Store) saveUser(id string, u core.UserGit) error {
	if !userIDRe.MatchString(id) {
		return fmt.Errorf("%w: user ID %q", core.ErrInvalid, id)
	}
	next := maps.Clone(s.users)
	if u == (core.UserGit{}) {
		delete(next, id)
	} else {
		next[id] = u
	}
	if err := writeJSON(filepath.Join(s.dir, usersFile), next); err != nil {
		return err
	}
	s.users = next
	return nil
}

// UserGit returns what the user chose; empty for one who chose nothing.
func (s *Store) UserGit(id string) core.UserGit {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.users[id]
}

// IdentityFor is who commits made on the user's request are made as: the
// user, or the installation's identity for one who set none and for "".
func (s *Store) IdentityFor(id string) core.GitIdentity {
	if u := s.UserGit(id); u.Email != "" {
		out := core.GitIdentity{Name: u.Name, Email: u.Email}
		if u.Sign {
			out.SigningKey = u.PublicKey
		}
		return out
	}
	v := s.Get()
	return core.GitIdentity{Name: v.GitName, Email: v.GitEmail}
}

// SetUserGit stores the user's name, address and whether to sign. Name and
// address empty: the installation's identity applies again.
func (s *Store) SetUserGit(id, name, email string, sign bool) error {
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[id]
	if (name == "") != (email == "") {
		return fmt.Errorf("%w: a commit needs a name and an e-mail address", core.ErrInvalid)
	}
	if sign && email == "" {
		return fmt.Errorf("%w: set your name and e-mail address to sign commits", core.ErrInvalid)
	}
	if sign && u.PublicKey == "" {
		return fmt.Errorf("%w: create a signing key first", core.ErrInvalid)
	}
	// Whoever is named answers for the commit, so nobody takes the address
	// of another user.
	for other, o := range s.users {
		if other != id && email != "" && strings.EqualFold(o.Email, email) {
			return fmt.Errorf("%w: another user of this Galactus commits with this address", core.ErrConflict)
		}
	}
	u.Name, u.Email, u.Sign = name, email, sign
	return s.saveUser(id, u)
}

// NewSigningKey makes the user a key, in place of an earlier one.
func (s *Store) NewSigningKey(id string) error {
	if !userIDRe.MatchString(id) {
		return fmt.Errorf("%w: user ID %q", core.ErrInvalid, id)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return err
	}
	block, err := ssh.MarshalPrivateKey(priv, "galactus")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := writeAtomic(s.keyPath(id), pem.EncodeToMemory(block)); err != nil {
		return err
	}
	u := s.users[id]
	u.PublicKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	return s.saveUser(id, u)
}

// RemoveSigningKey deletes the user's key and stops signing.
func (s *Store) RemoveSigningKey(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[id]
	u.PublicKey, u.Sign = "", false
	return s.dropKey(id, u)
}

// ForgetUser deletes everything stored about a user who was removed.
func (s *Store) ForgetUser(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropKey(id, core.UserGit{})
}

func (s *Store) dropKey(id string, next core.UserGit) error {
	if err := s.saveUser(id, next); err != nil {
		return err
	}
	if err := os.Remove(s.keyPath(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("settings: %w", err)
	}
	return nil
}

func (s *Store) keyPath(id string) string { return filepath.Join(s.dir, keyFile+id) }

// SignCommit signs a git commit with the user's key, as `ssh-keygen -Y sign
// -n git` would. The one who asks is an agent, so this signs nothing but a
// commit whose committer is the user, and only while the user wants it.
func (s *Store) SignCommit(id string, commit []byte) (string, error) {
	s.mu.RLock()
	u := s.users[id]
	var key []byte
	var err error
	if u.Sign && u.PublicKey != "" {
		key, err = os.ReadFile(s.keyPath(id))
	}
	s.mu.RUnlock()
	if err != nil {
		return "", fmt.Errorf("settings: read the signing key: %w", err)
	}
	if key == nil {
		return "", fmt.Errorf("%w: the user this session works for does not sign commits", core.ErrForbidden)
	}
	email, ok := committerEmail(commit)
	if !ok {
		return "", fmt.Errorf("%w: only commits are signed", core.ErrInvalid)
	}
	if email != u.Email {
		return "", fmt.Errorf("%w: the committer is <%s>, but this session commits as %s <%s>; do not set another committer", core.ErrForbidden, email, u.Name, u.Email)
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return "", fmt.Errorf("settings: the signing key: %w", err)
	}
	return sshsig(signer, commit)
}

// committerEmail reads the address of the committer header; ok is false for
// anything but a commit object.
func committerEmail(commit []byte) (email string, ok bool) {
	head, _, found := bytes.Cut(commit, []byte("\n\n"))
	if !found || !bytes.HasPrefix(head, []byte("tree ")) {
		return "", false
	}
	n := 0
	for line := range strings.SplitSeq(string(head), "\n") {
		if who, is := strings.CutPrefix(line, "committer "); is {
			_, rest, a := strings.Cut(who, "<")
			addr, _, b := strings.Cut(rest, ">")
			email, ok = addr, a && b
			n++
		}
	}
	return email, ok && n == 1
}

// sshsig is the signature format of OpenSSH (PROTOCOL.sshsig), in git's
// namespace.
func sshsig(signer ssh.Signer, msg []byte) (string, error) {
	const magic, namespace, hash = "SSHSIG", "git", "sha512"
	sum := sha512.Sum512(msg)
	sig, err := signer.Sign(rand.Reader, append([]byte(magic), ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Sum                       []byte
	}{namespace, "", hash, sum[:]})...))
	if err != nil {
		return "", err
	}
	blob := append([]byte(magic), ssh.Marshal(struct {
		Version                   uint32
		Key                       []byte
		Namespace, Reserved, Hash string
		Signature                 []byte
	}{1, signer.PublicKey().Marshal(), namespace, "", hash, ssh.Marshal(sig)})...)
	return string(pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: blob})), nil
}
