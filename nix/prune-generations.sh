# shellcheck shell=bash
# prune_generations PROFILE: keeps the newest five generations of a system
# profile and deletes what only older ones needed. Used by self-update.nix
# after an update that works; nothing here may make that update fail.
prune_generations() {
  if ! nix-env --profile "$1" --delete-generations +5; then
    echo "could not delete old system generations" >&2
    return 0
  fi
  # The boot menu must not offer what is about to be deleted.
  if ! "$1/bin/switch-to-configuration" boot; then
    echo "could not write the boot menu; not collecting garbage" >&2
    return 0
  fi
  # What it says at the end, for the console.
  nix-collect-garbage 2>&1 | tee "${garbage_log:-/dev/null}" || echo "could not collect garbage" >&2
}
