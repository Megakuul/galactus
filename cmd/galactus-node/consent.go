package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/megakuul/galactus/internal/node/runner"
	"github.com/megakuul/galactus/internal/proto"
)

// localConfig is what the owner of this machine has decided about it. It
// lives in the state directory, is written only by commands run on the
// machine (`galactus-node enrol`, `run`, `service install` and `config`
// with the flags below), and nothing the control plane sends can change it. The zero
// value, which is also what a missing file means, allows nothing beyond
// running jobs within the limits.
type localConfig struct {
	// AllowScreenshots: the control plane may capture the real display.
	AllowScreenshots bool `json:"allow_screenshots"`
	// AllowLocalTunnels: tunnels that name no job may reach this
	// machine's own loopback ports.
	AllowLocalTunnels bool `json:"allow_local_tunnels"`
	// AllowDisplay: container jobs may be given the real display session.
	AllowDisplay bool `json:"allow_display"`
	// LiveScreen: the real display may be watched live, or operated too.
	// Whoever allowed screenshots did not allow this.
	LiveScreen proto.LiveScreen `json:"live_screen,omitempty"`
	// MaxCores and MaxMemoryBytes cap the limits the control plane can set.
	MaxCores       float64 `json:"max_cores,omitempty"`
	MaxMemoryBytes uint64  `json:"max_memory_bytes,omitempty"`
	// Isolation is the least isolation jobs must have here; from "standard"
	// on, jobs that cannot get it are refused. The one setting that
	// restricts instead of allowing, so a missing file still means the most
	// permissive reading of it; `enrol` therefore writes the file with every
	// decision spelled out.
	Isolation proto.Isolation `json:"isolation,omitempty"`
	// RequireIsolation is what Isolation was before it had levels. It is
	// written along (true from "standard" on) for a helper of that time that
	// is installed again, and read from files that have nothing else.
	RequireIsolation bool `json:"require_isolation"`
	// KeepAwake: ask the operating system not to sleep while the helper
	// runs (awake.go). Not a permission; `setup` switches it on.
	KeepAwake bool `json:"keep_awake"`
	// AutoUpdate: the helper installs signed builds by itself (update.go). A
	// file that does not say, from before there was a choice, means yes.
	AutoUpdate bool `json:"auto_update"`
}

const configFile = "config.json"

func loadConfig(stateDir string) (localConfig, error) {
	c := localConfig{AutoUpdate: true}
	b, err := os.ReadFile(filepath.Join(stateDir, configFile))
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return localConfig{}, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		// Guessing here could switch something on or off behind the
		// owner's back.
		return localConfig{}, fmt.Errorf("%s: %w", filepath.Join(stateDir, configFile), err)
	}
	if c.MaxCores < 0 {
		return localConfig{}, fmt.Errorf("%s: max_cores is negative", filepath.Join(stateDir, configFile))
	}
	if c.LiveScreen, err = proto.ParseLiveScreen(string(c.LiveScreen)); err != nil {
		return localConfig{}, fmt.Errorf("%s: %w", filepath.Join(stateDir, configFile), err)
	}
	level, err := proto.ParseIsolation(string(c.Isolation))
	if err != nil {
		return localConfig{}, fmt.Errorf("%s: %w", filepath.Join(stateDir, configFile), err)
	}
	if c.RequireIsolation {
		level = proto.StricterIsolation(level, proto.IsolationStandard)
	}
	c.setIsolation(level)
	return c, nil
}

func (c *localConfig) setIsolation(level proto.Isolation) {
	c.Isolation, c.RequireIsolation = level, level.AtLeast(proto.IsolationStandard)
}

func saveConfig(stateDir string, c localConfig) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := filepath.Join(stateDir, configFile+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(stateDir, configFile))
}

