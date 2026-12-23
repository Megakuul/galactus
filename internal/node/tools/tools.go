// Package tools carries the programs the Linux helper cannot expect on a
// machine: bubblewrap and pasta, static, for jobs where podman does not work.
//
// The compressed files here are built by nix/node-tools.nix from the
// nixpkgs this repository is locked to; `just node-tools` renews them and the
// flake's node-tools check compares them. They are separate programs under
// their own licences (see README.md here), run as such.
package tools

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// ErrNone: this build carries no programs for its platform.
var ErrNone = errors.New("the helper carries no bubblewrap for this platform")

// Install unpacks the programs below dir, unless they are there unchanged,
// and returns their paths.
func Install(dir string) (bwrap, pasta string, err error) {
	if len(bwrapGz) == 0 || len(pastaGz) == 0 {
		return "", "", ErrNone
	}
	if bwrap, err = unpack(dir, "bwrap", bwrapGz); err != nil {
		return "", "", err
	}
	pasta, err = unpack(dir, "pasta", pastaGz)
	return bwrap, pasta, err
}

func unpack(dir, name string, gz []byte) (string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return "", err
	}
	want, err := io.ReadAll(zr)
	if err != nil {
		return "", err
	}
	// Named by content: jobs of an older helper may still run the old one.
	sum := sha256.Sum256(want)
	dir = filepath.Join(dir, hex.EncodeToString(sum[:6]))
	path := filepath.Join(dir, name)
	if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, want) {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, name+".tmp-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(want)
	if err := errors.Join(err, tmp.Chmod(0o500), tmp.Close()); err != nil {
		return "", err
	}
	return path, os.Rename(tmp.Name(), path)
}
