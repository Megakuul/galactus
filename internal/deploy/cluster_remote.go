package deploy

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/clusteragent"
	"github.com/megakuul/galactus/internal/core"
)

// What the cluster needs done on a machine. Everything a machine holds is
// derived from the control plane's records and written as a whole by
// clusterSync, so that a machine that missed something is right again after
// the next one.
type clusterRemote interface {
	// clusterJoin checks that t is a cluster machine and returns what it is.
	clusterJoin(ctx context.Context, t clusterMachine) (joinInfo, error)
	// clusterSync makes the machine run exactly spec and reports on it.
	clusterSync(ctx context.Context, t clusterMachine, spec syncSpec, log io.Writer) (machineReport, error)
	// clusterBuild builds a package of the flake in srcDir and keeps it.
	clusterBuild(ctx context.Context, t clusterMachine, serviceID, commit, srcDir, pkg string, log io.Writer) (string, error)
	// clusterTidy drops what clusterBuild kept of other commits.
	clusterTidy(ctx context.Context, t clusterMachine, serviceID, commit string)
	clusterHealth(ctx context.Context, t clusterMachine, c healthProbe, log io.Writer) error
	clusterStop(ctx context.Context, t clusterMachine, serviceID string, log io.Writer) error
	// clusterCopyState replaces the data of a service on to with that on from.
	clusterCopyState(ctx context.Context, from, to clusterMachine, serviceID string, log io.Writer) error
	// clusterDeleteState deletes the data of a service that is not placed on t.
	clusterDeleteState(ctx context.Context, t clusterMachine, serviceID string, log io.Writer) error
	clusterLogs(ctx context.Context, t clusterMachine, serviceID string, lines int, w io.Writer) error
	// clusterTell says something to the failover agent of the machine, which it
	// installs or brings up to date first. errNoAgent: there is none to install.
	clusterTell(ctx context.Context, t clusterMachine, tell clusteragent.Tell) (clusteragent.Status, error)
	// clusterUpdates starts turning on the updates of the machine's base system
	// (updates.sh), unless that runs. again: also a version that failed before.
	clusterUpdates(ctx context.Context, t clusterMachine, again bool) error
}

type joinInfo struct {
	NetKey   string
	System   string
	MemoryMB int // all of it
}

type syncSpec struct {
	Units map[string]string // service ID -> systemd unit
	// Secrets are the environment files of the services that get some, by
	// service ID (secrets.go).
	Secrets map[string]string
	// Net and Peers configure the private network, Proxy is the Caddyfile.
	Net   string
	Peers string
	Proxy string
	// Certs are the certificates that Proxy names, by file name. The content
	// of a file with a given name never changes.
	Certs map[string]string
	// Late are the services that, after a boot, wait a moment for the control
	// plane before they start: they may run elsewhere by now.
	Late map[string]bool
	// Final: Units is all that belongs here, not a step of a change. Then the
	// scheduled backups of others go as well: they would save old data.
	Final bool
	// Known has for services the last takeover that is in the records. One that
	// a machine has taken over since stays, although it is not in Units.
	Known map[string]int64
}

// machineReport is what a machine says after a sync.
type machineReport struct {
	units  map[string]unitStatus // by service ID
	update core.SystemUpdate
	// updateDetail and updateRetry are as in core.ClusterMachine. updateBack:
	// a version was taken back and none works yet, so other machines wait.
	updateDetail string
	updateRetry  time.Time
	updateBack   bool
}

type unitStatus struct {
	Active string // systemd's ActiveState
	Sub    string
}

type healthProbe struct {
	ServiceID string
	// URL is asked until it answers. Empty: the process has to stay up.
	URL string
	// Strict wants a 2xx or 3xx; otherwise anything below 500 will do.
	Strict  bool
	Seconds int
}

const (
	clusterBase = "/var/lib/galactus-cluster"
	// clusterUnits is the one unit directory under /etc that NixOS leaves
	// alone and that survives a reboot (see installBackup).
	clusterUnits = "/etc/systemd/system.control"
	clusterState = "/var/lib/private"
	// clusterUpdate is where the update of a machine's base system keeps its
	// state (nix/machine-update.nix).
	clusterUpdate = "/var/lib/galactus-machine-update"
	// clusterFlake is the flake that the installer wrote.
	clusterFlake = "/etc/nixos"
	// clusterProxyCerts is where the proxy sees its certificates, in the
	// state directory of its unit (nix/cluster-base.nix).
	clusterProxyCerts = "/var/lib/" + clusterProxyDir + "/certs"
	clusterProxyDir   = "galactus-cluster-proxy"
	// clusterPrefix starts the name of every unit and directory of a service.
	clusterPrefix = "galactus-app-"
)

