package deploy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Where Galactus keeps its files on a target. Everything is root-only.
const (
	remoteBase = "/var/lib/galactus-deploy"
	remoteRun  = "/run/galactus-deploy"
)

// remote is everything the service does on a target. The real implementation
// (sshRemote) drives the system ssh client; tests substitute a fake to walk
// the deployment state machine through its failure branches.
type remote interface {
	// pin makes first contact and returns the host key the server presents.
	pin(ctx context.Context, t core.DeployTarget) (string, error)
	probe(ctx context.Context, t core.DeployTarget) (probeInfo, error)
	exec(ctx context.Context, t core.DeployTarget, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)

	// upload unpacks a tar stream of the source tree and returns its directory.
	upload(ctx context.Context, t core.DeployTarget, projectID, commit string, tar io.Reader, log io.Writer) (string, error)
	// build builds nixosConfigurations.<attr> of the flake in srcDir and
	// returns the store path of the system.
	build(ctx context.Context, t core.DeployTarget, projectID, srcDir, attr string, log io.Writer) (string, error)
	// hook runs a project-declared shell command as root. fresh uses a new
	// connection.
	hook(ctx context.Context, t core.DeployTarget, command string, timeout time.Duration, fresh bool, log io.Writer) error

	// arm schedules the automatic revert to prev on the target.
	arm(ctx context.Context, t core.DeployTarget, deployID, prev string, after time.Duration, log io.Writer) error
	// activate runs switch-to-configuration test of system, detached from
	// the connection. errConn means the outcome is unknown.
	activate(ctx context.Context, t core.DeployTarget, deployID, system string, log io.Writer) error
	// activation reports, over a new connection, what happened.
	activation(ctx context.Context, t core.DeployTarget, deployID string) (activationState, error)
	// commit cancels the revert and makes system the boot default.
	commit(ctx context.Context, t core.DeployTarget, deployID, system string, log io.Writer) error
	// revert runs the armed revert now and waits for it.
	revert(ctx context.Context, t core.DeployTarget, deployID string, log io.Writer) error
	// stop ends what a canceled deployment still runs on the target.
	stop(ctx context.Context, t core.DeployTarget, deployID string, log io.Writer) error
	// cleanup removes source trees other than keepCommit. Best effort.
	cleanup(ctx context.Context, t core.DeployTarget, projectID, keepCommit string)

	backup(ctx context.Context, t core.DeployTarget, spec backupSpec, log io.Writer) (snapshotID string, err error)
	// installBackup delivers what the scheduled job on the target needs.
	// timer is false when the target has no galactus-backup.timer.
	installBackup(ctx context.Context, t core.DeployTarget, spec backupSpec, schedule string, log io.Writer) (timer bool, err error)
	// removeBackup deletes the delivered script and credentials, if any.
	removeBackup(ctx context.Context, t core.DeployTarget, projectID string, log io.Writer) error
	snapshots(ctx context.Context, t core.DeployTarget, creds backupCreds, projectID, targetID string) ([]snapshotInfo, error)
	restore(ctx context.Context, t core.DeployTarget, spec backupSpec, snapshotID string, log io.Writer) error
	backupState(ctx context.Context, t core.DeployTarget, projectID string) (remoteBackupState, error)

	clusterRemote

	// disconnect drops the shared connection to the target.
	disconnect(t core.DeployTarget)
}

type probeInfo struct {
	User        string
	NixOS       bool
	Version     string
	System      string
	Current     string
	Profile     string
	CanActivate bool
}

type activationState struct {
	Current string // running system
	Profile string // boot default
	// Known is false when the target has no record of the deployment (it
	// rebooted, or the revert was never armed).
	Known        bool
	ActivateDone bool
	ActivateExit int
	Reverted     bool // the revert started
	RevertDone   bool
	RevertExit   int
	Committed    bool
	TimerActive  bool
}

type backupCreds struct {
	Repository string
	Password   string
	Env        [][2]string
}

// secrets lists the values that must never reach a log.
func (c backupCreds) secrets() []string {
	s := []string{c.Password}
	for _, kv := range c.Env {
		s = append(s, kv[1])
	}
	return s
}

type backupSpec struct {
	ProjectID  string
	TargetID   string
	TargetName string
	Commit     string
	Reason     string // manual, pre-deploy, pre-restore; scheduled runs say "scheduled"
	State      StateDecl
	Retention  Retention
	Creds      backupCreds
	// AllowMissing tolerates declared directories and databases that do not exist yet
	// (first deploy to a fresh target).
	AllowMissing bool
}

type snapshotInfo struct {
	ID    string
	Time  time.Time
	Size  uint64
	Tags  []string
	Paths []string
}

func (s snapshotInfo) tag(key string) string {
	for _, t := range s.Tags {
		if v, ok := strings.CutPrefix(t, key+"="); ok {
			return v
		}
	}
	return ""
}

type remoteBackupState struct {
	LastSuccess time.Time
	LastError   string
	Timer       bool
}

