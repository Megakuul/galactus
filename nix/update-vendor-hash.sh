#!/usr/bin/env bash
# Recompute the single vendorHash in nix/go.nix after Go dependencies changed
# (go.mod / go.sum). Run from anywhere inside the repository:
#
#   nix/update-vendor-hash.sh
#
# This is all a dependency change needs: the hash covers the downloaded
# modules, and the build caches derived from them (nix/go.nix) follow by
# themselves. Only go.mod and go.sum are hashed, so adding an import from a
# module that is already required does not change it.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
file=nix/go.nix
# path: because Nix cannot read this repository's SHA-256 git objects
# (docs/STATUS.md); it also sees files that are not yet `git add`-ed.
flake="path:$PWD"

set_hash() {
  sed -i -E "s|^(  vendorHash = ).*;|\1$1;|" "$file"
}

old=$(grep -E '^  vendorHash = ' "$file")
set_hash 'lib.fakeHash'

log=$(nix build --no-link "$flake#galactus-node.goModules" 2>&1) && status=0 || status=$?

if got=$(grep -oE 'got: +sha256-[A-Za-z0-9+/=]+' <<<"$log" | awk '{print $2}') && [ -n "$got" ]; then
  set_hash "\"$got\""
elif [ "$status" -eq 0 ]; then
  # Cannot happen with fakeHash; restore and stop.
  sed -i -E "s|^  vendorHash = .*;|$old|" "$file"
  echo "unexpected: build with fakeHash succeeded" >&2
  exit 1
else
  sed -i -E "s|^  vendorHash = .*;|$old|" "$file"
  echo "$log" >&2
  echo "could not determine vendorHash (see above); left $file unchanged" >&2
  exit 1
fi

echo "vendorHash = $got"
nix build --no-link "$flake#galactus-node" "$flake#galactus"