// lateSeconds is how long a service waits after a boot (syncSpec.Late): longer
// than the control plane takes to notice that the machine is back.
const lateSeconds = 90

// toldFile is there once the control plane looked at a machine, and gone after
// a boot.
const toldFile = "/galactus-cluster-told"

// lateWait is what a late service does before it starts. It runs as the
// service and in its sandbox: the environment is the project's to choose, and
// a loader variable in it would be root's undoing.
func lateWait(told string) string {
	return `PATH="$PATH:/run/current-system/sw/bin"; n=` + strconv.Itoa(lateSeconds) +
		`; while [ "$n" -gt 0 ] && [ ! -e ` + shellQuote(told) + ` ]; do sleep 1; n=$((n - 1)); done`
}

// clusterDirs are the places above; tests that run the scripts have others.
type clusterDirs struct{ base, units, state, update, flake, run string }

var certFileRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.pem$`)

var netKeyRE = regexp.MustCompile(`^[A-Za-z0-9+/]{43}=$`)

func clusterUnit(serviceID string) string     { return clusterPrefix + serviceID + ".service" }
func clusterStateDir(serviceID string) string { return clusterState + "/" + clusterPrefix + serviceID }

func (r *sshRemote) clusterJoin(ctx context.Context, t clusterMachine) (joinInfo, error) {
	script := `set -eu; umask 077
if [ ! -e /etc/galactus-cluster-machine ]; then
  echo "this server is not a cluster machine: install it as one, or import Galactus' cluster-machine NixOS module" >&2
  exit 1
fi
B=` + r.cluster.base + `
mkdir -p "$B"; chmod 755 "$B"
[ -s "$B/net.key" ] || { wg genkey > "$B/net.key.new"; mv "$B/net.key.new" "$B/net.key"; }
echo "key=$(wg pubkey < "$B/net.key")"
echo "system=$(cat /run/current-system/system)"
echo "memory=$(($(sed -n 's/^MemTotal: *\([0-9]*\) kB$/\1/p' /proc/meminfo) / 1024))"
echo end=1
`
	var out bytes.Buffer
	errs := &tailBuffer{max: 2000}
	if err := r.script(ctx, t, "looking at the machine", script, false, nil, &out, errs); err != nil {
		if exitCode(err) == 1 && errs.String() != "" {
			return joinInfo{}, errors.New(lastLine(errs.String()))
		}
		return joinInfo{}, err
	}
	m := keyValues(out.Bytes())
	mem, _ := strconv.Atoi(m["memory"])
	// keyValues splits at the first "=", so the key's own padding is intact.
	if m["end"] != "1" || !netKeyRE.MatchString(m["key"]) || mem <= 0 {
		return joinInfo{}, errors.New("the machine gave an incomplete answer")
	}
	return joinInfo{NetKey: m["key"], System: m["system"], MemoryMB: mem}, nil
}

// put is a script fragment: content becomes the file, and dirty is marked if
// that changed it. The mark is only removed once the change took effect, so
// one that was cut off in between is finished by the next sync.
func put(path, content, dirty string) string {
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	d := heredoc(content)
	return "put " + shellQuote(path) + " " + shellQuote(dirty) + " <<'" + d + "'\n" + content + d + "\n"
}

func (r *sshRemote) clusterSync(ctx context.Context, t clusterMachine, spec syncSpec, log io.Writer) (machineReport, error) {
	ids := sortedKeys(spec.Units)
	told := shellQuote(r.cluster.run + toldFile)
	var b strings.Builder
	b.WriteString(`set -u; umask 022
B=` + r.cluster.base + `
U=` + r.cluster.units + `
D="$B/dirty"
W="$U/multi-user.target.wants"
mkdir -p "$D" "$U" "$W" "$B/roots" || exit 1
put() {
  cat > "$1.new" || exit 1
  if cmp -s "$1.new" "$1"; then rm -f "$1.new"; return; fi
  : > "$D/$2"; mv "$1.new" "$1" || exit 1
}
`)
	if err := r.putCerts(&b, t, spec); err != nil {
		return machineReport{}, err
	}
	b.WriteString(put(r.cluster.base+"/net.env", spec.Net, "net"))
	b.WriteString(put(r.cluster.base+"/peers.conf", spec.Peers, "net"))
	b.WriteString(put(r.cluster.base+"/Caddyfile", spec.Proxy, "proxy"))
	b.WriteString(`rc=0
