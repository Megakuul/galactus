#!/bin/sh
# Static checks of the packaging files, for maintainers and release.sh:
#   - shellcheck on every shell script
#   - the unit and plist embedded in the installers are identical to the
#     stand-alone files (one is edited, the other must follow)
#   - systemd-analyze verify on the unit, xmllint on the plist
# Tools come from nixpkgs; nothing is installed. The PowerShell scripts are
# checked separately (docs/node-install.md, "For maintainers"), because
# PSScriptAnalyzer has to be downloaded from the PowerShell Gallery.

set -eu
cd "$(dirname "$0")"

fail=0
check() {
	if "$@"; then
		printf 'ok    %s\n' "$*"
	else
		printf 'FAIL  %s\n' "$*"
		fail=1
	fi
}

# shellcheck disable=SC2329 # called through check "$@"
nixrun() {
	pkg=$1
	shift
	nix shell "nixpkgs#$pkg" -c "$@"
}

check nixrun shellcheck shellcheck -s sh get.sh linux/install.sh linux/uninstall.sh macos/install.sh macos/uninstall.sh node-assets.sh release.sh check.sh

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

sh linux/install.sh --print-unit >"$tmp/unit"
check cmp -s "$tmp/unit" linux/galactus-node.service
sh macos/install.sh --print-plist >"$tmp/plist"
check cmp -s "$tmp/plist" macos/org.galactus.node.plist

# systemd-analyze wants the ExecStart binary to exist; point it at a stub.
if command -v systemd-analyze >/dev/null 2>&1; then
	printf '#!/bin/sh\n' >"$tmp/galactus-node"
	chmod +x "$tmp/galactus-node"
	sed "s|^ExecStart=.*|ExecStart=$tmp/galactus-node run|" linux/galactus-node.service >"$tmp/galactus-node.service"
	check systemd-analyze verify --man=no "$tmp/galactus-node.service"
else
	echo "skip  systemd-analyze (not on this machine)"
fi
check nixrun libxml2 xmllint --noout macos/org.galactus.node.plist

exit $fail
