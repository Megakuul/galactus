# shellcheck shell=bash disable=SC2154
# The update of a machine (machine-update.nix), which sets before this:
#   flake attr state reboot max_postpone_hours health_seconds
# and, for the kind of machine (galactus.machine.autoUpdate.checks):
#   work               what an update waits for, in words
#   busy               whether there is any
#   before_switch      remembers what the machine does
#   switched FROM TO   what a switch leaves to do
#   well               whether the machine does again what it did; if not, says why in $why
#   may_restart        whether it may be away for a restart now; if not, says why
# With GALACTUS_NO_RESTART=1 it does not restart for a new kernel: that is how
# Galactus runs it the first time, at any hour (internal/deploy/updates.sh).
# checks.machine-update runs it with stand-ins.

mkdir -p "$state"
exec 9>"$state/lock"
flock -n 9 || exit 0

# What the machine should be, as one word: all local files, the lock
# file with the revision of Galactus among them.
fingerprint() {
  find "$flake" -type f -not -path "$flake/.git/*" -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -d ' ' -f 1
}
is() { [ -f "$state/$1" ] && [ "$(cat "$state/$1")" = "$want" ]; }

# Not nix alone: for github: inputs it asks GitHub's API, which allows
# 60 requests an hour for everything behind one address. A fleet uses
# that up. git's protocol has no such limit.
upstream_moved() {
  local input url ref have now
  input=$(jq -c '.nodes.galactus' "$flake/flake.lock" 2>/dev/null) || return 0
  [ "$(jq -r .original.type <<<"$input")" = github ] || return 0
  url=$(jq -r '"https://github.com/\(.original.owner)/\(.original.repo)"' <<<"$input")
  ref=$(jq -r '.original.ref // "HEAD"' <<<"$input")
  have=$(jq -r .locked.rev <<<"$input")
  now=$(git ls-remote "$url" "$ref" | head -n 1 | cut -f 1)
  [ "$now" != "$have" ]
}

# A new kernel runs after a restart only.
restart_for_kernel() {
  if [ "$reboot" != true ] || [ "${GALACTUS_NO_RESTART:-}" = 1 ]; then return 0; fi
  local part
  for part in kernel kernel-modules; do
    if [ "$(readlink -f "/run/booted-system/$part")" != "$(readlink -f "/run/current-system/$part")" ]; then
      if busy; then
        echo "a new kernel waits: $work running"
      elif ! may_restart; then
        echo "a new kernel waits for that"
      else
        echo "restarting into the new kernel"
        systemctl reboot
      fi
      return 0
    fi
  done
}

restore_lock() {
  if [ -f "$state/flake.lock.before" ]; then cp "$state/flake.lock.before" "$flake/flake.lock"; fi
}

rm -f "$state/flake.lock.before"
if [ -f "$flake/flake.lock" ]; then cp "$flake/flake.lock" "$state/flake.lock.before"; fi
if upstream_moved && ! nix flake update galactus --flake "path:$flake" --refresh; then
  restore_lock
  echo "cannot ask for a new version" >&2
  exit 1
fi

want=$(fingerprint)
if is applied; then
  rm -f "$state"/failed*
  restart_for_kernel
  exit 0
fi
if is failed; then
  echo "this version failed before; waiting for another one"
  restore_lock
  restart_for_kernel
  exit 0
fi
# A build can fail for reasons that pass (network, a full disk).
if is failed-build && [ -n "$(find "$state/failed-build" -mmin -360)" ]; then
  restore_lock
  restart_for_kernel
  exit 0
fi

# When memory runs out, the evaluation goes first and not what the machine is for.
if ! next=$(choom -n 1000 -- nix build --no-link --print-out-paths "path:$flake#nixosConfigurations.$attr.config.system.build.toplevel"); then
  echo "the new version does not build; trying it again in six hours" >&2
  echo "$want" >"$state/failed-build"
  restore_lock
  exit 1
fi
previous=$(readlink -f /run/current-system)
if [ "$next" = "$previous" ]; then
  echo "$want" >"$state/applied"
  rm -f "$state"/failed*
  restart_for_kernel
  exit 0
fi

if busy; then
  [ -f "$state/postponed" ] || touch "$state/postponed"
  if [ -z "$(find "$state/postponed" -mmin +$((max_postpone_hours * 60)))" ]; then
    echo "$work running; updating later"
    exit 0
  fi
  echo "$work still running after $max_postpone_hours hours; updating all the same"
fi
rm -f "$state/postponed"

# switch SYSTEM: make it current and the boot default.
switch() {
  local from
  from=$(readlink -f /run/current-system)
  nix-env --profile /nix/var/nix/profiles/system --set "$1"
  # The switch counts it as failed when root's last login ends in the middle of
  # it and root's own systemd with that. So this one stays until it is done.
  local stays='' rc=0
  if loginctl show-user root >/dev/null 2>&1 && [ ! -e /var/lib/systemd/linger/root ]; then
    if loginctl enable-linger root; then stays=1; fi
  fi
  "$1/bin/switch-to-configuration" switch || rc=1
  if [ -n "$stays" ]; then loginctl disable-linger root || true; fi
  [ "$rc" = 0 ] || return 1
  switched "$from" "$1"
}
healthy() {
  local end=$((SECONDS + health_seconds))
  while [ "$SECONDS" -lt "$end" ]; do
    if well; then
      # Not just the last word of something that is ending.
      sleep 5
      if well; then return 0; fi
    fi
    sleep 1
  done
  return 1
}

why=
before_switch
echo "updating: $previous -> $next"
if ! switch "$next"; then
  why="not everything of it could be started"
elif healthy; then
  echo "$want" >"$state/applied"
  rm -f "$state"/failed*
  echo "updated"
  restart_for_kernel
  exit 0
fi

echo "the new version does not work here${why:+: $why}; going back" >&2
switch "$previous" || true
restore_lock
if healthy; then
  echo "$want" >"$state/failed"
else
  # The old system is not well either: the control plane or the network is
  # away, say, which says nothing about the new one.
  echo "the previous version is not well either; trying again later" >&2
fi
exit 1
