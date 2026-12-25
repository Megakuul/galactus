package deploy

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"

	"github.com/megakuul/galactus/internal/core"
)

// One repository serves all services and clusters, so a restic can find it
// locked: by a cleanup (forget --prune) on another server, or by one that was
// interrupted and left its lock behind.
//
// resticLib is shell for the scripts that run restic on a server:
//
//   - rst runs restic under a host name no other server has. "restic unlock"
//     removes a lock of its own host name whose process is gone; with two
//     servers of the same name that would be the lock of a running restic.
//     Without the right to do so (not root) it is plain restic.
//   - locked SECONDS ARGS... runs restic and waits that long for a lock. Stale
//     locks are removed meanwhile, those in use never (no --remove-all). What
//     restic printed is in OUT, its messages in SAID.
//   - NODELETE is what the storage said when it refused to delete something.
//     Then restic cannot remove its own locks either: no wait helps, and a
//     cleanup would leave a lock that keeps everybody out.
//   - holder, reason and lockedwhy say in words who has the lock and what went wrong.
var resticLib = `export RESTIC_CACHE_DIR="${RESTIC_CACHE_DIR:-/var/cache/galactus-deploy/restic}"
OUT=""; SAID=""; NODELETE=""; LOCKHOST=""
if [ -r /etc/machine-id ]; then
  LOCKHOST="$(uname -n)-$(head -c 8 /etc/machine-id)"
  unshare --uts bash -c 'echo "$0" > /proc/sys/kernel/hostname' "$LOCKHOST" 2>/dev/null || LOCKHOST=""
fi
rst() {
  if [ -n "$LOCKHOST" ]; then
    unshare --uts bash -c 'echo "$0" > /proc/sys/kernel/hostname && exec restic "$@"' "$LOCKHOST" "$@"
  else
    restic "$@"
  fi
}
holder() {
  local who since
  who=$(printf '%s\n' "$SAID" | sed -n 's/.*already locked.* by \(PID [0-9]* on [^ ]*\) by .*/\1/p' | tail -n 1)
  since=$(printf '%s\n' "$SAID" | sed -n 's/.*lock was created at \([0-9-]* [0-9:]*\).*/\1/p' | tail -n 1)
  echo "${who:-another restic}${since:+, since $since}"
}
refused() {
  local no
  no=$(printf '%s\n' "$1" | sed -n '/Remove(<.*failed: .*\([Dd]enied\|authorized\|orbidden\|permi\|403\)/{s/.*) failed: //;s/^client.RemoveObject: //;p;}' | tail -n 1 | cut -c 1-300)
  [ -z "$no" ] || NODELETE="$no"
}
nodelete() {
  echo "the access keys of the backup storage are not allowed to delete, but restic has to remove old backups and its own locks, and a lock that stays blocks backups. Allow it (on S3: s3:DeleteObject for the objects of the bucket) and back up again; nothing has to be unlocked by hand. The storage said: $NODELETE"
}
lockedwhy() {
  if [ -n "$NODELETE" ]; then
    nodelete
  else
    echo "the backup storage is still locked after waiting $1 seconds ($(holder)). $LOCKHELP"
  fi
}
# Lines of a stack trace are indented or have no spaces.
reason() {
  local why
  why=$(said)
  printf '%s' "$why"
  if printf '%s\n' "$why" | grep -Eqi '` + core.StorageRefuses + `'; then printf '%s' '` + core.StorageRights + `'; fi
  echo
}
said() {
  printf '%s\n' "$SAID" | sed -e '/^[[:space:]]/d' -e '/ /!d' -e 's/.*"message":"\([^"]*\)".*/\1/' -e 's/^\(Fatal: \)*//' -e 's/\\n.*//' -e 's#://[^/@ ]*@#://#g' -e '/^[[:space:]]*$/d' | tail -n 1 | cut -c 1-400
}
locked() {
  local end=$((SECONDS + $1)) wait=$1 told="" left rc err unlocked
  shift
  err=$(mktemp) || return 1
  left=0
  while :; do
    rc=0
    if [ "$left" = 0 ]; then
      OUT=$(rst "$@" 2>"$err") || rc=$?
    else
      OUT=$(rst --retry-lock "${left}s" "$@" 2>"$err") || rc=$?
    fi
    SAID=$(cat "$err"; [ "$rc" = 0 ] || printf '%s\n' "$OUT")
    refused "$SAID"
    [ "$rc" = 11 ] || break
    left=$((end - SECONDS))
    [ "$left" -gt 0 ] || break
    # In use now, stale in a while: it is looked at again every minute.
    [ "$left" -le 60 ] || left=60
    if [ -z "$told" ]; then
      told=1
      echo "the backup storage is locked ($(holder)): removing the lock if it is stale, else waiting up to $wait seconds" >&2
    fi
    unlocked=$(rst unlock --quiet 2>&1) || refused "$unlocked"
    [ -z "$NODELETE" ] || break
  done
  rm -f "$err"
  return "$rc"
}
LOCKHELP="If that is a backup or a cleanup at work, try again when it is done. If it was interrupted, its lock expires 30 minutes later and the next backup removes it; nothing has to be unlocked by hand"
`

// haveRestic ends a script early on a machine without restic.
const haveRestic = `command -v restic >/dev/null 2>&1 || { echo "restic is not installed on the machine: import Galactus' cluster-base NixOS module" >&2; exit 127; }
`

// scriptVersion changes with the text of the scheduled backup, so servers get
// a new one as they get new settings: without a deployment.
var scriptVersion = sync.OnceValue(func() string {
	r := &sshRemote{base: remoteBase}
	body, err := r.backupScript(backupSpec{ServiceID: "service", ClusterID: "cluster", Reason: "scheduled", Dir: "/"})
	if err != nil {
		panic(err)
	}
	h := sha256.Sum256([]byte(body))
	return hex.EncodeToString(h[:6])
})

// sentVersion names what a server has to have for settings of this version;
// "" stands for no backups.
func sentVersion(settings string) string {
	if settings == "" {
		return ""
	}
	return settings + "+" + scriptVersion()
}

// plainFailure is what a script said last, without the prefix it has in a log.
func plainFailure(out string) string {
	return strings.TrimPrefix(lastLine(out), "backup failed: ")
}