// consentFlags registers the flags that change localConfig. The returned
// function applies those that were actually given on the command line and
// reports whether anything changed: a flag that is absent leaves the stored
// decision alone, so `--allow-screenshots` given once persists, and
// `--allow-screenshots=false` takes it back.
func consentFlags(fs *flag.FlagSet) func(c *localConfig) (changed bool, err error) {
	shots := fs.Bool("allow-screenshots", false, "let the control plane take screenshots of this machine's real display (stored; =false revokes)")
	tunnels := fs.Bool("allow-local-tunnels", false, "let the control plane open tunnels to this machine's own localhost ports, not only into jobs (stored; =false revokes)")
	display := fs.Bool("allow-display", false, "let container jobs use this machine's real display session; they can see and control it (stored; =false revokes)")
	live := fs.String("live-screen", "off", "what the users of the control plane who manage this machine may do with its real display, live: "+liveScreenChoices()+" (stored)")
	cores := fs.Float64("max-cores", 0, "most cores the control plane can grant jobs, whatever limits it sends (stored; 0: no local cap)")
	mem := fs.String("max-memory", "", "most memory the control plane can grant jobs, e.g. 8GiB (stored; 0: no local cap)")
	isolation := fs.String("isolation", "", isolationHelp())
	require := fs.Bool("require-isolation", false, "older name of --isolation=standard (=false: --isolation=auto)")
	auto := fs.Bool("auto-update", true, "install newer builds of the helper by itself, only signed ones and only while no job runs (stored; =false turns it off)")
	awake := new(bool)
	if runtime.GOOS != "windows" { // setup changes the power plans there
		awake = fs.Bool("keep-awake", false, "ask this system not to sleep while the helper runs (stored; =false lets it sleep)")
	}
	return func(c *localConfig) (bool, error) {
		before, chosen := *c, false
		var err error
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "allow-screenshots":
				c.AllowScreenshots = *shots
			case "allow-local-tunnels":
				c.AllowLocalTunnels = *tunnels
			case "allow-display":
				c.AllowDisplay = *display
			case "live-screen":
				l, perr := proto.ParseLiveScreen(*live)
				if perr != nil {
					err = perr
					return
				}
				if l.On(runtime.GOOS) != l {
					err = fmt.Errorf("--live-screen=%s: a screen cannot be operated from afar on this system yet; --live-screen=view shows it", l)
					return
				}
				c.LiveScreen = l
			case "max-cores":
				if *cores < 0 {
					err = errors.New("--max-cores is negative")
				}
				c.MaxCores = *cores
			case "max-memory":
				n, perr := runner.ParseSize(*mem)
				if perr != nil {
					err = perr
				}
				c.MaxMemoryBytes = uint64(n)
			case "isolation":
				level, perr := proto.ParseIsolation(*isolation)
				if perr != nil {
					err = perr
					return
				}
				c.setIsolation(level)
				chosen = true
			case "require-isolation": // visited after "isolation"
				switch {
				case chosen && *require != c.RequireIsolation:
					err = errors.New("--isolation and --require-isolation contradict each other: give only --isolation")
				case *require && !c.RequireIsolation:
					c.setIsolation(proto.IsolationStandard)
				case !*require && c.RequireIsolation:
					c.setIsolation(proto.IsolationAuto)
				}
			case "auto-update":
				c.AutoUpdate = *auto
			case "keep-awake":
				c.KeepAwake = *awake
			}
		})
		return *c != before, err
	}
}

// isolationMeaning is each level in a few words, as shown behind it.
var isolationMeaning = map[proto.Isolation]string{
	proto.IsolationNone:     "jobs run directly as this user and reach everything this user can",
	proto.IsolationAuto:     "in containers where they work, otherwise directly as this user",
	proto.IsolationStandard: "in a container (Linux: podman, or bubblewrap where podman does not work) or the system's sandbox (macOS), or not at all",
	proto.IsolationStrong:   "standard and more walls: no private network, display or tunnels to this machine; or not at all",
}

