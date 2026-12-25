package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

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
}

type joinInfo struct {
	NetKey   string
	System   string
	MemoryMB int // all of it
}

type syncSpec struct {
	Units map[string]string // service ID -> systemd unit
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
}

// machineReport is what a machine says after a sync.
type machineReport struct {
	units  map[string]unitStatus // by service ID
	update core.SystemUpdate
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

// clusterDirs are the places above; tests that run the scripts have others.
type clusterDirs struct{ base, units, state, update, run string }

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
	told := shellQuote(r.cluster.run + "/galactus-cluster-told") // gone after a boot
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
	if len(spec.Late) > 0 {
		b.WriteString(put(r.cluster.base+"/wait.sh", `PATH="$PATH:/run/current-system/sw/bin"
n=`+strconv.Itoa(lateSeconds)+`
while [ "$n" -gt 0 ] && [ ! -e `+told+` ]; do sleep 1; n=$((n - 1)); done
exit 0`, "reload"))
	}
	for _, id := range ids {
		if !idRE.MatchString(id) {
			return machineReport{}, fmt.Errorf("invalid service id %q", id)
		}
		// Apart from the unit, so that changing it restarts nothing.
		d := r.cluster.units + "/" + clusterUnit(id) + ".d"
		if spec.Late[id] {
			b.WriteString("mkdir -p " + shellQuote(d) + " || exit 1\n" + put(d+"/late.conf",
				fmt.Sprintf("[Service]\nTimeoutStartSec=%d\nExecStartPre=+/bin/sh %s/wait.sh", 2*lateSeconds, r.cluster.base), "reload"))
		} else {
			b.WriteString("[ ! -e " + shellQuote(d) + " ] || { rm -rf " + shellQuote(d) + "; : > \"$D/reload\"; }\n")
		}
		b.WriteString(put(r.cluster.units+"/"+clusterUnit(id), spec.Units[id], id))
		b.WriteString("ln -sfn ../" + clusterUnit(id) + " \"$W/" + clusterUnit(id) + "\"\n")
	}
	b.WriteString(`IDS=" ` + strings.Join(ids, " ") + ` "
for f in "$U"/` + clusterPrefix + `*.service; do
  [ -e "$f" ] || continue
  u=${f##*/}; id=${u#` + clusterPrefix + `}; id=${id%.service}
  case "$IDS" in *" $id "*) continue ;; esac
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
if [ -e "$D/proxy" ]; then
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
if [ "$(systemctl show -P LoadState galactus-machine-update.timer)" != loaded ]; then echo update=off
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
	return machineReport{units: st, update: core.SystemUpdate(m["update"])}, nil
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

func (r *sshRemote) clusterBuild(ctx context.Context, t clusterMachine, serviceID, commit, srcDir, pkg string, log io.Writer) (string, error) {
	if !idRE.MatchString(serviceID) || !commitRE.MatchString(commit) || !flakeAttrRE.MatchString(pkg) {
		return "", fmt.Errorf("invalid build of %q", pkg)
	}
	script := `set -eu; umask 022
R=` + shellQuote(r.cluster.base+"/roots/"+serviceID) + `
mkdir -p "$R"
echo "+ nix build path:"` + shellQuote(srcDir+"#"+pkg) + ` >&2
nix --extra-experimental-features 'nix-command flakes' build --out-link "$R/"` + shellQuote(commit) + ` ` + shellQuote("path:"+srcDir+"#"+pkg) + ` >&2 </dev/null
echo "GALACTUS_PACKAGE=$(readlink -f "$R/"` + shellQuote(commit) + `)"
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
    case $code in 000) ;; ` + good + `) exit 0 ;; esac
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
rm -rf -- "$S/`+name+`" "$S/`+name+`.incoming" "$S/`+name+`.replaced" `+shellQuote(p)+`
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
