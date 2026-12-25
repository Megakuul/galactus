# Runs machine-update.sh ($1) with stand-ins on PATH. See checks.nix.
# shellcheck shell=bash disable=SC2034,SC2329
set -euo pipefail
script=$1
dir=$(mktemp -d)
mkdir -p "$dir/bin" "$dir/flake" "$dir/state"
export dir

stub() { { echo "#!$BASH"; echo 'set -eu'; cat; } > "$dir/bin/$1"; chmod +x "$dir/bin/$1"; }
# The lock file of the stand-in holds only the version, and a version is a
# system that makes itself the current one.
stub nix <<'E2'
case "$1" in
flake) [ -z "${OFFLINE:-}" ] || exit 1; cp "$dir/remote" "$dir/flake/flake.lock" ;;
build) [ -z "${NOBUILD:-}" ] || exit 1; echo "$dir/$(cat "$dir/flake/flake.lock")" ;;
esac
E2
stub choom <<<'shift 3; exec "$@"'
stub nix-env <<<'true'
stub sleep <<<'true'
# /run/current-system is a file of the test.
stub readlink <<'E2'
case "$2" in /run/booted-system/*) echo "$dir/${BOOTED:-$(cat "$dir/current")}" ;; *) echo "$dir/$(cat "$dir/current")" ;; esac
E2
stub systemctl <<<'echo "$1" >> "$dir/calls"'
stub loginctl <<'E2'
case "$1" in show-user) [ -n "${LOGIN:-}" ] ;; *) echo "$1," >> "$dir/calls" ;; esac
E2
version() {
  mkdir -p "$dir/$1/bin"
  printf '#!%s\necho %s > "$dir/current"; echo %s >> "$dir/calls"; [ "${REFUSE:-}" != %s ]\n' "$BASH" "$1" "$1" "$1" > "$dir/$1/bin/switch-to-configuration"
  chmod +x "$dir/$1/bin/switch-to-configuration"
}
for v in a b c d e f; do version "$v"; done

# run EXPECTED-EXIT EXPECTED-SWITCHES [VAR=VALUE...]
run() {
  local want=$1 switches=$2 got=0
  shift 2
  rm -f "$dir/calls"; touch "$dir/calls"
  env "$@" PATH="$dir/bin:$PATH" "$BASH" -euo pipefail -c '
    flake=$dir/flake attr=x state=$dir/state reboot=${REBOOT:-false} max_postpone_hours=24 health_seconds=2 work="something is"
    busy() { [ -n "${BUSY:-}" ]; }
    before_switch() { :; }
    switched() { :; }
    may_restart() { [ -z "${ALONE:-}" ]; }
    well() { why="it is sick"; [ "${SICK:-}" != all ] && [ "${SICK:-}" != "$(cat "$dir/current")" ]; }
    source "$1"' machine-update "$script" > "$dir/out" 2>&1 || got=$?
  if [ "$got" != "$want" ] || [ "$(tr -d '\n' < "$dir/calls")" != "$switches" ]; then
    cat "$dir/out" "$dir/calls"; echo "exit code $got, not $want, or not the switches '$switches' ($*)"; exit 1
  fi
}
lock() { [ "$(cat "$dir/flake/flake.lock")" = "$1" ] || { echo "the lock file is not at $1"; exit 1; }; }
said() { grep -q "$1" "$dir/out" || { cat "$dir/out"; echo "it did not say: $1"; exit 1; }; }
failed() { [ -n "$(ls "$dir/state" | grep '^failed')" ]; }

echo a > "$dir/remote"; echo a > "$dir/flake/flake.lock"; echo a > "$dir/current"
run 0 ''
echo b > "$dir/remote"
run 1 '' OFFLINE=1
lock a
run 0 '' BUSY=1
said 'something is running; updating later'
run 0 b
lock b
run 0 '' # nothing new

echo c > "$dir/remote"
run 1 '' NOBUILD=1
lock b
failed
run 0 '' # not again at once
touch -d '7 hours ago' "$dir/state/failed-build"
run 0 c
lock c
! failed

echo d > "$dir/remote"
run 1 dc SICK=d
said 'does not work here: it is sick; going back'
lock c
failed
run 0 '' # not again
said 'failed before'

echo e > "$dir/remote"
run 1 ec SICK=all # says nothing about e
said 'trying again later'
lock c
run 1 enable-linger,edisable-linger,enable-linger,cdisable-linger, REFUSE=e LOGIN=1 # the switch itself fails
said 'not everything of it could be started; going back'
run 0 ''
said 'failed before'

echo f > "$dir/remote"
run 0 '' BUSY=1
touch -d '25 hours ago' "$dir/state/postponed"
run 0 f BUSY=1
lock f
! failed

echo a > "$dir/remote"
run 1 ''  NOBUILD=1
failed
echo f > "$dir/remote" # the change was taken back
run 0 ''
! failed

# A new kernel.
run 0 '' BOOTED=a
run 0 '' BOOTED=a REBOOT=true BUSY=1
run 0 '' BOOTED=a REBOOT=true ALONE=1
said 'a new kernel waits'
run 0 '' BOOTED=a REBOOT=true GALACTUS_NO_RESTART=1
run 0 reboot BOOTED=a REBOOT=true
run 0 '' REBOOT=true
echo b > "$dir/remote"
run 0 breboot BOOTED=a REBOOT=true
echo d > "$dir/remote"
run 1 db SICK=d BOOTED=a REBOOT=true
run 0 reboot BOOTED=a REBOOT=true # the older one that runs has it too
echo "machine-update: all good"
