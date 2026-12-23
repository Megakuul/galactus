package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	m := machineRecord{MachineInstall: core.MachineInstall{ID: core.NewID(), Host: req.Host, Name: req.Name, Disk: req.Disk, KeyID: req.KeyID, Role: req.Role, State: core.MachineInstalling, StartedAt: s.now()}, BootID: bootID()}
	if req.Role == core.MachineCluster {
		// Found out now, not after the disk is erased.
		if err := s.checkJoin(ctx, m.join()); err != nil {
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

	end, err := s.beginMachine(m.MachineInstall)
	if err != nil {
		return none, err
	}
	lg, err := s.openLog(m.ID)
	if err != nil {
		end()
		return none, err
	}
	m.AuditKey, _ = s.audit(core.AuditEntry{TargetID: m.ID, Action: "install machine", Detail: fmt.Sprintf("erase %s on %s, install %s", m.Disk, m.Host, m.Name)})
	err = kvPutJSON(ctx, s.store, nsMachines, m.ID, m)
	if err == nil {
		err = s.installDir().put(installRequest{ID: m.ID, Role: req.Role, Program: s.installerFor(req.Role), Args: args, Token: req.EnrolToken, BootID: m.BootID})
		if err == nil && !s.cfg.InstallUnit {
			if err = spawnRunner(s.cfg.DataDir); err != nil {
				s.installDir().withdraw(m.ID)
			}
		}
		if err != nil {
			_ = s.store.KVDelete(context.WithoutCancel(ctx), nsMachines, m.ID)
		}
	}
	if err != nil {
		s.setAuditResult(m.AuditKey, "not started: "+err.Error())
		lg.Close()
		_ = os.Remove(s.logPath(m.ID))
		end()
		return none, err
	}
	s.publish(core.TopicMachine, m.MachineInstall)
	s.wg.Add(1)
	go s.watchMachine(m, lg, end, false)
	return m.MachineInstall, nil
}

// machineRecord is an installation as persisted.
type machineRecord struct {
	core.MachineInstall
	AuditKey string `json:"audit_key,omitempty"`
	// BootID is the boot of this server it began in.
	BootID string `json:"boot_id,omitempty"`
}

// join is what adds the installed machine to the cluster.
func (m machineRecord) join() core.ClusterJoin {
	return core.ClusterJoin{MachineLogin: core.MachineLogin{Host: m.Host, KeyID: m.KeyID}, Name: strings.ToLower(m.Name)}
}

// beginMachine makes m the installation that runs, until end is called.
func (s *Service) beginMachine(m core.MachineInstall) (end func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return nil, fmt.Errorf("%w: Galactus is about to restart; try again in a minute", core.ErrConflict)
	}
	if s.machine != nil {
		return nil, fmt.Errorf("%w: %s is being installed; one machine at a time", core.ErrConflict, s.machine.Name)
	}
	s.machine = &m
	done := make(chan struct{})
	s.active[m.ID] = done
	return func() {
		s.mu.Lock()
		s.machine = nil
		close(done)
		delete(s.active, m.ID)
		s.mu.Unlock()
	}, nil
}

// watchMachine follows an installation to its end and does what is left then.
// resumed: an earlier galactusd started it. When this one stops, the record
// stays as it is and the next one goes on from there.
func (s *Service) watchMachine(m machineRecord, lg *deployLog, end func(), resumed bool) {
	defer s.wg.Done()
	defer end()
	defer lg.Close()
	if resumed {
		lg.Printf("Galactus is back and follows the installation again")
	}
	phase, res := s.awaitInstaller(m)
	if s.ctx.Err() != nil {
		return
	}
	state, problem := core.MachineInstalled, res.Error
	booting := phase == installLost && s.wasBooting(m)
	switch {
	case phase == installWaiting:
		state, problem = core.MachineFailed, "the installer did not start; nothing was changed"
		if s.cfg.InstallUnit {
			problem += ". On this server: systemctl status galactus-install.path galactus-install.service"
		}
	case phase == installLost && !booting:
		state, problem = core.MachineInterrupted, m.lostBecause()
	case problem != "":
		state = core.MachineFailed
	default:
		if err := s.settleMachine(m, lg, resumed, booting); err != nil {
			if s.ctx.Err() != nil {
				return
			}
			state, problem = core.MachineFailed, "it is installed, but could not be added to the cluster: "+lastLine(err.Error())
			if booting {
				state, problem = core.MachineInterrupted, m.lostBecause()+". Its system was installed already, but it did not come back: "+lastLine(err.Error())
			}
		}
	}
	m.State, m.Error, m.EndedAt = state, problem, s.now()
	switch state {
	case core.MachineInstalled:
		what := "a node"
		if m.Role == core.MachineCluster {
			what = "a machine of the cluster"
		}
		lg.Printf("done: %s is %s", m.Name, what)
	case core.MachineInterrupted:
		lg.Printf("INTERRUPTED: %s", problem)
	default:
		lg.Printf("FAILED: %s", problem)
	}
	s.saveMachine(m)
	result := string(state)
	if problem != "" {
		result += ": " + problem
	}
	s.setAuditResult(m.AuditKey, result)
}