// errSkipped: the backup had nothing to save (AllowMissing).
var errSkipped = errors.New("nothing to back up yet")

// ------------------------------------------------------------- sshRemote

type sshRemote struct {
	x    *sshExec
	base string // remoteBase, overridden in tests that run scripts locally
	run  string // remoteRun

	cluster clusterDirs
}

func newSSHRemote(x *sshExec) *sshRemote {
	return &sshRemote{x: x, base: remoteBase, run: remoteRun, cluster: clusterDirs{clusterBase, clusterUnits, clusterState}}
}

var (
	storePathRE = regexp.MustCompile(`^/nix/store/[a-z0-9]{32}-[A-Za-z0-9._+?=-]+$`)
	commitRE    = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	snapshotRE  = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
)

// preamble makes the scripts independent of how the login shell set PATH.
const preamble = `export PATH="$PATH:/run/current-system/sw/bin:/run/wrappers/bin"
`

func (r *sshRemote) projectDir(projectID string) (string, error) {
	if !idRE.MatchString(projectID) {
		return "", fmt.Errorf("invalid project id %q", projectID)
	}
	return r.base + "/projects/" + projectID, nil
}

func (r *sshRemote) runDir(deployID string) (string, error) {
	if !idRE.MatchString(deployID) {
		return "", fmt.Errorf("invalid deployment id %q", deployID)
	}
	return r.run + "/" + deployID, nil
}

// script runs a root script and maps a non-zero exit to an error.
func (r *sshRemote) script(ctx context.Context, t core.DeployTarget, what, script string, fresh bool, stdin io.Reader, stdout, stderr io.Writer) error {
	code, err := r.x.run(ctx, sshCall{target: t, script: preamble + markOf(ctx) + script, stdin: stdin, stdout: stdout, stderr: stderr, root: true, fresh: fresh})
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if code != 0 {
		return &exitError{what: what, code: code}
	}
	return nil
}

type exitError struct {
	what string
	code int
}

func (e *exitError) Error() string { return fmt.Sprintf("%s failed (exit %d)", e.what, e.code) }

func exitCode(err error) int {
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	return -1
}

func (r *sshRemote) pin(ctx context.Context, t core.DeployTarget) (string, error) {
	return r.x.pin(ctx, t)
}

func (r *sshRemote) disconnect(t core.DeployTarget) { r.x.closeMaster(t) }

const probeScript = `set -u
echo "user=$(id -un)"
if [ -e /etc/NIXOS ]; then echo nixos=1; fi
echo "version=$(cat /run/current-system/nixos-version 2>/dev/null)"
echo "system=$(cat /run/current-system/system 2>/dev/null)"
echo "current=$(readlink -f /run/current-system 2>/dev/null)"
echo "profile=$(readlink -f /nix/var/nix/profiles/system 2>/dev/null)"
if [ "$(id -u)" = 0 ]; then echo activate=root
elif sudo -n true 2>/dev/null; then echo activate=sudo
fi
echo end=1
`

func keyValues(out []byte) map[string]string {
	m := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			m[k] = v
		}
	}
	return m
}

func (r *sshRemote) probe(ctx context.Context, t core.DeployTarget) (probeInfo, error) {
	var out bytes.Buffer
	code, err := r.x.run(ctx, sshCall{target: t, script: preamble + probeScript, stdout: &out})
	if err != nil {
		return probeInfo{}, err
	}
	m := keyValues(out.Bytes())
	if code != 0 || m["end"] != "1" {
		return probeInfo{}, fmt.Errorf("probe did not complete (exit %d): is bash the login environment of %s?", code, t.User)
	}
	return probeInfo{
		User:        m["user"],
		NixOS:       m["nixos"] == "1",
		Version:     m["version"],
		System:      m["system"],
		Current:     m["current"],
		Profile:     m["profile"],
		CanActivate: m["activate"] != "",
	}, nil
}

func (r *sshRemote) exec(ctx context.Context, t core.DeployTarget, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	line, err := shellJoin(argv)
	if err != nil {
		return -1, err
	}
	// bash reads a script from a pipe one byte at a time, so after this line
	// the rest of stdin is the command's own. The line is parsed by bash,
	// not by whatever login shell the user has.
	return r.x.run(ctx, sshCall{target: t, script: "exec " + line + "\n", stdin: stdin, stdout: stdout, stderr: stderr})
}

func (r *sshRemote) upload(ctx context.Context, t core.DeployTarget, projectID, commit string, tar io.Reader, log io.Writer) (string, error) {
	p, err := r.projectDir(projectID)
	if err != nil {
		return "", err
	}
	if !commitRE.MatchString(commit) {
		return "", fmt.Errorf("invalid commit %q", commit)
	}
	dir := p + "/src/" + commit
	// One compound command: bash parses it completely before running it, so
	// tar gets exactly the bytes that follow the closing brace.
	script := `{
set -eu; umask 077
D=` + shellQuote(dir) + `
rm -rf "$D.tmp"; mkdir -p "$D.tmp"
rc=0; tar -x -f - -C "$D.tmp" --no-same-owner || rc=$?
cat >/dev/null || true
if [ "$rc" != 0 ]; then rm -rf "$D.tmp"; echo "unpacking the source tree failed" >&2; exit "$rc"; fi
rm -rf "$D"; mv "$D.tmp" "$D"
exit 0
}
`
	if err := r.script(ctx, t, "copying the source to the target", script, false, tar, log, log); err != nil {
		return "", err
	}
	return dir, nil
}

