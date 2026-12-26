// Package winenv provides the Windows toolchain fallback of R8.2: a workspace
// that carries a scoopfile.json (Scoop's own export format) and optionally a
// .vsconfig (Visual Studio's own component list) gets Scoop, the listed
// buckets and the listed apps before its job starts.
//
// The Scoop half ran on Windows 11 on 2026-12-26 (docs/VERIFIED.md): a machine
// without Scoop got it, an app and a pinned app. vswhere and installed Build
// Tools have not been seen: what is said about them is read in Microsoft's
// documentation. The tests use a fake command runner and a fake file system.
//
// The package is pure logic around an injected command runner, so it compiles
// and is tested on every OS. Paths that only exist on Windows (the Scoop
// root, Program Files) are joined with a backslash by hand; path/filepath
// would use '/' when the tests run on Linux.
//
// # Untrusted input
//
// scoopfile.json and .vsconfig come from the repository the agent edits.
// Every value taken from them is matched against an allowlist pattern before
// anything is started, and is then passed as its own argv element to
// `powershell -File <script>` or to vswhere.exe. No PowerShell or cmd command
// line is ever assembled from those values: with -File PowerShell hands the
// remaining arguments to the script as strings instead of parsing them as
// code, and the allowlist (letters, digits, '.', '_', '-', and '+' in
// versions; https URLs of a narrow shape) contains no character that
// PowerShell or cmd.exe treats specially even if that assumption were wrong.
// Scoop is started through its scoop.ps1 shim and not through scoop.cmd for
// the same reason: a .cmd goes through cmd.exe, whose quoting rules cannot be
// satisfied safely for arbitrary arguments.
//
// # Versions
//
// `scoop export` records the installed version of every app, so an exported
// file always pins. The pin is honoured: an app with a Version is installed
// as `<bucket>/<app>@<version>`. This deliberately differs from `scoop
// import`, which drops the version for apps that come from a bucket and so
// installs whatever the bucket has today. Scoop's caveat applies: when the
// requested version is not the one in the bucket's current manifest, Scoop
// looks it up in its sqlite cache or the bucket's git history if those are
// enabled, and otherwise generates a manifest by substituting the version
// into the current one, which does not work for every app (help text of
// https://github.com/ScoopInstaller/Scoop/blob/master/libexec/scoop-install.ps1).
// An app without a Version gets the bucket's current version.
//
// Scoop keeps one active version per app and the Scoop root is shared by all
// workspaces of the node's user. If an app is installed in another version
// than the pinned one, it is left alone and reported with a Note: replacing
// it would break the other workspace, and Scoop refuses to install a second
// version next to it anyway.
//
// # What is not done
//
// The optional "config" section of an export is ignored (it would change the
// node owner's Scoop configuration). Global installs are refused because they
// need administrator rights. Buckets are not pinned to a commit: the export
// format has no field for it. Apps that are installed but not listed are not
// removed. Scoop is not updated explicitly (`scoop install` updates an
// outdated Scoop on its own).
package winenv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	scoopfileName = "scoopfile.json"
	vsconfigName  = ".vsconfig"

	// installerURL is the documented entry point of Scoop's installer
	// (https://github.com/ScoopInstaller/Install#readme); it redirects to
	// install.ps1 of that repository.
	installerURL = "https://get.scoop.sh"

	// installerPathVar carries the download target into the constant
	// PowerShell download command, so that not even the helper's own cache
	// path is spliced into PowerShell source.
	installerPathVar = "GALACTUS_SCOOP_INSTALLER"

	// VsDevCmdVar is the variable in Ensure's result that holds the path of
	// VsDevCmd.bat when the workspace has a .vsconfig. It is this package's
	// invention, not a Visual Studio convention.
	VsDevCmdVar = "GALACTUS_VSDEVCMD"

	// stepTimeout bounds one tool invocation even when the caller's context
	// has no deadline: a hung download must not hold a job in "preparing"
	// for ever. Installing a large SDK over a slow line fits comfortably.
	stepTimeout = 30 * time.Minute

	maxDeclarationSize = 1 << 20
)

