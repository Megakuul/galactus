#!/bin/sh
# Install the Galactus node helper on a systemd-based Linux distribution
# (Debian, Ubuntu, Fedora, Arch and relatives). NixOS: use the module
# nixosModules.galactus-node instead; it does all of this declaratively.
#
# Read this before running it. It is meant to be read: every step says what
# it does and why, and every step is safe to repeat.
#
# Usage, as the user whose compute the node lends (not as root):
#
#   sh install.sh --binary ./galactus-node-linux-amd64
#   sh install.sh --url https://.../galactus-node-linux-amd64 --sha256 <hex>
#
# Options:
#   --binary PATH      install this file (add --sha256 to check it as well)
#   --url URL          download the binary over HTTPS; requires --sha256.
#                      Nothing is ever downloaded without a checksum.
#   --sha256 HEX       expected SHA-256 of the binary (64 hex digits)
#   --system-bin       install to /usr/local/bin (needs sudo) instead of
#                      ~/.local/bin
#   --node-url URL     with --token: enrol right away, e.g.
#   --token TOKEN        https://galactus.example.org:8421 and the one-time
#                        token from the web UI (Nodes, Enrol)
#   --no-service       only steps 1 to 4 (packaging/get.sh uses this and then
#                      runs `galactus-node setup`)
#   --no-sudo          never call sudo; print the root steps instead, for
#                      you or an administrator to run
#   --print-unit       print the systemd unit this script installs and exit
#   -h, --help         show this help
#
# What it does, in order:
#   1. checks the machine: systemd, cgroup v2, not root
#   2. verifies and installs the binary (atomically; a running helper keeps
#      its old copy until it restarts)
#   3. root steps, each explained before sudo asks for your password:
#      linger, cgroup controller delegation, subordinate uid/gid ranges
#   4. reports what rootless podman, GPU jobs and Nix still need, with your
#      distribution's package names; it installs no packages itself
#   5. installs and starts the user service galactus-node
#   6. prints the enrol command (or enrols, with --node-url and --token)
#
# Undo with uninstall.sh next to this file.

set -eu

UNIT_NAME=galactus-node.service
DROPIN_DIR=/etc/systemd/system/user@.service.d
DROPIN=$DROPIN_DIR/galactus-node-delegate.conf
CONTROLLERS="cpu cpuset io memory pids"

BINARY=
URL=
SHA256=
SYSTEM_BIN=0
NODE_URL=
TOKEN=
NO_SUDO=0
NO_SERVICE=0
ROOT_TODO=
NOTES=

