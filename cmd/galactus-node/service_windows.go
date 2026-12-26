package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/megakuul/galactus/internal/node/identity"
)

// On Windows the background service is a real Windows service: it starts at
// boot, with nobody logged in, which is what a server needs. It is set up by
// `galactus-node setup` (`service install` is the same) from the downloaded
// binary itself, as administrator, and runs as an account of its own that
// Windows manages and that has no rights beyond an ordinary user's.
//
// A service cannot show windows or take screenshots. A PC that lends its
// desktop for GUI tests uses the scheduled task of
// packaging/windows/install.ps1 instead.

const (
	winServiceName = "GalactusNode"
	winServiceUser = `NT SERVICE\` + winServiceName
	winInstallDir  = "Galactus"
	winExeName     = "galactus-node.exe"
	winPowerFile   = "power-before-setup.json"
	winSetupLog    = "setup.log" // named in packaging/windows/msi.py
	// Longer than the helper takes at most to stop its jobs and to deliver
	// their exits.
	winStopTimeout = 60 * time.Second
)

const setupUsage = `Usage:
  galactus-node setup [--url <node URL> --token <one-time token>] [--name N] [owner settings]
      install the helper as a Windows service that starts at boot, enrol this
      machine, and keep it awake: sleep, hibernation and the action on closing
      the lid are switched off. Shows the node in the notification area. Asks for administrator rights, and for the URL
      and the token if they are not given. Run it again to update the helper.
`

// ----------------------------------------------------------------- places

func knownFolder(id *windows.KNOWNFOLDERID, name string) (string, error) {
	// Asked of Windows, not of the environment, which whoever started this
	// program controls.
	dir, err := windows.KnownFolderPath(id, 0)
	if err != nil {
		return "", fmt.Errorf("cannot find the %s folder: %w", name, err)
	}
	return dir, nil
}

// programDir holds the installed helper. Only administrators can write there.
func programDir() (string, error) {
	dir, err := knownFolder(windows.FOLDERID_ProgramFiles, "Program Files")
	return filepath.Join(dir, winInstallDir), err
}

// serviceStateDir is the state directory of the service.
func serviceStateDir() (string, error) {
	dir, err := knownFolder(windows.FOLDERID_ProgramData, "ProgramData")
	return filepath.Join(dir, "galactus-node"), err
}

func serviceLog(stateDir string) string {
	return filepath.Join(stateDir, "logs", "galactus-node.log")
}

// defaultStateDir: the installed helper means the service's node, so that
// `status` and `config` need no --state-dir; any other copy means the user's.
func defaultStateDir() (string, error) {
	exe, err := installedExe()
	if err == nil {
		if dir, err := programDir(); err == nil && strings.EqualFold(filepath.Dir(exe), dir) {
			return serviceStateDir()
		}
	}
	return identity.DefaultStateDir()
}

// ------------------------------------------------------------------ setup

func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

var errNotElevated = errors.New(`this needs administrator rights: open PowerShell or the command prompt with "Run as administrator" and run it there`)

// ownConsole: the console window belongs to this process alone, so it was
// started from Explorer (or by the elevation below) and the window closes
// with it.
func ownConsole() bool {
	var pids [2]uint32
	n, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return n == 1
}

func stdinIsConsole() bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &mode) == nil
}

// startedByDoubleClick: without arguments and with a window of its own, this
// program was opened from Explorer, and whoever did that wants it installed.
func startedByDoubleClick() bool { return len(os.Args) < 2 && ownConsole() }

// winUnattended is given by the installer package (packaging/windows/msi.py),
// which runs this program as the system: nobody sees its window or can answer.
const winUnattended = "--unattended"

// unattended runs do without that word in args and with everything it prints
// in a file that is found next to the program, which every user may read.
func unattended(args []string, do func(args []string) error) (bool, error) {
	i := slices.Index(args, winUnattended)
	if i < 0 {
		return false, nil
	}
	dir, err := programDir()
	if err != nil {
		return true, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return true, err
	}
	f, err := os.Create(filepath.Join(dir, winSetupLog))
	if err != nil {
		return true, err
	}
	os.Stdout, os.Stderr = f, f
	os.Stdin, _ = os.Open(os.DevNull)
	err = do(slices.Delete(slices.Clone(args), i, i+1))
	if err != nil {
		fmt.Fprintf(f, "\ngalactus-node: %v\n", err)
	}
	f.Close()
	if err == nil && args[0] == "uninstall" {
		os.Remove(filepath.Join(dir, winSetupLog))
		os.Remove(dir) // stays while something is left in it
	}
	return true, err
}

func cmdSetup(args []string) error {
	if is, err := unattended(args, setup); is {
		return err
	}
	err := setup(args)
	if !ownConsole() {
		return err
	}
	// Leave the window open until its text has been read.
	if err != nil {
		fmt.Fprintf(os.Stderr, "\ngalactus-node: %v\n", err)
	}
	fmt.Print("\nPress Enter to close this window.")
	bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		os.Exit(1)
	}
	return nil
}

func setup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	nodeURL := fs.String("url", "", "node URL of the control plane, e.g. https://galactus.example.org:8421")
	token := fs.String("token", "", "one-time enrolment token from the control panel (Fleet, Add a node)")
	name := fs.String("name", "", "name of this node (default: the hostname)")
	force := fs.Bool("force", false, "replace an existing enrolment")
	keepPower := fs.Bool("keep-power-settings", false, "do not touch sleep, hibernation and the lid action; the node goes offline whenever this machine sleeps")
	noTray := fs.Bool("no-tray", false, "do not show the node in the notification area")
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
	if !elevated() {
		return setupElevated(args)
	}

	stateDir, err := serviceStateDir()
	if err != nil {
		return err
	}
	if err := makeStateDir(stateDir); err != nil {
		return err
	}
	if err := setupEnrolment(stateDir, *nodeURL, *token, *name, *force); err != nil {
		return err
	}
	e, err := newSvcEnv(stateDir)
	if err != nil {
		return err
	}
	e.keepPower = *keepPower
	if err := serviceInstall(e, apply); err != nil {
		return err
	}
	if !*noTray {
		if err := installTray(e); err != nil {
			e.say("NOT DONE: the tray icon: %v", err)
		}
	}
	return nil
}

// setupElevated runs the same command again as administrator, which makes
// Windows ask the person at the machine.
func setupElevated(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := runElevated(exe, append([]string{"setup"}, args...), windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("%w (asking for them failed: %v)", errNotElevated, err)
	}
	fmt.Println("Setup needs administrator rights and continues in a new window.")
	return nil
}

// runElevated starts a program as administrator, once the person at the
// machine agrees.
func runElevated(exe string, args []string, show int32) error {
	var words []string
	for _, a := range args {
		words = append(words, syscall.EscapeArg(a))
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	params, err := windows.UTF16PtrFromString(strings.Join(words, " "))
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, file, params, nil, show)
}

// setupEnrolment leaves the service's state directory with an identity: the
// one it has, one the user running this enrolled before, or a new one.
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
		adopted, err := adoptEnrolment(stateDir)
		if adopted || err != nil {
			return err
		}
		if !stdinIsConsole() {
			return errors.New("this machine is not enrolled yet: give --url and --token (control panel: Fleet, Add a node)")
		}
		in := bufio.NewReader(os.Stdin)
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

// adoptEnrolment moves an identity this user stored with `enrol` to the
// service: the control panel's command for other systems is `enrol ... &&
// service install`, and it works here too.
func adoptEnrolment(stateDir string) (bool, error) {
	from, err := identity.DefaultStateDir()
	if err != nil {
		return false, nil
	}
	id, err := identity.Load(from)
	if err != nil {
		return false, nil
	}
	// Two helpers with one identity would throw each other off.
	unlock, err := lockState(from)
	if err != nil {
		return false, fmt.Errorf("a galactus-node is running as node %s for this user (%s). Stop it, and if packaging/windows/install.ps1 set it up remove it with uninstall.ps1; or give --url and --token to make the service a node of its own", id.Name, from)
	}
	defer unlock()
	files := []string{"node.key", "node.crt", "ca.crt", configFile, "node.json"} // node.json last: with it the identity is complete
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(from, f))
		if os.IsNotExist(err) && f == configFile {
			continue
		}
		if err != nil {
			return false, err
		}
		if err := os.WriteFile(filepath.Join(stateDir, f), b, 0o600); err != nil {
			return false, err
		}
	}
	for _, f := range files {
		if err := os.Remove(filepath.Join(from, f)); err != nil && !os.IsNotExist(err) {
			return false, fmt.Errorf("moved the enrolment to %s, but a copy remains: %w", stateDir, err)
		}
	}
	fmt.Printf("Moved the enrolment of node %s (%s) from %s to %s.\n", id.NodeID, id.Name, from, stateDir)
	return true, nil
}