func isolationHelp() string {
	h := "how strongly jobs are kept away from the rest of this machine (stored). The console can only raise it"
	for _, l := range proto.IsolationLevels {
		h += fmt.Sprintf(".\n%s: %s", l, isolationMeaning[l])
	}
	switch runtime.GOOS {
	case "darwin":
		h += ".\nmacOS has no strong isolation: with it this node runs no jobs"
	case "windows":
		h += ".\nWindows has no isolation: with standard or strong this node runs no jobs"
	}
	return h
}

func (c localConfig) policy() runner.Policy {
	return runner.Policy{AllowLocalTunnels: c.AllowLocalTunnels, AllowDisplay: c.AllowDisplay, MaxCores: c.MaxCores, MaxMemoryBytes: c.MaxMemoryBytes, Isolation: c.Isolation}
}

// report is the configuration as the control plane is told it.
func (c localConfig) report() *proto.OwnerSettings {
	return &proto.OwnerSettings{
		AllowScreenshots: c.AllowScreenshots, AllowLocalTunnels: c.AllowLocalTunnels, AllowDisplay: c.AllowDisplay,
		LiveScreen: cmp.Or(c.LiveScreen, proto.LiveScreenOff).On(runtime.GOOS), Isolation: c.Isolation.Norm(), RequireIsolation: c.RequireIsolation, MaxCores: c.MaxCores, MaxMemoryBytes: c.MaxMemoryBytes,
	}
}

