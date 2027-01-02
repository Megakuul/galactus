# shellcheck shell=bash
# The self-update (self-update.nix), which sets before this:
#   flake input attr   what to update and build
#   health_url health_retries
#   state              directory of what is remembered between runs
#   system profile     the running system and the system profile
# and sources prune-generations.sh. checks.self-update runs it with stand-ins.
#
# $state/status.json tells galactusd how the update is going, for Fleet >
# This server (core.ServerUpdate). It is for display: failing to write it must
# never make an update fail.
mkdir -p "$state"
status=$state/status.json

# note JQ-FILTER [jq options]: changes the status; $now is the time.
note() {
  local filter=$1 old='{}'
  shift
  if jq -e 'type == "object"' "$status" >/dev/null 2>&1; then old=$(cat "$status"); fi
  if ! { jq --arg now "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$@" "$filter" <<<"$old" >"$status.new" \
    && chmod 0644 "$status.new" && mv "$status.new" "$status"; }; then
    echo "could not write $status" >&2
  fi
}

# phase NAME: what is being done now.
phase() { note '.phase = $p | .phase_since = $now' --arg p "$1"; }

# failed STEP [LOG]: the update to $after failed at build, switch or health.
failed() {
  local log=""
  if [ -n "${2:-}" ]; then log=$(tail -n 25 "$2" | tail -c 4000) || true; fi
  note '.failed = {commit: $c, step: $s, at: $now, log: $l}' --arg c "$after" --arg s "$1" --arg l "$log"
}

# The revision in the lock file as a version of the status.
locked() {
  nix flake metadata --json "$flake" 2>/dev/null | jq -c --arg i "$input" '
    .locks.nodes[$i] | {
      commit: (.locked.rev // .locked.narHash // ""),
      committed_at: (if .locked.lastModified then .locked.lastModified | todate else null end),
      repository: (if .locked.type == "github" and (.locked.host // "github.com") == "github.com"
        then "https://github.com/\(.locked.owner)/\(.locked.repo)" else "" end),
      branch: (.original.ref // "")
    } | with_entries(select(.value != null))'
}
commit_of() { jq -r '.commit // empty' <<<"${1:-null}"; }

healthy() {
  # The unit must be running and the health endpoint must answer.
  for _ in $(seq 1 "$health_retries"); do
    if systemctl is-active --quiet galactus.service \
      && curl -fsS -m 5 "$health_url" >/dev/null; then
      return 0
    fi
    sleep 5
  done
  return 1
}

# Nix remembers every flake it ever fetched or evaluated, and an update brings
# several. It fetches again what it needs.
trim_cache() {
  local dir=${XDG_CACHE_HOME:-${HOME:-/root}/.cache}/nix size
  size=$(du -sm "$dir" 2>/dev/null | cut -f1) || size=0
  if [ "${size:-0}" -gt 2048 ]; then
    echo "deleting $size MB that Nix kept of earlier updates"
    rm -rf "$dir" || true
  fi
}

restore_lock() { cp "$state/flake.lock.before" "$flake/flake.lock"; }

# However this ends, nothing is going on afterwards. An update that was cut off
# (the server shuts down) puts the lock file back: with the new revision in it
# the next run would find nothing to do.
unsettled=
tried=
finish() {
  if [ -n "$unsettled" ]; then restore_lock || true; fi
  if [ -n "$tried" ]; then trim_cache; fi
  note 'del(.phase, .phase_since, .target)'
}
trap finish EXIT

phase checking
old=$(locked) || old=
before=$(commit_of "$old")
cp "$flake/flake.lock" "$state/flake.lock.before"

# --refresh: without it Nix reuses its cached answer for the branch for
# up to an hour and reports "up to date" right after a push.
unsettled=1
if ! nix flake update "$input" --flake "$flake" --refresh 2>&1 | tee "$state/check.log"; then
  note '.check_error = $l' --arg l "$(tail -n 5 "$state/check.log" | tail -c 1000)"
  exit 1
fi
new=$(locked)
after=$(commit_of "$new")
note '.checked_at = $now | del(.check_error)'

if [ "$before" = "$after" ]; then
  unsettled=
  note '.current = $v | del(.failed)' --argjson v "$new"
  echo "up to date at ${after:-unknown}"
  exit 0
fi
if [ -n "$old" ]; then note '.current = $v' --argjson v "$old"; fi
if [ -f "$state/failed" ] && [ "$(cat "$state/failed")" = "$after" ]; then
  echo "revision $after failed before; waiting for a newer one"
  exit 0
fi

tried=1
echo "updating $input: ${before:-unknown} -> $after"
previous=$(readlink -f "$system")

note '.target = $v' --argjson v "$new"
phase building
if ! nixos-rebuild build --flake "$flake#$attr" 2>&1 | tee "$state/build.log"; then
  echo "build of $after failed; staying on $before"
  echo "$after" > "$state/failed"
  failed build "$state/build.log"
  exit 1
fi

phase switching
step=switch
# Not through a pipe: what the activation starts could keep it open.
if nixos-rebuild switch --flake "$flake#$attr" && step=health && healthy; then
  unsettled=
  echo "now running $after"
  echo "$after" > "$state/current"
  rm -f "$state/failed"
  note '.current = $v | .updated_at = $now | del(.failed, .phase, .phase_since, .target)' --argjson v "$new"
  # Every update adds a system, which would fill the disk (D87).
  garbage_log=$state/garbage.log
  rm -f "$garbage_log"
  prune_generations "$profile"
  if grep -q freed "$garbage_log" 2>/dev/null; then
    note '.collected = {at: $now, said: $s}' --arg s "$(grep freed "$garbage_log" | tail -n 1)"
  fi
  exit 0
fi

echo "revision $after is not healthy; switching back to $previous"
echo "$after" > "$state/failed"
failed "$step"
phase reverting
restore_lock
"$previous/bin/switch-to-configuration" switch || true
nix-env --profile "$profile" --set "$previous" || true
if healthy; then
  echo "back on the previous system"
else
  echo "the previous system is not healthy either; needs attention"
  note '.failed.stuck = true'
fi
exit 1