func (r *sshRemote) build(ctx context.Context, t core.DeployTarget, projectID, srcDir, attr string, log io.Writer) (string, error) {
	p, err := r.projectDir(projectID)
	if err != nil {
		return "", err
	}
	if !flakeAttrRE.MatchString(attr) {
		return "", fmt.Errorf("invalid flake attribute %q", attr)
	}
	// _NIXOS_REBUILD_REEXEC: build with the installed nixos-rebuild instead
	// of first building the one from the new flake. The out link in build/
	// keeps the closure alive until it becomes a profile generation.
	script := `set -eu
B=` + shellQuote(p+"/build") + `
SRC=` + shellQuote(srcDir) + `
ATTR=` + shellQuote(attr) + `
mkdir -p "$B"; cd "$B"; rm -f result
if command -v nixos-rebuild >/dev/null 2>&1; then
  echo "+ nixos-rebuild build --flake path:$SRC#$ATTR" >&2
  _NIXOS_REBUILD_REEXEC=1 nixos-rebuild build --flake "path:$SRC#$ATTR" >&2
else
  echo "+ nix build path:$SRC#nixosConfigurations.\"$ATTR\".config.system.build.toplevel" >&2
  nix --extra-experimental-features 'nix-command flakes' build --out-link result \
    "path:$SRC#nixosConfigurations.\"$ATTR\".config.system.build.toplevel" >&2
fi
out=$(readlink -f result)
if [ ! -x "$out/bin/switch-to-configuration" ]; then
  echo "the built system $out has no bin/switch-to-configuration (is system.switch.enable off?)" >&2
  exit 1
fi
echo "GALACTUS_SYSTEM=$out"
`
	var out bytes.Buffer
	if err := r.script(ctx, t, "building the system", script, false, nil, &out, log); err != nil {
		return "", err
	}
	sys := keyValues(out.Bytes())["GALACTUS_SYSTEM"]
	if !storePathRE.MatchString(sys) {
		return "", fmt.Errorf("the build did not report a system store path (got %q)", sys)
	}
	return sys, nil
}

func (r *sshRemote) hook(ctx context.Context, t core.DeployTarget, command string, timeout time.Duration, fresh bool, log io.Writer) error {
	secs := int(timeout / time.Second)
	if secs < 1 {
		secs = 1
	}
	// The remote timeout ends the command even when the connection is gone.
	script := "exec timeout --signal=TERM --kill-after=10 " + strconv.Itoa(secs) + " bash -c " + shellQuote(command) + "\n"
	cctx, cancel := context.WithTimeout(ctx, timeout+30*time.Second)
	defer cancel()
	err := r.script(cctx, t, "command", script, fresh, nil, log, log)
	if exitCode(err) == 124 {
		return fmt.Errorf("command timed out after %d seconds", secs)
	}
	return err
}

func heredoc(content string) (delim string) {
	for {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			panic(err)
		}
		delim = "GALACTUS_EOF_" + hex.EncodeToString(b[:])
		if !strings.Contains(content, delim) {
			return delim
		}
	}
}

// writeFile is a script fragment that writes content to path, verbatim.
func writeFile(path, content, mode string) string {
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	d := heredoc(content)
	q := shellQuote(path)
	return "cat > " + q + ".tmp <<'" + d + "'\n" + content + d + "\nchmod " + mode + " " + q + ".tmp\nmv " + q + ".tmp " + q + "\n"
}