// ErrBuildToolsMissing is wrapped by the error Ensure returns when the
// workspace has a .vsconfig and no Visual Studio installation with the listed
// components exists. The error text carries the command the node's owner has
// to run as administrator.
var ErrBuildToolsMissing = errors.New("visual studio build tools missing")

// Command is one program invocation.
type Command struct {
	Argv []string
	// Env is the full environment (KEY=VALUE); nil inherits the helper's.
	Env []string
	Dir string
	// Stdout and Stderr receive progress output shown to the job's owner.
	Stdout, Stderr io.Writer
}

// Exec runs one program to completion. Tests replace it with a recorder.
type Exec func(ctx context.Context, c Command) error

// Options is the input of Ensure.
type Options struct {
	// Tree is the workspace root, where scoopfile.json and .vsconfig live.
	Tree string
	// CacheDir is a persistent per-node directory owned by the helper. It
	// receives Scoop's download cache and the stamp files.
	CacheDir string
	// Env is the helper's environment (os.Environ() in production). SCOOP,
	// USERPROFILE, PATH, SystemRoot and ProgramFiles(x86) are read from it,
	// ignoring case, and the tools are started with it.
	Env []string
	// Exec starts the tools. Run is the production implementation.
	Exec Exec
	// Stat and ReadFile default to os.Stat and os.ReadFile.
	Stat     func(string) (fs.FileInfo, error)
	ReadFile func(string) ([]byte, error)
	// Note receives human-readable progress lines for the job's owner.
	Note func(string)
	// Output receives what the tools print.
	Output io.Writer
}

// Run is the production Exec. The error of a tool that exits non-zero is an
// *exec.ExitError.
//
// Cancelling the context kills the started process only. On Windows the
// processes PowerShell started in turn survive unless the caller has put the
// helper into a job object; this package does not create one.
func Run(ctx context.Context, c Command) error {
	if len(c.Argv) == 0 {
		return errors.New("winenv: empty command")
	}
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	cmd.Env = c.Env
	cmd.Dir = c.Dir
	cmd.Stdout = c.Stdout
	cmd.Stderr = c.Stderr
	// A grandchild that inherited the output pipes would otherwise keep
	// Wait blocked after the kill.
	cmd.WaitDelay = 10 * time.Second
	return cmd.Run()
}