if [ -e "$D/net" ]; then
  if systemctl restart galactus-cluster-net.service >&2; then rm -f "$D/net"; else rc=1; fi
fi
`)
	var late string
	if len(spec.Late) > 0 {
		late = "[Service]\nTimeoutStartSec=" + strconv.Itoa(2*lateSeconds) + "\nExecStartPre=-/bin/sh -c " +
			strings.ReplaceAll(unitWord(lateWait(r.cluster.run+toldFile)), "$", "$$")
	}
	if err := putSecrets(&b, r.cluster.base, spec.Secrets); err != nil {
		return machineReport{}, err
	}
	// Versions before this one ran it as root.
	b.WriteString("rm -f \"$B/wait.sh\"\n")
	for _, id := range ids {
		if !idRE.MatchString(id) {
			return machineReport{}, fmt.Errorf("invalid service id %q", id)
		}
		// Apart from the unit, so that changing it restarts nothing.
		d := r.cluster.units + "/" + clusterUnit(id) + ".d"
		if spec.Late[id] {
			b.WriteString("mkdir -p " + shellQuote(d) + " || exit 1\n" + put(d+"/late.conf", late, "reload"))
		} else {
			// Not the directory: the failover agent has a file there as well.
			b.WriteString("[ ! -e " + shellQuote(d+"/late.conf") + " ] || { rm -f " + shellQuote(d+"/late.conf") + "; : > \"$D/reload\"; }\n")
		}
		b.WriteString(put(r.cluster.units+"/"+clusterUnit(id), spec.Units[id], id))
		b.WriteString("ln -sfn ../" + clusterUnit(id) + " \"$W/" + clusterUnit(id) + "\"\n")
	}
	b.WriteString("known() {\n  case \"$1\" in\n")
	for _, id := range sortedKeys(spec.Known) {
		if idRE.MatchString(id) {
			b.WriteString("  " + id + ") echo " + strconv.FormatInt(spec.Known[id], 10) + " ;;\n")
		}
	}
	b.WriteString(`  *) echo 0 ;;
  esac
}
# This server has just gone on with it by itself, which is not recorded yet.
taken() {
  [ -s "$B/agent/taken/$1" ] && [ "$(cat "$B/agent/taken/$1")" -gt "$(known "$1")" ]
}
`)
	b.WriteString(`IDS=" ` + strings.Join(ids, " ") + ` "
for f in "$U"/` + clusterPrefix + `*.service; do
  [ -e "$f" ] || continue
  u=${f##*/}; id=${u#` + clusterPrefix + `}; id=${id%.service}
  case "$IDS" in *" $id "*) continue ;; esac
  ! taken "$id" || continue
  echo "stopping $u: it is no longer placed here" >&2
  systemctl stop "$u" >&2
  rm -f "$f" "$W/$u" "$D/$id"; rm -rf "$f.d" "$B/roots/$id"
  : > "$D/reload"
done
`)
	if spec.Final {
		b.WriteString(`for f in ` + shellQuote(r.base+"/projects") + `/*/backup.env; do
  [ -e "$f" ] || continue
  d=${f%/*}
  ! taken "${d##*/}" || continue
  case "$IDS" in *" ${d##*/} "*) ;; *) rm -f "$f" "$d/backup.sh" ;; esac
done
`)
	}
	b.WriteString(`# Services that wait for this (Late) may start now.
touch ` + told + `
[ -z "$(ls -A "$D")" ] || systemctl daemon-reload >&2
rm -f "$D/reload"
for id in $IDS; do
  u=` + clusterPrefix + `$id.service
  if [ -e "$D/$id" ]; then
    systemctl reset-failed "$u" 2>/dev/null
    # Whether it works is for the health check to say.
    systemctl restart "$u" >&2
    rm -f "$D/$id"
  elif [ "$(systemctl show -P ActiveState "$u")" = inactive ] || [ "$(systemctl show -P ActiveState "$u")" = failed ]; then
    systemctl start "$u" >&2
  fi
