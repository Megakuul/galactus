#!/bin/sh
# Install the Galactus node helper on macOS as a per-user LaunchAgent.
#
# Read this before running it; every step says what it does, and every step
# is safe to repeat. Jobs on macOS run natively as you, without isolation
# unless you ask for it (D70), and their core and memory limits are best
# effort (decision D5).
#
# Usage, as the user whose compute the node lends, logged in at the Mac:
#
#   sh install.sh --binary ./galactus-node-darwin-arm64
#   sh install.sh --url https://.../galactus-node-darwin-arm64 --sha256 <hex>
#
# Options:
#   --binary PATH      install this file (add --sha256 to check it as well)
#   --url URL          download over HTTPS; requires --sha256
#   --sha256 HEX       expected SHA-256 of the binary (64 hex digits)
#   --system-bin       install to /usr/local/bin (needs sudo) instead of
#                      ~/.local/bin
#   --node-url URL     with --token: enrol right away (URL and one-time
#   --token TOKEN        token from the web UI, Nodes, Enrol)
#   --print-plist      print the LaunchAgent template and exit
#   -h, --help         show this help
#
# What it does:
#   1. verifies the binary's checksum and removes the quarantine attribute
#      (see "Gatekeeper" below)
#   2. installs it, atomically
#   3. writes ~/Library/LaunchAgents/org.galactus.node.plist and loads it
#      with `launchctl bootstrap gui/<uid>`: the helper runs while you are
#      logged in and is restarted when it exits
#   4. reports what jobs will miss (Command Line Tools, Nix, Homebrew)
#   5. prints the enrol command and the permissions macOS will ask for
#
# Gatekeeper. Release binaries are not signed with an Apple Developer ID or
# notarized. Files downloaded by a browser carry the com.apple.quarantine
# attribute, and Gatekeeper refuses to run quarantined unsigned programs
# ("cannot be opened because the developer cannot be verified"). This
# script removes that attribute after the checksum matched: from then on
# you, not Apple, vouch for the file, on the strength of the checksum from
# your own control plane or release. If you prefer not to, build it
# yourself with Nix, which produces no quarantined file:
#   nix build github:megakuul/galactus#galactus-node   (Apple silicon)
#   nix build github:megakuul/galactus#galactus-node-darwin-amd64   (Intel)
# and pass --binary result/bin/galactus-node.
#
# Undo with uninstall.sh next to this file.

set -eu

LABEL=org.galactus.node
BINARY=
URL=
SHA256=
SYSTEM_BIN=0
NODE_URL=
TOKEN=
NOTES=

say() { printf '%s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }
die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}
note() {
	NOTES="$NOTES
  - $*"
}

# The LaunchAgent, byte for byte packaging/macos/org.galactus.node.plist
# (packaging/check.sh verifies that). Read its comments for each key.
print_plist() {
	cat <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!--
  org.galactus.node: the Galactus node helper as a per-user LaunchAgent.

  A LaunchAgent (not a LaunchDaemon) because jobs run natively as you
  (decision D5) and must reach your GUI session: screenshots and GUI tests
  need the logged-in user's window server, which a daemon cannot see. It
  therefore runs while you are logged in, not before.

  install.sh replaces __HOME__ with your home directory, __USER__ with your
  user name and __BIN__ with the helper's path (launchd does not expand ~ or
  $HOME). By hand:
    sed -e "s|__HOME__|$HOME|g" -e "s|__USER__|$(id -un)|g" \
      -e "s|__BIN__|$HOME/.local/bin/galactus-node|g" \
      org.galactus.node.plist > ~/Library/LaunchAgents/org.galactus.node.plist
    launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/org.galactus.node.plist
-->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>org.galactus.node</string>

	<key>ProgramArguments</key>
	<array>
		<string>__BIN__</string>
		<string>run</string>
	</array>

	<!-- Start at login (bootstrap into the gui/<uid> domain) and whenever
	     it exits: before enrolment it exits at once and is retried. -->
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<!-- Wait 15 s between restarts, as the Linux unit does. -->
	<key>ThrottleInterval</key>
	<integer>15</integer>
	<!-- Time to stop jobs and report them on logout or bootout. -->
	<key>ExitTimeOut</key>
	<integer>60</integer>

	<!-- launchd's default PATH is /usr/bin:/bin:/usr/sbin:/sbin. Jobs need
	     Nix (`nix develop` for projects with a flake) and Homebrew tools:
	     the Nix profile locations first, then Homebrew on Apple silicon
	     (/opt/homebrew) and Intel (/usr/local). -->
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>__HOME__/.local/bin:__HOME__/.nix-profile/bin:/etc/profiles/per-user/__USER__/bin:/nix/var/nix/profiles/default/bin:/run/current-system/sw/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
	</dict>

	<!-- Builds want the CPU when you grant it; the Background and Standard
	     process types let macOS throttle the helper and its jobs
	     (launchd.plist(5)). Limits come from the control panel. -->
	<key>ProcessType</key>
	<string>Interactive</string>

	<!-- launchd starts agents with 256 open files; compilers and test
	     runners need far more. 10240 is OPEN_MAX on macOS. -->
	<key>SoftResourceLimits</key>
	<dict>
		<key>NumberOfFiles</key>
		<integer>10240</integer>
	</dict>

	<key>StandardOutPath</key>
	<string>__HOME__/Library/Logs/galactus-node.log</string>
	<key>StandardErrorPath</key>
	<string>__HOME__/Library/Logs/galactus-node.log</string>
