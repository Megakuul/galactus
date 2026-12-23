package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/megakuul/galactus/internal/core"
)

var _ core.Machines = (*Service)(nil)

const (
	nsMachines      = "deploy.machines"
	keepMachines    = 20
	machineLookTime = 45 * time.Second
	// An evaluation, a build of the helper on the machine, two boots.
	machineInstallTime = 2 * time.Hour
)

var (
	machineNameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	diskRE        = regexp.MustCompile(`^/dev/[A-Za-z0-9/._:+@-]+$`)
	hostKeyRE     = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
)

// installerName is the program of nix/install-machine.nix for a role, the same
// one the user can run by hand.
func installerName(role core.MachineRole) string {
	if role == core.MachineCluster {
		return "install-cluster-machine"
	}
	return "install-fleet-machine"
}

func (s *Service) installerFor(role core.MachineRole) string {
	if s.installer != "" {
		return s.installer
	}
	return installerName(role)
}

func (s *Service) MachinesReady(role core.MachineRole) error {
	if _, err := exec.LookPath(s.installerFor(role)); err != nil {
		return fmt.Errorf("the program %s is not on galactusd's PATH (the NixOS module puts it there)", installerName(role))
	}
	if role != core.MachineCluster && s.cfg.NodeURL == "" {
		return errors.New("node_url is not configured, so a new node would not know where to connect")
	}
	return nil
}

// machineArgs checks a login and returns the arguments for it. Nothing the
// user typed can be taken for an option: every value is matched first.
func (s *Service) machineArgs(ctx context.Context, l core.MachineLogin) ([]string, error) {
	if l.Role != "" && l.Role != core.MachineFleet && l.Role != core.MachineCluster {
		return nil, invalidf("role must be fleet or cluster")
	}
	if err := s.MachinesReady(l.Role); err != nil {
		return nil, invalid(err)
	}
	if l.User == "" {
		l.User = "root"
	}
	if l.Port == 0 {
		l.Port = 22
	}
	switch {
	case !hostRE.MatchString(l.Host):
		return nil, invalidf("the address must be a host name or an IP address")
	case !userRE.MatchString(l.User):
		return nil, invalidf("invalid user name %q", l.User)
	case l.Port < 1 || l.Port > 65535:
		return nil, invalidf("the port must be between 1 and 65535")
	case !idRE.MatchString(l.KeyID):
		return nil, invalidf("choose an SSH key")
	}
	var k core.SSHKey
	if err := kvGetJSON(ctx, s.store, nsKeys, l.KeyID, &k); err != nil {
		return nil, err
	}
	return []string{l.User + "@" + l.Host, "--port", strconv.Itoa(l.Port), "--ssh-key", s.keysDir() + "/" + l.KeyID}, nil
}

// installerCmd runs the installer in a process group of its own, so that
// what it started ends with it, and as the first to go when memory runs out:
// it evaluates a NixOS system on what may be a small server.
func (s *Service) installerCmd(ctx context.Context, role core.MachineRole, args []string) *exec.Cmd {
	c := exec.CommandContext(ctx, "sh", append([]string{"-c", `echo 900 >/proc/self/oom_score_adj 2>/dev/null; exec "$@"`, "sh", s.installerFor(role)}, args...)...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGTERM) }
	c.WaitDelay = 10 * time.Second
	for _, v := range os.Environ() {
		// No agent: the key named here is the one that logs in.
		if !strings.HasPrefix(v, "SSH_AUTH_SOCK=") {
			c.Env = append(c.Env, v)
		}
	}
	return c
}

func (s *Service) LookAtMachine(ctx context.Context, l core.MachineLogin) (core.MachineFacts, error) {
	var f core.MachineFacts
	args, err := s.machineArgs(ctx, l)
	if err != nil {
		return f, err
	}
	ctx, cancel := context.WithTimeout(ctx, machineLookTime)
	defer cancel()
	c := s.installerCmd(ctx, l.Role, append(args, "--look"))
	var out bytes.Buffer
	said := &tailBuffer{max: 2000}
	c.Stdout, c.Stderr = &out, said
	if err := c.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return f, invalidf("%s did not answer within %s", l.Host, machineLookTime)
		}
		return f, invalidf("%s", machineSaid(said.buf, installerName(l.Role), err))
	}
	if err := json.Unmarshal(out.Bytes(), &f); err != nil {
		return f, fmt.Errorf("the installer's answer is not understood: %w", err)
	}
	return f, nil
}

// machineSaid turns the end of the installer's output into one message.
func machineSaid(b []byte, installer string, err error) string {
	msg := strings.TrimSpace(string(b))
	if i := strings.LastIndex(msg, installer+": "); i >= 0 {
		return msg[i+len(installer)+2:]
	}
	if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
		msg = msg[i+1:]
	}
	if msg == "" {
		return err.Error()
	}
	return msg
}