// awaitInstaller blocks until the installer is done, dead, or not coming.
func (s *Service) awaitInstaller(m machineRecord) (installPhase, installResult) {
	d := s.installDir()
	giveUp := time.Now().Add(s.tm.installStart)
	for {
		phase, res, err := d.look(m.ID)
		switch {
		case err != nil:
			slog.Warn("deploy: looking at the installation", "machine", m.Name, "error", err)
		case phase == installEnded || phase == installLost:
			return phase, res
		case phase == installWaiting && time.Now().After(giveUp) && d.withdraw(m.ID):
			return phase, res
		}
		select {
		case <-s.ctx.Done():
			return installRunning, res
		case <-time.After(installPoll):
		}
	}
}

func (m machineRecord) lostBecause() string {
	why := "the installer was stopped or killed"
	switch now := bootID(); {
	case m.BootID == "":
		why = "Galactus restarted during the installation"
	case now != "" && m.BootID != now:
		why = "the server that runs Galactus restarted or crashed during the installation"
	}
	return why + ". The machine may be half installed"
}

// wasBooting reports whether the installer of a lost installation had
// installed the system and was only waiting for it to start.
func (s *Service) wasBooting(m machineRecord) bool {
	b, err := os.ReadFile(s.logPath(m.ID))
	return err == nil && bytes.Contains(b, []byte("\nwaiting for "+m.Name+" to start\n"))
}

// settleMachine does what is left once the system is on the disk. A cluster
// machine joins. A fleet machine connects by itself, which is only looked at
// if its installer could not.
func (s *Service) settleMachine(m machineRecord, lg *deployLog, resumed, booting bool) error {
	var step func() error
	switch {
	case m.Role == core.MachineCluster:
		lg.Printf("adding %s to the cluster", m.join().Name)
		step = func() error { return s.joinInstalled(m) }
	case booting:
		lg.Printf("waiting for %s to connect", m.Name)
		step = func() error { return s.connected(m) }
	default:
		return nil
	}
	giveUp := time.Now().Add(s.tm.rejoin)
	for {
		err := step()
		// After a break this server's own network may still be coming up,
		// or the machine still starting.
		if err == nil || !(resumed || booting) || errors.Is(err, core.ErrConflict) || time.Now().After(giveUp) {
			return err
		}
		select {
		case <-s.ctx.Done():
			return err
		case <-time.After(s.tm.poll):
		}
	}
}

func (s *Service) joinInstalled(m machineRecord) error {
	join := m.join()
	ms, err := s.clusterMachines(s.ctx)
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

func (s *Service) connected(m machineRecord) error {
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

// RestartWaits is what a planned restart of galactusd waits for now, or "".
func (s *Service) RestartWaits() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopping || s.machine == nil {
		return ""
	}
	return fmt.Sprintf("the installation of %s (%s)", s.machine.Name, s.machine.Host)
}

// AwaitInstall blocks while an installation runs that would end with
// galactusd, or until ctx ends. beat is called every few seconds meanwhile.
func (s *Service) AwaitInstall(ctx context.Context, beat func(what string)) {
	s.mu.Lock()
	m := s.machine
	if m == nil || s.installSurvives {
		s.mu.Unlock()
		return
	}
	s.stopping = true
	done := s.active[m.ID]
	s.mu.Unlock()
	s.publish(core.TopicMachine, *m)
	for {
		beat(s.RestartWaits())
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Service) saveMachine(m machineRecord) {
	ctx := context.WithoutCancel(s.ctx)
	_ = kvPutJSON(ctx, s.store, nsMachines, m.ID, m)
	s.publish(core.TopicMachine, m.MachineInstall)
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

// recoverMachines picks up the installation an earlier galactusd began. The
// installer may still run, have ended meanwhile, or have died.
func (s *Service) recoverMachines() error {
	all, err := kvListJSON[machineRecord](s.ctx, s.store, nsMachines)
	if err != nil {
		return err
	}
	for _, m := range all {
		if m.State != core.MachineInstalling {
			continue
		}
		end, err := s.beginMachine(m.MachineInstall)
		if err != nil {
			// Only one runs at a time, so this one cannot.
			m.State, m.Error, m.EndedAt = core.MachineInterrupted, m.lostBecause(), s.now()
			s.saveMachine(m)
			continue
		}
		lg, err := s.openLog(m.ID)
		if err != nil {
			end()
			return err
		}
		s.wg.Add(1)
		go s.watchMachine(m, lg, end, true)
	}
	return nil
}