func (r *sshRemote) arm(ctx context.Context, t core.DeployTarget, deployID, prev string, after time.Duration, log io.Writer) error {
	dir, err := r.runDir(deployID)
	if err != nil {
		return err
	}
	if !storePathRE.MatchString(prev) {
		return fmt.Errorf("previous system %q is not a store path", prev)
	}
	secs := int(after / time.Second)
	if secs < 1 {
		secs = 1
	}
	// The revert script is self-contained: it runs from a systemd timer with
	// no connection to the control plane. The lock directory makes the timer
	// and a revert requested by the control plane mutually exclusive; the
	// committed marker makes a late timer harmless.
	revert := `export PATH="/run/current-system/sw/bin:/run/wrappers/bin:$PATH"
R=` + shellQuote(dir) + `
[ -e "$R/committed" ] && exit 0
mkdir "$R/revert.lock" 2>/dev/null || exit 0
: > "$R/reverted"
timeout 60 systemctl stop ` + shellQuote("galactus-activate-"+deployID+".service") + ` >/dev/null 2>&1
` + shellQuote(prev+"/bin/switch-to-configuration") + ` test > "$R/revert.log" 2>&1
rc=$?
echo "$rc" > "$R/revert.exit.tmp"; mv "$R/revert.exit.tmp" "$R/revert.exit"
exit "$rc"
`
	script := `set -eu; umask 077
R=` + shellQuote(dir) + `
PREV=` + shellQuote(prev) + `
if [ ! -x "$PREV/bin/switch-to-configuration" ]; then
  echo "the running system $PREV has no bin/switch-to-configuration, so it could not be returned to: refusing to activate" >&2
  exit 1
fi
rm -rf "$R"; mkdir -p "$R"
` + writeFile(dir+"/revert.sh", revert, "700") + `
BASH_BIN=$(readlink -f "$(command -v bash)")
systemd-run --quiet --unit=` + shellQuote("galactus-revert-"+deployID) + ` --on-active=` + strconv.Itoa(secs) + ` \
  --timer-property=AccuracySec=1s --description="Galactus: revert deployment unless confirmed" \
  -- "$BASH_BIN" "$R/revert.sh"
echo "revert to $PREV armed: fires in ` + strconv.Itoa(secs) + ` seconds unless the deployment is confirmed" >&2
`
	return r.script(ctx, t, "arming the automatic revert", script, false, nil, log, log)
}

func (r *sshRemote) activate(ctx context.Context, t core.DeployTarget, deployID, system string, log io.Writer) error {
	dir, err := r.runDir(deployID)
	if err != nil {
		return err
	}
	if !storePathRE.MatchString(system) {
		return fmt.Errorf("system %q is not a store path", system)
	}
	// The activation runs in its own systemd unit, as nixos-rebuild does:
	// if it restarts sshd or the network, this connection dies but the
	// activation runs to its end and leaves its exit status behind.
	act := `export PATH="/run/current-system/sw/bin:/run/wrappers/bin:$PATH"
R=` + shellQuote(dir) + `
[ -e "$R/reverted" ] && exit 1
` + shellQuote(system+"/bin/switch-to-configuration") + ` test > "$R/activate.log" 2>&1
rc=$?
echo "$rc" > "$R/activate.exit.tmp"; mv "$R/activate.exit.tmp" "$R/activate.exit"
exit "$rc"
`
	script := `set -u; umask 077
R=` + shellQuote(dir) + `
if [ ! -e "$R/revert.sh" ]; then echo "no revert is armed for this deployment: refusing to activate" >&2; exit 1; fi
` + writeFile(dir+"/activate.sh", act, "700") + `
BASH_BIN=$(readlink -f "$(command -v bash)")
rc=0
systemd-run --quiet --collect --no-ask-password --service-type=exec --wait \
  --unit=` + shellQuote("galactus-activate-"+deployID) + ` -- "$BASH_BIN" "$R/activate.sh" || rc=$?
cat "$R/activate.log" >&2 2>/dev/null || true
exit "$rc"
`
	return r.script(ctx, t, "switch-to-configuration test", script, false, nil, log, log)
}

func (r *sshRemote) activation(ctx context.Context, t core.DeployTarget, deployID string) (activationState, error) {
	dir, err := r.runDir(deployID)
	if err != nil {
		return activationState{}, err
	}
	script := `R=` + shellQuote(dir) + `
echo "current=$(readlink -f /run/current-system)"
echo "profile=$(readlink -f /nix/var/nix/profiles/system)"
[ -d "$R" ] && echo known=1
[ -e "$R/activate.exit" ] && echo "activate_exit=$(cat "$R/activate.exit")"
[ -e "$R/reverted" ] && echo reverted=1
[ -e "$R/revert.exit" ] && echo "revert_exit=$(cat "$R/revert.exit")"
[ -e "$R/committed" ] && echo committed=1
systemctl is-active --quiet ` + shellQuote("galactus-revert-"+deployID+".timer") + ` && echo timer=1
echo end=1
`
	var out bytes.Buffer
	if err := r.script(ctx, t, "checking the activation", script, true, nil, &out, nil); err != nil {
		return activationState{}, err
	}
	m := keyValues(out.Bytes())
	if m["end"] != "1" {
		return activationState{}, fmt.Errorf("%w: incomplete answer", errConn)
	}
	st := activationState{
		Current:     m["current"],
		Profile:     m["profile"],
		Known:       m["known"] == "1",
		Reverted:    m["reverted"] == "1",
		Committed:   m["committed"] == "1",
		TimerActive: m["timer"] == "1",
	}
	if v, ok := m["activate_exit"]; ok {
		st.ActivateDone = true
		st.ActivateExit, _ = strconv.Atoi(strings.TrimSpace(v))
	}
	if v, ok := m["revert_exit"]; ok {
		st.RevertDone = true
		st.RevertExit, _ = strconv.Atoi(strings.TrimSpace(v))
	}
	return st, nil
}

// Exit statuses of the commit script.
const (
	commitAlreadyReverted = 3
	commitNotRunning      = 4
	commitProfileFailed   = 5
)

