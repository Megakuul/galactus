package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The installer of a machine runs outside galactusd, as `galactusd
// run-install <data dir> [id]`, so that it outlives a restart or update of
// it: a machine whose installation is cut off has no system. With the NixOS
// module that is a systemd unit (galactus-install.service), which starts when
// a request file appears and serves all there are; elsewhere galactusd starts
// a detached process for each installation.
//
// Both sides meet in <data dir>/deploy:
//
//	install-requests/<id>.json  what to install; the runner deletes it when
//	                            it takes it
//	install/<id>/lock           held by the runner while the installation runs
//	install/<id>/result.json    how it ended
//
// The requests are in one directory because systemd notices new files only
// there, not in directories that are new themselves.
//
// So whoever gets the lock and finds neither file knows that the runner died.

const (
	runInstallCommand = "run-install"
	installPoll       = 250 * time.Millisecond
)

type installRequest struct {
	Role    core.MachineRole `json:"role,omitempty"`
	Program string           `json:"program"`
	Args    []string         `json:"args"`
	// Token is the fleet machine's enrolment token. It is on disk only until
	// the runner takes the request.
	Token  string `json:"token,omitempty"`
	BootID string `json:"boot_id,omitempty"`
}

type installResult struct {
	// Error is empty when the machine is installed.
	Error string `json:"error,omitempty"`
}

type installDir string

func (s *Service) installDir(id string) installDir {
	return installDir(filepath.Join(s.dir, "install", id))
}

func (d installDir) request() string {
	return filepath.Join(filepath.Dir(filepath.Dir(string(d))), "install-requests", filepath.Base(string(d))+".json")
}

func (d installDir) result() string { return filepath.Join(string(d), "result.json") }

// lock returns nil without an error when somebody else holds it and wait is
// false.
func (d installDir) lock(wait bool) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(string(d), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if err == nil {
			return f, nil
		}
		if err == syscall.EINTR {
			continue
		}
		f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, nil
		}
		return nil, err
	}
}

