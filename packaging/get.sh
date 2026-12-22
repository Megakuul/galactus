#!/bin/sh
# Turn this Linux machine or Mac into a Galactus node, without Nix:
#
#   curl -fsSL https://raw.githubusercontent.com/megakuul/galactus/main/packaging/get.sh | sh -s -- \
#     --url https://galactus.example.org:8421 --token <one-time token>
#
# The control panel (Fleet, Add a node) shows this command with both filled
# in. Run it as the user whose compute the node lends, not as root. It
#   1. downloads the helper for this machine and its checksums from the
#      project's release, and refuses a file that does not match;
#   2. on Linux runs packaging/linux/install.sh from the same release, which
#      prepares rootless containers and enforced limits (it asks for sudo and
#      says why); on macOS puts the helper into ~/.local/bin;
#   3. runs `galactus-node setup` with the options given here: enrolment,
#      background service, no sleep with the lid closed, tray icon.
# Run it again, without options, to update.
#
# The checksums come from the same place as the files. They catch a broken
# download, not a compromised release.
#
# GALACTUS_RELEASE: another release to install from (a URL).

set -eu

# In a function, so that a download of this script that breaks off halfway
# runs nothing.
main() {
	base=${GALACTUS_RELEASE:-https://github.com/megakuul/galactus/releases/download/node}

	[ "$(id -u)" != 0 ] || die "run this as the user the helper should run as, not as root (it calls sudo where it must)"
	case $(uname -s) in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) die "this script is for Linux and macOS; on Windows, run galactus-node-windows-amd64.exe from $base" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "there is no helper for the processor $(uname -m)" ;;
	esac
	if [ -e /etc/NIXOS ]; then
		die "this is NixOS: use 'nix run github:megakuul/galactus#galactus-node -- setup' or the module services.galactus-node (docs/node-install.md)"
	fi

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT INT TERM
	name=galactus-node-$os-$arch
	fetch SHA256SUMS
	fetch "$name"
	verify "$name"
	chmod 0755 "$tmp/$name"
	if [ "$os" = linux ]; then
		fetch galactus-node-packaging.tar.gz
		verify galactus-node-packaging.tar.gz
		tar -xzf "$tmp/galactus-node-packaging.tar.gz" -C "$tmp"
		sh "$tmp/galactus-node-packaging/packaging/linux/install.sh" --no-service --binary "$tmp/$name"
	else
		mkdir -p "$HOME/.local/bin"
		# A new file and a rename: macOS kills a program whose file changes.
		cp "$tmp/$name" "$HOME/.local/bin/galactus-node.new"
		mv -f "$HOME/.local/bin/galactus-node.new" "$HOME/.local/bin/galactus-node"
		say "installed $HOME/.local/bin/galactus-node"
	fi
	say ""
	"$HOME/.local/bin/galactus-node" setup "$@"
}

say() { printf '%s\n' "$*"; }
die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

fetch() {
	say "downloading $base/$1"
	if command -v curl >/dev/null 2>&1; then
		curl --fail --location --silent --show-error --output "$tmp/$1" "$base/$1"
	elif command -v wget >/dev/null 2>&1; then
		wget --quiet --output-document="$tmp/$1" "$base/$1"
	else
		die "neither curl nor wget is installed"
	fi || die "cannot download $base/$1"
}

verify() {
	want=$(awk -v f="$1" '$2 == f { print $1 }' "$tmp/SHA256SUMS")
	if command -v sha256sum >/dev/null 2>&1; then
		got=$(sha256sum "$tmp/$1" | cut -d ' ' -f 1)
	else
		got=$(shasum -a 256 "$tmp/$1" | cut -d ' ' -f 1)
	fi
	# A release is replaced file by file, so this can also mean "right now".
	[ -n "$want" ] && [ "$got" = "$want" ] || die "the checksum of $1 does not match (a new release may just be appearing: try again in a minute)"
}

main "$@"