// notes says in the capability report what the owner has and has not
// allowed, so that a refusal on the control plane's side has a reason the
// user can find.
func (c localConfig) notes() []string {
	var n []string
	if c.AllowLocalTunnels {
		n = append(n, "the owner of this node allows tunnels to its own localhost ports (--allow-local-tunnels)")
	} else {
		n = append(n, "tunnels reach only ports opened by the job they name; tunnels to this node's own localhost are refused unless its owner starts the helper with --allow-local-tunnels")
	}
	if c.AllowDisplay {
		n = append(n, "the owner of this node allows jobs to use its real display session (--allow-display)")
	}
	if c.RequireIsolation {
		n = append(n, fmt.Sprintf("the owner of this node only allows jobs with %s isolation or more (--isolation=%s)", c.Isolation, c.Isolation))
	}
	if c.MaxCores > 0 || c.MaxMemoryBytes > 0 {
		cores, mem := "no cap", "no cap"
		if c.MaxCores > 0 {
			cores = fmt.Sprintf("%.2f", c.MaxCores)
		}
		if c.MaxMemoryBytes > 0 {
			mem = fmt.Sprintf("%.1f GiB", float64(c.MaxMemoryBytes)/(1<<30))
		}
		n = append(n, fmt.Sprintf("the owner of this node caps what jobs can be granted, whatever limits are set: cores %s, memory %s", cores, mem))
	}
	return n
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// lines is every decision, one per line, as `status`, `config` and the
// helper's log show them.
func (c localConfig) lines() []string {
	out := []string{
		fmt.Sprintf("screenshots:     %s (--allow-screenshots)", onOff(c.AllowScreenshots)),
		fmt.Sprintf("local tunnels:   %s (--allow-local-tunnels)", onOff(c.AllowLocalTunnels)),
		fmt.Sprintf("live screen:     %s (--live-screen)", cmp.Or(c.LiveScreen, proto.LiveScreenOff)),
		fmt.Sprintf("real display:    %s for container jobs (--allow-display)", onOff(c.AllowDisplay)),
	}
	cores, mem := "none", "none"
	if c.MaxCores > 0 {
		cores = fmt.Sprintf("%.2f cores", c.MaxCores)
	}
	if c.MaxMemoryBytes > 0 {
		mem = fmt.Sprintf("%.1f GiB", float64(c.MaxMemoryBytes)/(1<<30))
	}
	out = append(out, fmt.Sprintf("local caps:      %s, %s (--max-cores, --max-memory)", cores, mem))
	out = append(out, fmt.Sprintf("isolation:       %s: %s (--isolation)", c.Isolation.Norm(), isolationMeaning[c.Isolation.Norm()]))
	out = append(out, fmt.Sprintf("auto-update:     %s, signed builds only (--auto-update)", onOff(c.AutoUpdate)))
	if runtime.GOOS != "windows" {
		out = append(out, fmt.Sprintf("keep awake:      %s while the helper runs (--keep-awake)", onOff(c.KeepAwake)))
	}
	return out
}

func (c localConfig) print() {
	for _, l := range c.lines() {
		fmt.Println(l)
	}
}

// printIsolation says, under the settings, what they come to on this
// machine: the two cases its owner has to know about are jobs that run as
// them, and a node that runs nothing.
func (c localConfig) printIsolation(info runner.Info) {
	switch {
	case info.Refused != "":
		fmt.Printf("                 NO JOBS RUN HERE: %s\n", info.Refused)
	case c.Isolation == proto.IsolationNone:
		// Chosen, so no warning.
	case !info.Isolated():
		fmt.Printf("                 WARNING: %s\n", notIsolatedWarning)
	}
}

// notIsolatedWarning is what isolation "none" means for the person whose
// machine this is, and what they can do about it.
const notIsolatedWarning = "jobs are NOT isolated on this machine. They run as this user and can read and write everything this user can (home directory, SSH keys, browser profiles). " +
	"`galactus-node config --isolation=standard` allows only isolated jobs (`galactus-node status` says why that does not work on a Linux machine); " +
	"`--isolation=none` says that this is fine here"

// consent is the live view of localConfig for a running helper: the file is
// read again when it has changed, so `galactus-node config ...` takes
// effect without a restart. If the file becomes unreadable everything is
// off, and isolation is required, until it is fixed.
type consent struct {
	stateDir string
	logf     func(string, ...any)

	mu    sync.Mutex
	cfg   localConfig
	stamp string
}

func (s *consent) fileStamp() string {
	fi, err := os.Stat(filepath.Join(s.stateDir, configFile))
	if err != nil {
		return "none"
	}
	return fmt.Sprintf("%d/%d", fi.ModTime().UnixNano(), fi.Size())
}

func (s *consent) get() localConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.fileStamp(); st != s.stamp {
		c, err := loadConfig(s.stateDir)
		if err != nil {
			// Nothing extra is allowed, and the one restriction the file
			// can hold is assumed: a damaged file must not be the way jobs
			// get out of their containers.
			s.logf("local configuration unreadable; until it is fixed nothing extra is allowed and jobs run only with strong isolation: %v", err)
			c = localConfig{}
			c.setIsolation(proto.IsolationStrong)
		}
		s.cfg, s.stamp = c, st
	}
	return s.cfg
}

func cmdConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	var c common
	c.register(fs, false)
	apply := consentFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.resolve(); err != nil {
		return err
	}
	cfg, err := loadConfig(c.stateDir)
	if err != nil {
		return err
	}
	changed, err := apply(&cfg)
	if err != nil {
		return err
	}
	if changed {
		if err := saveConfig(c.stateDir, cfg); err != nil {
			return err
		}
		fmt.Println("Stored. A running helper applies it within seconds.")
	}
	cfg.print()
	switch {
	case cfg.RequireIsolation && runtime.GOOS == "windows", cfg.Isolation == proto.IsolationStrong && runtime.GOOS != "linux":
		fmt.Println("                 This operating system does not offer that, so this node refuses every job. `galactus-node config --isolation=auto` takes it back.")
	case cfg.RequireIsolation:
		fmt.Println("                 `galactus-node status` shows whether that works on this machine; while it does not, every job is refused.")
	}
	return nil
}

func liveScreenChoices() string {
	if proto.LiveScreenControl.On(runtime.GOOS) != proto.LiveScreenControl {
		return "off or view; operating it is not possible on this system yet"
	}
	return "off, view, or control (watch it, move the pointer and type)"
}
