// node-release signs what packaging/node-assets.sh built, so that helpers
// install it by themselves (internal/node/update), and makes the key for it.
//
//	node-release keygen
//	    prints a new key pair: the private key on stdout, for a pipe into the
//	    secret store, the public one on stderr. See `just node-signing-key`.
//	node-release sign -version V -commit SHA -released UNIX DIR
//	    writes DIR/galactus-node-release.signed over the helpers in DIR. The
//	    private key is read from NODE_SIGNING_KEY.
//	node-release verify DIR
//	    checks such a directory with the keys compiled into the helper.
//
// The release workflow runs sign, after the tests on every system.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/node/update"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "node-release:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: node-release keygen | sign -version V -commit SHA -released UNIX DIR | verify DIR")
	}
	switch args[0] {
	case "keygen":
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		fmt.Println(base64.StdEncoding.EncodeToString(priv.Seed()))
		fmt.Fprintln(os.Stderr, base64.StdEncoding.EncodeToString(pub))
		return nil
	case "sign":
		fs := flag.NewFlagSet("sign", flag.ContinueOnError)
		var m update.Manifest
		fs.StringVar(&m.Version, "version", "", "version the helpers were built with")
		fs.StringVar(&m.Commit, "commit", "", "full revision they were built from")
		fs.Int64Var(&m.Released, "released", 0, "time of that revision, seconds since 1970")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return errors.New("sign takes one directory")
		}
		return sign(m, fs.Arg(0), os.Getenv("NODE_SIGNING_KEY"))
	case "verify":
		if len(args) != 2 {
			return errors.New("verify takes one directory")
		}
		m, err := verify(args[1])
		if err == nil {
			fmt.Printf("%s of %s: %d files, signature good\n", m.Version, m.Commit, len(m.Files))
		}
		return err
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func sign(m update.Manifest, dir, key string) error {
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(seed) != ed25519.SeedSize {
		return errors.New("NODE_SIGNING_KEY is not a key made by `node-release keygen`")
	}
	files, err := helpers(dir)
	if err != nil {
		return err
	}
	m.Files = files
	signed, err := update.Sign(m, ed25519.NewKeyFromSeed(seed))
	if err != nil {
		return err
	}
	// With the keys the helpers have: a release that they would refuse is
	// noticed here and not on every machine.
	if _, err := update.Verify(signed, update.Keys()); err != nil {
		return fmt.Errorf("the public key of NODE_SIGNING_KEY is missing in internal/node/update/keys.txt, or the release is incomplete: %w", err)
	}
	return os.WriteFile(filepath.Join(dir, update.ManifestName), signed, 0o644)
}

func verify(dir string) (*update.Manifest, error) {
	signed, err := os.ReadFile(filepath.Join(dir, update.ManifestName))
	if err != nil {
		return nil, err
	}
	m, err := update.Verify(signed, update.Keys())
	if err != nil {
		return nil, err
	}
	have, err := helpers(dir)
	if err != nil {
		return nil, err
	}
	for name, f := range m.Files {
		if have[name] != f {
			return nil, fmt.Errorf("%s is not the file that was signed", name)
		}
	}
	return m, nil
}

// helpers are the checksums of the helper programs in dir. Every platform has
// to be there: one that is missing would stop getting updates.
func helpers(dir string) (map[string]update.File, error) {
	out := map[string]update.File{}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, goarch := range []string{"amd64", "arm64"} {
			name := update.FileName(goos, goarch)
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(b)
			out[name] = update.File{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))}
		}
	}
	return out, nil
}