func (r *sshRemote) commit(ctx context.Context, t core.DeployTarget, deployID, system string, log io.Writer) error {
	dir, err := r.runDir(deployID)
	if err != nil {
		return err
	}
	if !storePathRE.MatchString(system) {
		return fmt.Errorf("system %q is not a store path", system)
	}
	// Order matters. The committed marker and stopping the timer come first:
	// from then on nothing reverts by itself, so the boot default is only
	// changed for a system that stays. If changing it fails, the marker is
	// withdrawn and the caller reverts explicitly.
	script := `set -u
trap '' HUP
R=` + shellQuote(dir) + `
SYS=` + shellQuote(system) + `
TIMER=` + shellQuote("galactus-revert-"+deployID+".timer") + `
if [ -e "$R/reverted" ]; then echo "the automatic revert already ran" >&2; exit 3; fi
: > "$R/committed"
systemctl stop "$TIMER" 2>/dev/null
if [ -e "$R/reverted" ]; then rm -f "$R/committed"; echo "the automatic revert already ran" >&2; exit 3; fi
cur=$(readlink -f /run/current-system)
if [ "$cur" != "$SYS" ]; then rm -f "$R/committed"; echo "the running system is $cur, not $SYS" >&2; exit 4; fi
if nix-env -p /nix/var/nix/profiles/system --set "$SYS" >&2 && "$SYS/bin/switch-to-configuration" boot >&2; then
  echo "$SYS is now the boot default" >&2
  exit 0
fi
rm -f "$R/committed"
echo "making $SYS the boot default failed" >&2
exit 5
`
	return r.script(ctx, t, "confirming the deployment", script, true, nil, log, log)
}

func (r *sshRemote) revert(ctx context.Context, t core.DeployTarget, deployID string, log io.Writer) error {
	dir, err := r.runDir(deployID)
	if err != nil {
		return err
	}
	script := `set -u
R=` + shellQuote(dir) + `
if [ ! -e "$R/revert.sh" ]; then echo "no revert is armed for this deployment on the target" >&2; exit 6; fi
BASH_BIN=$(readlink -f "$(command -v bash)")
systemd-run --quiet --collect --no-ask-password --service-type=exec --wait \
  --unit=` + shellQuote("galactus-revert-now-"+deployID) + ` -- "$BASH_BIN" "$R/revert.sh" >/dev/null 2>&1
i=0
while [ ! -e "$R/revert.exit" ] && [ "$i" -lt 900 ]; do sleep 1; i=$((i+1)); done
systemctl stop ` + shellQuote("galactus-revert-"+deployID+".timer") + ` 2>/dev/null
cat "$R/revert.log" >&2 2>/dev/null
if [ ! -e "$R/revert.exit" ]; then echo "the revert did not finish" >&2; exit 7; fi
exit "$(cat "$R/revert.exit")"
`
	return r.script(ctx, t, "reverting", script, true, nil, log, log)
}

func (r *sshRemote) cleanup(ctx context.Context, t core.DeployTarget, projectID, keepCommit string) {
	p, err := r.projectDir(projectID)
	if err != nil || !commitRE.MatchString(keepCommit) {
		return
	}
	script := `cd ` + shellQuote(p+"/src") + ` 2>/dev/null || exit 0
for d in *; do
  [ "$d" = ` + shellQuote(keepCommit) + ` ] || rm -rf -- "$d"
done
`
	_ = r.script(ctx, t, "cleanup", script, false, nil, nil, nil)
}

// ---------------------------------------------------------------- backups

// credsPreamble exports the repository credentials inside the script, which
// travels over the connection's stdin: they are in no argument list and in
// no file on the target.
func credsPreamble(c backupCreds) string {
	var b strings.Builder
	b.WriteString("export RESTIC_REPOSITORY=" + shellQuote(c.Repository) + "\n")
	b.WriteString("export RESTIC_PASSWORD=" + shellQuote(c.Password) + "\n")
	for _, kv := range c.Env {
		b.WriteString("export " + kv[0] + "=" + shellQuote(kv[1]) + "\n")
	}
	return b.String()
}