say() { printf '%s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}
# note collects what the owner still has to do; printed at the end.
note() {
	NOTES="$NOTES
  - $*"
}

usage() {
	sed -n '/^# Usage/,/^# Undo/p' "$0" | sed 's/^# \{0,1\}//'
}

# The unit file, byte for byte the same as packaging/linux/galactus-node.service
# (packaging/check.sh verifies that). It is embedded so that this script
# works on its own; read the comments in it for what each setting is for.
print_unit() {
	cat <<'UNIT'
# galactus-node.service: the Galactus node helper as a systemd USER service.
#
# Install by hand (packaging/linux/install.sh does the same):
#   mkdir -p ~/.config/systemd/user
#   cp galactus-node.service ~/.config/systemd/user/
#   # if the binary is not /usr/local/bin/galactus-node, fix ExecStart= below
#   systemctl --user daemon-reload
#   systemctl --user enable --now galactus-node
#
# Why a user service and not a system service with User=: rootless podman
# only gets working cpu and memory limits inside the user's own systemd
# manager (user@UID.service), whose cgroup is delegated to the user. A
# system service with User= is not. So the helper runs in the user manager,
# and two root-owned settings make that work at boot and with hard limits:
#   - linger (`sudo loginctl enable-linger $USER`): the user manager, and
#     with it this service, starts at boot and survives logout;
#   - controller delegation, a drop-in for user@.service with
#     `Delegate=cpu cpuset io memory pids`: without cpu and memory there,
#     the kernel cannot enforce the core and memory limits set live in the
#     control panel, and the helper falls back to best-effort limits.
# This mirrors nix/node-module.nix, which does both on NixOS.

[Unit]
Description=Galactus node helper
Documentation=https://github.com/megakuul/galactus/blob/main/docs/node-install.md
# Before enrolment the helper exits at once; Restart= below retries it
# forever, so it must never hit the start rate limit and give up.
StartLimitIntervalSec=0

[Service]
# Edit this line if the binary lives elsewhere (~/.local/bin: use
# %h/.local/bin/galactus-node). %h is the user's home directory.
ExecStart=/usr/local/bin/galactus-node run

# The user manager's default PATH has no per-user or Nix directories. The
# helper starts podman, runs `nix develop` for projects with a flake, and
# reads hardware information with lspci, vulkaninfo and friends from PATH.
# newuidmap/newgidmap (rootless podman) are in /usr/bin on every
# distribution covered here.
Environment=PATH=%h/.local/bin:%h/.nix-profile/bin:/nix/var/nix/profiles/default/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# Without a certificate (not enrolled yet) the helper exits; retry slowly
# so that enrolling later is enough, without touching the service.
Restart=always
RestartSec=15

# The helper owns its cgroup subtree. When it runs jobs without containers
# (--mode native, or podman missing) it puts each job in a child cgroup with
# kernel-enforced limits; that needs Delegate=yes here as well as the
# controllers delegated to the user manager (see the header).
Delegate=yes

# On stop, SIGTERM only the helper: it stops its jobs itself (up to 20 s),
# reports their exits to the control plane and then exits. Everything left
# after TimeoutStopSec is killed.
KillMode=mixed
TimeoutStopSec=60

# Hardening is deliberately minimal, as in nix/node-module.nix. On Linux the
# isolation of jobs comes from rootless containers, and these common options
# would break the helper:
#   NoNewPrivileges=     newuidmap/newgidmap are setuid (or have file
#                        capabilities); rootless podman cannot map ids.
#   PrivateUsers=, ProtectSystem=, ProtectHome=, PrivateTmp=, ReadOnlyPaths=
#                        in a user manager these imply a private user
#                        namespace (systemd.exec(5)), inside which podman
#                        cannot create its own; PrivateTmp also hides the
#                        X11 socket directory /tmp/.X11-unix from GUI jobs.
#   PrivateDevices=, DevicePolicy=
#                        hide /dev/dri (GPU render nodes), /dev/nvidia*,
#                        /dev/fuse (fuse-overlayfs) and /dev/net/tun (pasta,
#                        slirp4netns).
#   RestrictNamespaces=, SystemCallFilter=, MemoryDenyWriteExecute=
#                        containers need namespaces; jobs run arbitrary
#                        toolchains, including JIT compilers.
#   ProtectControlGroups=
#                        the helper writes its delegated cgroup subtree.
# What remains is the user's own uid: the helper can do what the user can,
# and jobs can do less (only their workspace is writable).

[Install]
WantedBy=default.target
UNIT
}

# as_root runs one shell command as root through sudo, after saying why.
# With --no-sudo it only records the command for the summary at the end.
# Commands passed here contain no single quotes, so the printed form can be
# pasted as is.
as_root() {
	why=$1
	cmd=$2
	say "$why"
	if [ "$NO_SUDO" = 1 ]; then
		ROOT_TODO="$ROOT_TODO
  sudo sh -c '$cmd'"
		say "   (--no-sudo: listed at the end instead of run)"
		return 0
	fi
	say "   running: sudo sh -c '$cmd'"
	sudo sh -c "$cmd"
}

while [ $# -gt 0 ]; do
	case $1 in
	--binary) BINARY=${2:?--binary needs a path}; shift 2 ;;
	--url) URL=${2:?--url needs a URL}; shift 2 ;;
	--sha256) SHA256=${2:?--sha256 needs a value}; shift 2 ;;
	--system-bin) SYSTEM_BIN=1; shift ;;
	--node-url) NODE_URL=${2:?--node-url needs a URL}; shift 2 ;;
	--token) TOKEN=${2:?--token needs a value}; shift 2 ;;
	--no-service) NO_SERVICE=1; shift ;;
	--no-sudo) NO_SUDO=1; shift ;;
	--print-unit) print_unit; exit 0 ;;
	-h | --help) usage; exit 0 ;;
	*) die "unknown option $1 (see --help)" ;;
	esac
