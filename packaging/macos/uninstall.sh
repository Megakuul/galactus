#!/bin/sh
# Remove the Galactus node helper LaunchAgent that install.sh set up.
#
# Usage:
#   sh uninstall.sh            unload the agent, remove it and the binary
#   sh uninstall.sh --purge    also delete the enrolment, workspaces and log
#
# The node stays listed on the control plane until you delete it in the web
# UI (Nodes). Permissions you granted (Screen Recording) stay listed in
# System Settings, Privacy & Security, until you remove them there.

set -eu

PURGE=0
case ${1:-} in
"") ;;
--purge) PURGE=1 ;;
-h | --help)
	sed -n '/^# Usage/,/^# System/p' "$0" | sed 's/^# \{0,1\}//'
	exit 0
	;;
*)
	echo "error: unknown option $1" >&2
	exit 1
	;;
esac

LABEL=org.galactus.node
PLIST=$HOME/Library/LaunchAgents/$LABEL.plist

# bootout sends SIGTERM: the helper stops its jobs and reports them first.
launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null && echo "unloaded $LABEL" || true
if [ -e "$PLIST" ]; then
	rm -f "$PLIST"
	echo "removed $PLIST"
fi
if [ -e "$HOME/.local/bin/galactus-node" ]; then
	rm -f "$HOME/.local/bin/galactus-node"
	echo "removed $HOME/.local/bin/galactus-node"
fi
if [ -e /usr/local/bin/galactus-node ]; then
	echo "removing /usr/local/bin/galactus-node (sudo)"
	sudo rm -f /usr/local/bin/galactus-node
fi

STATE_DIR="$HOME/Library/Application Support/galactus-node"
if [ "$PURGE" = 1 ]; then
	rm -rf "$STATE_DIR" "$HOME/Library/Logs/galactus-node.log"
	echo "removed $STATE_DIR and the log"
elif [ -d "$STATE_DIR" ]; then
	echo "kept $STATE_DIR (enrolment and workspaces; --purge deletes it)"
fi
echo "Delete the node in the web UI (Nodes) if it should not come back."
