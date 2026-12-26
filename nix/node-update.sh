# The update timer of nix/node-update.nix. Everything it knows about the
# machine comes in variables, so that cmd/galactus-node/nixtimer_test.go can
# run it with stand-ins.
#
#   FLAKE ATTRIBUTE INPUT REPOSITORY   the machine's configuration
#   NODE_USER HELPER STATUS            the node, and its status file
#   CHECK_USER                         who asks for the release: nobody else's user
#   STATE CURRENT_SYSTEM POSTPONE_MINUTES HEALTH_SECONDS

mkdir -p "$STATE"
exec 9>"$STATE/lock"
flock -n 9 || exit 0

node_value() { jq -r "$1" "$STATUS" 2>/dev/null || true; }
connected() {
  local pid
  pid=$(node_value '.pid // empty')
  [ -n "$pid" ] && [ -d "/proc/$pid" ] && [ "$(node_value .connected)" = true ]
}

# The installed helper is asked, because it holds the keys: it answers only
# with a release whose signature is good. The revision is what is signed.
# Not as the node's user: jobs without isolation are that user too, and could
# change what this process says. It needs nothing of the node, so it gets an
# empty state directory.
release=$(runuser -u "$CHECK_USER" -- "$HELPER" update --json --state-dir /var/empty)
if [ "$(jq -r .newer <<<"$release")" != true ]; then exit 0; fi
commit=$(jq -r .commit <<<"$release")
version=$(jq -r .version <<<"$release")
if ! [[ "$commit" =~ ^[0-9a-f]{40}$ ]]; then
  echo "the release names no revision: $commit" >&2
  exit 1
fi
if [ "$(cat "$STATE/failed" 2>/dev/null)" = "$commit" ]; then
  echo "version $version did not work here before; waiting for another one"
  exit 0
fi

system="$FLAKE#nixosConfigurations.\"$ATTRIBUTE\".config.system.build.toplevel"
current=$(readlink -f "$CURRENT_SYSTEM")

# Only the helper is to change. If the files hold something that is not in use,
# switching it on is up to whoever wrote it.
base=$(nix build --no-link --print-out-paths --no-write-lock-file "$system")
if [ "$current" != "$base" ] && [ "$(cat "$STATE/applied" 2>/dev/null)" != "$base $current" ]; then
  echo "version $version is available, but $FLAKE is not what this machine runs: run nixos-rebuild switch first" >&2
  exit 1
fi

next=$(nix build --no-link --print-out-paths --no-write-lock-file --override-input "$INPUT" "$REPOSITORY/$commit" "$system")
if [ "$next" = "$current" ]; then
  echo "input \"$INPUT\" of $FLAKE does not provide the helper: nothing changed" >&2
  exit 1
fi

if connected && [ "$(node_value '.running_jobs // 0')" -gt 0 ]; then
  [ -f "$STATE/postponed" ] || touch "$STATE/postponed"
  if [ -z "$(find "$STATE/postponed" -mmin "+$POSTPONE_MINUTES")" ]; then
    echo "version $version waits for the running jobs to end"
    exit 0
  fi
  echo "jobs have been running for $POSTPONE_MINUTES minutes; updating all the same"
fi
rm -f "$STATE/postponed"

switch() {
  nix-env --profile /nix/var/nix/profiles/system --set "$1"
  "$1/bin/switch-to-configuration" switch || return 1
  # A switch leaves the services of users alone.
  systemctl --user --machine="$NODE_USER@" daemon-reload
  systemctl --user --machine="$NODE_USER@" restart galactus-node.service
}
# A node that was connected has to connect again.
healthy() {
  [ "$was_connected" = 1 ] || return 0
  local _
  for _ in $(seq "$HEALTH_SECONDS"); do
    if connected; then
      # Not just the last word of a helper that is ending.
      sleep 5
      if connected; then return 0; fi
    fi
    sleep 1
  done
  return 1
}

was_connected=0
if connected; then was_connected=1; fi
echo "updating the helper to $version ($commit)"
if switch "$next" && healthy; then
  echo "$base $next" >"$STATE/applied"
  rm -f "$STATE/failed"
  echo "updated"
  exit 0
fi

echo "version $version does not work here; going back" >&2
switch "$current" || true
if healthy; then
  echo "$commit" >"$STATE/failed"
else
  # The old one does not connect either: the network or the control plane is
  # away, which says nothing about the new version.
  echo "the version before does not connect either; trying again later" >&2
fi
exit 1
