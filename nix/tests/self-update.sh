# Runs self-update.sh ($1) with stand-ins on PATH. See checks.nix.
# shellcheck shell=bash disable=SC2034
set -euo pipefail
script=$1
dir=$(mktemp -d)
mkdir -p "$dir/bin" "$dir/flake" "$dir/old/bin"
export dir

stub() { { echo "#!$BASH"; echo 'set -eu'; cat; } > "$dir/bin/$1"; chmod +x "$dir/bin/$1"; }
# The lock file of the stand-in holds only the revision.
stub nix <<'E'
case "$2" in
metadata) jq -n --arg r "$(cat "$dir/flake/flake.lock")" '{locks: {nodes: {galactus: {
  locked: {rev: $r, lastModified: 1766570000, type: "github", owner: "o", repo: "r"}, original: {ref: "main"}}}}}' ;;
update) [ -z "${OFFLINE:-}" ] || { echo "could not resolve host" >&2; exit 1; }
  cp "$dir/remote" "$dir/flake/flake.lock" ;;
esac
E
stub nixos-rebuild <<'E'
jq -r '"\($p) \(.phase) \(.target.commit)"' --arg p "$1" "$dir/state/status.json" >> "$dir/calls"
if [ "$1" = build ] && [ -n "${CUT:-}" ]; then kill -TERM "$(cat "$dir/pid")"; sleep 1; fi
if [ "$1" = "${FAIL:-}" ]; then echo "error: $1 broke" >&2; exit 1; fi
E
stub systemctl <<<'true'
stub curl <<'E'
if [ -n "${SICK:-}" ]; then
  [ "$SICK" = once ] && [ -e "$dir/reverted" ] || exit 1
fi
E
stub sleep <<<'true'
stub nix-env <<<'true'
{ echo "#!$BASH"; echo 'touch "$dir/reverted"'; } > "$dir/old/bin/switch-to-configuration"
chmod +x "$dir/old/bin/switch-to-configuration"

# run EXPECTED-EXIT [VAR=VALUE...]
run() {
  local want=$1 got=0
  shift
  rm -f "$dir/calls" "$dir/reverted"
  env "$@" PATH="$dir/bin:$PATH" "$BASH" -euo pipefail -c '
    echo $$ > "$dir/pid"
    flake=$dir/flake input=galactus attr=x health_url=x health_retries=2
    state=$dir/state system=$dir/old profile=$dir/profile
    prune_generations() { jq -e "has(\"phase\") | not" "$state/status.json" >/dev/null; echo pruned >> "$dir/calls"; echo "7 store paths deleted, 1.5 GiB freed" > "$garbage_log"; }
    source "$1"' self-update "$script" > "$dir/out" 2>&1 || got=$?
  if [ "$got" != "$want" ]; then cat "$dir/out"; echo "exit code $got, not $want ($*)"; exit 1; fi
}
# is JQ-CONDITION: about the status.
is() { jq -e "$1" "$dir/state/status.json" >/dev/null || { echo "not so: $1"; cat "$dir/state/status.json" "$dir/out"; exit 1; }; }
lock() { [ "$(cat "$dir/flake/flake.lock")" = "$1" ] || { echo "the lock file is not at $1"; exit 1; }; }
idle='(has("phase") or has("target") | not)'

echo a > "$dir/remote"; echo a > "$dir/flake/flake.lock"
run 0
is "$idle"' and .current.commit == "a" and .current.repository == "https://github.com/o/r" and .current.branch == "main"
  and (.current.committed_at | startswith("2025-")) and has("checked_at") and (has("updated_at") | not)'
[ "$(stat -c %a "$dir/state/status.json")" = 644 ]

run 1 OFFLINE=1
is "$idle"' and .current.commit == "a" and .check_error == "could not resolve host"'

echo b > "$dir/remote"
run 0
is "$idle"' and .current.commit == "b" and has("updated_at") and (has("check_error") or has("failed") | not)'
is '.collected.said == "7 store paths deleted, 1.5 GiB freed" and (.collected | has("at"))'
[ "$(tr '\n' ,  < "$dir/calls")" = "build building b,switch switching b,pruned," ]
lock b

# What Nix kept of earlier updates goes once it is large, also after a failure.
stub du <<<'printf "%s\tx\n" "${CACHE:-10}"'
mkdir -p "$dir/cache/nix"
echo c > "$dir/remote"
run 1 FAIL=build XDG_CACHE_HOME="$dir/cache"
[ -d "$dir/cache/nix" ]
rm "$dir/state/failed"
run 1 FAIL=build XDG_CACHE_HOME="$dir/cache" CACHE=3000
[ ! -e "$dir/cache/nix" ]
is "$idle"' and .current.commit == "b" and .failed.commit == "c" and .failed.step == "build" and (.failed.log | contains("build broke"))'
lock b
run 0 # not tried again, still said
[ ! -e "$dir/calls" ]
is "$idle"' and .current.commit == "b" and .failed.commit == "c"'
lock b

echo d > "$dir/remote"
run 1 SICK=once
is "$idle"' and .current.commit == "b" and .failed.commit == "d" and .failed.step == "health" and (.failed | has("stuck") | not)'
[ -e "$dir/reverted" ]
lock b

echo e > "$dir/remote"
run 1 SICK=always FAIL=switch
is '.failed.step == "switch" and .failed.stuck'

echo f > "$dir/remote"
run 143 CUT=1 # the server shuts down during the build
is "$idle"' and .current.commit == "b" and .failed.commit == "e"'
lock b
run 0 # and it is done afterwards
is "$idle"' and .current.commit == "f" and (has("failed") | not)'
lock f

echo '{"broken' > "$dir/state/status.json"
run 0
is '.current.commit == "f"'
echo "self-update: all good"
