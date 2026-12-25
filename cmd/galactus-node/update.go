package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/node/update"
	"github.com/megakuul/galactus/internal/proto"
)

// How the helper updates itself
//
// The program its owner installed is never touched: not the file, nor the
// service that starts it. A newer build goes into <state directory>/updates,
// and the installed program runs it as its child and watches it. So the one
// program that is known to work is always there to go back to, whatever the
// new one does, and it is the same on every system and for every way of
// starting the helper (service, nix run, a terminal).
//
//	installed: finds a signed newer build, fetches it, waits for the jobs to
//	           end, stops its own work, then starts the new one as "run"
//	new:       connects; the installed one sees that in status.json and keeps
//	           it, or ends it and goes back
//
// A build that runs as a child finds the next one the same way and hands over
// by ending with exitUpdate.
//
// Between two versions these stay as they are for good: exitUpdate, the
// variables below, standard input (closed: stop), the directory of
// update.Store, and "pid" and "connected" in status.json.

// commit and released are set when a release is built (packaging/
// node-assets.sh, nix/package.nix); see update.Build.
var commit, released = "", ""

// updatePace is "fast" in the binaries the update tests build.
var updatePace = ""

const (
	exitUpdate = 75

	envChild = "GALACTUS_NODE_CHILD" // set for a build run by the installed program
	envBase  = "GALACTUS_NODE_BASE"  // path of the installed program
	envTool  = "GALACTUS_NODE_PODMAN"
	// envManaged is set by the NixOS module: "nixos" or "nixos-timer".
	envManaged = "GALACTUS_NODE_MANAGED"
	// envReleases is another place to get releases from, for a machine that
	// does not reach GitHub. What comes from there has to be signed as well.
	envReleases = "GALACTUS_NODE_RELEASES"

	defaultReleases = "https://github.com/megakuul/galactus/releases/download/node"
)

var errUpdateReady = errors.New("restarting as the new version")

// lineage is what the environment said about how this process was started. It
// is taken out of the environment, which jobs may inherit.
var lineage = func() (l struct {
	child                    bool
	base, managed, inherited string
}) {
	take := func(k string) string {
		v := os.Getenv(k)
		os.Unsetenv(k)
		return v
	}
	l.child, l.base, l.managed, l.inherited = take(envChild) != "", take(envBase), take(envManaged), take(envTool)
	return l
}()

// installedExe is the program the owner installed, also when a newer build
// runs in its place.
func installedExe() (string, error) {
	if lineage.base != "" {
		return lineage.base, nil
	}
	return os.Executable()
}

// ownPodman is the podman this helper brings along. Builds for download have
// none and go on using that of the Nix build they took over from.
func ownPodman() string {
	if bundledPodman != "" {
		return bundledPodman
	}
	if _, err := os.Stat(lineage.inherited); lineage.inherited != "" && err == nil {
		return lineage.inherited
	}
	return ""
}

func thisBuild() update.Build {
	return update.Build{Version: helperVersion(), Commit: commit, Released: update.ParseReleased(released)}
}

func newStore(stateDir string) *update.Store {
	return &update.Store{Dir: filepath.Join(stateDir, "updates"), Self: thisBuild(), Keys: update.Keys()}
}

func releaseSource() update.Source {
	src := update.Source{URL: defaultReleases, Client: &http.Client{Timeout: 15 * time.Minute}}
	if u := os.Getenv(envReleases); u != "" {
		src.URL = u
	}
	return src
}

// updatable: there is something to compare a release with and to verify it.
func updatable(b update.Build, keys int) bool { return b.Released > 0 && keys > 0 }

type pace struct {
	poll, first, spread, every, retry time.Duration
	patience                          time.Duration // how long to wait for a moment without jobs before taking no new ones
	drain                             time.Duration // how long to take no new ones; then jobs again, and patience anew
	announce                          time.Duration // from taking no new jobs to stopping: longer than a load report takes
	confirm                           time.Duration // connected without a break for this long: it works
	probation                         time.Duration // no connection for this long: it does not
	judge                             time.Duration // the same for the version before it
	stop                              time.Duration
}

func updateTimes() pace {
	if updatePace == "fast" {
		return pace{poll: 100 * time.Millisecond, first: 300 * time.Millisecond, every: 2 * time.Second, retry: time.Second, patience: 4 * time.Second, drain: 6 * time.Second,
			announce: 300 * time.Millisecond, confirm: 2 * time.Second, probation: 12 * time.Second, judge: 8 * time.Second, stop: 10 * time.Second}
	}
	return pace{poll: 2 * time.Second, first: 2 * time.Minute, spread: 3 * time.Minute, every: 4 * time.Hour, retry: 20 * time.Minute, patience: 24 * time.Hour, drain: 30 * time.Minute,
		announce: 8 * time.Second, confirm: time.Minute, probation: 5 * time.Minute, judge: 3 * time.Minute, stop: 45 * time.Second}
}