done
` + tidySecrets(spec.Secrets) + `if [ -e "$D/proxy" ]; then
  if systemctl reload-or-restart galactus-cluster-proxy.service >&2; then rm -f "$D/proxy"; else rc=1; fi
fi
if [ -d "$P/certs" ]; then
  for f in "$P/certs"/*; do
    n=${f##*/}
    # Those that are not used any more go once the proxy does without them.
    case "$CERTS" in *" $n "*) echo "cert:$n=1" ;; *) [ -e "$D/proxy" ] || rm -f "$f" ;; esac
  done
fi
for id in $IDS; do
  echo "$id=$(systemctl show -P ActiveState ` + clusterPrefix + `$id.service) $(systemctl show -P SubState ` + clusterPrefix + `$id.service)"
done
# An update of the machine waits for this sign that it can still be reached.
[ "$rc" != 0 ] || touch "$B/seen"
M=` + r.cluster.update + `
kernel() { readlink -e "/run/$1-system/kernel" "/run/$1-system/kernel-modules"; }
# In the middle of a switch systemd restarts itself and answers nothing.
for _ in 1 2 3 4 5; do
  timer=$(systemctl show -P LoadState galactus-machine-update.timer)
  [ -z "$timer" ] || break
  sleep 1
done
# The setup holds this lock for as long as it runs, whatever systemd says.
at_work() {
  [ "$(systemctl show -P ActiveState galactus-machine-setup.service)" != active ] || return 0
  [ -e "$M/setup.lock" ] || return 1
  flock -s -n -E 9 "$M/setup.lock" true
  [ $? = 9 ]
}
setup=$(sed -n 1p "$M/setup.state" 2>/dev/null)
detail() { echo "update_detail=$(sed -n 2p "$M/setup.state")"; }
# Also while a later attempt fails for another reason, or runs.
back() { [ ! -e "$M/setup.failed" ] || echo update_back=1; }
if at_work; then echo update=setup; detail; back
elif [ -z "$timer" ]; then : # not known now; the next look says it
elif [ "$timer" = masked ]; then echo update=disabled
elif [ "$timer" != loaded ]; then
  # What was found out holds until the user changes the configuration.
  if [ -n "$setup" ] && [ "$setup" != running ] && [ -n "$(find ` + shellQuote(r.cluster.flake) + ` -newer "$M/setup.state" 2>/dev/null | head -n 1)" ]; then setup=; fi
  if [ "$(cat /etc/galactus-machine-update 2>/dev/null)" = off ]; then echo update=disabled
  else case "$setup" in
    disabled) echo update=disabled ;;
    own) echo update=manual; detail ;;
    retry | back) echo update=setup_failed; echo "update_retry=$(sed -n 3p "$M/setup.state")"; detail; back ;;
    running) echo update=setup_failed; echo "update_retry=$(($(stat -c %Y "$M/setup.state") + 3600))"
      echo "update_detail=it was cut off: the server restarted, or somebody stopped it"; back ;;
    *) echo update=off; back ;;
  esac; fi
elif [ -e "$M/failed" ] || [ -e "$M/failed-build" ] || [ "$(systemctl show -P ActiveState galactus-machine-update.service)" = failed ]; then echo update=failed
elif [ "$(kernel booted)" != "$(kernel current)" ]; then echo update=restart
else echo update=on; fi
echo end=1
exit "$rc"
`)
	var out bytes.Buffer
	err := r.script(ctx, t, "updating the machine", b.String(), false, nil, &out, log)
	m := keyValues(out.Bytes())
	r.sawCerts(t.ID, m)
	if err != nil {
		return machineReport{}, err
	}
	if m["end"] != "1" {
		return machineReport{}, fmt.Errorf("%w: incomplete answer", errConn)
	}
	st := map[string]unitStatus{}
	for _, id := range ids {
		a, sub, _ := strings.Cut(m[id], " ")
		st[id] = unitStatus{Active: a, Sub: sub}
	}
	rep := machineReport{units: st, update: core.SystemUpdate(m["update"]), updateDetail: m["update_detail"], updateBack: m["update_back"] == "1"}
	if n, _ := strconv.ParseInt(m["update_retry"], 10, 64); n > 0 {
		rep.updateRetry = time.Unix(n, 0).UTC()
	}
	return rep, nil
}

//go:embed updates.sh
var updatesScript string

func (r *sshRemote) clusterUpdates(ctx context.Context, t clusterMachine, again bool) error {
	forget := ""
	if again {
		forget = `rm -f "$M"/failed*; touch "$M/setup.again"` + "\n"
	}
	program := "M=" + shellQuote(r.cluster.update) + "\nflake=" + shellQuote(r.cluster.flake) + "\nseen=" + shellQuote(r.cluster.base+"/seen") + "\n" + updatesScript
	d := heredoc(program)
	script := `set -eu; umask 022