done

# --- 1. the machine ----------------------------------------------------------
step "Checking this machine"

[ "$(uname -s)" = Linux ] || die "this installer is for Linux; see docs/node-install.md for macOS and Windows"
# The helper must run as the person (or account) lending the machine: jobs
# see that account's caches, GPU session and display. Running it as root
# would give every job root's view of the machine.
[ "$(id -u)" != 0 ] || die "run this as the user the helper should run as, not as root (it calls sudo where it must)"
[ -d /run/systemd/system ] || die "systemd is not the init system here; the helper needs a systemd user manager"
[ -f /sys/fs/cgroup/cgroup.controllers ] || die "this machine does not use the unified cgroup v2 hierarchy, which the helper's live limits need (Debian 11+, Ubuntu 21.10+, Fedora 31+ and Arch use it by default)"
if [ -e /etc/NIXOS ]; then
	die "this is NixOS: use services.galactus-node from the flake's nixosModules.galactus-node (docs/node-install.md)"
fi

ME=$(id -un)
MYUID=$(id -u)
case $ME in
*[!A-Za-z0-9._-]*) die "user name '$ME' contains characters this script does not quote; follow docs/node-install.md by hand" ;;
esac
command -v sudo >/dev/null 2>&1 || [ "$NO_SUDO" = 1 ] || die "sudo is not installed; rerun with --no-sudo and give the printed root steps to an administrator"

# Distribution family, for package names.
DISTRO=unknown
if [ -r /etc/os-release ]; then
	# shellcheck disable=SC1091 # a system file, read for ID and ID_LIKE only
	ids=$(. /etc/os-release && printf '%s %s' "${ID:-}" "${ID_LIKE:-}")
	case " $ids " in
	*" debian "* | *" ubuntu "*) DISTRO=debian ;;
	*" fedora "* | *" rhel "* | *" centos "*) DISTRO=fedora ;;
	*" arch "*) DISTRO=arch ;;
	esac
fi
case $DISTRO in
debian) PKG_INSTALL="sudo apt install" ;;
fedora) PKG_INSTALL="sudo dnf install" ;;
arch) PKG_INSTALL="sudo pacman -S --needed" ;;
*) PKG_INSTALL="install with your package manager:" ;;
esac
# pkg maps a tool to this distribution's package name.
pkg() {
	case $DISTRO:$1 in
	debian:newuidmap) echo uidmap ;;
	fedora:newuidmap) echo shadow-utils ;;
	arch:newuidmap) echo shadow ;;
	*:pasta) echo passt ;;
	*:lspci) echo pciutils ;;
	*) echo "$1" ;;
	esac
}
say "user $ME (uid $MYUID), distribution family: $DISTRO"

# --- 2. the binary -----------------------------------------------------------
step "Verifying the helper binary"

