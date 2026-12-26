# shellcheck shell=bash disable=SC2154,SC2317,SC2329
# Turns on the updates of a cluster machine that was installed before there
# were any (docs/cluster.md, "Updates of the servers"). It runs on the machine
# as galactus-machine-setup.service, so it goes on, and goes back, also when
# SSH is gone. The control plane (updates.go) starts it and sets before this:
#   M       state of the machine's updates, as in nix/machine-update.nix
#   flake   the machine's flake
#   seen    touched whenever the control plane looked at the machine
#
# It builds the newest version from a copy of the flake and then runs the
# update program of that version. Every later update is done by the same one:
# it waits, switches, checks, goes back, and changes nothing in the flake but
# the revision of Galactus, and that only when it worked.
#
# $M/setup.state is what the control plane shows: a word, what there is to say
# about it, and when it is tried again (seconds since 1970).

main() {
set -u
umask 022
# As the update program has it from its unit.
export NIX_CONFIG="extra-experimental-features = nix-command flakes"
work=$M/setup
log=$work/log

say() {
  printf '%s\n%s\n%s\n' "$1" "$2" "${3:-0}" > "$M/setup.state.new"
  mv "$M/setup.state.new" "$M/setup.state"
  echo "$1: $2"
}
end() { say "$@"; rm -rf "$work"; exit 0; }
in_hours() { echo $(($(date +%s) + $1 * 3600)); }

# What $log says went wrong. Nix puts the cause of a failed build first and
# that of a failed evaluation last.
reason() {
  local r
  r=$(grep -m 1 -iE 'no space left on device' "$log") ||
    r=$(grep -A 2 -m 1 'Failed assertions:' "$log" | sed -n 2p | grep .) ||
    r=$(grep -m 1 -E 'error: (cannot build|builder for) ' -i "$log") ||
    r=$(grep -E 'error: .' "$log" | tail -n 1 | grep .) ||
    r=$(grep . "$log" | tail -n 1)
  tr -d '\000-\010\013-\037' <<<"$r" | sed 's/^[[:space:]]*//; s/^error:[[:space:]]*//' | cut -c 1-300
}
# step WHAT COMMAND...: its output goes to $log. When memory runs out, it goes
# first and not what the machine is for.
step() {
  local what=$1 rc
  shift
  "$@" > "$log.out" 2> >(tee "$log" >&2)
  rc=$?
  wait $! 2>/dev/null
  if [ "$rc" = 137 ]; then echo "error: the server ran out of memory while $what" > "$log"; fi
  return "$rc"
}
nix_() { choom -n 1000 -- nix "$@"; }

# The same question as in nix/cluster-base.nix, whose answer counts: this one
# only keeps the build out of the way.
busy() {
  case "$(systemctl show -P ActiveState galactus-backup.service)" in activating | active) return 0 ;; esac
  pgrep -u root -x 'nix|nix-build|nix-store|restic' >/dev/null && return 0
  # Of root's processes only: a service may call its own what it likes.
  [ -n "$(pgrep -u root . | sed 's|.*|/proc/&/environ|' | xargs -r grep -lzs '^GALACTUS_DEPLOYMENT=')" ]
}
wait_idle() {
  while busy; do
    say running "waits for a deployment, a build or a backup"
    sleep 30
  done
}

exec 8> "$M/setup.lock"
flock -w 10 8 || exit 0 # the control plane's look at it takes a moment
# A version that did not work here, and why; "-" for no particular one. As long
# as this is there, Galactus touches no other server.
bad=$M/setup.failed

grep -qs clusterMachine "$flake/flake.nix" ||
  { rm -f "$bad"; end own "$flake/flake.nix is not the one Galactus installs"; }

wait_idle
say running "looks for the newest version"
rm -rf "$work"
mkdir -p "$work/flake"
chmod 700 "$work"
cp -a "$flake/." "$work/flake" || end retry "$flake cannot be copied" "$(in_hours 6)"
rm -rf "$work/flake/.git"
system="path:$work/flake#nixosConfigurations.machine.config"

step "looking for the newest version" nix_ flake update galactus --flake "path:$work/flake" --refresh ||
  end retry "the newest version cannot be fetched: $(reason)" "$(in_hours 1)"

# A version that was taken back is not tried again, unless somebody asks.
version=$(cd "$work/flake" && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -d ' ' -f 1)
if [ ! -e "$M/setup.again" ] && [ "$(sed -n 1p "$bad" 2>/dev/null)" = "$version" ]; then
  end back "$(sed -n 2p "$bad")" "$(in_hours 6)"
fi
rm -f "$M/setup.again"

if ! step "reading the configuration" nix_ eval --json "$system.galactus.machine.autoUpdate.enable"; then
  if grep -q "attribute 'autoUpdate' missing" "$log"; then
    end retry "the version of Galactus that $flake/flake.nix names has no automatic updates" "$(in_hours 24)"
  fi
  end retry "the configuration cannot be read: $(reason)" "$(in_hours 6)"
fi
if [ "$(cat "$log.out")" = false ]; then rm -f "$bad"; end disabled ""; fi

say running "builds the new version"
step "building the new version" nix_ build --out-link "$work/system" "$system.system.build.toplevel" ||
  end retry "the new version does not build: $(reason)" "$(in_hours 6)"
update=$(sed -n 's/^ExecStart=//p' "$work/system/etc/systemd/system/galactus-machine-update.service" 2>/dev/null)
[ -x "$update" ] || end retry "the new version has no program for updates" "$(in_hours 24)"

while :; do
  wait_idle
  # Afterwards the control plane has to come by again, so it has to be there.
  while [ -z "$(find "$seen" -mmin -2 2>/dev/null)" ]; do
    say running "waits for Galactus to look at the server"
    sleep 5
  done
  say running "switches to the new version and checks it"
  # A deployment may have begun just now. The program then does nothing; it
  # would after a day of that, which is not for the first time.
  rm -f "$M/postponed"
  # Whatever ends the server in the middle of it may be the new version.
  marked=
  if [ ! -e "$bad" ]; then marked=1; printf '%s\n' - "it was cut off while it switched" > "$bad"; fi
  GALACTUS_NO_RESTART=1 "$update" 2>&1 | tee "$log"
  [ -e "$M/postponed" ] || break
  if [ -n "$marked" ]; then rm -f "$bad"; fi
  rm -f "$M/postponed"
  sleep 30
done

if [ "$(systemctl show -P LoadState galactus-machine-update.timer)" = loaded ]; then
  rm -rf "$work" "$M/setup.state" "$bad" "$M/setup.sh"
  echo "this server updates itself from now on"
  exit 0
fi
if grep -q 'going back' "$log"; then
  why=$(sed -n 's/.*does not work here: \(.*\); going back$/\1/p' "$log")
  if [ -e "$M/failed" ]; then
    why="the new version was taken back: ${why:-it does not work here}"
    printf '%s\n' "$version" "$why" > "$bad"
    end back "$why" "$(in_hours 6)"
  fi
  why="the new version was taken back (${why:-it does not work here}), and the server is not well with the one before either"
  printf '%s\n' - "$why" > "$bad"
  end back "$why" "$(in_hours 1)"
fi
if [ -n "$marked" ]; then rm -f "$bad"; fi
why=$(reason)
end retry "${why:-the update did not run}" "$(in_hours 6)"
}

main; exit
