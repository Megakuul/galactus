#!/bin/sh
# Remove the Galactus node helper that install.sh set up, as the same user.
#
# Usage:
#   sh uninstall.sh              stop and remove the service and the binary
#   sh uninstall.sh --purge      also delete the enrolment and all workspaces
#   sh uninstall.sh --system     also undo the root steps (linger, the
#                                delegation drop-in); asks sudo
#
# Kept unless you ask: the enrolment (so a reinstall reconnects as the same
# node), linger and delegation (other user services may rely on them), and
# always: subordinate uid/gid ranges and group memberships (other software
# uses them; remove by hand if you know they are unused).
#
# The node stays listed on the control plane until you delete it in the web
# UI (Nodes). Its certificate is useless without the key that --purge deletes.

set -eu

PURGE=0
SYSTEM=0
while [ $# -gt 0 ]; do
	case $1 in
	--purge) PURGE=1 ;;
	--system) SYSTEM=1 ;;
	-h | --help)
		sed -n '/^# Usage/,/^# UI/p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	*)
		printf 'error: unknown option %s\n' "$1" >&2
		exit 1
		;;
	esac
	shift
done

[ "$(id -u)" != 0 ] || {
	echo "error: run this as the user the helper ran as, not as root" >&2
	exit 1
}
ME=$(id -un)
MYUID=$(id -u)
: "${XDG_RUNTIME_DIR:=/run/user/$MYUID}"
export XDG_RUNTIME_DIR

UNIT=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/galactus-node.service
if systemctl --user show-environment >/dev/null 2>&1; then
	# Stopping lets the helper end its jobs and report them.
	systemctl --user disable --now galactus-node.service 2>/dev/null || true
fi
if [ -e "$UNIT" ] || [ -d "$UNIT.d" ]; then
	rm -rf "$UNIT" "$UNIT.d"
	echo "removed $UNIT"
	systemctl --user daemon-reload 2>/dev/null || true
fi

if [ -e "$HOME/.local/bin/galactus-node" ]; then
	rm -f "$HOME/.local/bin/galactus-node"
	echo "removed $HOME/.local/bin/galactus-node"
fi
if [ -e /usr/local/bin/galactus-node ]; then
	echo "removing /usr/local/bin/galactus-node (owned by root: sudo)"
	sudo rm -f /usr/local/bin/galactus-node
fi

STATE_DIR=${XDG_STATE_HOME:-$HOME/.local/state}/galactus-node
if [ "$PURGE" = 1 ] && [ -d "$STATE_DIR" ]; then
	# A container job can leave files owned by one of your subordinate ids
	# in its workspace; only `podman unshare` (your user namespace) can
	# delete those without root.
	if command -v podman >/dev/null 2>&1; then
		podman unshare rm -rf "$STATE_DIR" 2>/dev/null || rm -rf "$STATE_DIR"
	else
		rm -rf "$STATE_DIR"
	fi
	echo "removed $STATE_DIR (enrolment, workspaces, build caches)"
elif [ -d "$STATE_DIR" ]; then
	echo "kept $STATE_DIR (enrolment and workspaces; --purge deletes it)"
fi

if [ "$SYSTEM" = 1 ]; then
	echo "undoing linger for $ME and the delegation drop-in (sudo)"
	sudo loginctl disable-linger "$ME"
	if [ -e /etc/systemd/system/user@.service.d/galactus-node-delegate.conf ]; then
		sudo rm -f /etc/systemd/system/user@.service.d/galactus-node-delegate.conf
		sudo rmdir /etc/systemd/system/user@.service.d 2>/dev/null || true
		sudo systemctl daemon-reload
	fi
else
	echo "kept linger and cgroup delegation (--system undoes them)"
fi
echo "Delete the node in the web UI (Nodes) if it should not come back."