if [ -n "$SHA256" ]; then
	SHA256=$(printf '%s' "$SHA256" | tr 'A-F' 'a-f')
	case $SHA256 in
	*[!0-9a-f]*) die "--sha256 must be 64 hex digits" ;;
	esac
	[ ${#SHA256} -eq 64 ] || die "--sha256 must be 64 hex digits"
fi
if [ -n "$URL" ] && [ -n "$BINARY" ]; then die "give either --binary or --url, not both"; fi
if [ -n "$URL" ] && [ -z "$SHA256" ]; then die "--url needs --sha256: nothing is downloaded without a checksum to check it against"; fi
case $URL in
"" | https://*) ;;
*) die "--url must be an https:// URL" ;;
esac

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT INT TERM
NEW=$TMP/galactus-node

if [ -n "$URL" ]; then
	say "downloading $URL"
	if command -v curl >/dev/null 2>&1; then
		curl --fail --location --proto '=https' --tlsv1.2 --silent --show-error --output "$NEW" "$URL"
	elif command -v wget >/dev/null 2>&1; then
		wget --https-only --quiet --output-document="$NEW" "$URL"
	else
		die "neither curl nor wget is installed"
	fi
elif [ -n "$BINARY" ]; then
	[ -f "$BINARY" ] || die "$BINARY does not exist"
	cp "$BINARY" "$NEW"
else
	# Re-running without a binary keeps the installed one: useful to redo the
	# system setup after an OS upgrade.
	if [ "$SYSTEM_BIN" = 1 ]; then dirs="/usr/local/bin $HOME/.local/bin"; else dirs="$HOME/.local/bin /usr/local/bin"; fi
	for d in $dirs; do
		if [ -x "$d/galactus-node" ]; then
			cp "$d/galactus-node" "$NEW"
			say "no --binary or --url given: keeping $d/galactus-node"
			break
		fi
	done
	[ -f "$NEW" ] || die "give --binary PATH or --url URL --sha256 HEX (see --help)"
fi

if [ -n "$SHA256" ]; then
	actual=$(sha256sum "$NEW" | cut -d ' ' -f 1)
	[ "$actual" = "$SHA256" ] || die "checksum mismatch: expected $SHA256, got $actual. Do not install this file."
	say "sha256 ok: $actual"
else
	say "no --sha256 given for a local file: not checked (sha256: $(sha256sum "$NEW" | cut -d ' ' -f 1))"
fi
chmod 0755 "$NEW"
# Running it proves it is a helper for this CPU architecture.
VERSION=$("$NEW" version 2>/dev/null) || die "the binary does not run here; is it for $(uname -m)? (release names: galactus-node-linux-amd64, galactus-node-linux-arm64)"
say "helper version $VERSION"

# --- 2b. install it ----------------------------------------------------------
step "Installing the binary"

if [ "$SYSTEM_BIN" = 1 ]; then
	BIN_DIR=/usr/local/bin
	UNIT_EXEC=/usr/local/bin/galactus-node
else
	BIN_DIR=$HOME/.local/bin
	UNIT_EXEC=%h/.local/bin/galactus-node
fi
DEST=$BIN_DIR/galactus-node

# Copy next to the destination, then rename: a running helper keeps its old
# file, and nobody ever sees a half-written one.
if [ "$SYSTEM_BIN" = 1 ]; then
	if [ "$NO_SUDO" = 1 ]; then
		cp "$NEW" "$HOME/galactus-node.new"
		ROOT_TODO="$ROOT_TODO
  sudo install -m 0755 $HOME/galactus-node.new /usr/local/bin/galactus-node"
		say "--no-sudo: copied to $HOME/galactus-node.new; install it as root (listed at the end)"
	else
		say "/usr/local/bin is owned by root: sudo installs the file there"
		sudo install -m 0755 "$NEW" "$DEST.new"
		sudo mv -f "$DEST.new" "$DEST"
	fi
else
	mkdir -p "$BIN_DIR"
	install -m 0755 "$NEW" "$DEST.new"
	mv -f "$DEST.new" "$DEST"
fi
say "installed $DEST"
case :$PATH: in
*:"$BIN_DIR":*) ;;
*) note "$BIN_DIR is not on your PATH in this shell. Most distributions add ~/.local/bin at the next login when it exists; otherwise add it to your shell's profile. Until then use the full path $DEST." ;;
esac

# --- 3. root steps -----------------------------------------------------------
step "System setup that needs root"

# 3a. Linger: start this user's systemd manager at boot and keep it running
# after logout, so the helper serves jobs without anyone being logged in.
if [ -e "/var/lib/systemd/linger/$ME" ]; then
	say "linger: already enabled for $ME"
else
	as_root "linger: lets your user services (the helper) run from boot, without a login session." \
		"loginctl enable-linger $ME"
fi