// ---------------------------------------------------- finding and fetching

// updater looks for signed releases while the helper runs.
type updater struct {
	store *update.Store
	src   update.Source
	build update.Build
	mode  proto.UpdateMode // what the machine is; the owner's switch comes on top
	pace  pace

	allowed   func() bool // the owner's setting, asked every time
	connected func() bool
	idle      func() bool // no job, and everything about past ones delivered
	// setUpdating asks the control plane for no new jobs, or takes it back.
	setUpdating func(bool)
	// close ends the acceptance of jobs, if there is still none.
	close   func() bool
	changed func() // the report is different
	logf    func(string, ...any)

	mu  sync.Mutex
	rep proto.HelperUpdate
}

func (u *updater) report() *proto.HelperUpdate {
	u.mu.Lock()
	defer u.mu.Unlock()
	r := u.rep
	return &r
}

func (u *updater) set(f func(*proto.HelperUpdate)) {
	u.mu.Lock()
	before := u.rep
	f(&u.rep)
	same := before == u.rep
	u.mu.Unlock()
	if !same {
		u.changed()
	}
}

func (u *updater) currentMode() proto.UpdateMode {
	switch {
	case !updatable(u.build, len(u.store.Keys)):
		return proto.UpdateNone
	case !u.allowed():
		return proto.UpdateOff
	}
	return u.mode
}

// run returns nil when a new version is staged and this one has stopped
// accepting jobs, otherwise the end of ctx.
func (u *updater) run(ctx context.Context) error {
	var (
		started    = time.Now()
		next       = started.Add(u.pace.first + jitter(u.pace.spread))
		have       *update.Installed
		haveSince  time.Time
		announced  time.Time
		upSince    time.Time
		suspicious = u.store.Load().Suspect != ""
	)
	quiet := func() {
		if !announced.IsZero() {
			announced = time.Time{}
			u.setUpdating(false)
		}
	}
	defer quiet()
	u.set(func(r *proto.HelperUpdate) { r.Reverted = u.store.Load().Reverted })
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(u.pace.poll):
		}
		now := time.Now()
		up := u.connected()
		if !up {
			upSince = time.Time{}
		} else if upSince.IsZero() {
			upSince = now
		}
		if suspicious && (up && now.Sub(upSince) >= u.pace.confirm || !up && now.Sub(started) >= u.pace.judge) {
			suspicious = false
			if err := u.store.Judge(up); err != nil {
				u.logf("update: %v", err)
			}
			if !up {
				u.logf("update: this version does not connect either, so the network was at fault and not the new version")
			}
			u.set(func(r *proto.HelperUpdate) { r.Reverted = u.store.Load().Reverted })
		}
		mode := u.currentMode()
		u.set(func(r *proto.HelperUpdate) {
			r.Mode = mode
			if mode == proto.UpdateOff || mode == proto.UpdateNone {
				r.Available, r.Waiting, r.Held, r.Error = "", false, false, ""
			}
		})
		if mode == proto.UpdateOff || mode == proto.UpdateNone {
			have = nil
			quiet()
			continue
		}
		if !now.Before(next) {
			next = now.Add(u.pace.every + jitter(u.pace.every/4))
			m, in, err := u.look(ctx, mode)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				next = now.Add(u.pace.retry)
				u.logf("update: %v", err)
			}
			u.set(func(r *proto.HelperUpdate) {
				r.Error = ""
				if err != nil {
					r.Error = err.Error()
				} else {
					r.Available = ""
				}
				if m != nil {
					r.Available = m.Version
				}
			})
			if in != nil && (have == nil || have.ID != in.ID) {
				if have == nil {
					haveSince = now
				}
				have = in
				u.logf("update: version %s is signed and verified; it is installed once no job runs", in.Release.Version)
				u.set(func(r *proto.HelperUpdate) { r.Waiting = true })
			}
		}
		if have == nil || suspicious {
			continue
		}
		overdue := now.Sub(haveSince) >= u.pace.patience
		// Only from a working connection: the new version is judged by its own.
		ready := up && u.idle()
		switch {
		case !ready && !overdue:
			quiet()
		case !ready && !announced.IsZero() && now.Sub(announced) >= u.pace.drain:
			// A job that never ends (a forgotten dev server) must not take the
			// machine out of use. A moment without jobs is still taken.
			u.logf("update: some jobs did not end within %v; taking new ones again, the update waits on", u.pace.drain)
			quiet()
			haveSince = now
			u.set(func(r *proto.HelperUpdate) { r.Held = true })
		case announced.IsZero():
			announced = now
			u.setUpdating(true)
			if overdue {
				u.logf("update: jobs have been running for %v without a break; taking no new ones until they have ended", u.pace.patience)
			}
		case ready && now.Sub(announced) >= u.pace.announce:
			if err := u.store.Stage(have); err != nil {
				u.logf("update: %v", err)
				u.set(func(r *proto.HelperUpdate) { r.Error, r.Waiting, r.Held = err.Error(), false, false })
				have, next = nil, now.Add(u.pace.retry)
				quiet()
				continue
			}
			if !u.close() {
				u.store.Unstage()
				continue
			}
			u.logf("update: going from %s to %s", u.build.Version, have.Release.Version)
			announced = time.Time{} // it stays closed
			return nil
		}
	}
}

