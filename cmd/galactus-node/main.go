// galactus-node is the helper a user installs on a machine to lend its
// compute to a Galactus control plane. It dials out, reports what the
// machine can do, and runs the agent's commands within limits the user
// changes live from the control panel.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/megakuul/galactus/internal/node/agent"
	"github.com/megakuul/galactus/internal/node/identity"
	"github.com/megakuul/galactus/internal/node/probe"
	"github.com/megakuul/galactus/internal/node/runner"
	"github.com/megakuul/galactus/internal/node/screenshot"
	"github.com/megakuul/galactus/internal/proto"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = ""

// bundledPodman is the podman the helper was built with, set by the Nix
// package on Linux (-X main.bundledPodman=...). Without it a machine that has
// no podman runs jobs without isolation, or none at all.
var bundledPodman = ""

func helperVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 12 {
				return "dev-" + s.Value[:12]
			}
		}
	}
	return "dev"
}

const usage = `galactus-node lends this machine's compute to a Galactus control plane.

Usage:
  galactus-node enrol --url <node URL> --token <one-time token> [--name N]
  galactus-node run      connect and run jobs until stopped (in the foreground)
  galactus-node service  install, uninstall or show the background service that
                         keeps "run" going after logout and reboot
  galactus-node setup    everything in one go: enrol, install the background service,
                         keep the machine awake, show the tray icon
  galactus-node tray     show the state of this node in the menu bar or notification area
  galactus-node probe    print what this machine can do, as JSON
  galactus-node status   show enrolment, connection and how jobs would run
  galactus-node gc       remove least recently used workspaces over the disk budget
  galactus-node config   show or change what this machine's owner allows the control plane
  galactus-node update   look for a newer signed build (the running helper installs it by itself)

Inside a job (argv of a job, resolved to this helper on every platform):
  galactus-node cat <file>...   send files through the job's output
  galactus-node tar <path>...   send files and directories as a tar archive

Every command accepts --state-dir (default: %s).
Run "galactus-node <command> -h" for the options of a command.
`

func main() {
	// Internal sub-commands the runner starts inside jobs.
	runner.MaybeHelper()

	log.SetFlags(log.LstdFlags)
	if len(os.Args) < 2 && os.Getenv("SYSTEMD_EXEC_PID") == strconv.Itoa(os.Getpid()) {
		// Started directly by systemd without arguments (SYSTEMD_EXEC_PID
		// names the process systemd itself executed): a unit that names
		// only the binary means "run". Everywhere else `run` is explicit.
		os.Args = append(os.Args, "run")
	}
	if len(os.Args) == 1 && strings.EqualFold(filepath.Base(os.Args[0]), trayExeName) {
		os.Args = append(os.Args, "tray")
	}
	if startedByDoubleClick() {
		os.Args = append(os.Args, "setup")
	}
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "probe", "status", "config", "gc", "update":
		asCurrent(os.Args[1:])
	}
	var err error
	switch os.Args[1] {
	case "enrol", "enroll":
		err = cmdEnrol(os.Args[2:])
	case "run":
		err = cmdRun(os.Args[2:])
	case "probe":
		err = cmdProbe(os.Args[2:])
	case "status":
		err = cmdStatus(os.Args[2:])
	case "config":
		err = cmdConfig(os.Args[2:])
	case "service":
		err = cmdService(os.Args[2:])
	case "setup":
		err = cmdSetup(os.Args[2:])
	case "tray":
		err = cmdTray(os.Args[2:])
	case "update":
		err = cmdUpdate(os.Args[2:])
	case "gc":
		err = cmdGC(os.Args[2:])
	case "cat":
		os.Exit(runner.CatMain(os.Args[2:], os.Stdout, os.Stderr))
	case "tar":
		os.Exit(runner.TarMain(os.Args[2:], os.Stdout, os.Stderr))
	case "version", "--version":
		fmt.Println(helperVersion())
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "galactus-node: unknown command %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(2)
		}
		var refused *identity.RefusedError
		if errors.As(err, &refused) {
			// The control plane's own words, unchanged: its error bodies
			// are written for the person enrolling.
			fmt.Fprintf(os.Stderr, "%s\ngalactus-node: the control plane refused the enrolment (HTTP %d)\n", refused.Error(), refused.Status)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "galactus-node: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	dir, err := defaultStateDir()
	if err != nil {
		dir = "none, set --state-dir"
	}
	fmt.Fprintf(os.Stderr, usage, dir)
}