// Detect reports whether the workspace declares a Windows toolchain, that is
// whether scoopfile.json or .vsconfig exists as a file in tree.
func Detect(tree string) bool {
	for _, name := range []string{scoopfileName, vsconfigName} {
		// tree is a directory of the machine this code runs on, so the
		// native separator is right here, unlike for the Scoop root.
		if fi, err := os.Stat(filepath.Join(tree, name)); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

// Ensure makes the declared toolchain present and returns the variables the
// job has to be started with. With a scoopfile.json these are PATH (the Scoop
// shims directory in front of the PATH found in o.Env, ';'-separated, without
// duplicates), SCOOP and SCOOP_CACHE; with a .vsconfig additionally
// VsDevCmdVar. The caller must replace variables ignoring case: Windows
// usually spells the existing one "Path".
//
// Without either file the result is empty and nothing is started.
//
// Both files are validated completely before the first command runs. When
// everything is already installed no process is started, and a stamp in
// CacheDir keyed by the files' contents reduces a repeat call to reading the
// files and one or two Stat calls.
//
// Calls for the same Scoop root are serialised within the process. Nothing
// protects against a second process working on the same root.
func Ensure(ctx context.Context, o Options) (map[string]string, error) {
	if o.Stat == nil {
		o.Stat = os.Stat
	}
	if o.ReadFile == nil {
		o.ReadFile = os.ReadFile
	}
	if o.Note == nil {
		o.Note = func(string) {}
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("winenv: %w", err)
	}
	if o.Tree == "" {
		return nil, errors.New("winenv: no workspace tree given")
	}

	scoopRaw, haveScoop, err := readDeclaration(o, scoopfileName)
	if err != nil {
		return nil, err
	}
	vsRaw, haveVS, err := readDeclaration(o, vsconfigName)
	if err != nil {
		return nil, err
	}
	if !haveScoop && !haveVS {
		return map[string]string{}, nil
	}

	e := &ensurer{o: o, env: environ(o.Env)}
	if haveScoop {
		if e.file, err = parseScoopfile(scoopRaw); err != nil {
			return nil, err
		}
	}
	if haveVS {
		if e.components, err = parseVSConfig(vsRaw); err != nil {
			return nil, err
		}
	}
	if o.CacheDir == "" {
		return nil, errors.New("winenv: no cache directory given")
	}
	if haveScoop {
		if e.root, err = scoopRoot(e.env); err != nil {
			return nil, err
		}
	}

	unlock, err := lockRoot(ctx, strings.ToLower(e.root))
	if err != nil {
		return nil, fmt.Errorf("winenv: waiting for another job preparing the same Scoop root: %w", err)
	}
	defer unlock()

	stampPath := filepath.Join(o.CacheDir, "winenv", stampKey(e.root, scoopRaw, haveScoop, vsRaw, haveVS)+".json")
	if st, ok := readStamp(stampPath); ok && e.stampHolds(st) {
		if st.VS != "" {
			e.noteVS(st.VS)
		}
		return e.result(st.VS), nil
	}

	if e.o.Exec == nil {
		return nil, errors.New("winenv: no command runner given")
	}
	// Visual Studio first: it is the check that can fail without anything
	// the helper could do about it, and the owner should learn that before
	// minutes of downloads, not after.
	vsPath := ""
	if haveVS {
		if vsPath, err = e.ensureVS(ctx); err != nil {
			return nil, err
		}
	}
	if haveScoop {
		if err := e.ensureScoop(ctx); err != nil {
			return nil, err
		}
	}
	if err := writeStamp(stampPath, stamp{Root: e.root, VS: vsPath}); err != nil {
		// The stamp only saves time; the toolchain is in place.
		o.Note("Could not record the prepared toolchain, the next job will check it again: " + err.Error())
	}
	return e.result(vsPath), nil
}

type ensurer struct {
	o          Options
	env        environ
	file       *scoopfile
	components []string
	// root is the Scoop root, empty when the workspace has no scoopfile.
	root string
	// powershell is found on first use: the common case starts nothing and
	// should not pay for the lookup.
	powershell string
}

// readDeclaration reads one of the two files from the workspace root. A
// missing file is not an error.
func readDeclaration(o Options, name string) (data []byte, present bool, err error) {
	data, err = o.ReadFile(filepath.Join(o.Tree, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("winenv: reading %s: %w", name, err)
	}
	if len(data) > maxDeclarationSize {
		return nil, false, fmt.Errorf("winenv: %s is larger than %d bytes", name, maxDeclarationSize)
	}
	return data, true, nil
}

// scoopRoot follows Scoop's own rule: $env:SCOOP, else %USERPROFILE%\scoop
// (https://github.com/ScoopInstaller/Install/blob/master/install.ps1 and
// lib/core.ps1 of Scoop). Scoop also honours a root_path in its config file;
// that is not read here, an owner with a moved root has to set SCOOP for the
// node helper.
func scoopRoot(env environ) (string, error) {
	if v := strings.TrimSpace(env.get("SCOOP")); v != "" {
		return trimSeparators(v), nil
	}
	if v := strings.TrimSpace(env.get("USERPROFILE")); v != "" {
		return winJoin(v, "scoop"), nil
	}
	return "", errors.New("winenv: cannot locate Scoop: neither SCOOP nor USERPROFILE is set in the helper's environment")
}

func (e *ensurer) scoopShim() string  { return winJoin(e.root, "shims", "scoop.ps1") }
func (e *ensurer) scoopCache() string { return winJoin(e.o.CacheDir, "scoop-cache") }

func (e *ensurer) exists(path string) bool {
	_, err := e.o.Stat(path)
	return err == nil
}

// result builds the variables for the job. PATH is only returned when Scoop
// is involved; a workspace with just a .vsconfig keeps its PATH.
func (e *ensurer) result(vsPath string) map[string]string {
	out := map[string]string{}
	if e.root != "" {
		out["PATH"] = mergePath(winJoin(e.root, "shims"), e.env.get("PATH"))
		out["SCOOP"] = e.root
		out["SCOOP_CACHE"] = e.scoopCache()
	}
	if vsPath != "" {
		out[VsDevCmdVar] = vsDevCmd(vsPath)
	}
	return out
}

// toolEnv is the environment the tools are started with: the helper's, with
// the Scoop variables forced so that installer and scoop agree with this
// package about the root and put downloads into the helper's cache.
func (e *ensurer) toolEnv(extra map[string]string) []string {
	set := e.result("")
	for k, v := range extra {
		set[k] = v
	}
	return e.env.with(set)
}

func (e *ensurer) run(ctx context.Context, step string, c Command) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("winenv: %s: %w", step, err)
	}
	stepCtx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	if err := e.o.Exec(stepCtx, c); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("winenv: %s: %w (%v)", step, ctxErr, err)
		}
		if stepCtx.Err() != nil {
			return fmt.Errorf("winenv: %s: gave up after %s: %w", step, stepTimeout, err)
		}
		return fmt.Errorf("winenv: %s: %w", step, err)
	}
	return nil
}

