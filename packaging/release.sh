#!/bin/sh
# Build the node helper for every supported platform through the flake,
# collect the binaries under stable names, write SHA256SUMS, and optionally
# publish a GitHub release.
#
# Usage, from anywhere in the repository, on x86_64-linux or aarch64-linux
# with Nix (the cross builds need no other toolchain: CGO_ENABLED=0):
#
#   packaging/release.sh                         build into ./dist
#   packaging/release.sh --out /tmp/rel          build elsewhere
#   packaging/release.sh --release v0.1.0        also: gh release create
#   packaging/release.sh --release v0.1.0 --draft
#
# Output (names without a version, so that
# https://github.com/<owner>/galactus/releases/latest/download/<name> is a
# stable URL for the installers):
#   galactus-node-linux-amd64        galactus-node-linux-arm64
#   galactus-node-darwin-amd64       galactus-node-darwin-arm64
#   galactus-node-windows-amd64.exe  galactus-node-windows-arm64.exe
#   galactus-node-packaging.tar.gz   the installers (packaging/ and
#                                    docs/node-install.md), reproducible
#   SHA256SUMS                       `sha256sum -c SHA256SUMS` checks them all
#
# The binaries' version string is the flake's (0.1.0-<git rev>); a release
# requires a clean tree so that it never says "dirty".

set -eu

OUT=dist
TAG=
DRAFT=
while [ $# -gt 0 ]; do
	case $1 in
	--out) OUT=${2:?--out needs a directory}; shift 2 ;;
	--release) TAG=${2:?--release needs a tag}; shift 2 ;;
	--draft) DRAFT=--draft; shift ;;
	-h | --help) sed -n '/^# Usage/,/^# requires/p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
	*) echo "error: unknown option $1" >&2; exit 1 ;;
	esac
done

ROOT=$(git -C "$(dirname "$0")" rev-parse --show-toplevel)
cd "$ROOT"

if [ -n "$TAG" ]; then
	command -v gh >/dev/null 2>&1 || { echo "error: --release needs the GitHub CLI (gh)" >&2; exit 1; }
	if [ -n "$(git status --porcelain)" ]; then
		echo "error: the working tree has changes; a release must be built from a clean commit" >&2
		exit 1
	fi
fi

echo "==> static checks of the installers"
sh packaging/check.sh

VERSION=$(nix eval --raw .#galactus-node.version)
echo "==> building galactus-node $VERSION"

mkdir -p "$OUT"
rm -f "$OUT"/galactus-node-* "$OUT/SHA256SUMS"

for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64 windows-amd64 windows-arm64; do
	case $target in windows-*) exe=galactus-node.exe ext=.exe ;; *) exe=galactus-node ext= ;; esac
	echo "--> .#galactus-node-$target"
	path=$(nix build --no-link --print-out-paths ".#galactus-node-$target")
	# install, not cp: store files are read-only and dated 1970.
	install -m 0755 "$path/bin/$exe" "$OUT/galactus-node-$target$ext"
done

# The native package is what `nix run`/`nix profile install` give; build it
# too so a release never ships cross builds of a tree whose native build
# fails, and use it to check the version the binaries report.
native=$(nix build --no-link --print-out-paths .#galactus-node)
reported=$("$native/bin/galactus-node" version)
[ "$reported" = "$VERSION" ] || { echo "error: the binary reports $reported, the flake says $VERSION" >&2; exit 1; }

# A reproducible archive of the installers: sorted names, fixed owner and
# time, no gzip timestamp. Needs GNU tar (on macOS: nix shell nixpkgs#gnutar).
tar --version 2>/dev/null | grep -q 'GNU tar' || { echo "error: GNU tar is needed for a reproducible archive" >&2; exit 1; }
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner --format=gnu --mode='u+rw,go=rX' \
	--transform 's|^|galactus-node-packaging/|' \
	-cf - packaging/linux packaging/macos packaging/windows docs/node-install.md |
	gzip -n -9 >"$OUT/galactus-node-packaging.tar.gz"

(cd "$OUT" && sha256sum galactus-node-* >SHA256SUMS)
echo "==> $OUT"
cat "$OUT/SHA256SUMS"

if [ -n "$TAG" ]; then
	notes=$(mktemp)
	trap 'rm -f "$notes"' EXIT
	{
		echo "Node helper $VERSION. Installation: docs/node-install.md."
		echo
		echo "Linux:   sh install.sh --url <URL of galactus-node-linux-amd64> --sha256 <its sum below>"
		echo "macOS:   sh install.sh --url <URL of galactus-node-darwin-arm64> --sha256 <its sum below>"
		echo "Windows: powershell -ExecutionPolicy Bypass -File install.ps1 -Url <URL of galactus-node-windows-amd64.exe> -Sha256 <its sum below>"
		echo
		echo "The installers are in galactus-node-packaging.tar.gz. The binaries are not code-signed."
		echo
		echo '```'
		cat "$OUT/SHA256SUMS"
		echo '```'
	} >"$notes"
	# shellcheck disable=SC2086 # $DRAFT is empty or one flag
	gh release create "$TAG" $DRAFT --verify-tag --title "galactus-node $TAG" --notes-file "$notes" \
		"$OUT"/galactus-node-* "$OUT/SHA256SUMS"
fi