// common are the flags shared by all commands.
type common struct {
	stateDir string
	workDir  string
	mode     string
	limiter  string
	runtime  string
	image    string
	network  string
}

func (c *common) register(fs *flag.FlagSet, withRunner bool) {
	fs.StringVar(&c.stateDir, "state-dir", "", "directory for the node's key, certificate and workspaces")
	if !withRunner {
		return
	}
	fs.StringVar(&c.workDir, "work-dir", "", "directory for workspaces and build caches (default <state-dir>/work)")
	fs.StringVar(&c.mode, "mode", "", `how jobs run: "container", "native", or empty to use containers where a rootless runtime works`)
	fs.StringVar(&c.limiter, "limiter", "", `Linux native mode only: "cgroup", "scope" or "soft"; empty picks the strongest available`)
	fs.StringVar(&c.runtime, "runtime", "", "container runtime binary (default: podman, then rootless docker)")
	fs.StringVar(&c.image, "image", "", "run container jobs in this OCI image instead of a read-only view of the host system")
	fs.StringVar(&c.network, "network", "", "container network mode passed to the runtime (default: private namespace)")
}

func (c *common) resolve() error {
	if c.stateDir == "" {
		d, err := defaultStateDir()
		if err != nil {
			return err
		}
		c.stateDir = d
	}
	abs, err := filepath.Abs(c.stateDir)
	if err != nil {
		return err
	}
	c.stateDir = abs
	if c.workDir == "" {
		c.workDir = filepath.Join(c.stateDir, "work")
	}
	return nil
}

func (c *common) runnerConfig() runner.Config {
	return runner.Config{WorkRoot: c.workDir, Mode: c.mode, Limiter: c.limiter, Runtime: c.runtime, BundledRuntime: ownPodman(), Image: c.image, Network: c.network}
}