# 3b. Controller delegation. Rootless podman (and the helper's own job
# cgroups) can only enforce a controller that systemd delegates to the user
# manager. Many systemd versions delegate only memory and pids to
# user@.service; then core limits cannot be hard. The drop-in delegates all
# five. Delegate= lists from several drop-ins are merged, so this file does
# not override another one that delegates more.
delegated_now() {
	cat "/sys/fs/cgroup/user.slice/user-$MYUID.slice/user@$MYUID.service/cgroup.controllers" 2>/dev/null || true
}
missing_controllers() {
	have=" $1 "
	out=
	for c in $CONTROLLERS; do
		case $have in
		*" $c "*) ;;
		*) out="$out $c" ;;
		esac
	done
	printf '%s' "${out# }"
}
configured=$(systemctl show -p DelegateControllers --value "user@$MYUID.service" 2>/dev/null || true)
if [ -z "$(missing_controllers "$configured")" ]; then
	say "delegation: user@.service already delegates $CONTROLLERS"
else
	as_root "delegation: user@.service delegates only '${configured:-(unknown)}'; adding $CONTROLLERS so live core and memory limits are enforced by the kernel ($DROPIN)." \
		"mkdir -p $DROPIN_DIR && printf \"%s\\n\" \"# Installed by galactus-node install.sh: hand these cgroup controllers to every user manager,\" \"# so rootless podman can enforce cpu and memory limits (docs/node-install.md).\" \"[Service]\" \"Delegate=$CONTROLLERS\" > $DROPIN && systemctl daemon-reload"
fi
# What the running user manager has now. cpu and memory are the ones the
# live limits need; the others only matter for finer limits. A change to
# Delegate= reaches a user manager when it starts again.
live=$(delegated_now)
if [ -n "$live" ]; then
	say "delegation: your running user manager has: $live"
	case " $(missing_controllers "$live") " in
	*" cpu "* | *" memory "*) note "Your running user manager lacks the cpu or memory controller (it has: $live). The delegation takes effect when it restarts: log out of every session, or reboot. Until then the helper reports best-effort limits." ;;
	esac
fi

# 3c. Subordinate uid/gid ranges: rootless podman maps a container's users
# onto a range of ids that belongs to you. 65536 ids, not overlapping anyone
# else's range.
# getsubids (shadow 4.11+) also sees ranges from other sources (sssd).
has_subids() {
	if command -v getsubids >/dev/null 2>&1; then
		if [ "$1" = gid ]; then getsubids -g "$ME"; else getsubids "$ME"; fi >/dev/null 2>&1
		return
	fi
	[ "$1" = gid ] && f=/etc/subgid || f=/etc/subuid
	grep -q -e "^$ME:" -e "^$MYUID:" "$f" 2>/dev/null
}
if has_subids uid && has_subids gid; then
	say "subordinate ids: $ME has uid and gid ranges"
else
	start=$(cat /etc/subuid /etc/subgid 2>/dev/null | awk -F: 'BEGIN { m = 100000 } NF >= 3 { e = $2 + $3; if (e > m) m = e } END { print m }')
	end=$((start + 65535))
	as_root "subordinate ids: $ME has no range in /etc/subuid or /etc/subgid; adding $start-$end (after every existing range)." \
		"usermod --add-subuids $start-$end --add-subgids $start-$end $ME"
	note "Rootless podman notices new subordinate ids after: podman system migrate"
fi

# --- 4. what the runtime needs (reported, not installed) ---------------------
step "Checking what jobs need"

MISSING=
need() {
	case " $MISSING " in
	*" $(pkg "$1") "*) ;;
	*) MISSING="$MISSING $(pkg "$1")" ;;
	esac
}

if command -v podman >/dev/null 2>&1; then
	say "podman: $(podman --version 2>/dev/null)"
else
	say "podman: MISSING. The helper then isolates jobs with the bubblewrap it brings along; --isolation=strong needs podman."
	need podman
fi
# Debian ships newuidmap setuid root, Fedora with file capabilities; getcap
# is in /usr/sbin, which is not on an ordinary user's PATH everywhere.
GETCAP=$(PATH=$PATH:/usr/sbin:/sbin command -v getcap 2>/dev/null || true)
for t in newuidmap newgidmap; do
	p=$(command -v "$t" 2>/dev/null || true)
	if [ -z "$p" ]; then
		say "$t: MISSING (rootless podman needs it to map container ids)"
		need newuidmap
	elif [ -u "$p" ] || { [ -n "$GETCAP" ] && "$GETCAP" "$p" | grep -q cap_set; }; then
		say "$t: $p"
	elif [ -z "$GETCAP" ]; then
		say "$t: $p (not setuid; it may have file capabilities, which cannot be checked without getcap from libcap)"
	else
		say "$t: $p exists but is neither setuid nor has capabilities; reinstall $(pkg newuidmap)"
	fi
