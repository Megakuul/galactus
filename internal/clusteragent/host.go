package clusteragent

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// systemd is the Host of a real machine.
type systemd struct{}

func systemctl(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func unitName(id string) string { return unitPrefix + id + ".service" }

// Active: it runs, or systemd is about to start it (again).
func (systemd) Active(id string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "systemctl", "show", "-P", "ActiveState", unitName(id)).Output()
	switch strings.TrimSpace(string(out)) {
	case "active", "activating", "reloading":
		return true
	}
	return false
}

func (systemd) Start(id string) error {
	_ = systemctl("reset-failed", unitName(id))
	return systemctl("restart", "--no-block", unitName(id))
}

func (systemd) Stop(id string, grace time.Duration) error {
	err := systemctl("stop", "--no-block", unitName(id))
	time.AfterFunc(grace, func() {
		// Only what the stop has not ended: it may have been started since.
		out, _ := exec.Command("systemctl", "show", "-P", "ActiveState", unitName(id)).Output()
		if strings.TrimSpace(string(out)) == "deactivating" {
			_ = systemctl("kill", "-s", "KILL", unitName(id))
		}
	})
	return err
}

func (systemd) Freeze(id string) error { return systemctl("freeze", unitName(id)) }
func (systemd) Thaw(id string) error   { return systemctl("thaw", unitName(id)) }
func (systemd) Reload() error          { return systemctl("daemon-reload") }

// ReloadProxy only asks a proxy that runs. One that is still starting may have
// read the file before it changed, and systemd drops a reload meanwhile.
func (systemd) ReloadProxy() error {
	out, _ := exec.Command("systemctl", "show", "-P", "ActiveState", "galactus-cluster-proxy.service").Output()
	if s := strings.TrimSpace(string(out)); s != "active" {
		return fmt.Errorf("the proxy is %s", s)
	}
	return systemctl("reload-or-restart", "--no-block", "galactus-cluster-proxy.service")
}
