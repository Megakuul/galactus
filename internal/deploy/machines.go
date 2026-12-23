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
	"slices"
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
	keepMachines    = 50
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
	case req.Role != core.MachineCluster && req.EnrolToken == "" && s.nodes == nil:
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

	j := &machineJob{req: req, args: args, join: join,
		m: core.MachineInstall{ID: core.NewID(), Host: req.Host, Name: req.Name, Disk: req.Disk, KeyID: req.KeyID, Role: req.Role, State: core.MachineQueued, StartedAt: s.now()}}
	m := j.m
	if j.log, err = s.openLog(m.ID); err != nil {
		return none, err
	}
	undo := func(err error) (core.MachineInstall, error) {
		j.log.Close()
		_ = os.Remove(s.logPath(m.ID))
		return none, err
	}
	s.mu.Lock()
	for _, o := range s.installs {
		if o.m.Host == m.Host || strings.EqualFold(o.m.Name, m.Name) {
			s.mu.Unlock()
			return undo(fmt.Errorf("%w: %s (%s) is being installed already", core.ErrConflict, o.m.Name, o.m.Host))
		}
	}
	s.installs = append(s.installs, j)
	s.active[m.ID] = make(chan struct{})
	s.mu.Unlock()
	if err := kvPutJSON(ctx, s.store, nsMachines, m.ID, m); err != nil {
		s.endInstall(j)
		return undo(err)
	}
	_, j.audited = s.audit(core.AuditEntry{TargetID: m.ID, Action: "install machine", Detail: fmt.Sprintf("erase %s on %s, install %s", m.Disk, m.Host, m.Name)})
	s.mu.Lock()
	j.ready = true
	s.mu.Unlock()
	s.startInstalls()

	s.mu.Lock()
	m = j.m
	s.mu.Unlock()
	if m.State == core.MachineQueued {
		j.log.Printf("waiting: this server has no memory for one more installation until another one ends")
		s.wg.Add(1)
		go s.watchInstalls(j)
	}
	s.publishInstalls()
	return m, nil
}

// machineJob is an installation that has not ended. m is guarded by
// Service.mu, the rest does not change once ready is set.
type machineJob struct {
	m       core.MachineInstall
	ready   bool // recorded: it may start
	req     core.MachineInstallRequest
	args    []string
	join    core.ClusterJoin
	log     *deployLog
	audited func(result string)
}

const (
	// machineMemoryMB is what one installer may need here while it evaluates
	// the machine's system: about 700 MB, which it keeps while the machine
	// builds.
	machineMemoryMB = 1024
	maxInstalls     = 8
	installsPoll    = 15 * time.Second
)

// availableMemory returns what the kernel could hand out without swapping,
// in MB; 0 when it does not say.
func availableMemory() int {
	b, _ := os.ReadFile("/proc/meminfo")
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "MemAvailable:"); ok {
			kb, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), " kB"))
			return kb / 1024
		}
	}
	return 0
}

// startInstalls starts what waits, in order, while there is room. One always
// runs. For the others the memory has to do for all that run together: an
// installer takes its share minutes after it started, so what is available
// now says nothing about those that are running.
func (s *Service) startInstalls() {
	free := s.freeMemory()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	running := 0
	for _, j := range s.installs {
		if j.m.State == core.MachineInstalling {
			running++
		}
	}
	for _, j := range s.installs {
		if !j.ready || j.m.State != core.MachineQueued {
			continue
		}
		if running > 0 && (running >= maxInstalls || free < (running+1)*machineMemoryMB) {
			return
		}
		running++
		j.m.State, j.m.StartedAt = core.MachineInstalling, s.now()
		s.wg.Add(1)
		go s.runInstall(j, j.m)
	}
}

// watchInstalls looks for room until j has left the queue: memory also
// becomes free without an installation ending.
func (s *Service) watchInstalls(j *machineJob) {
	defer s.wg.Done()
	t := time.NewTicker(installsPoll)
	defer t.Stop()
	for {
		s.mu.Lock()
		waits := j.m.State == core.MachineQueued && slices.Contains(s.installs, j)
		s.mu.Unlock()
		if !waits {
			return
		}
		select {
		case <-s.ctx.Done():
			// recoverMachines records it at the next start.
			j.log.Close()
			return
		case <-t.C:
			s.startInstalls()
		}
	}
}

// endInstall lets go of an installation; whoever follows its log is done.
func (s *Service) endInstall(j *machineJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installs = slices.DeleteFunc(s.installs, func(o *machineJob) bool { return o == j })
	if c := s.active[j.m.ID]; c != nil {
		close(c)
		delete(s.active, j.m.ID)
	}
}

// keyInstalls names a machine whose installation uses the SSH key, or "".
func (s *Service) keyInstalls(keyID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.installs {
		if j.m.KeyID == keyID {
			return j.m.Name
		}
	}
	return ""
}

// machineTokenTTL covers the build on the machine: the token is used at its
// first boot.
const machineTokenTTL = 3 * time.Hour