done
if command -v pasta >/dev/null 2>&1; then
	say "network: pasta"
elif command -v slirp4netns >/dev/null 2>&1; then
	say "network: slirp4netns"
else
	say "network: MISSING pasta or slirp4netns (rootless container networking)"
	need pasta
fi
# Rootless podman uses the kernel's own overlayfs from Linux 5.13 on; older
# kernels need fuse-overlayfs.
kmaj=$(uname -r | cut -d. -f1)
kmin=$(uname -r | cut -d. -f2 | sed 's/[^0-9].*//')
if [ "$kmaj" -lt 5 ] || { [ "$kmaj" -eq 5 ] && [ "$kmin" -lt 13 ]; }; then
	if command -v fuse-overlayfs >/dev/null 2>&1; then
		say "storage: fuse-overlayfs (kernel $(uname -r))"
	else
		say "storage: kernel $(uname -r) is older than 5.13: rootless podman needs fuse-overlayfs"
		need fuse-overlayfs
	fi
else
	say "storage: kernel $(uname -r) has rootless overlayfs"
fi
command -v git >/dev/null 2>&1 || {
	say "git: missing (jobs and nix flakes use it)"
	need git
}
command -v lspci >/dev/null 2>&1 || {
	say "lspci: missing (the capability report names GPUs with it)"
	need lspci
}
if [ -n "$MISSING" ]; then
	note "Install the missing packages:  $PKG_INSTALL$MISSING"
fi

# GPU: render nodes (/dev/dri/renderD*) are usable by members of the render
# group (video on some distributions). Changing groups is reported, not
# done: it changes what everything you run can access.
groups_needed=
for g in video render; do
	if getent group "$g" >/dev/null 2>&1; then
		case " $(id -nG) " in
		*" $g "*) ;;
		*) groups_needed="${groups_needed:+$groups_needed,}$g" ;;
		esac
	fi
done
if [ -d /dev/dri ] && [ -n "$groups_needed" ]; then
	say "GPU: you are not in $groups_needed, so jobs cannot use /dev/dri"
	note "For GPU jobs: sudo usermod -aG $groups_needed $ME   (takes effect for the helper after the user manager restarts: log out of every session, or reboot)"
elif [ -d /dev/dri ]; then
	say "GPU: /dev/dri present and you are in the video/render groups"
else
	say "GPU: no /dev/dri on this machine"