func cmdEnrol(args []string) error {
	fs := flag.NewFlagSet("enrol", flag.ContinueOnError)
	var c common
	c.register(fs, false)
	nodeURL := fs.String("url", "", "node URL of the control plane, e.g. https://galactus.example.org:8421")
	fs.StringVar(nodeURL, "server", "", "alias of --url")
	token := fs.String("token", "", `one-time enrolment token from the control panel, "<secret>.<CA fingerprint>"`)
	name := fs.String("name", "", "name of this node (default: the hostname)")
	caFile := fs.String("ca-file", "", "PEM file with the CA the control plane's certificate must chain to, for a token without a fingerprint")
	caFP := fs.String("ca-fingerprint", "", "SHA-256 fingerprint of the control plane's CA (sha256:<hex>), for a token without a fingerprint")
	force := fs.Bool("force", false, "replace an existing enrolment")
	applyConsent := consentFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *nodeURL == "" || *token == "" {
		fs.Usage()
		return errors.New("--url and --token are required")
	}
	if err := c.resolve(); err != nil {
		return err
	}
	if old, err := identity.Load(c.stateDir); err == nil && !*force {
		return fmt.Errorf("already enrolled as node %s at %s; use --force to enrol again", old.NodeID, old.URL)
	}
	// What the owner allows, before the token is spent on a mistake in it:
	// the decisions already stored (an enrolment replaced with --force keeps
	// them), changed by the flags given now.
	local, err := loadConfig(c.stateDir)
	if err != nil {
		return err
	}
	if _, err := applyConsent(&local); err != nil {
		return err
	}
	opts := identity.EnrolOptions{URL: *nodeURL, Token: *token, Name: *name, StateDir: c.stateDir, CAFingerprint: *caFP}
	if *caFile != "" {
		pem, err := os.ReadFile(*caFile)
		if err != nil {
			return err
		}
		opts.CAPEM = pem
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	id, err := identity.Enrol(ctx, opts)
	if err != nil {
		return err
	}
	fmt.Printf("Enrolled as node %s (%s) at %s.\nIdentity stored in %s.\n", id.NodeID, id.Name, id.URL, c.stateDir)
	fmt.Printf("The control plane's certificate was verified before the token was sent; its CA is pinned:\n  %s\n", id.CAFingerprint)
	// Written even when nothing was given: the file then says "false" for
	// everything instead of saying nothing.
	if err := saveConfig(c.stateDir, local); err != nil {
		return fmt.Errorf("enrolled, but the owner settings could not be stored: %w", err)
	}
	self := selfCommand()
	fmt.Printf("\nWhat you, the owner of this machine, allow the control plane (stored in %s, changed only on this machine with `%s config`):\n", filepath.Join(c.stateDir, configFile), self)
	local.print()
	fmt.Printf(`
The token is used up and no longer needed: the identity above is what the helper connects with from now on.
Next, one of:
  %[1]s run               connect now, in the foreground; the node goes offline when this terminal closes
  %[1]s service install   install a background service that keeps the node online after logout and reboot
`, self)
	return nil
}

// selfCommand is how to call this helper again from a shell: by name when
// that finds this binary, otherwise by its path (a helper started with
// `nix run` is on no PATH).
func selfCommand() string {
	exe, err := installedExe()
	if err != nil {
		return "galactus-node"
	}
	if p, err := exec.LookPath("galactus-node"); err == nil {
		a, _ := filepath.EvalSymlinks(p)
		b, _ := filepath.EvalSymlinks(exe)
		if a != "" && a == b {
			return "galactus-node"
		}
	}
	return exe
}

func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	var c common
	c.register(fs, true)
	quick := fs.Bool("no-runner", false, "skip testing how jobs would run (no trial container); isolation is then reported as none")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.resolve(); err != nil {
		return err
	}
	opts := probe.Options{WorkDir: c.workDir}
	caps := probe.Collect(context.Background(), opts)
	if !*quick {
		local, _ := loadConfig(c.stateDir)
		cfg := c.runnerConfig()
		cfg.Policy = local.policy
		r, err := runner.New(cfg)
		if err != nil {
			return err
		}
		defer r.Shutdown(context.Background())
		caps = describe(context.Background(), opts, r.Info(), c.mode, local)
	}
	(&speedometer{}).fill(&caps)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(caps)
}

func cmdGC(args []string) error {
	fs := flag.NewFlagSet("gc", flag.ContinueOnError)
	var c common
	c.register(fs, false)
	fs.StringVar(&c.workDir, "work-dir", "", "directory for workspaces and build caches (default <state-dir>/work)")
	budget := fs.String("budget", defaultWorkspaceBudget, "disk space all workspaces together may use; least recently used ones beyond it are removed")
	maxAge := fs.Duration("max-age", 0, "also remove workspaces not used for this long (0: no age limit)")
	all := fs.Bool("all", false, "remove every workspace that has no running job")
	dry := fs.Bool("dry-run", false, "only show what would be removed")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.resolve(); err != nil {
		return err
	}
	b, err := runner.ParseSize(*budget)
	if err != nil {
		return err
	}
	// Safe beside a running helper: a workspace with a running job is
	// locked by that job and skipped.
	ws, err := runner.GC(c.workDir, runner.GCOptions{Budget: b, MaxAge: *maxAge, All: *all, DryRun: *dry})
	if err != nil {
		return err
	}
	var kept, freed int64
	for _, u := range ws {
		state := "kept"
		switch {
		case u.Removed && *dry:
			state = "would remove"
			freed += u.Bytes
		case u.Removed:
			state = "removed"
			freed += u.Bytes
		case u.InUse:
			state = "kept (a job is running)"
			kept += u.Bytes
		case u.Err != nil:
			state = "kept (could not remove: " + u.Err.Error() + ")"
			kept += u.Bytes
		default:
			kept += u.Bytes
		}
		fmt.Printf("%-40s %10s  last used %s  %s\n", u.ID, mib(u.Bytes), u.LastUsed.Local().Format(time.DateTime), state)
	}
	fmt.Printf("%d workspace(s): %s freed, %s kept (budget %s)\n", len(ws), mib(freed), mib(kept), *budget)
	return nil
}

