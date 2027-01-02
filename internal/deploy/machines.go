package deploy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

// KeepMachines is how many ended installations stay, with their logs.
const KeepMachines = 50

const (
	nsMachines      = "deploy.machines"
	machineLookTime = 45 * time.Second
	// An evaluation, a build of the helper on the machine, two boots.
	machineInstallTime = 2 * time.Hour
)

var (
	userRE        = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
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
func installerCmd(ctx context.Context, program string, args []string) *exec.Cmd {
	c := exec.CommandContext(ctx, "sh", append([]string{"-c", `echo 900 >/proc/self/oom_score_adj 2>/dev/null; exec "$@"`, "sh", program}, args...)...)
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
	c := installerCmd(ctx, s.installerFor(l.Role), append(args, "--look"))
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
	id := core.RequestID(ctx, "install")
	if old := (core.MachineInstall{}); id != "" && kvGetJSON(ctx, s.store, nsMachines, id, &old) == nil {
		return old, nil // the answer to the first request got lost
	}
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
	if req.Role != core.MachineCluster {
		req.ClusterID = ""
	} else {
		// Found out now, not after the disk is erased.
		if err := s.checkJoin(ctx, joinOf(core.MachineInstall{ClusterID: req.ClusterID, Host: req.Host, KeyID: req.KeyID, Name: req.Name})); err != nil {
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

	j := &machineJob{token: req.EnrolToken, args: args, bootID: bootID(),
		m: core.MachineInstall{ID: cmp.Or(id, core.NewID()), Host: req.Host, Name: req.Name, Disk: req.Disk, KeyID: req.KeyID, Role: req.Role, ClusterID: req.ClusterID, State: core.MachineQueued, StartedAt: s.now()}}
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
	if s.stopping {
		s.mu.Unlock()
		return undo(fmt.Errorf("%w: the installation begins when it is back", core.ErrRestarting))
	}
	for _, o := range s.installs {
		if o.m.Host == m.Host || strings.EqualFold(o.m.Name, m.Name) {
			s.mu.Unlock()
			return undo(fmt.Errorf("%w: %s (%s) is being installed already", core.ErrConflict, o.m.Name, o.m.Host))
		}
	}
	s.installs = append(s.installs, j)
	s.active[m.ID] = make(chan struct{})
	s.mu.Unlock()
	if err := s.putMachine(j, m); err != nil {
		s.endInstall(j)
		return undo(err)
	}
	j.auditKey, _ = s.audit(core.AuditEntry{ClusterID: m.ClusterID, Action: "install machine", Detail: fmt.Sprintf("erase %s on %s, install %s", m.Disk, m.Host, m.Name)})
	_ = s.putMachine(j, m) // with the audit entry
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
	m     core.MachineInstall
	ready bool // recorded: it may start
	args  []string
	token string // the enrolment token, if the caller brought one
	log   *deployLog
	// resumed: an earlier galactusd started it.
	resumed bool
	// bootID is the boot of this server it was asked for in.
	bootID   string
	auditKey string
}

// machineRecord is an installation as persisted.
type machineRecord struct {
	core.MachineInstall
	AuditKey string `json:"audit_key,omitempty"`
	BootID   string `json:"boot_id,omitempty"`
	// Args of the installer, while it waits for its turn.
	Args []string `json:"args,omitempty"`
}

func (s *Service) putMachine(j *machineJob, m core.MachineInstall) error {
	r := machineRecord{MachineInstall: m, AuditKey: j.auditKey, BootID: j.bootID}
	if m.State == core.MachineQueued {
		r.Args = j.args
	}
	return kvPutJSON(context.WithoutCancel(s.ctx), s.store, nsMachines, m.ID, r)
}

// joinOf is what adds the installed machine to its cluster.
func joinOf(m core.MachineInstall) core.ClusterJoin {
	return core.ClusterJoin{MachineLogin: core.MachineLogin{Host: m.Host, KeyID: m.KeyID}, ClusterID: m.ClusterID, Name: strings.ToLower(m.Name)}
}

const (
	// machineMemoryMB is what one installer may need here while it evaluates
	// the machine's system: about 700 MB, which it keeps while the machine
	// builds.
	machineMemoryMB = 1024
	maxInstalls     = 8
	installsPoll    = 15 * time.Second
	// queuedFor is how old a confirmation may be after a restart.
	queuedFor = 24 * time.Hour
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
	if s.ctx.Err() != nil || s.stopping {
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

// runInstall sees one installation through; m is its record as it started.
// The installer is a process of its own (installrun.go). When this galactusd
// stops, the record stays as it is and the next one goes on from there.
func (s *Service) runInstall(j *machineJob, m core.MachineInstall) {
	defer s.wg.Done()
	defer s.startInstalls() // the next one
	defer s.endInstall(j)
	defer j.log.Close()
	var msg string
	if j.resumed {
		j.log.Printf("Galactus is back and follows the installation again")
	} else {
		_ = s.putMachine(j, m)
		s.publishInstalls()
		msg = s.handOver(j, m)
	}
	m.State = core.MachineInstalled
	if msg != "" {
		m.State, m.Error = core.MachineFailed, msg
	} else if m.State, m.Error = s.followInstall(j, m); m.State == core.MachineInstalling {
		return
	}
	m.EndedAt = s.now()
	result := string(m.State)
	switch {
	case m.State == core.MachineInterrupted:
		j.log.Printf("INTERRUPTED: %s", m.Error)
	case m.State == core.MachineFailed:
		j.log.Printf("FAILED: %s", m.Error)
	case m.Role == core.MachineCluster:
		j.log.Printf("done: %s is a machine of the cluster", m.Name)
	default:
		j.log.Printf("done: %s is a node", m.Name)
	}
	if m.Error != "" {
		result += ": " + m.Error
	}
	s.saveMachine(j, m)
	_ = os.RemoveAll(string(s.installDir(m.ID)))
	s.setAuditResult(j.auditKey, result)
}

// handOver gives the installation to the runner. It returns why that is not
// possible, or "". Nothing is changed on the machine until then.
func (s *Service) handOver(j *machineJob, m core.MachineInstall) string {
	token := ""
	if m.Role == core.MachineCluster {
		// The cluster may have changed while this one waited.
		if err := s.checkJoin(s.ctx, joinOf(m)); err != nil {
			return err.Error()
		}
	} else if token = j.token; token == "" {
		// Made now and not when it was asked for: it would run out in the queue.
		var err error
		if token, err = s.nodes.NewEnrolToken(s.ctx, machineTokenTTL); err != nil {
			return "no enrolment token: " + err.Error()
		}
	}
	d := s.installDir(m.ID)
	err := d.put(installRequest{Role: m.Role, Program: s.installerFor(m.Role), Args: j.args, Token: token, BootID: j.bootID})
	if err == nil && !s.cfg.InstallUnit {
		if err = spawnRunner(s.cfg.DataDir, m.ID); err != nil {
			d.withdraw()
		}
	}
	if err != nil {
		return "the installer could not be started: " + err.Error()
	}
	return ""
}

// followInstall waits for the installer and does what is left then. The state
// is "installing" when this galactusd stops first.
func (s *Service) followInstall(j *machineJob, m core.MachineInstall) (core.MachineInstallState, string) {
	phase, res := s.awaitInstaller(m)
	if s.ctx.Err() != nil {
		return core.MachineInstalling, ""
	}
	booting := phase == installLost && s.wasBooting(m)
	switch {
	case phase == installWaiting:
		msg := "the installer did not start; nothing was changed on the machine"
		if s.cfg.InstallUnit {
			msg += ". On this server: systemctl status galactus-install.path galactus-install.service"
		}
		return core.MachineFailed, msg
	case phase == installLost && !booting:
		return core.MachineInterrupted, lostBecause(j.bootID)
	case res.Error != "":
		return core.MachineFailed, res.Error
	}
	if err := s.finishInstall(j, m, booting); err != nil {
		if s.ctx.Err() != nil {
			return core.MachineInstalling, ""
		}
		if booting {
			return core.MachineInterrupted, "its system was installed, but it did not come back afterwards: " + lastLine(err.Error())
		}
		return core.MachineFailed, "it is installed, but could not be added to the cluster: " + lastLine(err.Error())
	}
	return core.MachineInstalled, ""
}

// awaitInstaller blocks until the installer is done, dead, or not coming.
func (s *Service) awaitInstaller(m core.MachineInstall) (installPhase, installResult) {
	d := s.installDir(m.ID)
	giveUp := time.Now().Add(s.tm.installStart)
	for {
		phase, res, err := d.look()
		switch {
		case err != nil:
			slog.Warn("deploy: looking at the installation", "machine", m.Name, "error", err)
		case phase == installEnded || phase == installLost:
			return phase, res
		case phase == installWaiting && time.Now().After(giveUp) && d.withdraw():
			return phase, res
		}
		select {
		case <-s.ctx.Done():
			return installRunning, res
		case <-time.After(installPoll):
		}
	}
}

func lostBecause(boot string) string {
	why := "the installer was stopped or killed"
	switch now := bootID(); {
	case boot == "":
		why = "Galactus restarted during the installation"
	case now != "" && boot != now:
		why = "the server that runs Galactus restarted or crashed during the installation"
	}
	return why + ". The machine may be half installed"
}

// wasBooting reports whether the installer of a lost installation had
// installed the system and was only waiting for it to start.
func (s *Service) wasBooting(m core.MachineInstall) bool {
	b, err := os.ReadFile(s.logPath(m.ID))
	return err == nil && bytes.Contains(b, []byte("\nwaiting for "+m.Name+" to start\n"))
}

// finishInstall does what is left once the system is on the disk. A cluster
// machine joins. A fleet machine connects by itself, which is only looked at
// if its installer could not.
func (s *Service) finishInstall(j *machineJob, m core.MachineInstall, booting bool) error {
	var step func() error
	switch {
	case m.Role == core.MachineCluster:
		j.log.Printf("adding %s to the cluster", joinOf(m).Name)
		step = func() error { return s.joinInstalled(m) }
	case booting:
		j.log.Printf("waiting for %s to connect", m.Name)
		step = func() error { return s.connected(m) }
	default:
		return nil
	}
	giveUp := time.Now().Add(s.tm.rejoin)
	for {
		err := step()
		if errors.Is(err, errClusterBusy) && s.ctx.Err() == nil {
			// Another server is joining or a deployment is running.
			j.log.Printf("the cluster is being changed; waiting")
			if unlock, err := s.lockCluster(s.ctx, m.ClusterID); err == nil {
				unlock()
			}
			continue
		}
		// After a break this server's own network may still be coming up,
		// or the machine still starting.
		if err == nil || !(j.resumed || booting || errors.Is(err, errConn)) || errors.Is(err, core.ErrConflict) || time.Now().After(giveUp) {
			return err
		}
		select {
		case <-s.ctx.Done():
			return err
		case <-time.After(s.tm.poll):
		}
	}
}

func (s *Service) joinInstalled(m core.MachineInstall) error {
	join := joinOf(m)
	ms, err := s.clusterMachines(s.ctx, m.ClusterID)
	if err != nil {
		return err
	}
	for _, o := range ms {
		// An earlier galactusd got this far.
		if o.Name == join.Name && o.Host == join.Host {
			return nil
		}
	}
	_, err = s.JoinCluster(s.ctx, join)
	return err
}

func (s *Service) connected(m core.MachineInstall) error {
	if s.nodes != nil {
		all, err := s.nodes.List(s.ctx)
		if err != nil {
			return err
		}
		for _, n := range all {
			if strings.EqualFold(n.Name, m.Name) && n.Online && n.EnrolledAt.After(m.StartedAt) {
				return nil
			}
		}
	}
	return errors.New("the node has not connected")
}

// Installing reports whether a machine is being installed, which uses what Nix
// built here for it without anything in the store saying so.
func (s *Service) Installing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.installs, func(j *machineJob) bool { return j.m.State == core.MachineInstalling })
}

// AwaitInstalls blocks while installations run that would end with galactusd,
// or until ctx ends, and lets no further one start. beat is called every few
// seconds meanwhile with what is waited for.
func (s *Service) AwaitInstalls(ctx context.Context, beat func(what string)) {
	if s.installSurvives {
		return
	}
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.publishInstalls()
	next := time.Now()
	for {
		var names []string
		s.mu.Lock()
		for _, j := range s.installs {
			if j.m.State == core.MachineInstalling {
				names = append(names, j.m.Name)
			}
		}
		s.mu.Unlock()
		if len(names) == 0 {
			return
		}
		if !time.Now().Before(next) {
			beat("the installation of " + strings.Join(names, ", "))
			next = time.Now().Add(5 * time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(installPoll):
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
		s.setAuditResult(j.auditKey, "taken out of the queue; nothing was changed")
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
	return m.State == core.MachineInstalled || m.State == core.MachineFailed || m.State == core.MachineInterrupted
}

func (s *Service) saveMachine(j *machineJob, m core.MachineInstall) {
	ctx := context.WithoutCancel(s.ctx)
	_ = s.putMachine(j, m)
	all, err := s.MachineInstalls(ctx)
	if err != nil {
		return
	}
	for _, old := range all[min(KeepMachines, len(all)):] {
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
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range all {
		all[i].HoldsRestart = s.stopping && all[i].State == core.MachineInstalling
	}
	return all, nil
}

func (s *Service) MachineLog(ctx context.Context, id string, w io.Writer, follow bool) error {
	var m core.MachineInstall
	if err := kvGetJSON(ctx, s.store, nsMachines, id, &m); err != nil {
		return err
	}
	return s.copyLog(ctx, id, w, follow)
}

// recoverMachines picks up the installations an earlier galactusd started:
// their installers still run, have ended meanwhile, or have died. What was
// only waiting for its turn keeps waiting. The enrolment token is made then;
// the installer checks the host key, so it erases no other machine.
func (s *Service) recoverMachines() error {
	all, err := kvListJSON[machineRecord](s.ctx, s.store, nsMachines)
	if err != nil {
		return err
	}
	slices.SortStableFunc(all, func(a, b machineRecord) int { return a.StartedAt.Compare(b.StartedAt) })
	var queued []*machineJob
	for _, r := range all {
		if machineEnded(r.MachineInstall) {
			continue
		}
		m := r.MachineInstall
		j := &machineJob{m: m, ready: true, resumed: true, bootID: r.BootID, auditKey: r.AuditKey}
		if m.State == core.MachineQueued && (len(r.Args) == 0 || s.now().Sub(m.StartedAt) > queuedFor) {
			m.State, m.EndedAt = core.MachineFailed, s.now()
			m.Error = "its turn came too long after it was confirmed to erase a disk now. Nothing was changed on the machine; install it again"
			s.appendLog(m.ID, "FAILED: "+m.Error)
			s.saveMachine(j, m)
			s.setAuditResult(j.auditKey, string(m.State)+": "+m.Error)
			continue
		}
		if m.State == core.MachineQueued {
			j.args, j.resumed, j.bootID = r.Args, false, bootID()
		}
		if j.log, err = s.openLog(m.ID); err != nil {
			return err
		}
		s.mu.Lock()
		s.installs = append(s.installs, j)
		s.active[m.ID] = make(chan struct{})
		s.wg.Add(1)
		s.mu.Unlock()
		if m.State == core.MachineQueued {
			queued = append(queued, j)
			continue
		}
		go s.runInstall(j, m)
	}
	s.startInstalls()
	for _, j := range queued {
		go s.watchInstalls(j)
	}
	return nil
}