fi
if [ -e /dev/nvidiactl ]; then
	if grep -qs nvidia.com/gpu /etc/cdi/* /var/run/cdi/* /run/cdi/*; then
		say "NVIDIA: CDI specification found"
	else
		note "NVIDIA GPU: rootless containers get it through CDI. Install the NVIDIA Container Toolkit, then: sudo nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml"
	fi
fi

# Nix: projects declare their toolchain as a flake; the helper runs
# `nix develop` for them. A multi-user installation is what containers can
# use safely (they talk to the nix-daemon instead of writing the store).
if command -v nix >/dev/null 2>&1 || [ -x /nix/var/nix/profiles/default/bin/nix ]; then
	if [ -S /nix/var/nix/daemon-socket/socket ]; then
		say "nix: multi-user installation"
	else
		say "nix: single-user installation (works; containers then write /nix directly)"
	fi
	nixbin=$(command -v nix 2>/dev/null || echo /nix/var/nix/profiles/default/bin/nix)
	if ! "$nixbin" --extra-experimental-features '' config show experimental-features 2>/dev/null | grep -q flakes &&
		! "$nixbin" show-config 2>/dev/null | grep -q '^experimental-features.*flakes'; then
		note "Enable flakes for Nix: add 'experimental-features = nix-command flakes' to /etc/nix/nix.conf, then: sudo systemctl restart nix-daemon"
	fi
else
	say "nix: not installed (optional: projects with a flake.nix then use the host's tools)"
	note "Optional, for projects with a flake: install Nix as a multi-user (daemon) installation. Download the installer, read it, run it: curl -fsSLo nix-install.sh https://nixos.org/nix/install && sh nix-install.sh --daemon ; then enable flakes (experimental-features = nix-command flakes in /etc/nix/nix.conf)."
fi

if [ -n "${XDG_STATE_HOME:-}" ] && [ "$XDG_STATE_HOME" != "$HOME/.local/state" ]; then
	note "XDG_STATE_HOME is set to $XDG_STATE_HOME in this shell. The service may not see it; then enrolment (stored under \$XDG_STATE_HOME/galactus-node) and the service would use different directories. Enrol with --state-dir $HOME/.local/state/galactus-node, or set XDG_STATE_HOME for the user manager too."
fi

print_todo() {
	if [ -n "$ROOT_TODO" ]; then
		say "Run these as root (or give them to an administrator):$ROOT_TODO"
		say ""
	fi
	if [ -n "$NOTES" ]; then
		say "Still to do:$NOTES"
		say ""
	fi
}

if [ "$NO_SERVICE" = 1 ]; then
	step "The machine is prepared"
	print_todo
	exit 0
fi

# --- 5. the user service -----------------------------------------------------
step "Installing the user service"

UNIT_DIR=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
mkdir -p "$UNIT_DIR"
print_unit | sed "s|^ExecStart=/usr/local/bin/galactus-node run\$|ExecStart=$UNIT_EXEC run|" >"$UNIT_DIR/$UNIT_NAME.new"
mv -f "$UNIT_DIR/$UNIT_NAME.new" "$UNIT_DIR/$UNIT_NAME"
say "wrote $UNIT_DIR/$UNIT_NAME (put your own changes in a drop-in: systemctl --user edit galactus-node)"

# systemctl --user needs the user manager's bus; a shell from `su` or sudo
# has no XDG_RUNTIME_DIR, but the manager is reachable through the default.
: "${XDG_RUNTIME_DIR:=/run/user/$MYUID}"
export XDG_RUNTIME_DIR
SERVICE_OK=0
if systemctl --user show-environment >/dev/null 2>&1; then
	systemctl --user daemon-reload
	systemctl --user enable "$UNIT_NAME" >/dev/null
	SERVICE_OK=1
else
	note "Your systemd user manager is not reachable from this shell (no login session, and linger not enabled yet). After the root steps, log in again and run: systemctl --user daemon-reload && systemctl --user enable --now galactus-node"
fi

# --- 6. enrolment ------------------------------------------------------------
# The helper's default state directory (it honours XDG_STATE_HOME, as does
# this check); node.json is written by a successful enrolment.
STATE_DIR=${XDG_STATE_HOME:-$HOME/.local/state}/galactus-node
ENROLLED=0
if [ -f "$STATE_DIR/node.json" ]; then
	ENROLLED=1
elif [ -n "$NODE_URL" ] && [ -n "$TOKEN" ]; then
	step "Enrolling"
	# The temporary copy is the same file and exists even when --no-sudo
	# left /usr/local/bin for later.
	"$NEW" enrol --url "$NODE_URL" --token "$TOKEN" && ENROLLED=1
fi
if [ "$SERVICE_OK" = 1 ]; then
	# restart, not start: picks up a new binary on reinstall.
	systemctl --user restart "$UNIT_NAME"
	say "service galactus-node enabled and (re)started"
fi

# --- summary -----------------------------------------------------------------
step "Done"
print_todo
if [ "$ENROLLED" = 0 ]; then
	say "Enrol this machine once, with a token from the web UI (Nodes, Enrol):"
	say ""
	say "  $DEST enrol --url ${NODE_URL:-https://<your-galactus-host>:8421} --token <token>"
	say ""
	say "The service picks the enrolment up within 15 seconds."
else
	say "This machine is enrolled."
fi
say "Check it:"
say "  $DEST status                     enrolment, connection, how jobs run"
say "  $DEST probe                      the full capability report (JSON; see \"isolation\", \"hard_limits\", \"notes\")"
say "  systemctl --user status galactus-node"
say "  journalctl --user -u galactus-node -f       logs"