func tagValue(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// backupScript is the one implementation of a backup: the control plane
// pipes it to the target for on-demand backups, and installs the same text
// as <project dir>/backup.sh for the scheduled job.
func (r *sshRemote) backupScript(spec backupSpec) (string, error) {
	p, err := r.projectDir(spec.ProjectID)
	if err != nil {
		return "", err
	}
	if !idRE.MatchString(spec.TargetID) || !targetNameRE.MatchString(spec.TargetName) {
		return "", fmt.Errorf("invalid target %q", spec.TargetName)
	}
	if spec.Commit != "" && !commitRE.MatchString(spec.Commit) {
		return "", fmt.Errorf("invalid commit %q", spec.Commit)
	}
	var b strings.Builder
	b.WriteString(`set -euo pipefail
umask 077
export PATH="$PATH:/run/current-system/sw/bin:/run/wrappers/bin"
P=` + shellQuote(p) + `
REASON="${1:-` + tagValue(spec.Reason) + `}"
mkdir -p "$P"
ERR=""
fail() { ERR="$1"; echo "backup failed: $1" >&2; exit 1; }
trap 'rc=$?; rm -rf "$P/dumps"; if [ "$rc" != 0 ]; then printf "%s %s\n" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "${ERR:-backup script failed (exit $rc)}" > "$P/backup.last_error"; fi' EXIT
if [ -z "${RESTIC_REPOSITORY:-}" ]; then
  [ -r "$P/backup.env" ] || fail "no backup credentials on this target"
  set -a; . "$P/backup.env"; set +a
fi
export RESTIC_CACHE_DIR="${RESTIC_CACHE_DIR:-/var/cache/galactus-deploy/restic}"
command -v restic >/dev/null 2>&1 || fail "restic is not installed on the target: import Galactus' deploy-target NixOS module in its configuration"
exec 9>"$P/backup.lock"
flock -w 900 9 || fail "another backup of this project is still running"
if ! restic cat config >/dev/null 2>&1; then
  restic init >&2 || fail "the backup repository cannot be opened or initialised"
fi
rm -rf "$P/dumps"
paths=()
`)
	if len(spec.State.Databases) > 0 {
		b.WriteString("mkdir \"$P/dumps\"\n")
	}
	// Dumps first: the file snapshot then contains a dump that is at least
	// as old as the files, never one taken halfway through.
	for _, db := range spec.State.Databases {
		f := `"$P/dumps/` + db.Name + `.dump"`
		b.WriteString("echo " + shellQuote("dumping database "+db.Name) + " >&2\n")
		if spec.AllowMissing {
			// Before the first deployment the database may not exist.
			b.WriteString("if ! bash -c " + shellQuote(db.Dump) + " > " + f + " || [ ! -s " + f + " ]; then rm -f " + f + "; echo " +
				shellQuote("warning: database "+db.Name+" could not be dumped and is NOT in this backup") + " >&2; fi\n")
			continue
		}
		b.WriteString("bash -c " + shellQuote(db.Dump) + " > " + f + " || fail " + shellQuote("the dump command of database "+db.Name+" failed") + "\n")
		b.WriteString("[ -s " + f + " ] || fail " + shellQuote("the dump command of database "+db.Name+" produced no output") + "\n")
	}
	if len(spec.State.Databases) > 0 {
		b.WriteString("if [ -n \"$(ls -A \"$P/dumps\")\" ]; then paths+=(\"$P/dumps\"); fi\n")
	}
	for _, d := range spec.State.Directories {
		q := shellQuote(d)
		b.WriteString("if [ -d " + q + " ]; then paths+=(" + q + ")\n")
		if spec.AllowMissing {
			b.WriteString("else echo " + shellQuote("declared directory "+d+" does not exist yet: skipped") + " >&2\n")
		} else {
			b.WriteString("else fail " + shellQuote("declared directory "+d+" does not exist on the target") + "\n")
		}
		b.WriteString("fi\n")
	}
	host := shellQuote(spec.TargetName)
	b.WriteString(`if [ "${#paths[@]}" = 0 ]; then echo "GALACTUS_SKIPPED=1"; exit 0; fi
out=$(restic backup --quiet --json --host ` + host + ` --tag galactus --tag ` + shellQuote("project="+spec.ProjectID) +
		` --tag ` + shellQuote("target="+spec.TargetID) + ` --tag ` + shellQuote("commit="+tagValue(spec.Commit)) +
		` --tag "reason=$REASON" -- "${paths[@]}") || fail "restic backup failed"
id=$(printf '%s\n' "$out" | sed -n 's/.*"snapshot_id":"\([0-9a-f]*\)".*/\1/p' | tail -n 1)
[ -n "$id" ] || fail "restic did not report a snapshot"
date +%s > "$P/backup.last_success"
rm -f "$P/backup.last_error"
echo "GALACTUS_SNAPSHOT=$id"
echo "snapshot $id saved ($REASON)" >&2
`)
	ret := spec.Retention
	if ret == (Retention{}) {
		ret = DefaultRetention
	}
	forget := "restic forget --quiet --prune --group-by host --host " + host + " --tag " + shellQuote("project="+spec.ProjectID+",target="+spec.TargetID)
	for _, k := range []struct {
		flag string
		n    int
	}{{"--keep-last", ret.KeepLast}, {"--keep-daily", ret.KeepDaily}, {"--keep-weekly", ret.KeepWeekly}, {"--keep-monthly", ret.KeepMonthly}} {
		if k.n > 0 {
			forget += " " + k.flag + " " + strconv.Itoa(k.n)
		}
	}
	// The snapshot exists; failing to expire old ones is not a failed backup.
	b.WriteString(forget + " >&2 || echo \"warning: applying the retention policy failed\" >&2\n")
	return b.String(), nil
}

func (r *sshRemote) backup(ctx context.Context, t core.DeployTarget, spec backupSpec, log io.Writer) (string, error) {
	body, err := r.backupScript(spec)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := r.script(ctx, t, "backup", credsPreamble(spec.Creds)+body, false, nil, &out, log); err != nil {
		return "", err
	}
	m := keyValues(out.Bytes())
	if m["GALACTUS_SKIPPED"] == "1" {
		return "", errSkipped
	}
	id := m["GALACTUS_SNAPSHOT"]
	if !snapshotRE.MatchString(id) {
		return "", errors.New("the backup reported no snapshot")
	}
	return id, nil
}

var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (r *sshRemote) installBackup(ctx context.Context, t core.DeployTarget, spec backupSpec, schedule string, log io.Writer) (bool, error) {
	p, err := r.projectDir(spec.ProjectID)
	if err != nil {
		return false, err
	}
	spec.Reason = "scheduled"
	spec.AllowMissing = false
	body, err := r.backupScript(spec)
	if err != nil {
		return false, err
	}
	if schedule == "" {
		schedule = "daily"
	}
	if strings.ContainsAny(schedule, "\n\r\x00") {
		return false, errors.New("backup schedule must be one line")
	}
	env := "RESTIC_REPOSITORY=" + shellQuote(spec.Creds.Repository) + "\nRESTIC_PASSWORD=" + shellQuote(spec.Creds.Password) + "\n"
	for _, kv := range spec.Creds.Env {
		env += kv[0] + "=" + shellQuote(kv[1]) + "\n"
	}
	// system.control is systemd's directory for settings made at run time;
	// on NixOS it is the one unit directory under /etc that is not part of
	// the immutable system, and it survives reboots.
	dropin := "/etc/systemd/system.control/galactus-backup.timer.d"
	script := `set -eu; umask 077
P=` + shellQuote(p) + `
mkdir -p "$P"
` + writeFile(p+"/backup.env", env, "600") + writeFile(p+"/backup.sh", body, "700") + `
if ! systemctl cat galactus-backup.timer >/dev/null 2>&1; then
  echo "GALACTUS_TIMER=0"
  exit 0
fi
S=` + shellQuote(schedule) + `
if systemd-analyze calendar "$S" >/dev/null 2>&1; then
  mkdir -p ` + dropin + `
  printf '[Timer]\nOnCalendar=\nOnCalendar=%s\n' "$S" > ` + dropin + `/50-galactus.conf
  chmod 644 ` + dropin + `/50-galactus.conf
  systemctl daemon-reload
else
  echo "warning: backup schedule \"$S\" is not a valid systemd calendar expression; the module's default stays in effect" >&2
fi
systemctl restart galactus-backup.timer >&2
echo "GALACTUS_TIMER=1"
`
	var out bytes.Buffer
	if err := r.script(ctx, t, "installing the scheduled backup", script, false, nil, &out, log); err != nil {
		return false, err
	}
	return keyValues(out.Bytes())["GALACTUS_TIMER"] == "1", nil
}

// removeBackup deletes what installBackup delivered for a project.
func (r *sshRemote) removeBackup(ctx context.Context, t core.DeployTarget, projectID string, log io.Writer) error {
	p, err := r.projectDir(projectID)
	if err != nil {
		return err
	}
	script := `P=` + shellQuote(p) + `
if [ -e "$P/backup.env" ] || [ -e "$P/backup.sh" ]; then
  rm -f "$P/backup.env" "$P/backup.sh" || exit 1
  echo "removed the scheduled backup script and credentials of this project from the target" >&2
fi
`
	return r.script(ctx, t, "removing delivered backup credentials", script, false, nil, log, log)
}

type resticSnapshot struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Tags    []string  `json:"tags"`
	Paths   []string  `json:"paths"`
	Summary *struct {
		TotalBytesProcessed uint64 `json:"total_bytes_processed"`
	} `json:"summary"`
}

