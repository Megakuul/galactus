#!/usr/bin/env bash
# Time what a one-file change costs to rebuild through the flake.
#
#   tools/measure-rebuild.sh [ATTR...]      (default: galactusd galactus galactus-node)
#
# Works on a copy of the tree. Builds everything once, then for each probe
# file changes the code of that one file, rebuilds and prints the wall time
# and how many derivations Nix had to build. Each probe is run three times
# with a different change, so nothing comes from the store.
set -euo pipefail

cd "$(dirname "$0")/.."
attrs=("$@")
[ $# -gt 0 ] || attrs=(galactusd galactus galactus-node)

# From "nothing imports it" to "nearly everything imports it".
probes=(cmd/galactusd/main.go internal/session/queue.go internal/store/store.go internal/core/core.go)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
tar --exclude=.git --exclude=.direnv --exclude='result*' -cf - . | tar -xf - -C "$work"
cd "$work"

build() {
	local refs=()
	for a in "${attrs[@]}"; do refs+=("path:$work#$a"); done
	nix build --no-link -L "${refs[@]}" 2>"$work.log" || { tail -50 "$work.log" >&2; exit 1; }
}
timed() {
	local start end built
	start=$(date +%s.%N)
	build
	end=$(date +%s.%N)
	built=$(grep -oE '^(building|copying path) .*' "$work.log" | grep -c '^building' || true)
	awk -v l="$1" -v s="$start" -v e="$end" -v b="$built" 'BEGIN { printf "%-34s %7.1f s   %s built\n", l, e - s, b }'
}

echo "cores: $(nproc), nix: $(nix --version), attrs: ${attrs[*]}"
timed "first build (may use the store)"
timed "no change"
for f in "${probes[@]}"; do
	for i in 1 2 3; do
		printf '\nfunc init() { _ = "%s-%s" }\n' "$(date +%s%N)" "$i" >>"$f"
		timed "$f #$i"
	done
done