M=` + shellQuote(r.cluster.update) + `
mkdir -p "$M"
[ "$(systemctl show -P ActiveState galactus-machine-setup.service)" != active ] || exit 0
` + forget + `cat > "$M/setup.sh" <<'` + d + `'
` + program + d + `
# Its own unit, so that it does not end with this connection.
systemd-run --quiet --collect --unit galactus-machine-setup --description "Galactus: turning on the updates of this server" \
  -p Nice=15 -p IOSchedulingClass=idle -p CPUWeight=20 -p OOMPolicy=continue \
  -E PATH=/run/current-system/sw/bin:/run/wrappers/bin -E HOME=/root bash "$M/setup.sh" >&2
`
	errs := &tailBuffer{max: 2000}
	err := r.script(ctx, t, "turning on updates", script, false, nil, nil, errs)
	if exitCode(err) > 0 {
		return fmt.Errorf("%w: %s", err, lastLine(errs.String()))
	}
	return err
}

// putCerts adds what brings the certificates of spec to t. Those it had after
// the last sync are not sent again.
func (r *sshRemote) putCerts(b *strings.Builder, t clusterMachine, spec syncSpec) error {
	names := sortedKeys(spec.Certs)
	r.certsMu.Lock()
	has := r.certsOn[t.ID]
	r.certsMu.Unlock()
	fmt.Fprintf(b, "P=%s\nCERTS=%s\n", shellQuote(r.cluster.state+"/"+clusterProxyDir), shellQuote(" "+strings.Join(names, " ")+" "))
	if len(names) == 0 {
		return nil
	}
	// The unit runs as a user that systemd makes up. Before its first start it
	// has no directory; systemd takes over the one made here.
	b.WriteString(`[ -d "${P%/*}" ] || mkdir -m 700 "${P%/*}" || exit 1
[ -d "$P" ] || mkdir -m 700 "$P" || exit 1
mkdir -p "$P/certs" && chmod 700 "$P/certs" && chown --reference="$P" "$P/certs" || exit 1
`)
	for _, n := range names {
		if !certFileRE.MatchString(n) {
			return fmt.Errorf("invalid certificate file %q", n)
		}
		f := `"$P/certs/` + n + `"`
		if has[n] {
			b.WriteString("[ -s " + f + " ] || { echo 'a certificate is gone and is sent with the next update' >&2; exit 1; }\n")
			continue
		}
		d := heredoc(spec.Certs[n])
		b.WriteString("[ -s " + f + " ] || { (umask 077; cat > \"$P/new.pem\") <<'" + d + "'\n" + strings.TrimSuffix(spec.Certs[n], "\n") + "\n" + d + "\n" +
			`chown --reference="$P" "$P/new.pem" && mv "$P/new.pem" ` + f + "; } || exit 1\n")
	}
	return nil
}

// sawCerts notes which certificates a machine said it has.
func (r *sshRemote) sawCerts(machineID string, said map[string]string) {
	has := map[string]bool{}
	for k := range said {
		if n, ok := strings.CutPrefix(k, "cert:"); ok {
			has[n] = true
		}
	}
	r.certsMu.Lock()
	defer r.certsMu.Unlock()
	if r.certsOn == nil {
		r.certsOn = map[string]map[string]bool{}
	}
	r.certsOn[machineID] = has
}

// buildMost ends a build whose connection is gone; the control plane's own
// limit (timing.build) is shorter.
const buildMost = 4 * time.Hour

// unprivilegedBuild gets the source on its input and the package as $1.
const unprivilegedBuild = `set -eu
export HOME=/tmp/home
mkdir "$HOME" /tmp/src
tar -x -C /tmp/src -f -
nix --extra-experimental-features "nix-command flakes" build --out-link /tmp/out "path:/tmp/src#$1" >&2 </dev/null
readlink -f /tmp/out`

// clusterBuild runs nix as a user that exists only for this build. What a flake
// names as its inputs is read by the program that evaluates it, outside of the
// build sandbox: as root, "path:/var/lib/galactus-cluster" would be one. That
// user sees the source and what everybody may read; the builds are the nix
// daemon's, and root only keeps the result.
func (r *sshRemote) clusterBuild(ctx context.Context, t clusterMachine, serviceID, commit, srcDir, pkg string, log io.Writer) (string, error) {
	if !idRE.MatchString(serviceID) || !commitRE.MatchString(commit) || !flakeAttrRE.MatchString(pkg) {
		return "", fmt.Errorf("invalid build of %q", pkg)
	}
	script := `set -eu; umask 022