func mib(b int64) string { return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20)) }

// defaultWorkspaceBudget bounds the disk a node keeps for workspaces unless
// its owner says otherwise.
const defaultWorkspaceBudget = "50GiB"

const statusFile = "status.json"

// helperStatus is what the running helper writes to status.json, for
// `status`, `setup` and the tray icon.
type helperStatus struct {
	agent.Status
	PID     int       `json:"pid"`
	Updated time.Time `json:"updated"`
	Name    string    `json:"name,omitempty"`
	URL     string    `json:"url,omitempty"`
	Version string    `json:"version,omitempty"`

	Update *proto.HelperUpdate `json:"update,omitempty"`
}

func publishStatus(stateDir string, s helperStatus) {
	b, _ := json.Marshal(s)
	tmp := filepath.Join(stateDir, statusFile+".tmp")
	if os.WriteFile(tmp, b, 0o600) != nil {
		return
	}
	letTrayRead(stateDir, tmp)
	// Windows refuses to replace a file while somebody reads it.
	for range 20 {
		if os.Rename(tmp, filepath.Join(stateDir, statusFile)) == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func readStatus(stateDir string) (helperStatus, error) {
	var s helperStatus
	b, err := os.ReadFile(filepath.Join(stateDir, statusFile))
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	var c common
	c.register(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.resolve(); err != nil {
		return err
	}
	fmt.Printf("helper version:  %s (%s/%s)\n", helperVersion(), runtime.GOOS, runtime.GOARCH)
	fmt.Printf("state directory: %s\n", c.stateDir)
	id, err := identity.Load(c.stateDir)
	switch {
	case errors.Is(err, identity.ErrNotEnrolled):
		fmt.Println("enrolment:       not enrolled")
	case err != nil:
		fmt.Printf("enrolment:       broken: %v\n", err)
	default:
		fmt.Printf("enrolment:       node %s (%s) at %s\n", id.NodeID, id.Name, id.URL)
		if cert, err := id.Certificate(); err != nil {
			fmt.Printf("certificate:     unreadable: %v\n", err)
		} else {
			left := time.Until(cert.NotAfter).Round(time.Hour)
			state := "valid"
			if left <= 0 {
				state = "EXPIRED"
			}
			fmt.Printf("certificate:     %s until %s (%v)\n", state, cert.NotAfter.Format("2006-01-02"), left)
		}
		reach := "unreachable"
		if u, err := url.Parse(id.URL); err == nil {
			host := u.Host
			if u.Port() == "" {
				host = net.JoinHostPort(u.Hostname(), "443")
			}
			if conn, err := net.DialTimeout("tcp", host, 5*time.Second); err == nil {
				conn.Close()
				reach = "reachable (TCP)"
			} else {
				reach = "unreachable: " + err.Error()
			}
		}
		fmt.Printf("control plane:   %s\n", reach)
	}
	// What the running helper last wrote.
	var asked proto.Isolation
	if b, err := os.ReadFile(filepath.Join(c.stateDir, statusFile)); err == nil {
		var st helperStatus
		if json.Unmarshal(b, &st) == nil {
			alive := processAlive(st.PID)
			switch {
			case !alive:
				fmt.Printf("helper:          not running (last seen %s)\n", st.Updated.Local().Format(time.DateTime))
			case st.Connected:
				fmt.Printf("helper:          running (pid %d), connected since %s, %d job(s)\n", st.PID, st.Since.Local().Format(time.DateTime), st.Jobs)
			default:
				fmt.Printf("helper:          running (pid %d), DISCONNECTED since %s: %s\n", st.PID, st.Since.Local().Format(time.DateTime), st.LastError)
			}
			if alive {
				l := st.Limits
				asked = l.Isolation
				cores, mem := "half the threads (default)", "half the memory (default)"
				if l.Cores > 0 {
					cores = fmt.Sprintf("%.2f cores", l.Cores)
				}
				if l.MemoryBytes > 0 {
					mem = fmt.Sprintf("%.1f GiB", float64(l.MemoryBytes)/(1<<30))
				}
				paused := ""
				if l.Paused {
					paused = ", PAUSED"
				}
				fmt.Printf("limits:          %s, %s%s\n", cores, mem, paused)
				if l := updateLine(st.Update); l != "" {
					fmt.Printf("updates:         %s\n", l)
				}
				if st.Version != "" && st.Version != helperVersion() {
					fmt.Printf("                 the running helper is version %s\n", st.Version)
				}
			}
		}
	} else {
		fmt.Println("helper:          not running")
	}
	local, localErr := loadConfig(c.stateDir)
	if localErr != nil {
		local.setIsolation(proto.IsolationStrong) // as the running helper does
	}
	rcfg := c.runnerConfig()
	rcfg.Policy = local.policy
	r, err := runner.New(rcfg)
	if err != nil {
		fmt.Printf("jobs:            cannot run: %v\n", err)
		return nil
	}
	defer r.Shutdown(context.Background())
	r.SetIsolation(asked)
	info := r.Info()
	if asked != "" {
		fmt.Printf("isolation level: %s; the console asks for %s and this machine's owner for %s, the stricter one counts\n", info.Level, asked, local.Isolation.Norm())
	}
	hard := "limits are best effort"
	if info.HardLimits {
		hard = "limits enforced by the kernel"
	}
	fmt.Printf("jobs run:        isolation %q via %s; %s\n", info.Isolation, info.Limiter, hard)
	// What the owner of this machine allows the control plane.
	if localErr != nil {
		fmt.Printf("owner settings:  unreadable; a running helper allows nothing extra and runs jobs only with strong isolation: %v\n", localErr)
	} else {
		local.print()
		local.printIsolation(info)
	}
	for _, n := range info.Notes {
		fmt.Printf("                 note: %s\n", n)
	}
	return nil
}

func cmdRun(args []string) error {
	if lineage.child {
		return runAsBuild(args)
	}
	if ran, err := runAsService(args); ran {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals...)
	defer stop()
	return runHelper(ctx, stop, args)
}

// runOnce connects and runs jobs as this very program until ctx ends, or
// until a newer version is ready to take over (errUpdateReady). stop is called
// when a shutdown begins.
func runOnce(ctx context.Context, stop func(), args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var c common
	c.register(fs, true)
	grace := fs.Duration("disconnect-grace", 60*time.Second, "how long jobs that were not started detached keep running without a connection")
	spool := fs.String("spool-limit", "1GiB", "disk space one job's undelivered output may take while the control plane is away or slow")
	budget := fs.String("workspace-budget", defaultWorkspaceBudget, "disk space all workspaces together may use; least recently used ones beyond it are removed (0: never remove)")
	applyConsent := consentFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.resolve(); err != nil {
		return err
	}
	spoolLimit, err := runner.ParseSize(*spool)
	if err != nil {
		return err
	}
	wsBudget, err := runner.ParseSize(*budget)
	if err != nil {
		return err
	}
	id, err := identity.Load(c.stateDir)
	if err == nil {
		// What the owner allows: the stored decisions, changed by the flags
		// given now, which are stored in turn.
		var local localConfig
		if local, err = loadConfig(c.stateDir); err == nil {
			var changed bool
			if changed, err = applyConsent(&local); err == nil && changed {
				err = saveConfig(c.stateDir, local)
			}
		}
	}
	if err != nil {
		return err
	}
	tlsCfg, err := id.TLSConfig()
	if err != nil {
		return err
	}
	unlock, err := lockState(c.stateDir)
	// When the installed program was killed and started again, the build it ran
	// before may still be stopping its jobs. That is no fault of this one.
	for end := time.Now().Add(time.Minute); lineage.child && err != nil && ctx.Err() == nil && time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
		unlock, err = lockState(c.stateDir)
	}
	if err != nil {
		return err
	}
	defer unlock()

	client := &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSClientConfig:     tlsCfg,
		TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{}, // HTTP/1.1: WebSocket upgrade
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}}
	syncer := &agent.Syncer{BaseURL: id.URL, Client: client, Logf: log.Printf}
	cfg := c.runnerConfig()
	cfg.Sync = syncer.Sync
	cfg.Logf = log.Printf
	owner := &consent{stateDir: c.stateDir, logf: log.Printf}
	cfg.Policy = func() runner.Policy { return owner.get().policy() }
	// Both the owner's and the console's changes are worth a new report.
	reprobe := make(chan struct{}, 1)
	cfg.IsolationChanged = func() {
		select {
		case reprobe <- struct{}{}:
		default:
		}
	}
	r, err := runner.New(cfg)
	if err != nil {
		return err
	}
	info := r.Info()
	log.Printf("galactus-node %s: jobs run with isolation %q via %s (kernel-enforced limits: %v)", helperVersion(), info.Isolation, info.Limiter, info.HardLimits)
	for _, n := range info.Notes {
		log.Printf("note: %s", n)
	}
	// What the owner has decided, every time the helper starts: these are
	// the settings a person forgets they made.
	start := owner.get()
	for _, l := range start.lines() {
		log.Printf("owner setting: %s", l)
	}
	switch {
	case info.Refused != "":
		log.Printf("WARNING: no jobs will run: %s", info.Refused)
	case !info.Isolated() && start.Isolation != proto.IsolationNone:
		log.Printf("WARNING: %s", notIsolatedWarning)
	}

	popts := probe.Options{WorkDir: c.workDir, Isolation: info.Isolation, HardLimits: info.HardLimits}
	var a *agent.Agent
	var updating atomic.Bool
	up := &updater{
		store: newStore(c.stateDir), src: releaseSource(), build: thisBuild(), mode: proto.UpdateAuto, pace: updateTimes(),
		allowed:     func() bool { return owner.get().AutoUpdate },
		connected:   func() bool { return a.Status().Connected },
		idle:        func() bool { return len(r.Jobs()) == 0 && a.Delivered() },
		setUpdating: updating.Store,
		close:       r.CloseIfIdle,
		changed:     func() { cfg.IsolationChanged() }, // another report
		logf:        log.Printf,
	}
	if lineage.managed != "" {
		up.mode = proto.UpdateMode(lineage.managed)
	}
	up.rep.Mode = up.currentMode()
	speed := &speedometer{file: filepath.Join(c.stateDir, speedFile)}
	caps := newCapsWatcher(
		func() string {
			return probe.Signature(popts) + owner.fileStamp() + string(r.Level()) + updateLine(up.report())
		},
		func(ctx context.Context) proto.Capabilities {
			caps := describe(ctx, popts, r.Info(), c.mode, owner.get())
			speed.fill(&caps)
			caps.Update = up.report()
			return caps
		},
	)
	sampler := probe.NewSampler()
	writeStatus := func(s agent.Status) {
		publishStatus(c.stateDir, helperStatus{Status: s, PID: os.Getpid(), Updated: time.Now(), Name: id.Name, URL: id.URL, Version: helperVersion(), Update: up.report()})
	}
	a, err = agent.New(agent.Config{
		URL:          id.URL,
		HTTPClient:   client,
		Version:      helperVersion(),
		Runner:       r,
		Capabilities: caps.current,
		Load: func(ctx context.Context) proto.Load {
			l := sampler.Sample(ctx)
			l.MemoryAvailableBytes, _ = r.AvailableMemory()
			l.DiskLow = r.DiskLow()
			l.Updating = updating.Load()
			return l
		},
		Screenshot:       screenshot.Capture,
		AllowScreenshots: func() bool { return owner.get().AllowScreenshots && r.Level() != proto.IsolationStrong },
		DisconnectGrace:  *grace,
		SpoolDir:         filepath.Join(c.stateDir, "spool"),
		SpillLimit:       spoolLimit,
		OnStatus:         writeStatus,
		Logf:             log.Printf,
	})
	if err != nil {
		return err
	}
	writeStatus(agent.Status{Since: time.Now(), LastError: "starting"})

	runCtx, cancelRun := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(runCtx) }()
	// A driver loaded, a display that appeared, podman installed: the
	// control plane learns of it without the helper being restarted.
	go func() {
		sig := reprobeSignal(runCtx)
		for {
			select {
			case <-runCtx.Done():
				return
			case <-sig:
				cfg.IsolationChanged() // the same request
			}
		}
	}()
	go caps.watch(runCtx, reprobe, func(c proto.Capabilities) {
		r.PolicyChanged()
		a.Republish()
		if a.UpdateCapabilities(c) {
			log.Printf("this machine's capabilities changed; the control plane was told")
		}
	})
	go stayAwake(runCtx, awakeRequests(), func() bool { return owner.get().KeepAwake }, 5*time.Second, 5*time.Minute, log.Printf)
	if wsBudget > 0 {
		go collectWorkspaces(runCtx, r, c.workDir, wsBudget)
	}

	newer := make(chan struct{})
	go func() {
		if up.run(runCtx) == nil {
			close(newer)
		}
	}()

	var result error
	select {
	case <-ctx.Done():
		stop() // a second signal kills the helper the hard way
		log.Printf("shutting down: stopping jobs")
	case <-newer:
		result = errUpdateReady
	}
	// Jobs first, while the connection is still up, so that their exits
	// reach the control plane; then the connection.
	a.Closing()
	killCtx, cancelKill := context.WithTimeout(context.Background(), 20*time.Second)
	r.Shutdown(killCtx)
	cancelKill()
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 3*time.Second)
	a.Drain(drainCtx)
	cancelDrain()
	cancelRun()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
	writeStatus(agent.Status{Since: time.Now(), LastError: "stopped"})
	log.Printf("stopped")
	return result
}