</dict>
</plist>
PLIST
}

while [ $# -gt 0 ]; do
	case $1 in
	--binary) BINARY=${2:?--binary needs a path}; shift 2 ;;
	--url) URL=${2:?--url needs a URL}; shift 2 ;;
	--sha256) SHA256=${2:?--sha256 needs a value}; shift 2 ;;
	--system-bin) SYSTEM_BIN=1; shift ;;
	--node-url) NODE_URL=${2:?--node-url needs a URL}; shift 2 ;;
	--token) TOKEN=${2:?--token needs a value}; shift 2 ;;
	--print-plist) print_plist; exit 0 ;;
	-h | --help) sed -n '/^# Usage/,/^# Undo/p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
	*) die "unknown option $1 (see --help)" ;;
	esac
done

step "Checking this Mac"
[ "$(uname -s)" = Darwin ] || die "this installer is for macOS"
[ "$(id -u)" != 0 ] || die "run this as yourself, not as root: jobs run as the user who installs the helper"
ME=$(id -un)
MYUID=$(id -u)
case $ME in
*[!A-Za-z0-9._-]*) die "user name '$ME' contains characters this script does not quote; follow docs/node-install.md by hand" ;;
esac
case $(uname -m) in
arm64) WANT=darwin-arm64 ;;
x86_64) WANT=darwin-amd64 ;;
*) die "unknown CPU architecture $(uname -m)" ;;
esac
say "user $ME (uid $MYUID), macOS $(sw_vers -productVersion 2>/dev/null || echo '?'), binary needed: galactus-node-$WANT"

step "Verifying the helper binary"
sha256_of() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
if [ -n "$SHA256" ]; then
	SHA256=$(printf '%s' "$SHA256" | tr 'A-F' 'a-f')
	case $SHA256 in *[!0-9a-f]*) die "--sha256 must be 64 hex digits" ;; esac
	[ ${#SHA256} -eq 64 ] || die "--sha256 must be 64 hex digits"
fi
if [ -n "$URL" ] && [ -n "$BINARY" ]; then die "give either --binary or --url, not both"; fi
if [ -n "$URL" ] && [ -z "$SHA256" ]; then die "--url needs --sha256: nothing is downloaded without a checksum"; fi
case $URL in "" | https://*) ;; *) die "--url must be an https:// URL" ;; esac

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT INT TERM
NEW=$TMP/galactus-node
if [ -n "$URL" ]; then
	say "downloading $URL"
	curl --fail --location --proto '=https' --tlsv1.2 --silent --show-error --output "$NEW" "$URL"
elif [ -n "$BINARY" ]; then
	[ -f "$BINARY" ] || die "$BINARY does not exist"
	cp "$BINARY" "$NEW"
else
	die "give --binary PATH or --url URL --sha256 HEX (see --help)"
fi
if [ -n "$SHA256" ]; then
	actual=$(sha256_of "$NEW")
	[ "$actual" = "$SHA256" ] || die "checksum mismatch: expected $SHA256, got $actual. Do not install this file."
	say "sha256 ok: $actual"
else
	say "no --sha256 given for a local file: not checked (sha256: $(sha256_of "$NEW"))"
fi
chmod 0755 "$NEW"
# Gatekeeper: see the header. The attribute is copied along with the file;
# removing it from our copy leaves your original untouched.
if xattr "$NEW" 2>/dev/null | grep -q com.apple.quarantine; then
	xattr -d com.apple.quarantine "$NEW"
	say "removed the quarantine attribute (unsigned binary; trusted on its checksum)"
fi
VERSION=$("$NEW" version 2>/dev/null) || die "the binary does not run here. Is it galactus-node-$WANT? A binary killed at once ('Killed: 9') has a broken code signature; build it with Nix instead (see the header)."
say "helper version $VERSION"

step "Installing the binary"
if [ "$SYSTEM_BIN" = 1 ]; then
	BIN_DIR=/usr/local/bin
	say "/usr/local/bin is owned by root: sudo installs the file there"
	sudo mkdir -p "$BIN_DIR"
	sudo install -m 0755 "$NEW" "$BIN_DIR/galactus-node.new"
	sudo mv -f "$BIN_DIR/galactus-node.new" "$BIN_DIR/galactus-node"
else
	BIN_DIR=$HOME/.local/bin
	mkdir -p "$BIN_DIR"
	install -m 0755 "$NEW" "$BIN_DIR/galactus-node.new"
	mv -f "$BIN_DIR/galactus-node.new" "$BIN_DIR/galactus-node"
fi
DEST=$BIN_DIR/galactus-node
say "installed $DEST"
case :$PATH: in
*:"$BIN_DIR":*) ;;
*) note "$BIN_DIR is not on your PATH. Add it in ~/.zprofile: export PATH=\"$BIN_DIR:\$PATH\" (or use the full path $DEST)." ;;
esac