// look asks for the newest release. The first result is news for this
// machine, the second one what to install.
func (u *updater) look(ctx context.Context, mode proto.UpdateMode) (*update.Manifest, *update.Installed, error) {
	m, signed, err := u.store.Latest(ctx, u.src)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot look for a new version: %w", err)
	}
	if !u.store.Candidate(m, u.build) {
		return nil, nil, nil
	}
	if mode != proto.UpdateAuto {
		return m, nil, nil
	}
	in, err := u.store.Fetch(ctx, u.src, m, signed)
	if err != nil {
		return m, nil, fmt.Errorf("cannot fetch version %s: %w", m.Version, err)
	}
	return m, in, nil
}

func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return rand.N(d)
}

// ------------------------------------------------- running the right build

// runHelper runs the helper until ctx ends: this program, or the newer build
// that was installed over it.
func runHelper(ctx context.Context, stop func(), args []string) error {
	stateDir, err := stateDirOf(args)
	if err != nil {
		return err
	}
	store := newStore(stateDir)
	if lineage.managed != "" || !updatable(store.Self, len(store.Keys)) {
		return runOnce(ctx, stop, args)
	}
	for {
		in := store.Pick(log.Printf)
		if in == nil {
			if err := runOnce(ctx, stop, args); !errors.Is(err, errUpdateReady) {
				return err
			}
			continue
		}
		if again, err := runBuild(ctx, store, in, stateDir, args); !again {
			return err
		}
	}
}

// stateDirOf finds --state-dir among the arguments of a command without
// knowing the others.
func stateDirOf(args []string) (string, error) {
	var c common
	for i, a := range args {
		name, v, has := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if name != "state-dir" || !strings.HasPrefix(a, "-") {
			continue
		}
		if !has && i+1 < len(args) {
			v = args[i+1]
		}
		c.stateDir = v
	}
	err := c.resolve()
	return c.stateDir, err
}

// buildEnv is the environment for a build that runs in place of this one.
func buildEnv() []string {
	env := os.Environ()
	if exe, err := installedExe(); err == nil {
		env = append(env, envBase+"="+exe)
	}
	if p := ownPodman(); p != "" {
		env = append(env, envTool+"="+p)
	}
	return env
}

// runBuild runs an installed build until it ends. again: ask the store what
// to run next.
func runBuild(ctx context.Context, store *update.Store, in *update.Installed, stateDir string, args []string) (again bool, err error) {
	p := updateTimes()
	cmd := exec.Command(in.Path, append([]string{"run"}, args...)...)
	cmd.Env = append(buildEnv(), envChild+"=1")
	// The log of a Windows service is not its standard error.
	cmd.Stdout, cmd.Stderr = os.Stdout, log.Writer()
	cmd.SysProcAttr = apartFromTerminal()
	life, err := cmd.StdinPipe()
	if err != nil {
		return false, err
	}
	log.Printf("update: running version %s (%s)", in.Release.Version, in.Path)
	if err := cmd.Start(); err != nil {
		life.Close()
		if in.Unproven {
			log.Printf("update: version %s does not start: %v; going back", in.Release.Version, err)
			return true, store.Revert(in.ID, true)
		}
		return false, err
	}
	defer passSignals(cmd.Process)()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	end := func() {
		life.Close()
		select {
		case <-ended:
		case <-time.After(p.stop):
			cmd.Process.Kill()
			<-ended
		}
	}

	started := time.Now()
	var up time.Time
	for unproven := in.Unproven; ; {
		select {
		case <-ctx.Done():
			end()
			return false, nil
		case err := <-ended:
			life.Close()
			code := cmd.ProcessState.ExitCode()
			if ctx.Err() != nil {
				return false, nil
			}
			if unproven {
				log.Printf("update: version %s ended before it had proven itself (%v); going back", in.Release.Version, cmd.ProcessState)
				return true, store.Revert(in.ID, true)
			}
			if code == exitUpdate {
				return true, nil
			}
			if err == nil {
				return false, nil
			}
			// Whatever restarts the helper when it fails does so now.
			return false, fmt.Errorf("version %s ended: %w", in.Release.Version, err)
		case <-time.After(p.poll):
		}
		if !unproven {
			// Nothing to watch any more; the select above has all events.
			select {
			case <-ctx.Done():
			case err := <-ended:
				ended <- err
			}
			continue
		}
		s, err := readStatus(stateDir)
		if err != nil || s.PID != cmd.Process.Pid || !s.Connected {
			up = time.Time{}
			if time.Since(started) >= p.probation {
				log.Printf("update: version %s does not connect; going back", in.Release.Version)
				end()
				return true, store.Revert(in.ID, false)
			}
			continue
		}
		if up.IsZero() {
			up = time.Now()
		}
		if time.Since(up) >= p.confirm {
			if err := store.Confirm(in.ID); err != nil {
				log.Printf("update: %v", err)
				continue
			}
			unproven = false
			log.Printf("update: version %s is connected and stays", in.Release.Version)
		}
	}
}

