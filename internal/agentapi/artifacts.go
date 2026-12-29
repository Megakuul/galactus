package agentapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

// Artifacts are files an agent hands to the user for download (a built
// binary, a report, a recording). They are stored outside the working tree:
//
//	<ArtifactsDir>/<session ID>/index.json    the records, oldest first
//	<ArtifactsDir>/<session ID>/files/<name>  the content
//
// The CLI uploads the bytes over the socket. The server never opens a path
// the sandbox names, so a symlink in the working tree cannot make the
// control plane read its own files.

// Topics published on the bus with an Artifact: TopicArtifact when one is
// stored or replaced, TopicArtifactRemoved when the agent deleted one or it
// was evicted to keep the store under its overall cap. Deleting a session's
// artifacts with DeleteArtifacts publishes nothing; the caller knows.
const (
	TopicArtifact        = "artifact"
	TopicArtifactRemoved = "artifact.removed"
)

// Artifact describes one stored file.
type Artifact = wire.Artifact

var (
	artifactNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
	// A session ID becomes a directory name, and the HTTP API passes on
	// what a URL said.
	artifactOwnerRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	// Names Windows will not create a file under, whatever the extension;
	// the user downloads artifacts onto every kind of machine.
	windowsDeviceRE = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\..*)?$`)
)

// checkArtifactName refuses names that are not a plain file name on every
// platform: no path separators, no leading dot, no trailing dot, no device
// names, at most 128 characters.
func checkArtifactName(name string) error {
	if !artifactNameRE.MatchString(name) || strings.HasSuffix(name, ".") || windowsDeviceRE.MatchString(name) {
		return fmt.Errorf("%w: artifact name %q is not usable: letters, digits and . _ + - only, starting with a letter or digit, not ending in a dot, at most 128 characters, and not a Windows device name such as con or nul (choose one with --name)", core.ErrInvalid, name)
	}
	return nil
}

func (s *Server) artifactDir(sessionID string) (string, error) {
	if s.deps.ArtifactsDir == "" {
		return "", errors.New("artifacts are not available on this control plane")
	}
	if !artifactOwnerRE.MatchString(sessionID) {
		return "", fmt.Errorf("%w: invalid session ID %q", core.ErrInvalid, sessionID)
	}
	return filepath.Join(s.deps.ArtifactsDir, sessionID), nil
}

func readArtifactIndex(dir string) ([]Artifact, error) {
	b, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if errors.Is(err, os.ErrNotExist) {
		return []Artifact{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Artifact{}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("artifact index of %s is damaged: %v", filepath.Base(dir), err)
	}
	return out, nil
}

func writeArtifactIndex(dir string, as []Artifact) error {
	b, err := json.MarshalIndent(as, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "index.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "index.json"))
}

// Artifacts lists the artifacts of a session, oldest first. It works whether
// or not the session's socket is open. A session without artifacts has an
// empty list.
func (s *Server) Artifacts(sessionID string) ([]Artifact, error) {
	dir, err := s.artifactDir(sessionID)
	if err != nil {
		return nil, err
	}
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	return readArtifactIndex(dir)
}

// OpenArtifact opens one artifact for reading. The caller closes it. A
// missing artifact is core.ErrNotFound.
func (s *Server) OpenArtifact(sessionID, name string) (io.ReadSeekCloser, Artifact, error) {
	dir, err := s.artifactDir(sessionID)
	if err != nil {
		return nil, Artifact{}, err
	}
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	as, err := readArtifactIndex(dir)
	if err != nil {
		return nil, Artifact{}, err
	}
	i := slices.IndexFunc(as, func(a Artifact) bool { return a.Name == name })
	if i < 0 {
		return nil, Artifact{}, fmt.Errorf("artifact %q of session %s: %w", name, sessionID, core.ErrNotFound)
	}
	// The name comes from the index, which only holds validated names.
	f, err := os.Open(filepath.Join(dir, "files", as[i].Name))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, Artifact{}, fmt.Errorf("artifact %q of session %s: %w", name, sessionID, core.ErrNotFound)
		}
		return nil, Artifact{}, err
	}
	return f, as[i], nil
}

// DeleteArtifacts removes every artifact of a session. The session manager
// (or whoever deletes sessions) calls it when a session is deleted; a
// session without artifacts is not an error.
func (s *Server) DeleteArtifacts(sessionID string) error {
	dir, err := s.artifactDir(sessionID)
	if err != nil {
		return err
	}
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	_, err = s.deps.Disks.Remove(context.Background(), dir)
	return err
}

// WhileArtifactsRest calls do while no artifact is stored, read or deleted.
func (s *Server) WhileArtifactsRest(do func() error) error {
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	return do()
}

// deleteArtifact removes one artifact of a session and returns its record.
func (s *Server) deleteArtifact(sessionID, name string) (Artifact, error) {
	dir, err := s.artifactDir(sessionID)
	if err != nil {
		return Artifact{}, err
	}
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	as, err := readArtifactIndex(dir)
	if err != nil {
		return Artifact{}, err
	}
	i := slices.IndexFunc(as, func(a Artifact) bool { return a.Name == name })
	if i < 0 {
		return Artifact{}, fmt.Errorf("no artifact %q in this session (see galactus artifacts): %w", name, core.ErrNotFound)
	}
	a := as[i]
	if err := writeArtifactIndex(dir, slices.Delete(as, i, i+1)); err != nil {
		return Artifact{}, err
	}
	// The index no longer names the file, so a failed removal only leaks
	// space; the next eviction pass does not see it either way.
	if err := os.Remove(filepath.Join(dir, "files", a.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("agentapi: remove artifact", "session", sessionID, "name", a.Name, "err", err)
	}
	return a, nil
}

// allArtifacts reads the indexes of every session. A damaged index is
// skipped: its files cannot be counted or evicted, but they must not stop
// every other session's uploads. The caller holds artifactMu.
func (s *Server) allArtifactsLocked() map[string][]Artifact {
	out := map[string][]Artifact{}
	entries, err := os.ReadDir(s.deps.ArtifactsDir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if (!e.IsDir() && e.Type()&os.ModeSymlink == 0) || !artifactOwnerRE.MatchString(e.Name()) {
			continue
		}
		as, err := readArtifactIndex(filepath.Join(s.deps.ArtifactsDir, e.Name()))
		if err != nil {
			slog.Warn("agentapi: artifact index", "session", e.Name(), "err", err)
			continue
		}
		out[e.Name()] = as
	}
	return out
}

// evictLocked removes the oldest artifacts of all sessions, never one of
// keep's, until need more bytes fit under the overall cap. It returns what
// it removed. The caller holds artifactMu and has checked that need alone
// fits.
func (s *Server) evictLocked(keep string, keepIndex []Artifact, need int64) ([]Artifact, error) {
	all := s.allArtifactsLocked()
	// keep's index as it will be once the upload is in (a replaced copy
	// already taken out).
	all[keep] = keepIndex
	var used int64
	type cand struct {
		owner string
		a     Artifact
	}
	var cands []cand
	for owner, as := range all {
		for _, a := range as {
			used += a.Size
			cands = append(cands, cand{owner, a})
		}
	}
	if used+need <= s.deps.ArtifactMaxTotal {
		return nil, nil
	}
	slices.SortFunc(cands, func(x, y cand) int { return x.a.CreatedAt.Compare(y.a.CreatedAt) })
	var evicted []Artifact
	for _, c := range cands {
		if used+need <= s.deps.ArtifactMaxTotal {
			break
		}
		dir := filepath.Join(s.deps.ArtifactsDir, c.owner)
		as := slices.DeleteFunc(slices.Clone(all[c.owner]), func(a Artifact) bool { return a.Name == c.a.Name })
		if c.owner != keep {
			if err := writeArtifactIndex(dir, as); err != nil {
				return evicted, err
			}
		}
		all[c.owner] = as
		if err := os.Remove(filepath.Join(dir, "files", c.a.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("agentapi: evict artifact", "session", c.owner, "name", c.a.Name, "err", err)
		}
		used -= c.a.Size
		evicted = append(evicted, c.a)
	}
	// keep's own index is written by the caller, without what was evicted.
	return evicted, nil
}

// putArtifact stores r as the session's artifact name, replacing an earlier
// one of that name, and returns it with the artifacts evicted to make room.
func (s *Server) putArtifact(sess core.Session, name string, r io.Reader) (Artifact, []Artifact, error) {
	dir, err := s.artifactDir(sess.ID)
	if err != nil {
		return Artifact{}, nil, err
	}
	if err := checkArtifactName(name); err != nil {
		return Artifact{}, nil, err
	}
	maxFile, maxAll, maxTotal := s.deps.ArtifactMaxFile, s.deps.ArtifactMaxSession, s.deps.ArtifactMaxTotal
	if err := s.deps.Disks.Mkdir(dir); err != nil {
		return Artifact{}, nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o700); err != nil {
		return Artifact{}, nil, err
	}
	// The upload goes to a temporary file first, so a failed or oversized
	// one never replaces a good artifact.
	tmp, err := os.CreateTemp(dir, "upload-*")
	if err != nil {
		return Artifact{}, nil, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, maxFile+1))
	if err != nil {
		return Artifact{}, nil, fmt.Errorf("receiving the file: %w", err)
	}
	if n > maxFile {
		return Artifact{}, nil, fmt.Errorf("%w: the file is larger than the %s allowed per artifact. Compress it, split it, or hand over only what the user needs", core.ErrInvalid, wire.FormatBytes(uint64(maxFile)))
	}
	if n > maxTotal {
		return Artifact{}, nil, fmt.Errorf("%w: the file is larger than the %s the control plane keeps for all artifacts together. Compress it, split it, or hand over only what the user needs", core.ErrInvalid, wire.FormatBytes(uint64(maxTotal)))
	}
	if err := tmp.Close(); err != nil {
		return Artifact{}, nil, err
	}

	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	as, err := readArtifactIndex(dir)
	if err != nil {
		return Artifact{}, nil, err
	}
	as = slices.DeleteFunc(as, func(a Artifact) bool { return a.Name == name })
	var used int64
	for _, a := range as {
		used += a.Size
	}
	if len(as) >= s.maxArtifacts {
		return Artifact{}, nil, fmt.Errorf("%w: this session has %d artifacts, the most it may have; pack several into one archive or remove some with galactus artifact --delete NAME", core.ErrInvalid, len(as))
	}
	if used+n > maxAll {
		return Artifact{}, nil, fmt.Errorf("%w: this session's artifacts would take %s, more than the %s allowed per session (%s are stored in %d other artifacts; storing under an existing name replaces it, galactus artifact --delete NAME removes one)",
			core.ErrInvalid, wire.FormatBytes(uint64(used+n)), wire.FormatBytes(uint64(maxAll)), wire.FormatBytes(uint64(used)), len(as))
	}
	evicted, err := s.evictLocked(sess.ID, as, n)
	if err != nil {
		return Artifact{}, evicted, err
	}
	as = slices.DeleteFunc(as, func(a Artifact) bool {
		return slices.ContainsFunc(evicted, func(e Artifact) bool { return e.SessionID == sess.ID && e.Name == a.Name })
	})
	if err := os.Rename(tmp.Name(), filepath.Join(dir, "files", name)); err != nil {
		return Artifact{}, evicted, err
	}
	a := Artifact{
		Name: name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil)),
		CreatedAt: time.Now().UTC(), SessionID: sess.ID, ProjectID: sess.ProjectID,
	}
	as = append(as, a)
	if err := writeArtifactIndex(dir, as); err != nil {
		return Artifact{}, evicted, err
	}
	return a, evicted, nil
}

func (ss *session) handleArtifacts(w http.ResponseWriter, r *http.Request) {
	if ss.srv.deps.ArtifactsDir == "" {
		writeUnavailable(w, "artifacts are not available on this control plane")
		return
	}
	as, err := ss.srv.Artifacts(ss.s.ID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, as)
}

func (ss *session) publish(topic string, payload any) {
	if ss.srv.deps.Bus != nil {
		ss.srv.deps.Bus.Publish(topic, payload)
	}
}

func (ss *session) handleArtifactPut(w http.ResponseWriter, r *http.Request) {
	if ss.srv.deps.ArtifactsDir == "" {
		writeUnavailable(w, "artifacts are not available on this control plane; to hand a file to the user, commit it or describe how to build it")
		return
	}
	defer ss.enter()()
	// Refuse from the announced size where possible: the client waits for
	// "100 Continue" and then never sends a file that is too large.
	if max := ss.srv.deps.ArtifactMaxFile; r.ContentLength > max {
		writeErr(w, http.StatusRequestEntityTooLarge, wire.CodeBadRequest, fmt.Sprintf("the file has %s, more than the %s allowed per artifact. Compress it, split it, or hand over only what the user needs", wire.FormatBytes(uint64(r.ContentLength)), wire.FormatBytes(uint64(max))))
		return
	}
	a, evicted, err := ss.srv.putArtifact(ss.s, r.URL.Query().Get("name"), r.Body)
	for _, e := range evicted {
		ss.publish(TopicArtifactRemoved, e)
	}
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	ss.publish(TopicArtifact, a)
	for _, e := range evicted {
		a.Evicted = append(a.Evicted, e.SessionID+"/"+e.Name)
	}
	writeJSON(w, a)
}

func (ss *session) handleArtifactDelete(w http.ResponseWriter, r *http.Request) {
	if ss.srv.deps.ArtifactsDir == "" {
		writeUnavailable(w, "artifacts are not available on this control plane")
		return
	}
	a, err := ss.srv.deleteArtifact(ss.s.ID, r.PathValue("name"))
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	ss.publish(TopicArtifactRemoved, a)
	writeJSON(w, a)
}
