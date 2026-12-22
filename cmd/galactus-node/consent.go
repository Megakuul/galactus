package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/megakuul/galactus/internal/node/runner"
)

// localConfig is what the owner of this machine has decided about it. It
// lives in the state directory, is written only by commands run on the
// machine (`galactus-node run` and `galactus-node config` with the flags
// below), and nothing the control plane sends can change it. The zero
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
	// MaxCores and MaxMemoryBytes cap the limits the control plane can set.
	MaxCores       float64 `json:"max_cores,omitempty"`
	MaxMemoryBytes uint64  `json:"max_memory_bytes,omitempty"`
}

const configFile = "config.json"

func loadConfig(stateDir string) (localConfig, error) {
	var c localConfig
	b, err := os.ReadFile(filepath.Join(stateDir, configFile))
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		// Guessing here could switch something on or off behind the
		// owner's back.
		return localConfig{}, fmt.Errorf("%s: %w", filepath.Join(stateDir, configFile), err)
	}
	if c.MaxCores < 0 {
		return localConfig{}, fmt.Errorf("%s: max_cores is negative", filepath.Join(stateDir, configFile))
	}
	return c, nil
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
	cores := fs.Float64("max-cores", 0, "most cores the control plane can grant jobs, whatever limits it sends (stored; 0: no local cap)")
	mem := fs.String("max-memory", "", "most memory the control plane can grant jobs, e.g. 8GiB (stored; 0: no local cap)")
	return func(c *localConfig) (bool, error) {
		before := *c
		var err error
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "allow-screenshots":
				c.AllowScreenshots = *shots
			case "allow-local-tunnels":
				c.AllowLocalTunnels = *tunnels
			case "allow-display":
				c.AllowDisplay = *display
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
			}
		})
		return *c != before, err
	}
}

func (c localConfig) policy() runner.Policy {
	return runner.Policy{AllowLocalTunnels: c.AllowLocalTunnels, AllowDisplay: c.AllowDisplay, MaxCores: c.MaxCores, MaxMemoryBytes: c.MaxMemoryBytes}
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

func (c localConfig) print() {
	fmt.Printf("screenshots:     %s (--allow-screenshots)\n", onOff(c.AllowScreenshots))
	fmt.Printf("local tunnels:   %s (--allow-local-tunnels)\n", onOff(c.AllowLocalTunnels))
	fmt.Printf("real display:    %s for container jobs (--allow-display)\n", onOff(c.AllowDisplay))
	cores, mem := "none", "none"
	if c.MaxCores > 0 {
		cores = fmt.Sprintf("%.2f cores", c.MaxCores)
	}
	if c.MaxMemoryBytes > 0 {
		mem = fmt.Sprintf("%.1f GiB", float64(c.MaxMemoryBytes)/(1<<30))
	}
	fmt.Printf("local caps:      %s, %s (--max-cores, --max-memory)\n", cores, mem)
}

// consent is the live view of localConfig for a running helper: the file is
// read again when it has changed, so `galactus-node config ...` takes
// effect without a restart. If the file becomes unreadable everything is
// off until it is fixed.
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
			s.logf("local configuration unreadable, allowing nothing extra until it is fixed: %v", err)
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
	return nil
}