func writeJSONFile(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	// The machine may lose power right after an installation.
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// bootID tells two boots of this server apart; empty where that is unknown.
func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

// put hands a request to the runner.
func (d installDir) put(req installRequest) error {
	for _, dir := range []string{string(d), filepath.Dir(d.request())} {
		if err := mkPrivateDir(dir); err != nil {
			return err
		}
	}
	l, err := d.lock(false)
	if err != nil {
		return err
	}
	if l == nil {
		return fmt.Errorf("%w: this installation runs already", core.ErrConflict)
	}
	defer l.Close()
	return writeJSONFile(d.request(), req)
}

type installPhase int

const (
	installRunning installPhase = iota
	installWaiting              // the runner has not taken the request yet
	installEnded
	installLost // the runner died
)

// look tells how far the installation is.
func (d installDir) look() (installPhase, installResult, error) {
	var res installResult
	if _, err := os.Stat(string(d)); errors.Is(err, os.ErrNotExist) {
		return installLost, res, nil
	}
	l, err := d.lock(false)
	if err != nil {
		return installRunning, res, err
	}
	if l == nil {
		return installRunning, res, nil
	}
	defer l.Close()
	if err := readJSONFile(d.result(), &res); err == nil {
		return installEnded, res, nil
	}
	if _, err := os.Stat(d.request()); err == nil {
		return installWaiting, installResult{}, nil
	}
	return installLost, installResult{}, nil
}

// withdraw takes back a request that no runner took. False: one just did.
func (d installDir) withdraw() bool {
	l, err := d.lock(false)
	if err != nil || l == nil {
		return false
	}
	defer l.Close()
	return os.Remove(d.request()) == nil
}

// spawnRunner starts the runner of one installation detached from this process.
func spawnRunner(dataDir, id string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if dataDir, err = filepath.Abs(dataDir); err != nil {
		return err
	}
	c := exec.Command(self, runInstallCommand, dataDir, id)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}

// outlivesUs reports whether a detached process survives the end of this one.
// Not as the main process of a systemd service, whose cgroup is emptied, nor
// as the first process of a container.
func outlivesUs() bool {
	pid := os.Getpid()
	return pid != 1 && os.Getenv("SYSTEMD_EXEC_PID") != strconv.Itoa(pid)
}

// MaybeRunInstall makes the process the runner of installations and exits,
// if it was started as one. Programs that use this package call it first.
func MaybeRunInstall() {
	if len(os.Args) < 3 || os.Args[1] != runInstallCommand {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	var err error
	if len(os.Args) > 3 {
		err = runInstall(ctx, os.Args[2], os.Args[3])
	} else {
		err = runInstalls(ctx, os.Args[2])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "galactusd run-install:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// runInstalls runs every installation asked for, also those that are asked for
// while it is at it, and returns when none is left. systemd starts it again
// for a request that comes in just then.
func runInstalls(ctx context.Context, dataDir string) error {
	type end struct {
		id  string
		err error
	}
	ends := make(chan end)
	running := map[string]bool{}
	var failed error
	for {
		found, err := filepath.Glob(filepath.Join(dataDir, "deploy", "install-requests", "*.json"))
		if err != nil {
			return err
		}
		for _, f := range found {
			// One that failed stays marked: it is not tried in a loop.
			id := strings.TrimSuffix(filepath.Base(f), ".json")
			if _, known := running[id]; known || ctx.Err() != nil {
				continue
			}
			running[id] = true
			go func() { ends <- end{id, runInstall(ctx, dataDir, id)} }()
		}
		busy := false
		for _, r := range running {
			busy = busy || r
		}
		if !busy {
			return failed
		}
		select {
		case e := <-ends:
			running[e.id] = false
			if e.err != nil {
				failed = errors.Join(failed, fmt.Errorf("%s: %w", e.id, e.err))
			}
		case <-time.After(installPoll):
		}
	}
}

func runInstall(ctx context.Context, dataDir, id string) error {
	if !idRE.MatchString(id) {
		return fmt.Errorf("invalid installation %q", id)
	}
	dir := filepath.Join(dataDir, "deploy")
	d := installDir(filepath.Join(dir, "install", id))
	l, err := d.lock(true)
	if err != nil {
		return err
	}
	defer l.Close()
	// For whoever has to stop it by hand.
	_ = l.Truncate(0)
	fmt.Fprintf(l, "%d\n", os.Getpid())

	var req installRequest
	err = readJSONFile(d.request(), &req)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	// Also when it is not understood: the unit starts for as long as the
	// file is there.
	if rerr := os.Remove(d.request()); rerr != nil {
		return rerr
	}
	if err != nil {
		return err
	}
	if req.BootID != bootID() {
		return writeJSONFile(d.result(), installResult{Error: "this server restarted before the installation began; nothing was changed"})
	}
	lg, err := openLogFile(filepath.Join(dir, "logs", id+".log"))
	if err != nil {
		return errors.Join(err, writeJSONFile(d.result(), installResult{Error: "the installation did not begin: " + err.Error()}))
	}
	defer lg.Close()
	var secrets []string
	if req.Token != "" {
		secrets = []string{req.Token}
		lg.addSecrets(secrets)
	}
	cctx, cancel := context.WithTimeout(ctx, machineInstallTime)
	defer cancel()
	said := &tailBuffer{max: 2000}
	c := installerCmd(cctx, req.Program, req.Args)
	c.Env = append(c.Env, "GALACTUS_ENROL_TOKEN="+req.Token)
	w := io.MultiWriter(lg, said)
	c.Stdout, c.Stderr = w, w
	err = c.Run()
	res := installResult{}
	if err != nil {
		if ctx.Err() != nil {
			// No result: that is how galactusd sees that it was cut off.
			lg.Printf("the installer was told to stop")
			return nil
		}
		res.Error = redact(machineSaid(said.buf, installerName(req.Role), err), secrets)
		if cctx.Err() != nil {
			res.Error = fmt.Sprintf("not finished after %s", machineInstallTime)
		}
	}
	return writeJSONFile(d.result(), res)
}
