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
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Where Galactus keeps its files on a machine. Everything is root-only.
const remoteBase = "/var/lib/galactus-deploy"

// remote is everything the service does on a machine. The real implementation
// (sshRemote) drives the system ssh client; tests substitute a fake to walk
// deployments through their failure branches.
type remote interface {
	// pin makes first contact and returns the host key the server presents.
	pin(ctx context.Context, t clusterMachine) (string, error)
	// upload unpacks a tar stream of the source tree and returns its directory.
	upload(ctx context.Context, t clusterMachine, projectID, commit string, tar io.Reader, log io.Writer) (string, error)
	// stop ends what a canceled deployment still runs on the machine.
	stop(ctx context.Context, t clusterMachine, deployID string, log io.Writer) error
	// cleanup removes source trees other than keepCommit. Best effort.
	cleanup(ctx context.Context, t clusterMachine, projectID, keepCommit string)

	backup(ctx context.Context, t clusterMachine, spec backupSpec, log io.Writer) (snapshotID string, size uint64, err error)
	// installBackup delivers what the scheduled job on the machine needs.
	// timer is false when the machine has no galactus-backup.timer.
	installBackup(ctx context.Context, t clusterMachine, spec backupSpec, schedule string, log io.Writer) (timer bool, err error)
	// removeBackup deletes the delivered script and credentials, if any.
	removeBackup(ctx context.Context, t clusterMachine, serviceID string, log io.Writer) error
	snapshots(ctx context.Context, t clusterMachine, creds backupCreds, serviceID, clusterID string) ([]snapshotInfo, error)
	restore(ctx context.Context, t clusterMachine, spec backupSpec, snapshotID, unit string, step func(string), log io.Writer) error
	backupState(ctx context.Context, t clusterMachine, serviceID string) (remoteBackupState, error)
	// openRepository tries it without changing anything: false when there is
	// none yet.
	openRepository(ctx context.Context, t clusterMachine, creds backupCreds) (exists bool, err error)

	clusterRemote

	// disconnect drops the shared connection to the machine.
	disconnect(t clusterMachine)
	// dial opens a TCP connection from the machine to addr.
	dial(ctx context.Context, t clusterMachine, addr string) (net.Conn, error)
	// close ends what dial keeps open.
	close()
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

// backupSpec describes the data of one service. Its snapshots carry the IDs of
// the service and the cluster, so they are found again after a move and after
// the cluster got another name.
type backupSpec struct {
	ServiceID string
	ClusterID string
	MachineID string // where the data is
	Commit    string
	Reason    string // manual, pre-deploy, pre-restore; scheduled runs say "scheduled"
	Dir       string
	Creds     backupCreds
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
	Warning     string // the backup is there, but old ones pile up
	Timer       bool
}

// ------------------------------------------------------------- sshRemote

type sshRemote struct {
	x    *sshExec
	base string // remoteBase, overridden in tests that run scripts locally
	tun  tunnels

	cluster clusterDirs
	// agents are the failover agents, by system (guard.go).
	agents map[string]agentProgram

	// certsOn has the certificate files each machine is known to have.
	certsMu sync.Mutex
	certsOn map[string]map[string]bool
}

func newSSHRemote(x *sshExec) *sshRemote {
	return &sshRemote{x: x, base: remoteBase, cluster: clusterDirs{clusterBase, clusterUnits, clusterState, clusterUpdate, clusterFlake, "/run"}}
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

// script runs a script and maps a non-zero exit to an error.
func (r *sshRemote) script(ctx context.Context, t clusterMachine, what, script string, fresh bool, stdin io.Reader, stdout, stderr io.Writer) error {
	code, err := r.x.run(ctx, sshCall{target: t, script: preamble + markOf(ctx) + script, stdin: stdin, stdout: stdout, stderr: stderr, fresh: fresh})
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

func (r *sshRemote) pin(ctx context.Context, t clusterMachine) (string, error) {
	return r.x.pin(ctx, t)
}

func (r *sshRemote) disconnect(t clusterMachine) {
	r.x.closeMaster(t)
	r.tun.drop(t.ID, nil)
}

func (r *sshRemote) dial(ctx context.Context, t clusterMachine, addr string) (net.Conn, error) {
	return r.tun.dial(ctx, t, r.x.keyPath(t.KeyID), addr)
}

func (r *sshRemote) close() { r.tun.closeAll() }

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

func (r *sshRemote) upload(ctx context.Context, t clusterMachine, projectID, commit string, tar io.Reader, log io.Writer) (string, error) {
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
	if err := r.script(ctx, t, "copying the source to the machine", script, false, tar, log, log); err != nil {
		return "", err
	}
	return dir, nil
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

func (r *sshRemote) cleanup(ctx context.Context, t clusterMachine, projectID, keepCommit string) {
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
// no file on the machine.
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

// keepSnapshots is what remains of a service's backups after each one: the
// latest five whatever their age (pre-deploy backups of a busy day), then a
// week of dailies, a month of weeklies and half a year of monthlies.
const keepSnapshots = "--keep-last 5 --keep-daily 7 --keep-weekly 4 --keep-monthly 6"

// backupScript is the one implementation of a backup: the control plane
// pipes it to the machine for on-demand backups, and installs the same text
// as <project dir>/backup.sh for the scheduled job.
func (r *sshRemote) backupScript(spec backupSpec) (string, error) {
	p, err := r.projectDir(spec.ServiceID)
	if err != nil {
		return "", err
	}
	if !idRE.MatchString(spec.ClusterID) {
		return "", fmt.Errorf("invalid cluster id %q", spec.ClusterID)
	}
	if spec.Commit != "" && !commitRE.MatchString(spec.Commit) {
		return "", fmt.Errorf("invalid commit %q", spec.Commit)
	}
	if spec.MachineID != "" && !idRE.MatchString(spec.MachineID) {
		return "", fmt.Errorf("invalid machine id %q", spec.MachineID)
	}
	// "project" and "target" are what the tags were called before a service
	// and a cluster could be meant; older snapshots have them.
	dir, host := shellQuote(spec.Dir), shellQuote(spec.ClusterID)
	return `set -euo pipefail
umask 077
export PATH="$PATH:/run/current-system/sw/bin:/run/wrappers/bin"
P=` + shellQuote(p) + `
DIR=` + dir + `
REASON="${1:-` + tagValue(spec.Reason) + `}"
mkdir -p "$P"
ERR=""
fail() { ERR="$1"; echo "backup failed: $1" >&2; exit 1; }
trap 'rc=$?; if [ "$rc" != 0 ]; then printf "%s %s\n" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "${ERR:-backup script failed (exit $rc)}" > "$P/backup.last_error"; fi' EXIT
if [ -z "${RESTIC_REPOSITORY:-}" ]; then
  [ -r "$P/backup.env" ] || fail "no backup credentials on this machine"
  set -a; . "$P/backup.env"; set +a
fi
command -v restic >/dev/null 2>&1 || fail "nothing was saved: restic is not installed on the machine; import Galactus' cluster-base NixOS module in its configuration"
` + resticLib + `# Nobody waits for the scheduled one, so it outlasts a lock whose restic died
# just now on another server (stale after 30 minutes). A deployment is not kept
# waiting for the cleanup: the next backup does it as well.
case "$REASON" in
  scheduled) WAIT=2100 CLEANWAIT=600 ;;
  *) WAIT=600 CLEANWAIT=60 ;;
esac
WAIT="${GALACTUS_LOCK_WAIT:-$WAIT}" CLEANWAIT="${GALACTUS_LOCK_WAIT:-$CLEANWAIT}"
exec 9>"$P/backup.lock"
flock -w 900 9 || fail "nothing was saved: another backup of this service is still running after 15 minutes; try again when it is done"
rc=0; locked 0 cat config --no-lock --quiet || rc=$?
if [ "$rc" = 10 ]; then
  # Two that create it at once leave a repository nobody can read, so the
  # services of a server take turns.
  exec 8>` + shellQuote(r.base+"/restic-init.lock") + `
  flock -w 300 8 || fail "nothing was saved: another service is still creating the backup repository; try again"
  rc=0; locked 0 cat config --no-lock --quiet || rc=$?
  if [ "$rc" = 10 ]; then
    rc=0; locked 0 init --quiet || rc=$?
    [ "$rc" = 0 ] || fail "nothing was saved: the backup repository does not exist and cannot be created: $(reason)"
  fi
  exec 8>&-
fi
if [ "$rc" = 12 ]; then
  fail "nothing was saved: the backup repository exists, but this password does not open it; correct it in Settings > Backups"
elif [ "$rc" != 0 ]; then
  fail "nothing was saved: the backup repository cannot be opened: $(reason)"
fi
[ -d "$DIR" ] || fail "nothing was saved: the directory $DIR does not exist on the machine"
rc=0
locked "$WAIT" backup --quiet --json --host ` + host + ` --tag galactus --tag ` + shellQuote("project="+spec.ServiceID) +
		` --tag ` + shellQuote("target="+spec.ClusterID) + ` --tag ` + shellQuote("commit="+tagValue(spec.Commit)) +
		` --tag ` + shellQuote("machine="+tagValue(spec.MachineID)) + ` --tag "reason=$REASON" -- "$DIR" || rc=$?
[ -z "$SAID" ] || printf '%s\n' "$SAID" >&2
case "$rc" in
  0) ;;
  3) fail "only a part was saved: some files could not be read, see the messages of restic" ;;
  11) fail "nothing was saved: $(lockedwhy "$WAIT")" ;;
  *) fail "nothing was saved: restic backup failed: $(reason)" ;;
esac
id=$(printf '%s\n' "$OUT" | sed -n 's/.*"snapshot_id":"\([0-9a-f]*\)".*/\1/p' | tail -n 1)
[ -n "$id" ] || fail "restic did not report a snapshot, so it is not certain that anything was saved"
date +%s > "$P/backup.last_success"
rm -f "$P/backup.last_error"
echo "GALACTUS_SNAPSHOT=$id"
printf '%s\n' "$OUT" | sed -n 's/.*"total_bytes_processed":\([0-9]*\).*/GALACTUS_SNAPSHOT_SIZE=\1/p' | tail -n 1
echo "snapshot $id saved ($REASON)" >&2
# The snapshot exists; failing to expire old ones is not a failed backup, but
# it is told: they would pile up.
rc=0
[ -n "$NODELETE" ] || locked "$CLEANWAIT" forget --quiet --prune --group-by host --host ` + host + ` --tag ` + shellQuote("project="+spec.ServiceID+",target="+spec.ClusterID) + ` ` + keepSnapshots + ` || rc=$?
if [ "$rc" = 0 ] && [ -z "$NODELETE" ]; then
  rm -f "$P/backup.last_warning"
else
  [ -z "$SAID" ] || printf '%s\n' "$SAID" >&2
  why=$(reason)
  [ "$rc" != 11 ] || why="the backup storage was in use ($(holder))"
  W="the backup was saved, but old backups could not be removed: $why. The next backup tries again"
  [ -z "$NODELETE" ] || W="the backup was saved, but $(nodelete)"
  echo "$W" > "$P/backup.last_warning"
  echo "warning: $W" >&2
fi
`, nil
}

func (r *sshRemote) backup(ctx context.Context, t clusterMachine, spec backupSpec, log io.Writer) (id string, size uint64, err error) {
	body, err := r.backupScript(spec)
	if err != nil {
		return "", 0, err
	}
	var out bytes.Buffer
	if err := r.script(ctx, t, "backup", credsPreamble(spec.Creds)+body, false, nil, &out, log); err != nil {
		return "", 0, err
	}
	kv := keyValues(out.Bytes())
	id = kv["GALACTUS_SNAPSHOT"]
	if !snapshotRE.MatchString(id) {
		return "", 0, errors.New("the backup reported no snapshot")
	}
	size, _ = strconv.ParseUint(kv["GALACTUS_SNAPSHOT_SIZE"], 10, 64)
	return id, size, nil
}

var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (r *sshRemote) installBackup(ctx context.Context, t clusterMachine, spec backupSpec, schedule string, log io.Writer) (bool, error) {
	p, err := r.projectDir(spec.ServiceID)
	if err != nil {
		return false, err
	}
	spec.Reason = "scheduled"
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

// removeBackup deletes what installBackup delivered for a service.
func (r *sshRemote) removeBackup(ctx context.Context, t clusterMachine, serviceID string, log io.Writer) error {
	p, err := r.projectDir(serviceID)
	if err != nil {
		return err
	}
	script := `P=` + shellQuote(p) + `
if [ -e "$P/backup.env" ] || [ -e "$P/backup.sh" ]; then
  rm -f "$P/backup.env" "$P/backup.sh" || exit 1
  echo "removed the scheduled backup script and credentials of this service from the machine" >&2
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

func (r *sshRemote) snapshots(ctx context.Context, t clusterMachine, creds backupCreds, serviceID, clusterID string) ([]snapshotInfo, error) {
	if !idRE.MatchString(serviceID) || !idRE.MatchString(clusterID) {
		return nil, fmt.Errorf("invalid service or cluster id %q, %q", serviceID, clusterID)
	}
	// Exit 10: there is no repository yet, which is an empty list, unlike a
	// wrong password or an unreachable store.
	query := "snapshots --json --tag " + shellQuote("project="+serviceID+",target="+clusterID)
	// Somebody waits for the list. Reading needs no lock, except that a
	// cleanup may delete a snapshot meanwhile, so that is the second choice.
	script := credsPreamble(creds) + haveRestic + resticLib + `
rc=0
locked "${GALACTUS_LOCK_WAIT:-10}" ` + query + ` || rc=$?
if [ "$rc" = 11 ]; then rc=0; locked 0 --no-lock ` + query + ` || rc=$?; fi
if [ "$rc" = 10 ]; then echo '[]'; exit 0; fi
if [ "$rc" != 0 ]; then reason >&2; exit "$rc"; fi
printf '%s\n' "$OUT"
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

// restoreSteps tells the steps of a restore from what its script says.
type restoreSteps struct {
	step func(string)
	line []byte
}

func (w *restoreSteps) Write(p []byte) (int, error) {
	for _, b := range p {
		if b != '\n' {
			if len(w.line) < 32 { // only the first word counts
				w.line = append(w.line, b)
			}
			continue
		}
		first, _, _ := strings.Cut(string(w.line), " ")
		w.line = w.line[:0]
		if s, ok := restoreProgress[first]; ok && s != "" && w.step != nil {
			w.step(s)
		}
	}
	return len(p), nil
}

// restore makes the directory of a service what it was in a snapshot. unit, if
// set, is stopped meanwhile.
func (r *sshRemote) restore(ctx context.Context, t clusterMachine, spec backupSpec, snapshotID, unit string, step func(string), log io.Writer) error {
	if !snapshotRE.MatchString(snapshotID) {
		return fmt.Errorf("invalid snapshot id %q", snapshotID)
	}
	var b strings.Builder
	b.WriteString(credsPreamble(spec.Creds))
	start, again, stop, kept := "", ":", "", ""
	if unit != "" {
		// Whatever happens, the service is started again: a half-restored
		// service that runs can be inspected and restored once more, one
		// that stays down is an outage on top.
		up := "systemctl start " + shellQuote(unit)
		stop = "trap " + shellQuote(up) + " EXIT\n  echo " + shellQuote("stopping "+unit) + " >&2\n  systemctl stop " + shellQuote(unit)
		again = "trap - EXIT\n    " + up + ` || { echo "nothing was restored, the data is unchanged, but the service does not start again" >&2; exit 1; }`
		start = "trap - EXIT\n  echo " + shellQuote("starting "+unit) + " >&2\n  " + up
		kept = " and the service was not stopped for it"
	}
	// The lock is dealt with while the service still runs. Should another
	// restic take it just then, the service runs again while this one waits.
	//
	// --delete: the directory ends up exactly as in the snapshot; files
	// created since would otherwise survive the restore.
	b.WriteString(`set -euo pipefail
umask 077
echo "` + restoreBegan + `" >&2
DIR=` + shellQuote(spec.Dir) + `
SNAP=` + shellQuote(snapshotID) + `
` + haveRestic + resticLib + `
WAIT="${GALACTUS_LOCK_WAIT:-600}"
# A restore that lost its connection goes on here and starts the service at its
# end, which must not happen in the middle of this one.
L=/run/lock; [ -w "$L" ] || L="$(dirname "$DIR")"
exec 9>"$L/galactus-restore-$(basename "$DIR").lock"
! command -v flock >/dev/null || flock -w "$WAIT" 9 || { echo "nothing was restored: an earlier restore of the same data is still running" >&2; exit 11; }
END=$((SECONDS + WAIT))
while :; do
  left=$((END - SECONDS)); [ "$left" -gt 0 ] || left=0
  rc=0; locked "$left" cat snapshot "$SNAP" || rc=$?
  if [ "$rc" = 11 ]; then
    echo "nothing was restored, the data is unchanged` + kept + `: $(lockedwhy "$WAIT")" >&2
    exit 11
  elif [ "$rc" != 0 ]; then
    echo "nothing was restored, the data is unchanged` + kept + `: $(reason)" >&2
    exit "$rc"
  fi
  ` + stop + `
  echo "restoring $DIR" >&2
  mkdir -p "$DIR"
  rc=0; locked 10 restore "$SNAP:$DIR" --target "$DIR" --delete || rc=$?
  [ -z "$OUT$SAID" ] || printf '%s\n' "$OUT" "$SAID" >&2
  if [ "$rc" != 0 ] && [ "$rc" != 11 ]; then
    echo "the restore stopped halfway, so the data may be a mixture of old and restored files: restore again, this snapshot or the one made just before. $(reason)" >&2
    exit "$rc"
  fi
  if [ "$rc" = 11 ]; then
    ` + again + `
    continue
  fi
  ` + start + `
  break
done
`)
	b.WriteString("echo \"restore of snapshot $SNAP finished\" >&2\n")
	return r.script(ctx, t, "restore", b.String(), false, nil, log, io.MultiWriter(log, &restoreSteps{step: step}))
}

func (r *sshRemote) backupState(ctx context.Context, t clusterMachine, serviceID string) (remoteBackupState, error) {
	p, err := r.projectDir(serviceID)
	if err != nil {
		return remoteBackupState{}, err
	}
	script := `P=` + shellQuote(p) + `
[ -s "$P/backup.last_success" ] && echo "success=$(cat "$P/backup.last_success")"
[ -s "$P/backup.last_error" ] && echo "error=$(head -n 1 "$P/backup.last_error")"
[ -s "$P/backup.last_warning" ] && echo "warning=$(head -n 1 "$P/backup.last_warning")"
systemctl is-active --quiet galactus-backup.timer 2>/dev/null && echo timer=1
echo end=1
`
	var out bytes.Buffer
	if err := r.script(ctx, t, "reading the backup status", script, false, nil, &out, nil); err != nil {
		return remoteBackupState{}, err
	}
	m := keyValues(out.Bytes())
	st := remoteBackupState{LastError: m["error"], Warning: m["warning"], Timer: m["timer"] == "1"}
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
