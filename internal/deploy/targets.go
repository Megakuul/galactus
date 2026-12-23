package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/megakuul/galactus/internal/core"
)

// buildOnTarget is the only supported value of DeployTarget.BuildOn.
const buildOnTarget = "target"

func (s *Service) PutTarget(ctx context.Context, t core.DeployTarget) (core.DeployTarget, error) {
	if !targetNameRE.MatchString(t.Name) {
		return t, invalidf("target name %q: use lowercase letters, digits and dashes", t.Name)
	}
	if t.Name == core.ClusterTarget || t.ID == core.ClusterTarget {
		return t, invalidf("the name %q belongs to the production cluster", t.Name)
	}
	if t.Kind != core.TargetTest && t.Kind != core.TargetProduction {
		return t, invalidf("target kind must be %q or %q", core.TargetTest, core.TargetProduction)
	}
	if !hostRE.MatchString(t.Host) {
		return t, invalidf("host %q is not a host name or IP address", t.Host)
	}
	if t.Port < 0 || t.Port > 65535 {
		return t, invalidf("port %d is out of range", t.Port)
	}
	if t.User == "" {
		t.User = "root"
	}
	if !userRE.MatchString(t.User) {
		return t, invalidf("user %q is not a login name", t.User)
	}
	var key core.SSHKey
	if err := kvGetJSON(ctx, s.store, nsKeys, t.KeyID, &key); err != nil {
		if errors.Is(err, core.ErrNotFound) {
			return t, invalidf("key %q does not exist: generate or import a key first", t.KeyID)
		}
		return t, fmt.Errorf("key %q: %w", t.KeyID, err)
	}
	if t.BuildOn == "" {
		t.BuildOn = buildOnTarget
	}
	if t.BuildOn != buildOnTarget {
		return t, invalidf("build_on %q: building on a node is not implemented, only %q is (see docs/deployments.md)", t.BuildOn, buildOnTarget)
	}
	if t.HostKey != "" {
		hk, _, err := normalizeHostKey(t.HostKey)
		if err != nil {
			return t, invalid(err)
		}
		t.HostKey = hk
	}
	all, err := s.ListTargets(ctx)
	if err != nil {
		return t, err
	}
	var old *core.DeployTarget
	for i := range all {
		if all[i].ID == t.ID && t.ID != "" {
			old = &all[i]
		} else if all[i].Name == t.Name {
			return t, fmt.Errorf("%w: a target named %q exists", core.ErrConflict, t.Name)
		}
	}
	switch {
	case t.ID == "":
		t.ID = core.NewID()
		t.CreatedAt = s.now()
		// The contract's default: agents may run commands on test targets.
		// A bool cannot say "unset", so a new test target always starts
		// with it on; an update can turn it off.
		if t.Kind == core.TargetTest {
			t.AllowExec = true
		}
	case old == nil:
		return t, fmt.Errorf("target %q: %w", t.ID, core.ErrNotFound)
	default:
		t.CreatedAt = old.CreatedAt
		// The shared connection belongs to the old address and key.
		s.rem.disconnect(*old)
	}
	if err := kvPutJSON(ctx, s.store, nsTargets, t.ID, t); err != nil {
		return t, err
	}
	s.publish(core.TopicTarget, t)
	return t, nil
}

func (s *Service) GetTarget(ctx context.Context, idOrName string) (core.DeployTarget, error) {
	var t core.DeployTarget
	err := kvGetJSON(ctx, s.store, nsTargets, idOrName, &t)
	if err == nil {
		return t, nil
	}
	if !errors.Is(err, core.ErrNotFound) {
		return t, err
	}
	all, err := s.ListTargets(ctx)
	if err != nil {
		return t, err
	}
	for _, c := range all {
		if c.Name == idOrName {
			return c, nil
		}
	}
	return t, fmt.Errorf("deployment target %q: %w", idOrName, core.ErrNotFound)
}

// ListTargets returns the registered targets and, if there is one, the
// production cluster, which is deployed to like a target.
func (s *Service) ListTargets(ctx context.Context) ([]core.DeployTarget, error) {
	ts, err := kvListJSON[core.DeployTarget](ctx, s.store, nsTargets)
	if err != nil {
		return nil, err
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].Name < ts[j].Name })
	ms, err := s.clusterMachines(ctx)
	if err != nil {
		return nil, err
	}
	if len(ms) > 0 {
		ts = append(ts, clusterAsTarget(ms))
	}
	return ts, nil
}