func (r *sshRemote) snapshots(ctx context.Context, t core.DeployTarget, creds backupCreds, projectID, targetID string) ([]snapshotInfo, error) {
	if !idRE.MatchString(projectID) || !idRE.MatchString(targetID) {
		return nil, fmt.Errorf("invalid project or target id %q, %q", projectID, targetID)
	}
	// Exit 10: there is no repository yet, which is an empty list, unlike a
	// wrong password or an unreachable store.
	script := credsPreamble(creds) + `export RESTIC_CACHE_DIR="${RESTIC_CACHE_DIR:-/var/cache/galactus-deploy/restic}"
command -v restic >/dev/null 2>&1 || { echo "restic is not installed on the target: import Galactus' deploy-target NixOS module" >&2; exit 127; }
rc=0
restic snapshots --json --tag ` + shellQuote("project="+projectID+",target="+targetID) + ` || rc=$?
if [ "$rc" = 10 ]; then echo '[]'; exit 0; fi
exit "$rc"
`
	var out, errb bytes.Buffer
	if err := r.script(ctx, t, "listing snapshots", script, false, nil, &out, &errb); err != nil {
		if msg := lastLine(errb.String()); errb.Len() > 0 {
			return nil, fmt.Errorf("%w: %s", err, redact(msg, creds.secrets()))
		}
		return nil, err
	}
	var raw []resticSnapshot
	// restic prints the array last; anything before it would be a warning.
	data := out.Bytes()
	if i := bytes.LastIndex(data, []byte("\n[")); i >= 0 {
		data = data[i+1:]
	}
	if err := json.Unmarshal(bytes.TrimSpace(data), &raw); err != nil {
		return nil, fmt.Errorf("unexpected answer from restic snapshots: %v", err)
	}
	list := make([]snapshotInfo, 0, len(raw))
	for _, s := range raw {
		si := snapshotInfo{ID: s.ID, Time: s.Time, Tags: s.Tags, Paths: s.Paths}
		if s.Summary != nil {
			si.Size = s.Summary.TotalBytesProcessed
		}
		list = append(list, si)
	}
	return list, nil
}