// collectWorkspaces keeps the workspaces within the disk budget: once at
// start and then hourly, which is often enough for something that grows by
// builds and cheap enough for a walk over every workspace. When the disk is
// nearly full it does not wait for the hour and removes more than the budget
// asks for, after the dev environments of workspaces that are gone: those cost
// nobody a build cache.
func collectWorkspaces(ctx context.Context, r *runner.Runner, workDir string, budget int64) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	var last time.Time
	for {
		missing := runner.DiskMissing(workDir)
		// A full disk may be full of other things: no walk every minute.
		wait := time.Hour
		if missing > 0 {
			wait = 10 * time.Minute
		}
		if time.Since(last) < wait {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			continue
		}
		last = time.Now()
		freeShells := func() {
			if missing == 0 {
				return
			}
			n, err := r.FreeShells(ctx, missing)
			if err != nil {
				log.Printf("removing unused dev environments: %v", err)
			}
			if n > 0 {
				log.Printf("the disk was nearly full: %s of dev environments that no workspace uses removed from the Nix store", mib(int64(n)))
			}
			missing = runner.DiskMissing(workDir)
		}
		freeShells()
		removed := false
		ws, err := runner.GC(workDir, runner.GCOptions{Budget: budget, Free: int64(missing)})
		if err != nil {
			log.Printf("workspace garbage collection: %v", err)
		}
		for _, u := range ws {
			switch {
			case u.Removed:
				removed = true
				log.Printf("workspace %s removed: %s, not used since %s, and the workspaces exceeded their budget of %s or the disk was nearly full", u.ID, mib(u.Bytes), u.LastUsed.Local().Format(time.DateTime), mib(budget))
			case u.Err != nil:
				log.Printf("workspace %s could not be removed: %v", u.ID, u.Err)
			}
		}
		if missing = runner.DiskMissing(workDir); removed {
			freeShells()
		}
	}
}
