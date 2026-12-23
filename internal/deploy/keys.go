package deploy

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/megakuul/galactus/internal/core"
)

func validKeyName(name string) error {
	if name == "" || len(name) > 64 {
		return invalidf("key name must be 1 to 64 characters")
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return invalidf("key name must be printable text")
		}
	}
	return nil
}

func (s *Service) GenerateKey(ctx context.Context, name string) (core.SSHKey, error) {
	if err := validKeyName(name); err != nil {
		return core.SSHKey{}, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return core.SSHKey{}, fmt.Errorf("generating a key failed")
	}
	return s.storeKey(ctx, name, priv)
}

// ImportKey never puts anything derived from the input into an error: the
// input is a private key, or something the user pasted by mistake.
func (s *Service) ImportKey(ctx context.Context, name string, private []byte) (core.SSHKey, error) {
	if err := validKeyName(name); err != nil {
		return core.SSHKey{}, err
	}
	key, err := ssh.ParseRawPrivateKey(private)
	if err != nil {
		var pm *ssh.PassphraseMissingError
		if errors.As(err, &pm) {
			return core.SSHKey{}, invalidf("%s", "the key is protected by a passphrase; import an unencrypted copy (ssh-keygen -p -N '' -f <copy>)")
		}
		return core.SSHKey{}, invalidf("not an unencrypted private key in OpenSSH or PEM format")
	}
	if k, ok := key.(*rsa.PrivateKey); ok && k.N.BitLen() < 2048 {
		return core.SSHKey{}, invalidf("RSA keys shorter than 2048 bits are not accepted")
	}
	return s.storeKey(ctx, name, key)
}

func (s *Service) storeKey(ctx context.Context, name string, key any) (core.SSHKey, error) {
	existing, err := s.ListKeys(ctx)
	if err != nil {
		return core.SSHKey{}, err
	}
	for _, k := range existing {
		if k.Name == name {
			return core.SSHKey{}, fmt.Errorf("%w: a key named %q exists", core.ErrConflict, name)
		}
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return core.SSHKey{}, invalidf("unsupported key type (supported: Ed25519, ECDSA, RSA)")
	}
	// Always stored in OpenSSH format, whatever was imported: it is the one
	// format every ssh client reads.
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		return core.SSHKey{}, invalidf("unsupported key type (supported: Ed25519, ECDSA, RSA)")
	}
	k := core.SSHKey{
		ID:        core.NewID(),
		Name:      name,
		PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " galactus",
		CreatedAt: s.now(),
	}
	if err := mkPrivateDir(s.keysDir()); err != nil {
		return core.SSHKey{}, err
	}
	if err := writeFileAtomic(s.keysDir()+"/"+k.ID, pem.EncodeToMemory(block), 0o600); err != nil {
		return core.SSHKey{}, fmt.Errorf("storing the key failed: %w", err)
	}
	if err := kvPutJSON(ctx, s.store, nsKeys, k.ID, k); err != nil {
		os.Remove(s.keysDir() + "/" + k.ID)
		return core.SSHKey{}, err
	}
	return k, nil
}

func (s *Service) ListKeys(ctx context.Context) ([]core.SSHKey, error) {
	keys, err := kvListJSON[core.SSHKey](ctx, s.store, nsKeys)
	if err != nil {
		return nil, err
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Name < keys[j].Name })
	return keys, nil
}

func (s *Service) DeleteKey(ctx context.Context, id string) error {
	var k core.SSHKey
	if err := kvGetJSON(ctx, s.store, nsKeys, id, &k); err != nil {
		return err
	}
	targets, err := s.ListTargets(ctx)
	if err != nil {
		return err
	}
	for _, t := range targets {
		if t.KeyID == id {
			return fmt.Errorf("%w: key %q is used by target %s", core.ErrConflict, k.Name, t.Name)
		}
	}
	machines, err := s.clusterMachines(ctx)
	if err != nil {
		return err
	}
	for _, m := range machines {
		if m.KeyID == id {
			return fmt.Errorf("%w: key %q is used by the cluster machine %s", core.ErrConflict, k.Name, m.Name)
		}
	}
	s.mu.Lock()
	m := s.machine
	s.mu.Unlock()
	if m != nil && m.KeyID == id {
		return fmt.Errorf("%w: key %q is installing %s", core.ErrConflict, k.Name, m.Name)
	}
	if err := os.Remove(s.keysDir() + "/" + id); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.store.KVDelete(ctx, nsKeys, id)
}
