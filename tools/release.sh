#!/usr/bin/env bash
# Build the release binaries through the flake into a directory, named the
# way packaging/linux/install.sh expects them (galactus-node-linux-amd64,
# ...), add the packaging files, and write SHA256SUMS.
#
#   tools/release.sh [DIR]          (default dist/)
#
# On x86_64-linux it also adds the cross-built galactus-node for every
# target the flake defines (packages.*.galactus-node-<os>-<arch>). Run it on
# each Linux system you release for and merge the directories; rerun
# `tools/release.sh --sums DIR` on the merged directory.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

sums() {
	local list
	list=$(cd "$1" && find . -maxdepth 1 -type f ! -name SHA256SUMS -printf '%P\n' | LC_ALL=C sort | xargs -r sha256sum)
	printf '%s\n' "$list" >"$1/SHA256SUMS"
	echo "wrote $1/SHA256SUMS"
}

if [ "${1:-}" = --sums ]; then
	sums "${2:?usage: tools/release.sh --sums DIR}"
	exit 0
fi

out=${1:-dist}
mkdir -p "$out"
system=$(nix eval --raw --impure --expr builtins.currentSystem)
case $system in
x86_64-linux) suffix=linux-amd64 ;;
aarch64-linux) suffix=linux-arm64 ;;
*)
	echo "release: unsupported system $system" >&2
	exit 1
	;;
esac

# attr -> file name in the release
declare -A assets=([galactus]="galactus-$suffix")
case $system in *-linux) assets[galactusd]="galactusd-$suffix" ;; esac

if [ "$system" = x86_64-linux ]; then
	mapfile -t cross < <(nix eval --json ".#packages.$system" --apply 'ps: builtins.filter (n: builtins.match "galactus-node-[a-z]+-[a-z0-9]+" n != null) (builtins.attrNames ps)' | tr -d '[]"' | tr , '\n')
	for a in "${cross[@]}"; do assets[$a]=$a; done
else
	assets[galactus-node]="galactus-node-$suffix"
fi

for attr in "${!assets[@]}"; do
	path=$(nix build -L --no-link --print-out-paths ".#packages.$system.$attr")
	exe=$(nix eval --raw ".#packages.$system.$attr.exe")
	name=${assets[$attr]}
	case $exe in *.exe) name=$name.exe ;; esac
	install -m 0755 "$path/bin/$exe" "$out/$name"
	echo "$out/$name"
done

if [ -d packaging/linux ] && [[ $system == *-linux ]]; then
	for f in packaging/linux/*; do
		install -m 0644 "$f" "$out/$(basename "$f")"
	done
	chmod 0755 "$out"/*.sh 2>/dev/null || true
fi

sums "$out"