R=` + shellQuote(r.cluster.base+"/roots/"+serviceID) + `
mkdir -p "$R"
echo "+ nix build "` + shellQuote("path:"+srcDir+"#"+pkg) + ` >&2
p=$(tar -C ` + shellQuote(srcDir) + ` -c -f - . | systemd-run --quiet --collect --pipe --wait --service-type=exec \
  --description="Galactus: building a service" \
  -p DynamicUser=yes -p PrivateTmp=yes -p PrivateDevices=yes -p ProtectHome=yes -p ProtectSystem=strict \
  -p ProtectProc=invisible -p CapabilityBoundingSet= -p NoNewPrivileges=yes -p UMask=0077 \
  -p ` + shellQuote("InaccessiblePaths=-"+r.cluster.base+" -"+r.base+" -"+r.cluster.update+" -"+r.cluster.flake) + ` \
  -p RuntimeMaxSec=` + strconv.Itoa(int(buildMost.Seconds())) + ` \
  -E PATH="$PATH" -E NIX_REMOTE=daemon ${` + markVar + `:+-E ` + markVar + `="$` + markVar + `"} \
  -- /bin/sh -c ` + shellQuote(unprivilegedBuild) + ` build ` + shellQuote(pkg) + `)
case "$p" in /nix/store/*) ;; *) echo "the build gave no store path" >&2; exit 1 ;; esac
nix-store --realise "$p" --add-root "$R/"` + shellQuote(commit) + ` >/dev/null
# On the disk before it counts: nix holds a path for good that a power cut left
# with empty files, and then neither runs it nor builds it again.
sync -f /nix/store || exit 1
echo "GALACTUS_PACKAGE=$p"
`
	var out bytes.Buffer
	if err := r.script(ctx, t, "building "+pkg, script, false, nil, &out, log); err != nil {
		return "", err
	}
	p := keyValues(out.Bytes())["GALACTUS_PACKAGE"]
	if !storePathRE.MatchString(p) {
		return "", fmt.Errorf("the build of %s did not give one store path (got %q)", pkg, p)
	}
	return p, nil
}

func (r *sshRemote) clusterTidy(ctx context.Context, t clusterMachine, serviceID, commit string) {
	if !idRE.MatchString(serviceID) || !commitRE.MatchString(commit) {
		return
	}
	script := `cd ` + shellQuote(r.cluster.base+"/roots/"+serviceID) + ` 2>/dev/null || exit 0
for l in *; do [ "$l" = ` + shellQuote(commit) + ` ] || rm -f -- "$l"; done
`
	_ = r.script(ctx, t, "cleanup", script, false, nil, nil, nil)
}

func (r *sshRemote) clusterHealth(ctx context.Context, t clusterMachine, c healthProbe, log io.Writer) error {
	if !idRE.MatchString(c.ServiceID) {
		return fmt.Errorf("invalid service id %q", c.ServiceID)
	}
	good := "[1234]??"
	if c.Strict {
		good = "[23]??"
	}
	script := `set -u
u=` + clusterUnit(c.ServiceID) + `
URL=` + shellQuote(c.URL) + `
end=$(($(date +%s) + ` + strconv.Itoa(c.Seconds) + `))
code=000; up=0; n=$(systemctl show -P NRestarts "$u")
while [ "$(date +%s)" -lt "$end" ]; do
  if [ -n "$URL" ]; then
    code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$URL" </dev/null)
    # An answer counts only from the service itself: something else could be at
    # its address while it does not start.
    case $code in 000) ;; ` + good + `) [ "$(systemctl show -P ActiveState "$u")" != active ] || exit 0; code=000 ;; esac
  else
    # No request to make: it is well if it ran ten seconds without a restart.
    now=$(systemctl show -P NRestarts "$u")
    if [ "$(systemctl show -P ActiveState "$u")" = active ] && [ "$now" = "$n" ]; then up=$((up+1)); else up=0; n=$now; fi
    [ "$up" -lt 10 ] || exit 0
  fi
  sleep 1
done
if [ -z "$URL" ]; then echo "it does not stay up" >&2
elif [ "$code" = 000 ]; then echo "nothing answers at $URL; the service must listen on \$HOST:\$PORT" >&2
else echo "$URL answers with status $code" >&2; fi
echo "--- its last output:" >&2
journalctl -u "$u" -n 40 --no-pager -o cat >&2
exit 1
`
	cctx, cancel := context.WithTimeout(ctx, time.Duration(c.Seconds+60)*time.Second)
	defer cancel()
	return r.script(cctx, t, "health check", script, false, nil, log, log)
}

func (r *sshRemote) clusterStop(ctx context.Context, t clusterMachine, serviceID string, log io.Writer) error {
	if !idRE.MatchString(serviceID) {
		return fmt.Errorf("invalid service id %q", serviceID)
	}
	return r.script(ctx, t, "stopping the service", "systemctl stop "+clusterUnit(serviceID)+"\n", false, nil, log, log)
}

func (r *sshRemote) clusterCopyState(ctx context.Context, from, to clusterMachine, serviceID string, log io.Writer) error {
	if !idRE.MatchString(serviceID) {
		return fmt.Errorf("invalid service id %q", serviceID)
	}
	name := clusterPrefix + serviceID
	const noData = 3
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	sent := make(chan error, 1)
	go func() {
		err := r.script(ctx, from, "reading the data", `cd `+r.cluster.state+`/`+name+` 2>/dev/null || exit `+strconv.Itoa(noData)+`
exec tar --numeric-owner -c -f - .
`, false, nil, pw, log)
		pw.CloseWithError(err)
		sent <- err
	}()
	// Unpacked next to the data first: a copy that was cut off replaces nothing.
	recv := r.script(ctx, to, "writing the data", `{
set -eu; umask 077
D=`+r.cluster.state+`/`+name+`
mkdir -p `+r.cluster.state+`
rm -rf "$D.incoming"; mkdir "$D.incoming"
tar --numeric-owner -x -p -f - -C "$D.incoming" || { cat >/dev/null; exit 1; }
exit 0
}
`, false, pr, log, log)
	pr.CloseWithError(errors.New("the receiving side ended"))
	serr := <-sent
	if exitCode(serr) == noData {
		fmt.Fprintln(log, "the service has not written any data yet")
		return nil
	}
	if serr != nil {
		return serr
	}
	if recv != nil {
		return recv
	}
	return r.script(ctx, to, "putting the data in place", `set -eu
D=`+r.cluster.state+`/`+name+`
rm -rf "$D.replaced"
[ ! -e "$D" ] || mv "$D" "$D.replaced"
mv "$D.incoming" "$D"
sync -f "$D"
`, false, nil, log, log)
}

func (r *sshRemote) clusterDeleteState(ctx context.Context, t clusterMachine, serviceID string, log io.Writer) error {
	p, err := r.projectDir(serviceID)
	if err != nil {
		return err
	}
	name := clusterPrefix + serviceID
	return r.script(ctx, t, "deleting the data", `set -eu
if [ -e `+shellQuote(r.cluster.units+"/"+clusterUnit(serviceID))+` ]; then echo "the service still runs here" >&2; exit 1; fi
S=`+shellQuote(r.cluster.state)+`
rm -rf -- "$S/`+name+`" "$S/`+name+`.incoming" "$S/`+name+`.replaced" "$S/`+name+`.copy" `+shellQuote(p)+`
# What systemd made next to it.
L="${S%/*}/`+name+`"
[ ! -L "$L" ] || rm -f -- "$L"
`, false, nil, log, log)
}

func (r *sshRemote) clusterLogs(ctx context.Context, t clusterMachine, serviceID string, lines int, w io.Writer) error {
	if !idRE.MatchString(serviceID) {
		return fmt.Errorf("invalid service id %q", serviceID)
	}
	return r.script(ctx, t, "reading the log", "exec journalctl -u "+clusterUnit(serviceID)+" -n "+strconv.Itoa(lines)+" --no-pager -o short-iso\n", false, nil, w, nil)
}