// runAsBuild is `run` for a build that the installed program started.
func runAsBuild(args []string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		// Closed when the installed program wants this one to stop, and
		// also when it is no more.
		io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	err := runOnce(ctx, cancel, args)
	if errors.Is(err, errUpdateReady) {
		os.Exit(exitUpdate)
	}
	return err
}

// asCurrent hands a command over to the newer build that serves this state
// directory, so that `config` knows the settings the running helper has.
func asCurrent(args []string) {
	if lineage.base != "" || lineage.managed != "" || len(args) < 1 {
		return
	}
	stateDir, err := stateDirOf(args[1:])
	if err != nil {
		return
	}
	store := newStore(stateDir)
	if !updatable(store.Self, len(store.Keys)) {
		return
	}
	in := store.Current()
	if in == nil {
		return
	}
	cmd := exec.Command(in.Path, args...)
	cmd.Env = buildEnv()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); cmd.ProcessState != nil {
		os.Exit(cmd.ProcessState.ExitCode())
	} else {
		log.Printf("update: %v", err)
	}
}

// ----------------------------------------------------------------- command

func cmdUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	var c common
	c.register(fs, false)
	asJSON := fs.Bool("json", false, "print the newest signed release as JSON, with \"newer\" saying whether it is news for this helper")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage:
  galactus-node update [--json]
      look for a newer signed build and say what will happen with it. Installs
      nothing: the running helper does that by itself once no job runs.
      "galactus-node config --auto-update=false" switches that off.
`)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.resolve(); err != nil {
		return err
	}
	b := thisBuild()
	store := newStore(c.stateDir)
	if !updatable(b, len(store.Keys)) {
		return fmt.Errorf("this helper (%s) was not built from a release or has no key to verify one with, so it does not update", b.Version)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	m, _, err := store.Latest(ctx, releaseSource())
	if err != nil {
		return fmt.Errorf("cannot look for a new version: %w", err)
	}
	newer := store.Candidate(m, b)
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"version": m.Version, "commit": m.Commit, "released": m.Released, "newer": newer})
	}
	fmt.Printf("this helper:     %s\nnewest release:  %s, signed, from %s\n", b.Version, m.Version, time.Unix(m.Released, 0).Format(time.DateTime))
	local, err := loadConfig(c.stateDir)
	switch {
	case !newer && m.Newer(b):
		fmt.Println("That version did not work on this machine and is not tried again.")
	case !newer:
		fmt.Println("There is nothing newer.")
	case lineage.managed != "":
		fmt.Println("The helper comes from this machine's NixOS configuration and is updated with it.")
	case err != nil || !local.AutoUpdate:
		fmt.Println("Automatic updates are off (`galactus-node config --auto-update` turns them on).")
	default:
		fmt.Println("The running helper installs it by itself once no job runs.")
	}
	return nil
}

// updateLine is the state of updates for `status`.
func updateLine(r *proto.HelperUpdate) string {
	if r == nil {
		return ""
	}
	s := map[proto.UpdateMode]string{
		proto.UpdateAuto: "automatic, signed builds only", proto.UpdateOff: "off (--auto-update turns them on)",
		proto.UpdateNixOS: "with this machine's NixOS configuration", proto.UpdateNixOSTimer: "by a timer of this machine's NixOS configuration",
		proto.UpdateNone: "none: this build is not from a signed release",
	}[r.Mode]
	if r.Available != "" {
		s += "; version " + r.Available + " is available"
	}
	if r.Waiting {
		s += " and waits for the running jobs"
	}
	if r.Held {
		s += ", some of which do not end: stop those nobody needs"
	}
	if r.Reverted != "" {
		s += "; version " + r.Reverted + " did not work here and was taken back"
	}
	if r.Error != "" {
		s += "; the last look failed: " + r.Error
	}
	return s
}
