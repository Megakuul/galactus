#!/usr/bin/env bash
# Recompute the single vendorHash in nix/package.nix after Go dependencies
# changed. Run from anywhere inside the repository:
#
#   nix/update-vendor-hash.sh
#
# Precondition: every Go file, go.mod and go.sum is tracked by git
# (`git add`), because flakes only see tracked files.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
file=nix/package.nix

set_hash() {
  sed -i -E "s|^(  vendorHash = ).*;|\1$1;|" "$file"
}

old=$(grep -E '^  vendorHash = ' "$file")
set_hash 'lib.fakeHash'

log=$(nix build --no-link .#galactusd.goModules 2>&1) && status=0 || status=$?

if got=$(grep -oE 'got: +sha256-[A-Za-z0-9+/=]+' <<<"$log" | awk '{print $2}') && [ -n "$got" ]; then
  set_hash "\"$got\""
elif grep -q 'vendor folder is empty' <<<"$log"; then
  set_hash 'null'
  got=null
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
nix build --no-link .#galactusd .#galactus-node .#galactus
