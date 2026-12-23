package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	stateFile = "state.json"
	// maxStarts is how often an unproven version is started before it is
	// given up: the machine may go down with it every time.
	maxStarts = 3
)

// Store is <state directory>/updates: the builds that were installed over the
// owner's own, and which of them to run.
//
//	state.json
//	<first 16 digits of the program's checksum>/
//	    galactus-node[.exe]
//	    galactus-node-release.signed    what makes it trustworthy
//
// The signature and the checksum are checked again before every start, so the
// directory is a cache and not something that has to be trusted.
type Store struct {
	Dir  string
	Self Build // the program its owner installed
	Keys []ed25519.PublicKey
}

// State is what has to survive a restart. One process writes at a time: the
// running helper until it ends for an update, its parent from then on until
// the new version has proven itself.
type State struct {
	// Current is the proven version, empty for the owner's own program.
	Current string `json:"current,omitempty"`
	// Pending is installed and has to prove itself.
	Pending string `json:"pending,omitempty"`
	Starts  int    `json:"starts,omitempty"`
	// Suspect did not connect in time. If the version before it does, Suspect
	// is to blame; if not, the network was.
	Suspect string `json:"suspect,omitempty"`
	// Bad versions are never installed again.
	Bad []string `json:"bad,omitempty"`
	// Reverted is the version name of the last one that was taken back.
	Reverted string `json:"reverted,omitempty"`
}

func id(f File) string { return strings.ToLower(f.SHA256[:16]) }

// Load reads the state; without a readable one the owner's program runs.
func (s *Store) Load() State {
	var st State
	b, err := os.ReadFile(filepath.Join(s.Dir, stateFile))
	if err != nil || json.Unmarshal(b, &st) != nil {
		return State{}
	}
	return st
}

func (s *Store) save(st State) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	tmp := filepath.Join(s.Dir, stateFile+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.Dir, stateFile))
}

// Installed is a build in the store that has just been verified.
type Installed struct {
	ID       string
	Path     string
	Release  *Manifest
	Unproven bool
}

func (s *Store) program(id string) string {
	name := "galactus-node"
	if goos == "windows" {
		name += ".exe"
	}
	return filepath.Join(s.Dir, id, name)
}

func (s *Store) open(id string) (*Installed, error) {
	if len(id) != 16 || strings.ContainsAny(id, `/\.`) {
		return nil, errors.New("bad name")
	}
	signed, err := os.ReadFile(filepath.Join(s.Dir, id, ManifestName))
	if err != nil {
		return nil, err
	}
	m, err := Verify(signed, s.Keys)
	if err != nil {
		return nil, err
	}
	f, err := m.Here()
	if err != nil {
		return nil, err
	}
	in, err := os.Open(s.program(id))
	if err != nil {
		return nil, err
	}
	defer in.Close()
	h := sha256.New()
	if _, err := io.Copy(h, in); err != nil {
		return nil, err
	}
	if hex.EncodeToString(h.Sum(nil)) != strings.ToLower(f.SHA256) {
		return nil, errors.New("the program was changed after it was installed")
	}
	return &Installed{ID: id, Path: s.program(id), Release: m}, nil
}

// usable is a verified build that is newer than the owner's own program,
// which wins when the owner installed something newer by hand.
func (s *Store) usable(id string, logf func(string, ...any)) *Installed {
	if id == "" {
		return nil
	}
	in, err := s.open(id)
	if err != nil {
		logf("update: not running the installed version %s: %v", id, err)
		return nil
	}
	if !in.Release.Newer(s.Self) {
		return nil
	}
	return in
}

// Current is the proven build, nil for the owner's own. It changes nothing.
func (s *Store) Current() *Installed {
	return s.usable(s.Load().Current, func(string, ...any) {})
}

// Pick returns the build to run now, nil for the owner's own. It counts the
// starts of one that has not proven itself.
func (s *Store) Pick(logf func(string, ...any)) *Installed {
	st := s.Load()
	before := fmt.Sprint(st)
	var pick *Installed
	if st.Pending != "" {
		if st.Starts >= maxStarts {
			logf("update: version %s was started %d times and never proved itself; going back", st.Pending, st.Starts)
			s.condemn(&st, st.Pending)
		} else if pick = s.usable(st.Pending, logf); pick != nil {
			pick.Unproven = true
			st.Starts++
		} else {
			st.Pending, st.Starts = "", 0
		}
	}
	if pick == nil {
		if pick = s.usable(st.Current, logf); pick == nil {
			st.Current = ""
		}
	}
	if fmt.Sprint(st) != before {
		if err := s.save(st); err != nil {
			logf("update: %v", err)
			if pick != nil && pick.Unproven {
				// Starts that cannot be counted could go on forever.
				return s.usable(st.Current, logf)
			}
		}
	}
	return pick
}

