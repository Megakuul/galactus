#!/usr/bin/env bash
# Renews the programs the Linux helper carries (internal/node/tools), from the
# nixpkgs this repository is locked to. With --check it only compares them:
# --check DIR takes programs that are already built.
set -euo pipefail
cd "$(dirname "$0")/.."

check=
built=
if [ "${1:-}" = --check ]; then
  check=1
  built=${2:-}
fi
[ -n "$built" ] || built=$(nix build --no-link --print-out-paths .#galactus-node-tools)

bad=0
for arch in amd64 arm64; do
  for tool in bwrap pasta; do
    into=internal/node/tools/$tool-$arch.gz
    if [ -n "$check" ]; then
      gzip -dc "$into" | cmp - "$built/$arch/$tool" || bad=1
    else
      gzip -n -9 <"$built/$arch/$tool" >"$into"
      ls -l "$into"
    fi
  done
done
if [ "$bad" = 1 ]; then
  echo "the programs in internal/node/tools are not those of the locked nixpkgs; run: just node-tools" >&2
  exit 1
fi
