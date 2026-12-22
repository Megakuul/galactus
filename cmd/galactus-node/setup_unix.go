//go:build !windows

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/node/identity"
)

const setupUsage = `Usage:
  galactus-node setup [--url <node URL> --token <one-time token>] [--name N] [owner settings]
      enrol this machine, install the helper as a background service of your
      user, keep the machine awake (also with the lid closed) and show the
      node in the menu bar or notification area. Asks for the URL and the
      token if they are missing, and calls sudo for the one step that needs
      it: what closing the lid does. Run it again to update the helper.
`

func defaultStateDir() (string, error) { return identity.DefaultStateDir() }

// serviceStateDir: the service runs as the user, with the user's node.
func serviceStateDir() (string, error) { return identity.DefaultStateDir() }

func startedByDoubleClick() bool { return false }

// runAsService: systemd and launchd run the helper like a terminal does.
func runAsService([]string) (bool, error) { return false, nil }

// letTrayRead: the tray icon runs as the same user as the helper.
func letTrayRead(stateDir, file string) {}

func cmdSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	var c common
	c.register(fs, false)
	nodeURL := fs.String("url", "", "node URL of the control plane, e.g. https://galactus.example.org:8421")
	token := fs.String("token", "", "one-time enrolment token from the control panel (Fleet, Add a node)")
	name := fs.String("name", "", "name of this node (default: the hostname)")
	force := fs.Bool("force", false, "replace an existing enrolment")
	keepPower := fs.Bool("keep-power-settings", false, "let this machine sleep as before; the node is offline while it does")
	noTray := fs.Bool("no-tray", false, "do not show the node in the menu bar or notification area")
	apply := consentFlags(fs)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, setupUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if (*nodeURL == "") != (*token == "") {
		return errors.New("--url and --token belong together")
	}
	if os.Getuid() == 0 {
		return errors.New("run this as the user whose compute the node lends, not as root: jobs run as that user. It calls sudo where it must")
	}
	if err := c.resolve(); err != nil {
		return err
	}
	e, err := newSvcEnv(c.stateDir)
	if err != nil {
		return err
	}
	e.keepPower = *keepPower
	if err := setupEnrolment(c.stateDir, *nodeURL, *token, *name, *force); err != nil {
		return err
	}
	return setupMachine(e, !*noTray, apply)
}

// setupMachine does everything after the enrolment.
func setupMachine(e *svcEnv, tray bool, apply func(*localConfig) (bool, error)) error {
	settings := func(c *localConfig) (bool, error) {
		before := *c
		c.KeepAwake = !e.keepPower
		_, err := apply(c)
		return *c != before, err
	}
	if managed := platformPreflight(e); managed != nil {
		// NixOS with the module: the system's configuration has the service,
		// the sleep settings and the tray icon; the enrolment was missing.
		local, err := loadConfig(e.stateDir)
		if err != nil {
			return err
		}
		if _, err := apply(&local); err != nil {
			return err
		}
		if err := saveConfig(e.stateDir, local); err != nil {
			return err
		}
		e.say("The service comes from this system's configuration, so nothing was installed. It connects within 15 seconds.")
		return nil
	}
	started := time.Now()
	if err := serviceInstall(e, settings); err != nil {
		return err
	}
	e.say("")
	if e.keepPower {
		e.say("Left the sleep settings alone: the node is offline whenever this machine sleeps.")
	} else {
		preventSleep(e)
	}
	if tray {
		if err := installTray(e); err != nil {
			e.say("NOT DONE: the tray icon: %v", err)
		}
	}
	for end := time.Now().Add(setupPatience); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if s, err := readStatus(e.stateDir); err == nil && s.Connected && s.Updated.After(started) {
			e.say("\nThis machine is connected to the control plane as node %s.", s.Name)
			return nil
		}
	}
	e.say("\nThe service is installed but not connected yet. It keeps trying; `%s status` shows how it goes.", selfCommand())
	return nil
}

// setupPatience is how long setup waits to see the node connected.
var setupPatience = 20 * time.Second

func setupEnrolment(stateDir, nodeURL, token, name string, force bool) error {
	id, err := identity.Load(stateDir)
	if err == nil && !force {
		if token != "" {
			fmt.Printf("This machine is already enrolled as node %s (%s) at %s; it stays that node and the token was not used. --force enrols it anew.\n", id.NodeID, id.Name, id.URL)
		}
		return nil
	}
	if err != nil && !errors.Is(err, identity.ErrNotEnrolled) && !force {
		return err
	}
	if token == "" {
		// Not standard input: with `curl ... | sh` that is the script.
		tty, err := os.Open("/dev/tty")
		if err != nil {
			return errors.New("this machine is not enrolled yet: give --url and --token (control panel: Fleet, Add a node)")
		}
		defer tty.Close()
		in := bufio.NewReader(tty)
		fmt.Println("This machine is not enrolled yet. In the control panel, open Fleet, Add a node, and create a command: it contains both.")
		if nodeURL, err = ask(in, "Node URL (https://...): "); err != nil {
			return err
		}
		if token, err = ask(in, "Token: "); err != nil {
			return err
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	id, err = identity.Enrol(ctx, identity.EnrolOptions{URL: nodeURL, Token: token, Name: name, StateDir: stateDir})
	if err != nil {
		return err
	}
	fmt.Printf("Enrolled as node %s (%s) at %s; its CA is pinned: %s\n", id.NodeID, id.Name, id.URL, id.CAFingerprint)
	return nil
}

// asRoot says what a step is for and runs it with sudo, or leaves it to the
// user, who sees the exact command either way.
func (e *svcEnv) asRoot(why, script string) bool {
	e.say("%s This needs an administrator:", why)
	e.say("    sudo sh -c '%s'", script)
	if err := e.sudo(script); err != nil {
		e.say("NOT DONE (%s). Run the command above yourself.", strings.TrimSpace(err.Error()))
		return false
	}
	return true
}