func (r *sshRemote) restore(ctx context.Context, t core.DeployTarget, spec backupSpec, snapshotID string, log io.Writer) error {
	p, err := r.projectDir(spec.ProjectID)
	if err != nil {
		return err
	}
	if !snapshotRE.MatchString(snapshotID) {
		return fmt.Errorf("invalid snapshot id %q", snapshotID)
	}
	var b strings.Builder
	b.WriteString(credsPreamble(spec.Creds))
	b.WriteString(`set -euo pipefail
umask 077
export RESTIC_CACHE_DIR="${RESTIC_CACHE_DIR:-/var/cache/galactus-deploy/restic}"
P=` + shellQuote(p) + `
SNAP=` + shellQuote(snapshotID) + `
command -v restic >/dev/null 2>&1 || { echo "restic is not installed on the target" >&2; exit 127; }
`)
	units := ""
	for _, u := range spec.State.Services {
		units += " " + shellQuote(u)
	}
	if units != "" {
		// Whatever happens, the services are started again: a half-restored
		// service that runs can be inspected and restored once more, one
		// that stays down is an outage on top.
		b.WriteString("started=0\nstart_units() { systemctl start" + units + "; }\n")
		b.WriteString("finish() { if [ \"$started\" = 0 ]; then start_units || true; fi; rm -rf \"$P/restore\"; }\ntrap finish EXIT\n")
		b.WriteString("echo " + shellQuote("stopping "+strings.Join(spec.State.Services, " ")) + " >&2\nsystemctl stop" + units + "\n")
	} else {
		b.WriteString("finish() { rm -rf \"$P/restore\"; }\ntrap finish EXIT\n")
	}
	for _, d := range spec.State.Directories {
		q := shellQuote(d)
		b.WriteString("echo " + shellQuote("restoring "+d) + " >&2\nmkdir -p " + q + "\n")
		// --delete: the directory ends up exactly as in the snapshot; files
		// created since would otherwise survive the restore.
		b.WriteString("restic restore \"$SNAP\":" + q + " --target " + q + " --delete >&2\n")
	}
	if len(spec.State.Databases) > 0 {
		b.WriteString("rm -rf \"$P/restore\"; mkdir -p \"$P/restore\"\nrestic restore \"$SNAP:$P/dumps\" --target \"$P/restore\" >&2\n")
		for _, db := range spec.State.Databases {
			b.WriteString("echo " + shellQuote("restoring database "+db.Name) + " >&2\n")
			b.WriteString("bash -c " + shellQuote(db.Restore) + " < \"$P/restore/" + db.Name + ".dump\" >&2\n")
		}
	}
	if units != "" {
		b.WriteString("start_units\nstarted=1\n")
	}
	b.WriteString("echo \"restore of snapshot $SNAP finished\" >&2\n")
	return r.script(ctx, t, "restore", b.String(), false, nil, log, log)
}

func (r *sshRemote) backupState(ctx context.Context, t core.DeployTarget, projectID string) (remoteBackupState, error) {
	p, err := r.projectDir(projectID)
	if err != nil {
		return remoteBackupState{}, err
	}
	script := `P=` + shellQuote(p) + `
[ -s "$P/backup.last_success" ] && echo "success=$(cat "$P/backup.last_success")"
[ -s "$P/backup.last_error" ] && echo "error=$(head -n 1 "$P/backup.last_error")"
systemctl is-active --quiet galactus-backup.timer 2>/dev/null && echo timer=1
echo end=1
`
	var out bytes.Buffer
	if err := r.script(ctx, t, "reading the backup status", script, false, nil, &out, nil); err != nil {
		return remoteBackupState{}, err
	}
	m := keyValues(out.Bytes())
	st := remoteBackupState{LastError: m["error"], Timer: m["timer"] == "1"}
	if n, err := strconv.ParseInt(strings.TrimSpace(m["success"]), 10, 64); err == nil && n > 0 {
		st.LastSuccess = time.Unix(n, 0).UTC()
	}
	return st, nil
}

// redact removes secret values from text that is about to be logged or
// returned.
func redact(s string, secrets []string) string {
	for _, sec := range secrets {
		if len(sec) >= 4 {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return s
}