// findPowerShell prefers Windows PowerShell 5.1 at its fixed location: it is
// part of every supported Windows, and Scoop's installer targets it.
func (e *ensurer) findPowerShell() (string, error) {
	if e.powershell != "" {
		return e.powershell, nil
	}
	var candidates []string
	if sysRoot := e.env.get("SystemRoot"); sysRoot != "" {
		candidates = append(candidates, winJoin(sysRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"))
	}
	for _, exe := range []string{"powershell.exe", "pwsh.exe"} {
		for _, dir := range splitPath(e.env.get("PATH")) {
			candidates = append(candidates, winJoin(dir, exe))
		}
	}
	for _, c := range candidates {
		if e.exists(c) {
			e.powershell = c
			return c, nil
		}
	}
	return "", errors.New("winenv: PowerShell not found (looked for %SystemRoot%\\System32\\WindowsPowerShell\\v1.0\\powershell.exe and for powershell.exe and pwsh.exe on PATH); Scoop cannot be installed or run without it")
}

// psFile builds a PowerShell invocation that runs a script file with literal
// arguments. -ExecutionPolicy Bypass applies to this process only and is
// what Scoop's installer asks for on machines with the default Restricted
// policy; -NonInteractive turns a prompt into an error instead of a hang.
func psFile(powershell, script string, args ...string) []string {
	argv := []string{powershell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script}
	return append(argv, args...)
}

func (e *ensurer) scoop(ctx context.Context, step string, args ...string) error {
	ps, err := e.findPowerShell()
	if err != nil {
		return err
	}
	return e.run(ctx, step, Command{
		Argv:   psFile(ps, e.scoopShim(), args...),
		Env:    e.toolEnv(nil),
		Stdout: e.o.Output,
		Stderr: e.o.Output,
	})
}

func (e *ensurer) ensureScoop(ctx context.Context) error {
	if !e.exists(e.scoopShim()) {
		if err := e.installScoop(ctx); err != nil {
			return err
		}
	}

	var missingBuckets []bucket
	for _, b := range e.file.buckets {
		if !e.exists(winJoin(e.root, "buckets", b.name)) {
			missingBuckets = append(missingBuckets, b)
		}
	}
	var missingApps []app
	for _, a := range e.file.apps {
		if !e.appPresent(a, true) {
			missingApps = append(missingApps, a)
		}
	}

	// The installer unpacks the main bucket from an archive when there is no
	// git. An older version of an app is found in the bucket's history only,
	// so a pin needs git and a bucket cloned with it. Without them Scoop makes
	// a manifest up from the current one and downloads it for every processor
	// to learn its checksums, which failed for the first app it was tried with.
	pinned := slices.ContainsFunc(missingApps, func(a app) bool { return a.version != "" && !strings.EqualFold(a.name, "git") })
	noHistory := pinned && !e.exists(winJoin(e.root, "buckets", "main", ".git"))
	needsGit := (len(missingBuckets) > 0 || noHistory) && !e.gitPresent()
	if (needsGit || len(missingApps) > 0) && e.serviceAccount() && !e.exists(winJoin(e.root, "apps", "lessmsi", "current")) {
		// Windows Installer refuses the account of a service (error 1601), and
		// with it fails every app that comes as an .msi, 7-Zip and so git
		// among them. lessmsi unpacks those itself.
		if err := e.installApp(ctx, app{name: "lessmsi", source: "main"}, "to unpack .msi files, for which Windows does not let a service use its installer"); err != nil {
			return err
		}
		if err := e.scoop(ctx, "telling Scoop to use lessmsi", "config", "use_lessmsi", "true"); err != nil {
			return err
		}
	}
	if needsGit {
		// `scoop bucket add` clones with git and refuses without it ("Git
		// is required for buckets. Run 'scoop install git' and try again.",
		// lib/buckets.ps1). If the project lists git itself, that entry
		// decides the version.
		git := app{name: "git", source: "main"}
		for i, a := range missingApps {
			if strings.EqualFold(a.name, "git") {
				git = a
				missingApps = append(missingApps[:i:i], missingApps[i+1:]...)
				break
			}
		}
		if err := e.installApp(ctx, git, "git is needed for buckets and pinned versions"); err != nil {
			return err
		}
	}
	if noHistory {
		// Replaces a main bucket from an archive with a clone.
		e.o.Note("Fetching the history of Scoop's main bucket, to find pinned versions in it. This is done once.")
		if err := e.scoop(ctx, "updating Scoop", "update"); err != nil {
			return err
		}
	}

	for _, b := range missingBuckets {
		e.o.Note(fmt.Sprintf("Adding Scoop bucket %s.", b.name))
		args := []string{"bucket", "add", b.name}
		if b.source != "" {
			args = append(args, b.source)
		}
		step := "adding Scoop bucket " + b.name
		if err := e.scoop(ctx, step, args...); err != nil {
			return err
		}
		if !e.exists(winJoin(e.root, "buckets", b.name)) {
			return fmt.Errorf("winenv: %s: scoop reported no error but %s does not exist", step, winJoin(e.root, "buckets", b.name))
		}
	}

	for _, a := range missingApps {
		if err := e.installApp(ctx, a, ""); err != nil {
			return err
		}
	}
	return nil
}

func (e *ensurer) installApp(ctx context.Context, a app, reason string) error {
	note := fmt.Sprintf("Installing %s with Scoop", a.describe())
	if reason != "" {
		note += " (" + reason + ")"
	}
	e.o.Note(note + ".")
	step := "installing " + a.describe()
	if err := e.scoop(ctx, step, a.installArgs()...); err != nil {
		return err
	}
	// scoop-install.ps1 ends with `exit 0` even when an app failed to
	// install, so the exit status alone proves nothing.
	if !e.appPresent(a, false) {
		return fmt.Errorf("winenv: %s: scoop reported no error but the app is not in %s; see the tool output", step, winJoin(e.root, "apps", a.name))
	}
	return nil
}

// appPresent checks Scoop's layout <root>\apps\<name>\<version> with the
// junction <root>\apps\<name>\current pointing at the active version
// (lib/core.ps1: versiondir, currentdir). With Scoop's no_junction setting
// there is no "current"; an unpinned app is then installed again by Scoop,
// which answers "already installed" and changes nothing.
func (e *ensurer) appPresent(a app, note bool) bool {
	dir := winJoin(e.root, "apps", a.name)
	if a.version != "" && e.exists(winJoin(dir, a.version)) {
		return true
	}
	if !e.exists(winJoin(dir, "current")) {
		return false
	}
	if a.version != "" && note {
		e.o.Note(fmt.Sprintf("%s is installed in another version than the pinned %s; leaving it as it is, because the Scoop installation is shared with other workspaces.", a.name, a.version))
	}
	return true
}

// serviceAccount: the helper runs as a service (`galactus-node setup`) and not
// as a person. The profiles of such accounts are kept in one place.
func (e *ensurer) serviceAccount() bool {
	return strings.Contains(strings.ToLower(e.env.get("USERPROFILE")), `\serviceprofiles\`)
}

func (e *ensurer) gitPresent() bool {
	if e.exists(winJoin(e.root, "shims", "git.exe")) || e.exists(winJoin(e.root, "apps", "git", "current")) {
		return true
	}
	for _, dir := range splitPath(e.env.get("PATH")) {
		if e.exists(winJoin(dir, "git.exe")) || e.exists(winJoin(dir, "git.cmd")) {
			return true
		}
	}
	return false
}

// installScoop runs Scoop's documented installer for the current user
// (https://github.com/ScoopInstaller/Install#readme). -RunAsAdmin is not
// passed: the helper is not an administrator, and the installer refuses to
// run elevated without that switch, which is the behaviour wanted here.
// The installer reads $env:SCOOP for the root and needs no git (it falls
// back to zip archives), so no parameters are needed.
func (e *ensurer) installScoop(ctx context.Context) error {
	ps, err := e.findPowerShell()
	if err != nil {
		return err
	}
	e.o.Note(fmt.Sprintf("Scoop is not installed on this node. Installing it for the current user into %s with the official installer from %s (no administrator rights involved).", e.root, installerURL))

	if err := os.MkdirAll(filepath.Join(e.o.CacheDir, "winenv"), 0o755); err != nil {
		return fmt.Errorf("winenv: preparing the cache directory: %w", err)
	}
	script := winJoin(e.o.CacheDir, "winenv", "install-scoop.ps1")
	defer os.Remove(filepath.Join(e.o.CacheDir, "winenv", "install-scoop.ps1"))

	// A constant command: the only variable part, the target path, arrives
	// through the environment. Tls12 is forced because Windows PowerShell
	// 5.1 on older systems still defaults to TLS 1.0.
	download := "$ErrorActionPreference = 'Stop'; $ProgressPreference = 'SilentlyContinue'; " +
		"[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12; " +
		"Invoke-WebRequest -UseBasicParsing -Uri '" + installerURL + "' -OutFile $env:" + installerPathVar
	err = e.run(ctx, "downloading the Scoop installer from "+installerURL, Command{
		Argv:   []string{ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", download},
		Env:    e.toolEnv(map[string]string{installerPathVar: script}),
		Stdout: e.o.Output,
		Stderr: e.o.Output,
	})
	if err != nil {
		return err
	}
	err = e.run(ctx, "installing Scoop", Command{
		Argv:   psFile(ps, script),
		Env:    e.toolEnv(nil),
		Stdout: e.o.Output,
		Stderr: e.o.Output,
	})
	if err != nil {
		return err
	}
	if !e.exists(e.scoopShim()) {
		return fmt.Errorf("winenv: installing Scoop: the installer reported no error but %s does not exist; see the tool output", e.scoopShim())
	}
	return nil
}

// stamp records a successful Ensure. Its file name is the key.
type stamp struct {
	Root string `json:"root"`
	VS   string `json:"vs,omitempty"`
}

// stampKey covers everything the outcome depends on. Lengths and presence
// flags are hashed too, so that no two different pairs of files produce the
// same input.
func stampKey(root string, scoopRaw []byte, haveScoop bool, vsRaw []byte, haveVS bool) string {
	h := sha256.New()
	fmt.Fprintf(h, "winenv stamp v1\n%d:%s\n", len(root), strings.ToLower(root))
	fmt.Fprintf(h, "%t:%d:", haveScoop, len(scoopRaw))
	h.Write(scoopRaw)
	fmt.Fprintf(h, "\n%t:%d:", haveVS, len(vsRaw))
	h.Write(vsRaw)
	return hex.EncodeToString(h.Sum(nil))
}

func readStamp(path string) (stamp, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return stamp{}, false
	}
	var st stamp
	if json.Unmarshal(data, &st) != nil {
		return stamp{}, false
	}
	return st, true
}

// stampHolds is the whole cost of a repeat job. It notices a removed Scoop
// root or Visual Studio, not a single app the owner uninstalled by hand;
// deleting CacheDir\winenv forces a full check.
func (e *ensurer) stampHolds(st stamp) bool {
	if !strings.EqualFold(st.Root, e.root) {
		return false
	}
	if e.root != "" && !e.exists(e.scoopShim()) {
		return false
	}
	if (st.VS != "") != (e.components != nil) {
		return false
	}
	return st.VS == "" || e.exists(vsDevCmd(st.VS))
}

func writeStamp(path string, st stamp) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Written under another name first: a crash must not leave a truncated
	// stamp. (A truncated one would be ignored, not trusted, but there is
	// no reason to leave one.)
	tmp, err := os.CreateTemp(filepath.Dir(path), "stamp-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

var (
	rootLocksMu sync.Mutex
	rootLocks   = map[string]chan struct{}{}
)

// lockRoot serialises Ensure per Scoop root: two scoop processes installing
// into one root at the same time corrupt each other's work. A channel is
// used instead of a sync.Mutex so that a waiting job can still be cancelled.
func lockRoot(ctx context.Context, key string) (unlock func(), err error) {
	rootLocksMu.Lock()
	ch, ok := rootLocks[key]
	if !ok {
		ch = make(chan struct{}, 1)
		rootLocks[key] = ch
	}
	rootLocksMu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// environ is a KEY=VALUE list with Windows semantics: names compare without
// regard to case.
type environ []string

func (e environ) get(key string) string {
	for _, kv := range e {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// with returns a copy in which the given variables replace every spelling of
// the same name.
func (e environ) with(set map[string]string) []string {
	out := make([]string, 0, len(e)+len(set))
	for _, kv := range e {
		k, _, _ := strings.Cut(kv, "=")
		replaced := false
		for name := range set {
			if strings.EqualFold(k, name) {
				replaced = true
				break
			}
		}
		if !replaced {
			out = append(out, kv)
		}
	}
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	// Map order would make the environment differ from run to run.
	slices.Sort(names)
	for _, name := range names {
		out = append(out, name+"="+set[name])
	}
	return out
}

func trimSeparators(s string) string {
	// A bare drive root ("C:\") keeps its separator: "C:" means the current
	// directory of that drive.
	for len(s) > 3 && (strings.HasSuffix(s, `\`) || strings.HasSuffix(s, "/")) {
		s = s[:len(s)-1]
	}
	return s
}

// winJoin joins path elements with a backslash on every OS.
func winJoin(elem ...string) string {
	out := ""
	for _, el := range elem {
		if el == "" {
			continue
		}
		if out == "" {
			out = el
			continue
		}
		out = strings.TrimRight(out, `\/`) + `\` + strings.TrimLeft(el, `\/`)
	}
	return out
}

func splitPath(path string) []string {
	var out []string
	for _, p := range strings.Split(path, ";") {
		// Quotes around an entry are dropped. An entry that contains a
		// semicolon inside quotes is not supported and falls apart here.
		p = strings.Trim(strings.TrimSpace(p), `"`)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// mergePath puts first in front of the existing PATH and drops repeated
// entries, comparing as Windows does: without case and without a trailing
// separator.
func mergePath(first, existing string) string {
	seen := map[string]bool{}
	var out []string
	for _, p := range append([]string{first}, splitPath(existing)...) {
		key := strings.ToLower(trimSeparators(strings.ReplaceAll(p, "/", `\`)))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return strings.Join(out, ";")
}