func (s *Service) InstallMachine(ctx context.Context, req core.MachineInstallRequest) (core.MachineInstall, error) {
	var none core.MachineInstall
	args, err := s.machineArgs(ctx, req.MachineLogin)
	if err != nil {
		return none, err
	}
	switch {
	case !machineNameRE.MatchString(req.Name):
		return none, invalidf("the name may have letters, digits and dashes, at most 63")
	case !diskRE.MatchString(req.Disk):
		return none, invalidf("the disk must be a path under /dev")
	case !hostKeyRE.MatchString(req.HostKey):
		return none, invalidf("host_key must be the fingerprint the machine showed (SHA256:...)")
	case req.Role != core.MachineCluster && req.EnrolToken == "":
		return none, errors.New("no enrolment token")
	}
	join := core.ClusterJoin{MachineLogin: core.MachineLogin{Host: req.Host, KeyID: req.KeyID}, Name: strings.ToLower(req.Name)}
	if req.Role == core.MachineCluster {
		// Found out now, not after the disk is erased.
		if err := s.checkJoin(ctx, join); err != nil {
			return none, err
		}
	}
	if k := strings.TrimSpace(req.AuthorizedKey); k != "" {
		pk, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(k))
		if err != nil || len(bytes.TrimSpace(rest)) > 0 {
			return none, invalidf("the additional key is not one SSH public key")
		}
		args = append(args, "--authorized-key", strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk))))
	}
	args = append(args, "--name", req.Name, "--disk", req.Disk, "--host-key", req.HostKey, "--yes")
	if req.Role != core.MachineCluster {
		args = append(args, "--url", s.cfg.NodeURL)
	}
	if f := s.cfg.NodeHelperFlake; f != "" {
		args = append(args, "--flake-url", f)
	}
	// The machine builds for itself; this server only evaluates.
	args = append(args, "--", "--build-on", "remote")

	m := core.MachineInstall{ID: core.NewID(), Host: req.Host, Name: req.Name, Disk: req.Disk, KeyID: req.KeyID, Role: req.Role, State: core.MachineInstalling, StartedAt: s.now()}
	s.mu.Lock()
	if s.machine != nil {
		busy := s.machine.Name
		s.mu.Unlock()
		return none, fmt.Errorf("%w: %s is being installed; one machine at a time", core.ErrConflict, busy)
	}
	s.machine = &m
	s.active[m.ID] = make(chan struct{})
	s.mu.Unlock()
	end := func() {
		s.mu.Lock()
		s.machine = nil
		close(s.active[m.ID])
		delete(s.active, m.ID)
		s.mu.Unlock()
	}
	lg, err := s.openLog(m.ID)
	if err == nil {
		err = kvPutJSON(ctx, s.store, nsMachines, m.ID, m)
	}
	if err != nil {
		if lg != nil {
			lg.Close()
		}
		end()
		return none, err
	}
	if req.EnrolToken != "" {
		lg.addSecrets([]string{req.EnrolToken})
	}
	_, audited := s.audit(core.AuditEntry{TargetID: m.ID, Action: "install machine", Detail: fmt.Sprintf("erase %s on %s, install %s", m.Disk, m.Host, m.Name)})
	started := m

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer end()
		defer lg.Close()
		cctx, cancel := context.WithTimeout(s.ctx, machineInstallTime)
		defer cancel()
		said := &tailBuffer{max: 2000}
		c := s.installerCmd(cctx, req.Role, args)
		c.Env = append(c.Env, "GALACTUS_ENROL_TOKEN="+req.EnrolToken)
		w := io.MultiWriter(lg, said)
		c.Stdout, c.Stderr = w, w
		err := c.Run()
		if s.ctx.Err() != nil {
			// recoverMachines records it at the next start.
			lg.Printf("galactusd is stopping; the installation is cut off")
			return
		}
		if err == nil && req.Role == core.MachineCluster {
			lg.Printf("adding %s to the cluster", join.Name)
			if _, jerr := s.JoinCluster(cctx, join); jerr != nil {
				err = jerr
				said = &tailBuffer{max: 2000, buf: []byte("it is installed, but could not be added to the cluster: " + lastLine(jerr.Error()))}
			}
		}
		done := m
		done.State, done.EndedAt = core.MachineInstalled, s.now()
		if err != nil {
			done.State, done.Error = core.MachineFailed, redact(machineSaid(said.buf, installerName(req.Role), err), []string{req.EnrolToken})
			if cctx.Err() != nil {
				done.Error = fmt.Sprintf("not finished after %s", machineInstallTime)
			}
			lg.Printf("FAILED: %s", done.Error)
		} else {
			what := "a node"
			if req.Role == core.MachineCluster {
				what = "a machine of the cluster"
			}
			lg.Printf("done: %s is %s", m.Name, what)
		}
		s.saveMachine(done)
		result := string(done.State)
		if done.Error != "" {
			result += ": " + done.Error
		}
		audited(result)
	}()
	return started, nil
}

func (s *Service) saveMachine(m core.MachineInstall) {
	ctx := context.WithoutCancel(s.ctx)
	_ = kvPutJSON(ctx, s.store, nsMachines, m.ID, m)
	all, err := s.MachineInstalls(ctx)
	if err != nil {
		return
	}
	for _, old := range all[min(keepMachines, len(all)):] {
		if old.State != core.MachineInstalling {
			_ = s.store.KVDelete(ctx, nsMachines, old.ID)
			_ = os.Remove(s.logPath(old.ID))
		}
	}
}

func (s *Service) MachineInstalls(ctx context.Context) ([]core.MachineInstall, error) {
	all, err := kvListJSON[core.MachineInstall](ctx, s.store, nsMachines)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].StartedAt.After(all[j].StartedAt) })
	return all, nil
}

func (s *Service) MachineLog(ctx context.Context, id string, w io.Writer, follow bool) error {
	var m core.MachineInstall
	if err := kvGetJSON(ctx, s.store, nsMachines, id, &m); err != nil {
		return err
	}
	return s.copyLog(ctx, id, w, follow)
}

// recoverMachines settles installations that an earlier galactusd did not
// finish. They ended with it.
func (s *Service) recoverMachines() error {
	all, err := s.MachineInstalls(s.ctx)
	if err != nil {
		return err
	}
	for _, m := range all {
		if m.State == core.MachineInstalling {
			m.State, m.EndedAt = core.MachineFailed, s.now()
			m.Error = "galactusd restarted during the installation. The machine may be half installed: start it in a rescue system and install it again"
			s.appendLog(m.ID, "FAILED: "+m.Error)
			s.saveMachine(m)
		}
	}
	return nil
}