func (s *Store) versionOf(id string) string {
	if in, err := s.open(id); err == nil {
		return in.Release.Version
	}
	return id
}

func (s *Store) condemn(st *State, id string) {
	st.Reverted = s.versionOf(id)
	if !slices.Contains(st.Bad, id) {
		st.Bad = append(st.Bad, id)
	}
	if n := len(st.Bad); n > 20 {
		st.Bad = st.Bad[n-20:]
	}
	if st.Pending == id {
		st.Pending, st.Starts = "", 0
	}
	if st.Suspect == id {
		st.Suspect = ""
	}
}

// Confirm makes a pending version the one to run from now on.
func (s *Store) Confirm(id string) error {
	st := s.Load()
	if st.Pending != id {
		return nil
	}
	old := st.Current
	st.Current, st.Pending, st.Starts, st.Suspect, st.Reverted = id, "", 0, "", ""
	if err := s.save(st); err != nil {
		return err
	}
	// The one before stays until the next update: `status` may run from it.
	ents, _ := os.ReadDir(s.Dir)
	for _, e := range ents {
		if e.IsDir() && e.Name() != id && e.Name() != old {
			os.RemoveAll(filepath.Join(s.Dir, e.Name()))
		}
	}
	return nil
}

// Revert goes back from a pending version. certain: it is to blame whatever
// happens next, because it ended by itself; otherwise Judge finds out.
func (s *Store) Revert(id string, certain bool) error {
	st := s.Load()
	if certain {
		s.condemn(&st, id)
	} else if st.Pending == id {
		st.Pending, st.Starts, st.Suspect, st.Reverted = "", 0, id, s.versionOf(id)
	}
	return s.save(st)
}

// Judge settles what a suspect's failure to connect meant, once it is known
// whether the version before it connects.
func (s *Store) Judge(connected bool) error {
	st := s.Load()
	if st.Suspect == "" {
		return nil
	}
	if connected {
		s.condemn(&st, st.Suspect)
	} else {
		st.Suspect, st.Reverted = "", ""
	}
	return s.save(st)
}

// Unstage takes Stage back.
func (s *Store) Unstage() error {
	st := s.Load()
	st.Pending, st.Starts = "", 0
	return s.save(st)
}

// Source is where releases are published.
type Source struct {
	URL    string
	Client *http.Client // nil: the default one
}

func (src Source) get(ctx context.Context, name string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(src.URL, "/")+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "galactus-node")
	c := src.Client
	if c == nil {
		c = http.DefaultClient
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("%s: %s", name, res.Status)
	}
	return res.Body, nil
}

// Latest is the newest release, verified, and the same as signed.
func (s *Store) Latest(ctx context.Context, src Source) (*Manifest, []byte, error) {
	body, err := src.get(ctx, ManifestName)
	if err != nil {
		return nil, nil, err
	}
	defer body.Close()
	signed, err := io.ReadAll(io.LimitReader(body, maxManifest))
	if err != nil {
		return nil, nil, err
	}
	m, err := Verify(signed, s.Keys)
	return m, signed, err
}

// Candidate reports whether a release is worth installing over running.
func (s *Store) Candidate(m *Manifest, running Build) bool {
	f, err := m.Here()
	if err != nil || !m.Newer(running) || !m.Newer(s.Self) {
		return false
	}
	st := s.Load()
	return !slices.Contains(st.Bad, id(f)) && st.Suspect != id(f)
}

// Fetch brings the program of a verified release into the store. Nothing runs
// it before Stage.
func (s *Store) Fetch(ctx context.Context, src Source, m *Manifest, signed []byte) (*Installed, error) {
	f, err := m.Here()
	if err != nil {
		return nil, err
	}
	if in, err := s.open(id(f)); err == nil && in.Release.Released == m.Released {
		return in, nil
	}
	dir := filepath.Join(s.Dir, id(f))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	name := FileName(goos, goarch)
	body, err := src.get(ctx, name)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	tmp, err := os.CreateTemp(dir, "download-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(body, f.Size+1))
	if err := errors.Join(err, tmp.Chmod(0o700), tmp.Sync(), tmp.Close()); err != nil {
		return nil, err
	}
	if n != f.Size || hex.EncodeToString(h.Sum(nil)) != strings.ToLower(f.SHA256) {
		// The files of a release are replaced one by one, the signed list
		// last, so this can also mean "right now".
		return nil, fmt.Errorf("the download of %s does not match its signed checksum", name)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestName), signed, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), s.program(id(f))); err != nil {
		return nil, err
	}
	return s.open(id(f))
}

// Stage makes an installed build the one to try at the next start.
func (s *Store) Stage(in *Installed) error {
	if _, err := s.open(in.ID); err != nil {
		return err
	}
	st := s.Load()
	st.Pending, st.Starts, st.Suspect = in.ID, 0, ""
	return s.save(st)
}
