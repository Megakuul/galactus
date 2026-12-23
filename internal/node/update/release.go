// Package update decides which build of the helper may run on a machine
// besides the one its owner installed, and keeps those builds.
//
// There is one source of trust: the public keys in keys.txt, compiled into
// the helper. A release is a signed list of files with their checksums; the
// workflow that builds the helper signs it, after the tests have passed on
// Linux, macOS and Windows. Where the files come from does not matter, and
// the control plane has no part in it: nothing here reads anything it sent.
package update

import (
	"bytes"
	"crypto/ed25519"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
)

//go:embed keys.txt
var keysTxt string

// testKey replaces the keys. Only test builds set it, when they are linked
// (-X .../update.testKey=...), so that they can sign releases of their own;
// nothing can set it in a program that exists.
var testKey = ""

const goos, goarch = runtime.GOOS, runtime.GOARCH

// ManifestName is the one file that has to be fetched to know a release.
const ManifestName = "galactus-node-release.signed"

// product ends up in every signature, so that nothing else ever signed with
// the same key passes for a release of the helper.
const product = "galactus-node release 1\n"

const (
	maxManifest = 1 << 20
	maxFile     = 300 << 20
)

// Manifest is what the signature covers.
type Manifest struct {
	Version string `json:"version"`
	// Commit is the full revision the files were built from.
	Commit string `json:"commit"`
	// Released orders releases, in seconds since 1970. A helper never goes to
	// one that is not newer than itself, so an old signed release cannot be
	// played back to it.
	Released int64           `json:"released"`
	Files    map[string]File `json:"files"`
}

type File struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Build is what a helper knows about itself.
type Build struct {
	Version  string
	Commit   string
	Released int64
}

// ParseReleased reads the number a build is linked with; 0 for a build that
// is not from a release.
func ParseReleased(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// Newer reports whether the release has something for this build. The same
// revision built elsewhere (the flake) is not news.
func (m *Manifest) Newer(than Build) bool {
	if than.Commit != "" && m.Commit == than.Commit {
		return false
	}
	return m.Released > than.Released
}

// FileName is the helper's file for a platform.
func FileName(goos, goarch string) string {
	n := "galactus-node-" + goos + "-" + goarch
	if goos == "windows" {
		n += ".exe"
	}
	return n
}

// Here is the file for the machine this runs on.
func (m *Manifest) Here() (File, error) {
	name := FileName(goos, goarch)
	f, ok := m.Files[name]
	if !ok {
		return File{}, fmt.Errorf("release %s has no %s", m.Version, name)
	}
	return f, nil
}

// Keys are the public keys a release may be signed with.
func Keys() []ed25519.PublicKey {
	src := keysTxt
	if testKey != "" {
		src = testKey
	}
	return parseKeys(src)
}

func parseKeys(src string) []ed25519.PublicKey {
	var out []ed25519.PublicKey
	for _, line := range strings.Split(src, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if b, err := base64.StdEncoding.DecodeString(f[0]); err == nil && len(b) == ed25519.PublicKeySize {
			out = append(out, b)
		}
	}
	return out
}

// ErrSignature: the file is no release, or not one of ours.
var ErrSignature = errors.New("the release is not signed with a key this helper trusts")

// Sign renders a release: the signature on the first line, the signed text
// behind it. One file, so that the two always belong together.
func Sign(m Manifest, key ed25519.PrivateKey) ([]byte, error) {
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	sig := ed25519.Sign(key, append([]byte(product), body...))
	return append([]byte(base64.StdEncoding.EncodeToString(sig)+"\n"), body...), nil
}

// Verify returns the release only if one of the keys signed it.
func Verify(signed []byte, keys []ed25519.PublicKey) (*Manifest, error) {
	line, body, ok := bytes.Cut(signed, []byte("\n"))
	sig, err := base64.StdEncoding.DecodeString(string(line))
	if !ok || err != nil || len(sig) != ed25519.SignatureSize {
		return nil, ErrSignature
	}
	good := false
	for _, k := range keys {
		good = good || ed25519.Verify(k, append([]byte(product), body...), sig)
	}
	if !good {
		return nil, ErrSignature
	}
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("the signed release is malformed: %w", err)
	}
	if m.Version == "" || m.Commit == "" || m.Released <= 0 {
		return nil, errors.New("the signed release is incomplete")
	}
	for name, f := range m.Files {
		if b, err := hex.DecodeString(f.SHA256); err != nil || len(b) != 32 || f.Size <= 0 || f.Size > maxFile {
			return nil, fmt.Errorf("the signed release has no usable checksum for %s", name)
		}
	}
	return &m, nil
}