func (s *Service) DeleteTarget(ctx context.Context, id string) error {
	t, err := s.GetTarget(ctx, id)
	if err != nil {
		return err
	}
	if isClusterTarget(t) {
		return invalidf("the cluster is not a single target; remove its machines instead")
	}
	if err := s.acquire(t, "its removal"); err != nil {
		return err
	}
	defer s.release(t.ID)
	s.rem.disconnect(t)
	os.Remove(filepath.Join(s.dir, "known_hosts", t.ID))
	return s.store.KVDelete(ctx, nsTargets, t.ID)
}

// CheckTarget connects and probes. The first successful contact pins the
// host key. A reachable target that cannot be deployed to is reported in
// TargetInfo.Error; a changed host key is an error.
func (s *Service) CheckTarget(ctx context.Context, id string) (core.TargetInfo, error) {
	t, err := s.GetTarget(ctx, id)
	if err != nil {
		return core.TargetInfo{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.tm.probe)
	defer cancel()
	if isClusterTarget(t) {
		return s.clusterInfo(ctx)
	}
	info := core.TargetInfo{HostKey: t.HostKey}
	if t.HostKey == "" {
		hk, err := s.rem.pin(ctx, t)
		if err != nil {
			info.Error = "first contact failed: " + err.Error()
			return info, nil
		}
		// Re-read: the target may have been edited while we connected.
		cur, err := s.GetTarget(ctx, t.ID)
		if err != nil {
			return info, err
		}
		if cur.HostKey == "" {
			cur.HostKey = hk
			if err := kvPutJSON(ctx, s.store, nsTargets, cur.ID, cur); err != nil {
				return info, err
			}
			s.publish(core.TopicTarget, cur)
		}
		t = cur
		info.HostKey = t.HostKey
	}
	p, err := s.rem.probe(ctx, t)
	if err != nil {
		if errors.Is(err, ErrHostKeyChanged) {
			info.Error = err.Error()
			return info, err
		}
		info.Error = err.Error()
		return info, nil
	}
	info.Reachable = true
	info.NixOSVersion = p.Version
	info.System = p.System
	info.CurrentSystem = p.Current
	switch {
	case !p.NixOS:
		info.Error = "the server is not running NixOS"
	case !p.CanActivate:
		info.Error = fmt.Sprintf("user %s can log in but cannot activate a system: it is not root and `sudo -n` asks for a password", t.User)
	}
	return info, nil
}

// Exec runs argv on the target as the target's login user. Nothing is
// interpreted by a shell on the control plane, and the remote side receives
// exactly argv.
func (s *Service) Exec(ctx context.Context, targetID, sessionID string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	t, err := s.GetTarget(ctx, targetID)
	if err != nil {
		return -1, err
	}
	line, qerr := shellJoin(argv)
	if qerr != nil {
		line = fmt.Sprintf("%q", argv)
	}
	_, done := s.audit(core.AuditEntry{TargetID: t.ID, SessionID: sessionID, Action: "exec", Detail: line})
	if sessionID != "" && !t.AllowExec {
		done("refused: the target does not allow commands from sessions")
		return -1, fmt.Errorf("%w: target %s does not allow commands from agent sessions (allow_exec is off)", core.ErrForbidden, t.Name)
	}
	if qerr != nil {
		done("refused: " + qerr.Error())
		return -1, invalid(qerr)
	}
	if isClusterTarget(t) {
		done("refused: not one machine")
		return -1, invalidf("the cluster is several machines, not one to run a command on")
	}
	if t.HostKey == "" {
		done("refused: host key not pinned")
		return -1, errNotChecked(t)
	}
	code, err := s.rem.exec(ctx, t, argv, stdin, stdout, stderr)
	if err != nil {
		done("error: " + err.Error())
		return -1, err
	}
	done(fmt.Sprintf("exit %d", code))
	return code, nil
}

func errNotChecked(t core.DeployTarget) error {
	return fmt.Errorf("target %s has no pinned host key yet: run the target check once to pin it", t.Name)
}
