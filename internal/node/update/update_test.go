package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func key(b byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{b}, ed25519.SeedSize))
}

func pub(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

func release(version string, released int64, prog []byte) Manifest {
	sum := sha256.Sum256(prog)
	return Manifest{Version: version, Commit: "commit-" + version, Released: released,
		Files: map[string]File{FileName(goos, goarch): {SHA256: hex.EncodeToString(sum[:]), Size: int64(len(prog))}}}
}

// A key in keys.txt that cannot be read would silently mean no updates, or
// one key fewer than its owner believes.
func TestKeysFile(t *testing.T) {
	lines := 0
	for _, l := range strings.Split(keysTxt, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			lines++
		}
	}
	if n := len(parseKeys(keysTxt)); n != lines {
		t.Fatalf("%d of %d keys are readable", n, lines)
	}
	b := base64.StdEncoding.EncodeToString(pub(key(1)))
	if n := len(parseKeys("# c\n\n" + b + " 2026-12-23\n" + b[:20] + "\n")); n != 1 {
		t.Fatalf("%d keys", n)
	}
}

func TestVerify(t *testing.T) {
	good, err := Sign(release("v2", 20, []byte("x")), key(1))
	if err != nil {
		t.Fatal(err)
	}
	keys := []ed25519.PublicKey{pub(key(2)), pub(key(1))}
	if m, err := Verify(good, keys); err != nil || m.Version != "v2" {
		t.Fatalf("%+v %v", m, err)
	}
	line, body, _ := bytes.Cut(good, []byte("\n"))
	// The same text signed for another purpose.
	foreign := append([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key(1), body))+"\n"), body...)
	for name, b := range map[string][]byte{
		"changed text":    bytes.Replace(good, []byte(`"v2"`), []byte(`"v3"`), 1),
		"appended text":   append(bytes.Clone(good), ' '),
		"no signature":    body,
		"empty signature": append([]byte("\n"), body...),
		"signature alone": line,
		"empty":           nil,
		"other purpose":   foreign,
	} {
		if m, err := Verify(b, keys); !errors.Is(err, ErrSignature) || m != nil {
			t.Errorf("%s: %+v %v", name, m, err)
		}
	}
	if _, err := Verify(good, []ed25519.PublicKey{pub(key(2))}); !errors.Is(err, ErrSignature) {
		t.Errorf("another key: %v", err)
	}
	if _, err := Verify(good, nil); !errors.Is(err, ErrSignature) {
		t.Errorf("no key: %v", err)
	}
	// Signed, but useless.
	for name, m := range map[string]Manifest{
		"no version": release("", 20, nil),
		"no time":    release("v2", 0, []byte("x")),
		"checksum":   {Version: "v", Commit: "c", Released: 1, Files: map[string]File{"f": {SHA256: "../../x", Size: 1}}},
		"size":       {Version: "v", Commit: "c", Released: 1, Files: map[string]File{"f": {SHA256: strings.Repeat("0", 64), Size: maxFile + 1}}},
	} {
		b, _ := Sign(m, key(1))
		if _, err := Verify(b, keys); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNewer(t *testing.T) {
	m := &Manifest{Commit: "b", Released: 20}
	for _, c := range []struct {
		b    Build
		want bool
	}{
		{Build{Commit: "a", Released: 10}, true},
		{Build{Commit: "a", Released: 20}, false},
		{Build{Commit: "c", Released: 30}, false}, // an old release played back
		{Build{Commit: "b", Released: 10}, false}, // the same revision
	} {
		if m.Newer(c.b) != c.want {
			t.Errorf("%+v", c.b)
		}
	}
}

// fixture is a store and a place to fetch from.
type fixture struct {
	*Store
	src   Source
	files map[string][]byte
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{files: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := f.files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	f.Store = &Store{Dir: filepath.Join(t.TempDir(), "updates"), Self: Build{Version: "v1", Commit: "commit-v1", Released: 10}, Keys: []ed25519.PublicKey{pub(key(1))}}
	f.src = Source{URL: srv.URL + "/"}
	return f
}

func (f *fixture) install(t *testing.T, version string, released int64) *Installed {
	t.Helper()
	prog := []byte("program " + version)
	f.files[ManifestName], _ = Sign(release(version, released, prog), key(1))
	f.files[FileName(goos, goarch)] = prog
	m, signed, err := f.Latest(context.Background(), f.src)
	if err != nil {
		t.Fatal(err)
	}
	in, err := f.Fetch(context.Background(), f.src, m, signed)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Stage(in); err != nil {
		t.Fatal(err)
	}
	return in
}

func (f *fixture) picks(t *testing.T, version string, unproven bool) *Installed {
	t.Helper()
	in := f.Pick(t.Logf)
	got := ""
	if in != nil {
		got = in.Release.Version
	}
	if got != version || in != nil && in.Unproven != unproven {
		t.Fatalf("runs %q (%+v), want %q", got, in, version)
	}
	return in
}

func TestStoreConfirmAndRevert(t *testing.T) {
	f := newFixture(t)
	f.picks(t, "", false)
	v2 := f.install(t, "v2", 20)
	if f.Current() != nil {
		t.Fatal("an unproven version counts as current")
	}
	f.picks(t, "v2", true)
	if err := f.Confirm(v2.ID); err != nil {
		t.Fatal(err)
	}
	f.picks(t, "v2", false)

	// It ends by itself: never again.
	v3 := f.install(t, "v3", 30)
	f.picks(t, "v3", true)
	f.Revert(v3.ID, true)
	f.picks(t, "v2", false)
	m := release("v3", 30, []byte("program v3"))
	if st := f.Load(); st.Reverted != "v3" || f.Candidate(&m, Build{Released: 20}) {
		t.Fatalf("%+v", st)
	}

	// It does not connect, and v2 does.
	v4 := f.install(t, "v4", 40)
	f.picks(t, "v4", true)
	f.Revert(v4.ID, false)
	f.picks(t, "v2", false)
	m = release("v4", 40, []byte("program v4"))
	if f.Candidate(&m, Build{Released: 20}) {
		t.Fatal("a suspect is tried again before it was judged")
	}
	f.Judge(true)
	if f.Candidate(&m, Build{Released: 20}) {
		t.Fatal("a version that did not work is tried again")
	}

	// It does not connect, and neither does v2.
	v5 := f.install(t, "v5", 50)
	f.picks(t, "v5", true)
	f.Revert(v5.ID, false)
	f.Judge(false)
	m = release("v5", 50, []byte("program v5"))
	if st := f.Load(); st.Reverted != "" || !f.Candidate(&m, Build{Released: 20}) {
		t.Fatalf("a version was blamed for the network: %+v", st)
	}
}

// A machine that goes down with a new version every time.
func TestStoreGivesUpAfterStarts(t *testing.T) {
	f := newFixture(t)
	f.install(t, "v2", 20)
	for range maxStarts {
		f.picks(t, "v2", true)
	}
	f.picks(t, "", false)
	if st := f.Load(); st.Reverted != "v2" || len(st.Bad) != 1 {
		t.Fatalf("%+v", st)
	}
}

// The directory is not trusted: what runs is verified every time.
func TestStoreRefusesWhatWasChanged(t *testing.T) {
	f := newFixture(t)
	in := f.install(t, "v2", 20)
	f.Confirm(in.ID)
	os.Chmod(in.Path, 0o700)
	os.WriteFile(in.Path, []byte("something else"), 0o700)
	f.picks(t, "", false)

	f = newFixture(t)
	in = f.install(t, "v2", 20)
	f.Confirm(in.ID)
	f.Keys = []ed25519.PublicKey{pub(key(2))} // the key was replaced
	f.picks(t, "", false)

	f = newFixture(t)
	f.save(State{Current: "../../evil/ab"})
	f.picks(t, "", false)
}

// The owner installed something newer by hand.
func TestStoreOwnersProgramWins(t *testing.T) {
	f := newFixture(t)
	in := f.install(t, "v2", 20)
	f.Confirm(in.ID)
	f.Self = Build{Version: "v3", Commit: "commit-v3", Released: 30}
	f.picks(t, "", false)
}

func TestFetchRefusals(t *testing.T) {
	f := newFixture(t)
	prog := []byte("program")
	signed, _ := Sign(release("v2", 20, prog), key(1))
	m, _ := Verify(signed, f.Keys)
	for name, served := range map[string][]byte{"changed": []byte("progrbm"), "short": []byte("prog"), "long": []byte("program and more"), "missing": nil} {
		delete(f.files, FileName(goos, goarch))
		if served != nil {
			f.files[FileName(goos, goarch)] = served
		}
		if in, err := f.Fetch(context.Background(), f.src, m, signed); err == nil {
			t.Errorf("%s: %+v", name, in)
		}
		if left, _ := filepath.Glob(filepath.Join(f.Dir, "*", "*")); len(left) != 0 {
			t.Errorf("%s: left behind %v", name, left)
		}
	}
}