// runInstall runs one installation; m is its record as it started.
func (s *Service) runInstall(j *machineJob, m core.MachineInstall) {
	defer s.wg.Done()
	defer s.startInstalls() // the next one
	defer s.endInstall(j)
	defer j.log.Close()
	cctx, cancel := context.WithTimeout(s.ctx, machineInstallTime)
	defer cancel()
	_ = kvPutJSON(context.WithoutCancel(s.ctx), s.store, nsMachines, m.ID, m)
	s.publishInstalls()

	msg := s.install(cctx, j)
	if s.ctx.Err() != nil {
		// recoverMachines records it at the next start.
		j.log.Printf("galactusd is stopping; the installation is cut off")
		return
	}
	m.State, m.EndedAt = core.MachineInstalled, s.now()
	result := string(m.State)
	if msg != "" {
		if cctx.Err() != nil {
			msg = fmt.Sprintf("not finished after %s", machineInstallTime)
		}
		m.State, m.Error = core.MachineFailed, msg
		result = string(m.State) + ": " + msg
		j.log.Printf("FAILED: %s", msg)
	} else if m.Role == core.MachineCluster {
		j.log.Printf("done: %s is a machine of the cluster", m.Name)
	} else {
		j.log.Printf("done: %s is a node", m.Name)
	}
	s.saveMachine(m)
	j.audited(result)
}

// install does the work and returns what went wrong, or "".
func (s *Service) install(ctx context.Context, j *machineJob) string {
	token := j.req.EnrolToken
	if j.req.Role == core.MachineCluster {
		// The cluster may have changed while this one waited, and the disk is
		// still untouched.
		if err := s.checkJoin(ctx, j.join); err != nil {
			return err.Error()
		}
	} else if token == "" {
		// Made now and not when it was asked for: it would run out in the queue.
		var err error
		if token, err = s.nodes.NewEnrolToken(ctx, machineTokenTTL); err != nil {
			return "no enrolment token: " + err.Error()
		}
	}
	if token != "" {
		j.log.addSecrets([]string{token})
	}
	said := &tailBuffer{max: 2000}
	c := s.installerCmd(ctx, j.req.Role, j.args)
	c.Env = append(c.Env, "GALACTUS_ENROL_TOKEN="+token)
	w := io.MultiWriter(j.log, said)
	c.Stdout, c.Stderr = w, w
	if err := c.Run(); err != nil {
		msg := machineSaid(said.buf, installerName(j.req.Role), err)
		if token != "" {
			msg = redact(msg, []string{token})
		}
		return msg
	}
	if j.req.Role != core.MachineCluster {
		return ""
	}
	for {
		j.log.Printf("adding %s to the cluster", j.join.Name)
		_, err := s.JoinCluster(ctx, j.join)
		if err == nil {
			return ""
		}
		if !errors.Is(err, errClusterBusy) || ctx.Err() != nil {
			return "it is installed, but could not be added to the cluster: " + lastLine(err.Error())
		}
		// Another server is joining or a deployment is running.
		j.log.Printf("the cluster is being changed; waiting")
		if unlock, err := s.lockCluster(ctx); err == nil {
			unlock()
		}
	}
}

func (s *Service) RemoveMachineInstall(ctx context.Context, id string) error {
	s.mu.Lock()
	i := slices.IndexFunc(s.installs, func(j *machineJob) bool { return j.m.ID == id })
	var j *machineJob
	if i >= 0 {
		j = s.installs[i]
		if !j.ready || j.m.State != core.MachineQueued {
			s.mu.Unlock()
			return fmt.Errorf("%w: %s is being installed; that cannot be stopped", core.ErrConflict, j.m.Name)
		}
		s.installs = slices.Delete(s.installs, i, i+1)
	}
	s.mu.Unlock()
	if j != nil {
		j.log.Close()
		j.audited("taken out of the queue; nothing was changed")
		s.endInstall(j)
	} else {
		var m core.MachineInstall
		if err := kvGetJSON(ctx, s.store, nsMachines, id, &m); err != nil {
			return err
		}
	}
	if err := s.store.KVDelete(ctx, nsMachines, id); err != nil {
		return err
	}
	_ = os.Remove(s.logPath(id))
	s.publishInstalls()
	return nil
}

func (s *Service) publishInstalls() {
	s.installsPub.Lock()
	defer s.installsPub.Unlock()
	if all, err := s.MachineInstalls(context.WithoutCancel(s.ctx)); err == nil {
		s.publish(core.TopicMachines, all)
	}
}

func machineEnded(m core.MachineInstall) bool {
	return m.State == core.MachineInstalled || m.State == core.MachineFailed
}

func (s *Service) saveMachine(m core.MachineInstall) {
	ctx := context.WithoutCancel(s.ctx)
	_ = kvPutJSON(ctx, s.store, nsMachines, m.ID, m)
	all, err := s.MachineInstalls(ctx)
	if err != nil {
		return
	}
	for _, old := range all[min(keepMachines, len(all)):] {
		if machineEnded(old) {
			_ = s.store.KVDelete(ctx, nsMachines, old.ID)
			_ = os.Remove(s.logPath(old.ID))
		}
	}
	s.publishInstalls()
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
		if !machineEnded(m) {
			waited := m.State == core.MachineQueued
			m.State, m.EndedAt = core.MachineFailed, s.now()
			m.Error = "galactusd restarted before its turn came. Nothing was changed on the machine; install it again"
			if !waited {
				m.Error = "galactusd restarted during the installation. The machine may be half installed: start it in a rescue system and install it again"
			}
			s.appendLog(m.ID, "FAILED: "+m.Error)
			s.saveMachine(m)
		}
	}
	return nil
}