step "Checking what jobs need"
# git, make and clang come with the Command Line Tools. Without them,
# /usr/bin/git is a stub that opens an installation dialog: a job would
# hang on it while you are away.
if xcode-select -p >/dev/null 2>&1; then
	say "Command Line Tools: $(xcode-select -p)"
else
	say "Command Line Tools: MISSING"
	note "Install the Command Line Tools (git, clang, make): xcode-select --install"
fi
if command -v nix >/dev/null 2>&1 || [ -x /nix/var/nix/profiles/default/bin/nix ]; then
	say "nix: installed"
else
	say "nix: not installed (projects with a flake.nix then use the Mac's own tools)"
	note "For projects with a flake, install Nix (multi-user, with flakes enabled). Download the installer, read it, run it: curl -fsSLo nix-install.sh https://nixos.org/nix/install && sh nix-install.sh ; then add 'experimental-features = nix-command flakes' to /etc/nix/nix.conf"
fi
if [ -x /opt/homebrew/bin/brew ] || [ -x /usr/local/bin/brew ]; then
	say "homebrew: installed (its tools are on the helper's PATH)"
else
	say "homebrew: not installed (optional)"
fi

step "Installing the LaunchAgent"
AGENTS=$HOME/Library/LaunchAgents
PLIST=$AGENTS/$LABEL.plist
mkdir -p "$AGENTS" "$HOME/Library/Logs"
print_plist | sed -e "s|__HOME__|$HOME|g" -e "s|__USER__|$ME|g" -e "s|__BIN__|$DEST|g" >"$PLIST.new"
plutil -lint "$PLIST.new" >/dev/null || die "the generated $PLIST.new is not a valid property list"
mv -f "$PLIST.new" "$PLIST"
say "wrote $PLIST"

# Load it into your GUI login domain. bootout first, so that a changed
# plist and a new binary take effect; the helper stops its jobs on SIGTERM.
LOADED=0
launchctl bootout "gui/$MYUID/$LABEL" 2>/dev/null || true
launchctl enable "gui/$MYUID/$LABEL" 2>/dev/null || true
if launchctl bootstrap "gui/$MYUID" "$PLIST"; then
	LOADED=1
	say "loaded $LABEL into gui/$MYUID; it starts at every login"
else
	note "Could not load the agent into gui/$MYUID (are you logged in at this Mac, not only over SSH?). After logging in: launchctl bootstrap gui/$MYUID $PLIST"
fi

STATE_DIR="$HOME/Library/Application Support/galactus-node"
ENROLLED=0
if [ -f "$STATE_DIR/node.json" ]; then
	ENROLLED=1
elif [ -n "$NODE_URL" ] && [ -n "$TOKEN" ]; then
	step "Enrolling"
	"$DEST" enrol --url "$NODE_URL" --token "$TOKEN" && ENROLLED=1
	[ "$LOADED" = 1 ] && launchctl kickstart -k "gui/$MYUID/$LABEL" 2>/dev/null || true
fi

step "Done"
if [ -n "$NOTES" ]; then
	say "Still to do:$NOTES"
	say ""
fi
if [ "$ENROLLED" = 0 ]; then
	say "Enrol this Mac once, with a token from the web UI (Nodes, Enrol):"
	say ""
	say "  $DEST enrol --url ${NODE_URL:-https://<your-galactus-host>:8421} --token <token>"
	say ""
	say "launchd restarts the helper within 15 seconds and it connects."
else
	say "This Mac is enrolled."
fi
cat <<EOF

Permissions macOS will ask for (System Settings, Privacy & Security):
  - Screen Recording, for galactus-node: needed for screenshots of GUI tests,
    which you first allow on the helper's side:
      $DEST config --allow-screenshots
    macOS asks the first time one is taken. The permission is tied to the
    binary's signature, so after updating an unsigned helper you may have
    to grant it again.
  - Accessibility: only if input injection (clicking and typing into GUI
    tests) is ever enabled. The helper does not use it today.
  - Full Disk Access: NOT needed. Workspaces live under
    ~/Library/Application Support/galactus-node. Do not grant it.
  - Folder prompts (Documents, Desktop, Downloads) appear only if a job
    reaches into those folders; answer No unless you meant that.
  - macOS lists the helper under Login Items as a background item; leave
    it allowed there or it will not start at login.

Limits on macOS are soft: core limits are applied by pausing and resuming
jobs, memory limits are reported, not enforced. Jobs run as you, unisolated,
unless you run: galactus-node config --isolation=standard

Check it:
  $DEST status                    enrolment, connection, how jobs run
  $DEST probe                     the full capability report (JSON)
  launchctl print gui/$MYUID/$LABEL | head -30
  tail -f ~/Library/Logs/galactus-node.log
EOF