// ----------------------------------------------------------- directories

const stateDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// makeStateDir creates the directory for the node's key so that from its
// first moment only administrators and the system can enter it. Every user
// may create directories in ProgramData, so one that is there already is
// trusted only if it belongs to an administrator or the system.
func makeStateDir(dir string) error {
	sd, err := windows.SecurityDescriptorFromString("O:BA" + stateDirSDDL)
	if err != nil {
		return err
	}
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	err = windows.CreateDirectory(path, &sa)
	if err == nil {
		return nil
	}
	if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return fmt.Errorf("cannot create %s: %w", dir, err)
	}
	if fi, err := os.Lstat(dir); err != nil {
		return err
	} else if !fi.IsDir() {
		return fmt.Errorf("%s exists and is not a plain directory; remove it and run setup again", dir)
	}
	have, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("cannot tell who owns %s: %w", dir, err)
	}
	owner, _, err := have.Owner()
	if err != nil {
		return err
	}
	if !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) && !owner.IsWellKnown(windows.WinLocalSystemSid) {
		return fmt.Errorf("%s exists but was not created by an administrator (its owner is %s); check what it is, remove it and run setup again", dir, owner)
	}
	return nil
}

// letServiceIn gives the service's account the state directory, next to the
// administrators and the system, and nobody else.
func letServiceIn(dir, account string) error {
	sddl := stateDirSDDL
	if !strings.EqualFold(account, "LocalSystem") {
		if rest, ok := strings.CutPrefix(account, `.\`); ok {
			host, err := os.Hostname()
			if err != nil {
				return err
			}
			account = host + `\` + rest
		}
		sid, _, _, err := windows.LookupSID("", account)
		if err != nil {
			return fmt.Errorf("cannot look up the account %s: %w", account, err)
		}
		sddl += "(A;OICI;FA;;;" + sid.String() + ")"
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	err = windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	if err != nil {
		return fmt.Errorf("cannot give %s access to %s: %w", account, dir, err)
	}
	return nil
}

// ---------------------------------------------------------------- service

// openService returns nil without an error when the service does not exist.
func openService() (*mgr.Mgr, *mgr.Service, error) {
	m, err := mgr.Connect()
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return nil, nil, errNotElevated
	}
	if err != nil {
		return nil, nil, fmt.Errorf("cannot reach the Windows service manager: %w", err)
	}
	s, err := m.OpenService(winServiceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return m, nil, nil
	}
	if err != nil {
		m.Disconnect()
		return nil, nil, fmt.Errorf("cannot open the service %s: %w", winServiceName, err)
	}
	return m, s, nil
}

func platformSupported() error { return nil }

func platformPreflight(e *svcEnv) error {
	if !elevated() {
		return errNotElevated
	}
	return nil
}

func platformActive(e *svcEnv) bool {
	m, s, err := openService()
	if err != nil {
		return false
	}
	defer m.Disconnect()
	if s == nil {
		return false
	}
	defer s.Close()
	st, err := s.Query()
	return err == nil && st.State != svc.Stopped
}

func stopService(s *mgr.Service) error {
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State != svc.Stopped && st.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return fmt.Errorf("cannot stop the service %s: %w", winServiceName, err)
		}
	}
	for end := time.Now().Add(winStopTimeout + 15*time.Second); ; time.Sleep(200 * time.Millisecond) {
		if st, err = s.Query(); err != nil {
			return err
		}
		if st.State == svc.Stopped {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("the service %s does not stop", winServiceName)
		}
	}
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// setAside renames an executable that may still be running, which Windows
// allows although it can be neither replaced nor deleted, and has it deleted
// at once or, if that fails, at the next boot.
func setAside(exe string) error {
	old := fmt.Sprintf("%s.old-%d", strings.TrimSuffix(exe, ".exe"), time.Now().UnixNano())
	if err := os.Rename(exe, old); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	removeOld(strings.TrimSuffix(exe, ".exe")+".old-*", 3*time.Second)
	return nil
}

// removeOld deletes programs that were renamed to make way, those of earlier
// updates included. A program stays in use for a moment after it ended (virus
// scanners look at it too), so it tries for a while; what is left then is
// deleted at the next boot.
func removeOld(pattern string, patience time.Duration) {
	for end := time.Now().Add(patience); ; time.Sleep(200 * time.Millisecond) {
		var left []string
		olds, _ := filepath.Glob(pattern)
		for _, f := range olds {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				left = append(left, f)
			}
		}
		if len(left) == 0 {
			return
		}
		if time.Now().After(end) {
			for _, f := range left {
				if p, err := windows.UTF16PtrFromString(f); err == nil {
					windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
				}
			}
			return
		}
	}
}

func platformInstall(e *svcEnv) error {
	dir, err := programDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	exe := filepath.Join(dir, winExeName)
	m, s, err := openService()
	if err != nil {
		return err
	}
	defer m.Disconnect()

	// The new program is complete on the disk before the old one stops.
	inPlace := strings.EqualFold(e.exe, exe)
	fresh := exe + ".new"
	if !inPlace {
		if err := copyFile(e.exe, fresh); err != nil {
			os.Remove(fresh)
			return fmt.Errorf("cannot copy the helper to %s: %w", dir, err)
		}
	}
	if s != nil {
		if err := stopService(s); err != nil {
			s.Close()
			return err
		}
	}
	if !inPlace {
		if err := setAside(exe); err != nil {
			return fmt.Errorf("cannot replace %s: %w", exe, err)
		}
		if err := os.Rename(fresh, exe); err != nil {
			return err
		}
	}

	cfg := mgr.Config{
		StartType:        mgr.StartAutomatic,
		ErrorControl:     mgr.ErrorNormal,
		DisplayName:      "Galactus node",
		Description:      "Lends this machine's compute to a Galactus control plane.",
		ServiceStartName: winServiceUser,
	}
	args := []string{"run", "--state-dir", e.stateDir}
	account := winServiceUser
	if s == nil {
		if s, err = m.CreateService(winServiceName, exe, cfg, args...); err != nil {
			return fmt.Errorf("cannot create the service %s: %w", winServiceName, err)
		}
	} else {
		// The account may have been changed on purpose and stays.
		was, err := s.Config()
		if err != nil {
			s.Close()
			return err
		}
		account, cfg.ServiceStartName = was.ServiceStartName, ""
		cfg.ServiceType, cfg.SidType = was.ServiceType, was.SidType
		cfg.BinaryPathName = syscall.EscapeArg(exe)
		for _, a := range args {
			cfg.BinaryPathName += " " + syscall.EscapeArg(a)
		}
		if err := s.UpdateConfig(cfg); err != nil {
			s.Close()
			return fmt.Errorf("cannot change the service %s: %w", winServiceName, err)
		}
	}
	defer s.Close()
	again := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 15 * time.Second}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{again, again, again}, 24*60*60); err != nil {
		return fmt.Errorf("cannot make Windows restart the service when it fails: %w", err)
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("cannot make Windows restart the service when it fails: %w", err)
	}
	if err := letServiceIn(e.stateDir, account); err != nil {
		return err
	}
	e.say("Installed %s as the service %q, which starts at boot and runs as %s.", exe, winServiceName, account)

	if e.keepPower {
		e.say("Left the power settings alone: the node goes offline whenever this machine sleeps.")
	} else {
		problems, err := keepAwake(winPlans{}, filepath.Join(dir, winPowerFile))
		if err != nil {
			problems = append(problems, err.Error())
		}
		if len(problems) == 0 {
			e.say("This machine now stays awake: sleep, hibernation and the lid action are off in every power plan. `service uninstall` restores them.")
		} else {
			e.say("WARNING: this machine may still go to sleep:")
			for _, p := range problems {
				e.say("  - %s", p)
			}
		}
	}

	started := time.Now()
	if err := s.Start(); err != nil {
		return fmt.Errorf("the service is installed but does not start: %w (log: %s)", err, serviceLog(e.stateDir))
	}
	return waitConnected(e, s, started)
}

// waitConnected reports how the first seconds of the service went. A control
// plane that cannot be reached right now is no failed installation.
func waitConnected(e *svcEnv, s *mgr.Service, started time.Time) error {
	last := "it has not reported yet"
	for end := started.Add(30 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == svc.Stopped {
			return fmt.Errorf("the service started and stopped again; see %s", serviceLog(e.stateDir))
		}
		now, err := readStatus(e.stateDir)
		if err != nil || now.Updated.Before(started) {
			continue
		}
		if now.Connected {
			e.say("The service is running and connected to the control plane.")
			return nil
		}
		last = now.LastError
	}
	e.say("The service is running but not connected yet (%s). It keeps trying; `galactus-node status` and %s show how it goes.", last, serviceLog(e.stateDir))
	return nil
}

func platformUninstall(e *svcEnv) error {
	if !elevated() {
		return errNotElevated
	}
	dir, err := programDir()
	if err != nil {
		return err
	}
	m, s, err := openService()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s == nil {
		e.say("The service %s is not installed.", winServiceName)
	} else {
		defer s.Close()
		if err := stopService(s); err != nil {
			return err
		}
		if err := s.Delete(); err != nil {
			return fmt.Errorf("cannot remove the service %s: %w", winServiceName, err)
		}
		e.say("Stopped and removed the service %s.", winServiceName)
	}

	record := filepath.Join(dir, winPowerFile)
	if _, err := os.Stat(record); err == nil {
		problems, err := restorePower(winPlans{}, record)
		if err != nil {
			problems = append(problems, err.Error())
		}
		if len(problems) == 0 {
			e.say("Restored the power settings from before the installation.")
		} else {
			e.say("WARNING: not every power setting could be restored (the earlier values are in %s):", record)
			for _, p := range problems {
				e.say("  - %s", p)
			}
		}
	}
	if err := setAside(filepath.Join(dir, winExeName)); err != nil {
		return err
	}
	os.Remove(dir) // stays while something is left in it
	e.say("Removed the helper from %s.", dir)
	e.say("The enrolment and the workspaces stay in %s; delete that directory if this machine should not come back, and the node in the control panel (Fleet).", e.stateDir)
	return nil
}

// platformStop leaves the service automatic: it is back at the next boot.
func platformStop(e *svcEnv) error { return withService(stopService) }
func platformStart(e *svcEnv) error {
	return withService(func(s *mgr.Service) error { return s.Start() })
}

func withService(do func(*mgr.Service) error) error {
	if !elevated() {
		return errNotElevated
	}
	m, s, err := openService()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s == nil {
		return fmt.Errorf("the service %s is not installed", winServiceName)
	}
	defer s.Close()
	return do(s)
}

func platformStatus(e *svcEnv) svcState {
	st := svcState{what: "Windows service " + winServiceName}
	m, s, err := openService()
	if err != nil {
		return svcState{notes: []string{"unknown: " + err.Error()}}
	}
	defer m.Disconnect()
	if s == nil {
		return st
	}
	defer s.Close()
	st.installed, st.enabled, st.running = true, "unknown", "unknown"
	if c, err := s.Config(); err == nil {
		st.file = "runs as " + c.ServiceStartName
		if words, err := windows.DecomposeCommandLine(c.BinaryPathName); err == nil && len(words) > 0 {
			st.exe = words[0]
		}
		st.enabled = "not by itself"
		if c.StartType == mgr.StartAutomatic {
			st.enabled = "at boot"
		}
	}
	if q, err := s.Query(); err == nil {
		switch q.State {
		case svc.Running:
			st.running = fmt.Sprintf("running (pid %d)", q.ProcessId)
		case svc.Stopped:
			st.running = "stopped"
		default:
			st.running = "changing"
		}
	}
	st.notes = append(st.notes, "log: "+serviceLog(e.stateDir))
	return st
}

// --------------------------------------------------- inside the service

// runAsService runs the helper under the service manager, if that is what
// started this process.
func runAsService(args []string) (bool, error) {
	is, err := svc.IsWindowsService()
	if err != nil || !is {
		return false, nil
	}
	return true, svc.Run(winServiceName, serviceMain(args))
}

type serviceMain []string

func (args serviceMain) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	if stateDir, err := serviceStateDir(); err == nil {
		if l, err := openLogFile(serviceLog(stateDir), 10<<20); err == nil {
			log.SetOutput(l)
		}
		if f, err := os.Create(filepath.Join(stateDir, "logs", "crash.log")); err == nil {
			debug.SetCrashOutput(f, debug.CrashOptions{})
			f.Close()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runHelper(ctx, cancel, args) }()
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.Running, Accepts: accepts}
	for {
		select {
		case err := <-done:
			if err != nil {
				log.Printf("galactus-node: %v", err)
				// A failure, so that Windows starts the service again.
				return true, 1
			}
			return false, 0
		case r := <-requests:
			switch r.Cmd {
			case svc.Interrogate:
				status <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: uint32(winStopTimeout / time.Millisecond)}
				cancel()
			}
		}
	}
}
