# The body of install-fleet-machine and install-cluster-machine
# (nix/install-machine.nix, which sets role, name, template and release and
# checks this file with shellcheck).

usage() {
	cat <<EOF
Erase a machine and install NixOS on it as a Galactus $role machine.

Usage: $name [USER@]HOST --ssh-key FILE [options]

  HOST must be reachable over SSH and run any Linux with 1.5 GB of memory or
  more: a rescue system, a NixOS installer, or whatever is on it now. USER is
  root (the default) or may use sudo without a password.

  --ssh-key FILE        the key that may log in as root afterwards. A private
                        key also logs in now; with a public key (.pub), your
                        SSH agent does that
  --authorized-key KEY  another public key that may log in (repeatable)$role_help
  --name NAME           host name (default: what the machine is called now)
  --disk DEVICE         disk to erase (default: the only one, if there is one)
  --port PORT           SSH port now
  --port-after PORT     SSH port from the first restart on (default: 22). For a
                        machine behind a router that forwards another one
  --wait SECONDS        how long the machine may take to let us in after it
                        started the installer, and half of how long after the
                        last restart, which goes through the firmware
                        (default: 300)
  --save DIR            also write the machine's configuration to DIR
  --flake-url URL       where the machine gets Galactus from
                        (default: github:megakuul/galactus)
  --yes                 do not ask before erasing
  --host-key SHA256:... stop unless the machine shows this host key
  --look                print what the machine is, as JSON, and change nothing
  -- ARGS...            more options for nixos-anywhere
EOF
}

say() { printf '%s\n' "$*"; }
die() {
	printf '%s: %s\n' "$name" "$*" >&2
	exit 1
}

if [ "$role" = fleet ]; then
	role_help="
  --url URL             node URL of the control plane
  --token TOKEN         one-time token (control panel: Fleet, Add a node), or
                        in the environment as GALACTUS_ENROL_TOKEN"
else
	role_help="
                        Add the one the control panel shows under Deploy, Keys"
fi

target='' key='' node_url='' token=${GALACTUS_ENROL_TOKEN:-} host_name='' disk='' port=22 port_after=22 patience=300 save='' yes=0 look=0 host_key=''
unset GALACTUS_ENROL_TOKEN
flake_url=github:megakuul/galactus
authorized=() more=()
while [ $# -gt 0 ]; do
	case $1 in
	--ssh-key) key=${2:?--ssh-key needs a file} && shift 2 ;;
	--authorized-key) authorized+=("${2:?--authorized-key needs a key}") && shift 2 ;;
	--url) node_url=${2:?--url needs a URL} && shift 2 ;;
	--token) token=${2:?--token needs a token} && shift 2 ;;
	--name) host_name=${2:?--name needs a name} && shift 2 ;;
	--disk) disk=${2:?--disk needs a device} && shift 2 ;;
	--port) port=${2:?--port needs a number} && shift 2 ;;
	--port-after) port_after=${2:?--port-after needs a number} && shift 2 ;;
	--wait) patience=${2:?--wait needs a number of seconds} && shift 2 ;;
	--save) save=${2:?--save needs a directory} && shift 2 ;;
	--flake-url) flake_url=${2:?--flake-url needs a URL} && shift 2 ;;
	--yes) yes=1 && shift ;;
	--host-key) host_key=${2:?--host-key needs a fingerprint} && shift 2 ;;
	--look) look=1 && shift ;;
	-h | --help) usage && exit 0 ;;
	--) shift && more=("$@") && break ;;
	-*) die "unknown option $1 (see --help)" ;;
	*)
		[ -z "$target" ] || die "one machine at a time: $target or $1?"
		target=$1
		shift
		;;
	esac
done
if [ -z "$target" ] || [ -z "$key" ]; then
	usage >&2
	die "the machine and --ssh-key are needed"
fi
case $target in *@*) ;; *) target=root@$target ;; esac
[ "$target" != root@ADDRESS ] || die "replace ADDRESS with the address of the machine"
if [ "$look" = 1 ]; then
	: # the rest is not needed for that
elif [ "$role" = fleet ]; then
	[ -n "$node_url" ] && [ -n "$token" ] || die "a fleet machine needs --url and --token (control panel: Fleet, Add a node)"
elif [ -n "$node_url$token" ]; then
	die "--url and --token are for fleet machines; Galactus reaches a $role machine over SSH"
fi
[[ $patience =~ ^[1-9][0-9]{0,4}$ ]] || die "--wait needs a number of seconds: $patience"
if [ -n "$save" ] && [ -e "$save" ]; then die "$save exists already"; fi

umask 077
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# --- the keys
[ -f "$key" ] || die "$key does not exist"
login=()
if first=$(head -n 1 "$key") && [[ $first == *"PRIVATE KEY"* ]]; then
	login=(-i "$key")
	public=$(ssh-keygen -y -f "$key") || die "cannot read $key"
else
	public=$first
	# So that nixos-anywhere, too, asks the agent for this key.
	printf '%s\n' "$public" >"$tmp/login.pub"
	more+=(--ssh-option "IdentityFile=$tmp/login.pub")
fi
keys=()
for k in "$public" ${authorized[@]+"${authorized[@]}"}; do
	# Type and key only: a comment is free text, and this goes into a file.
	k=$(awk '{ print $1, $2 }' <<<"$k")
	ssh-keygen -l -f - <<<"$k" >/dev/null 2>&1 || die "not an SSH public key: $k"
	keys+=("$k")
done

# --- the machine as it is now
# nixos-anywhere accepts whatever host key it meets, so the key shown below is
# for the user to compare, not a guarantee.
ssh_options=(-o "UserKnownHostsFile=$tmp/known_hosts" -o StrictHostKeyChecking=accept-new -o ConnectTimeout=15)
[ "$look" = 1 ] || say "looking at $target"
# shellcheck disable=SC2016 # runs over there
facts=$(ssh "${ssh_options[@]}" ${login[@]+"${login[@]}"} -p "$port" "$target" '
	echo "arch=$(uname -m)"
	echo "name=$(uname -n | cut -d . -f 1)"
	for d in /sys/block/*; do
		n=${d##*/}
		case $n in loop* | ram* | zram* | sr* | fd* | dm-* | md*) continue ;; esac
		[ "$(cat "$d/removable")" = 0 ] && [ "$(cat "$d/ro")" = 0 ] && [ "$(cat "$d/size")" -gt 0 ] || continue
		p=/dev/$n
		for l in /dev/disk/by-id/*; do
			case $l in */wwn-* | */nvme-eui.* | */nvme-nvme.*) continue ;; esac
			[ "$(readlink -f "$l")" = "$p" ] && p=$l && break
		done
		echo "disk=$p $(($(cat "$d/size") / 2097152))GB $(cat "$d/device/model" 2>/dev/null)"
	done
	PATH=$PATH:/usr/sbin:/sbin
	echo "addresses=$(ip -j address show 2>/dev/null | tr -d "\n")"
	echo "routes4=$(ip -j -4 route show 2>/dev/null | tr -d "\n")"
	echo "routes6=$(ip -j -6 route show 2>/dev/null | tr -d "\n")"
	for n in /sys/class/net/*; do
		[ ! -e "$n/device" ] || echo "card=${n##*/} $(cat "$n/address")"
		[ ! -e "/proc/net/vlan/${n##*/}" ] || echo "vlan=${n##*/}"
	done
	cat /run/systemd/resolve/resolv.conf /etc/resolv.conf 2>/dev/null | sed -n "s/^nameserver[[:space:]]*/dns=/p"
') || die "cannot log in to $target"
fact() { sed -n "s/^$1=//p" <<<"$facts"; }
seen=$(ssh-keygen -lf "$tmp/known_hosts" | head -n 1)
if [ -n "$host_key" ] && [ "$(cut -d ' ' -f 2 <<<"$seen")" != "$host_key" ]; then
	die "$target shows another host key than before: $seen. Nothing was changed"
fi

case $(fact arch) in
x86_64) system=x86_64-linux ;;
aarch64) system=aarch64-linux ;;
*) die "no Galactus machine runs on the processor $(fact arch)" ;;
esac
[ -n "$host_name" ] || host_name=$(fact name | tr -cd 'A-Za-z0-9-')
if [ "$look" = 1 ]; then
	fact disk | jq -Rn --arg system "$system" --arg name "$host_name" --arg key "$(cut -d ' ' -f 2 <<<"$seen")" '{
		system: $system, name: $name, host_key: $key,
		disks: [inputs | capture("^(?<path>[^ ]+) (?<size>[^ ]+) ?(?<model>.*?) *$")]
	}'
	exit 0
fi
[[ $host_name =~ ^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$ ]] || die "'$host_name' cannot be a host name; give --name"
disks=$(fact disk)
if [ -z "$disk" ]; then
	case $(grep -c . <<<"$disks") in
	0) die "found no disk on $target; give --disk" ;;
	1) disk=${disks%% *} ;;
	*) die "$target has several disks; choose the one to erase with --disk:
$disks" ;;
	esac
fi
[[ $disk =~ ^/dev/[A-Za-z0-9/._:+@-]+$ ]] || die "--disk must be a path under /dev: $disk"

# --- its network, as far as DHCP does not provide it
# A card is found by its hardware address: the new system may call it
# something else. What DHCP or the router hands out is not written down.
network=''
if addresses=$(fact addresses) && [ -n "$addresses" ]; then
	routes4=$(fact routes4) routes6=$(fact routes6)
	network=$(jq -n --argjson all "$addresses" --argjson r4 "${routes4:-[]}" --argjson r6 "${routes6:-[]}" \
		--arg cards "$(fact card)" --arg vlans "$(fact vlan)" --arg dns "$(fact dns)" '
		def fixed: select(.protocol as $p | ["dhcp", "kernel", "ra"] | index($p) | not);
		($vlans | split("\n")) as $vlans
		| ($cards | split("\n") | map(select(. != "") | split(" ") | {name: .[0], mac: .[1]})) as $cards
		| ($r4 + $r6 | map(select(.dst == "default") | .dev)) as $outside
		| [ $all[]
			| .ifname as $name
			| select(any($cards[]; .name == $name) or ($outside | index($name)))
			| . as $i
			# A bridge or a bond has the hardware address of its card.
			| (first($cards[] | select(.name == $name)) // first($cards[] | select(.mac == $i.address)) // null) as $card
			| [.addr_info[]? | select(.scope == "global" and ((.dynamic // .temporary // .mngtmpaddr // false) | not) and .protocol != "kernel_ra" and .local != null)] as $a
			| select($a != [])
			| {
				name: $name, mac: $card.mac,
				odd: (if $card == null or ($vlans | index($name)) then $name else null end),
				v4: [$a[] | select(.family == "inet") | {address: .local, prefixLength: .prefixlen}],
				v6: [$a[] | select(.family == "inet6") | {address: .local, prefixLength: .prefixlen}],
				r4: [$r4[] | select(.dev == $name) | fixed],
				r6: [$r6[] | select(.dev == $name) | fixed]
			} ]
		| if . == [] then empty else {
			cards: .,
			# Those with a scope (fe80::1%eth0) name a card of the old system.
			dns: ($dns | split("\n") | map(select(. != "" and (test("^127\\.|^::1$|%") | not))) | reduce .[] as $s ([]; if index($s) then . else . + [$s] end))
		} end') || die "cannot make sense of the network of $target. Nothing was changed"
fi
if [ -n "$network" ]; then
	odd=$(jq -r '[.cards[].odd | select(. != null)] | join(", ")' <<<"$network")
	[ -z "$odd" ] || die "$target has a fixed address on $odd, which is a VLAN or no network card of its own. The new system could not be reached there. Nothing was changed"
	if jq -e '[.cards[] | (.r4 + .r6)[] | select(.via != null or .nexthops != null)] != []' <<<"$network" >/dev/null; then
		die "$target has a fixed address and a route that cannot be carried over (several gateways, or IPv4 through an IPv6 gateway). Nothing was changed"
	fi
fi

# network_nix prints it as settings of NixOS. JSON strings of addresses are
# Nix strings too.
network_nix() {
	jq -r '
		def gateway(r; name): ([r[] | select(.dst == "default" and .gateway != null)] | sort_by(.metric // 0) | first) as $r
			| if $r then {name: name, address: $r.gateway, metric: ($r.metric // 0)} else empty end;
		def addresses(l): l | map("{ address = \"\(.address)\"; prefixLength = \(.prefixLength); }") | join(" ");
		def routes(l; full): [l[] | select(.dst != "default" and .gateway != null) | (.dst | split("/")) as $d
			| "{ address = \"\($d[0])\"; prefixLength = \($d[1] // full); via = \"\(.gateway)\"; }"] | join(" ");
		def default(option; l): (l | sort_by(.metric) | first) as $g
			| if $g then "  networking.\(option) = { address = \"\($g.address)\"; interface = \"\($g.name)\"; };" else empty end;
		.cards |= (to_entries | map(.value + {new: "lan\(.key)"}))
		| "  # The network as it was before the installation, where DHCP does not provide it.",
		(.cards[]
			| "  systemd.network.links.\"10-\(.new)\" = { matchConfig.MACAddress = \"\(.mac)\"; linkConfig.Name = \"\(.new)\"; };",
			"  networking.interfaces.\(.new) = {",
			# Only one family is fixed: the other one still comes from outside.
			"    useDHCP = \(.v4 == []);",
			"    ipv4.addresses = [ \(addresses(.v4)) ];",
			"    ipv6.addresses = [ \(addresses(.v6)) ];",
			"    ipv4.routes = [ \(routes(.r4; 32)) ];",
			"    ipv6.routes = [ \(routes(.r6; 128)) ];",
			"  };"),
		default("defaultGateway"; [.cards[] | gateway(.r4; .new)]),
		default("defaultGateway6"; [.cards[] | gateway(.r6; .new)]),
		"  networking.nameservers = [ \(.dns | if . == [] then ["9.9.9.9", "1.1.1.1"] else . end | map("\"\(.)\"") | join(" ")) ];"
	' <<<"$network"
}

say ""
say "  machine    $target ($system), will be called $host_name"
say "  host key   $seen"
say "  disks      ${disks//$'\n'/$'\n'             }"
say "  to erase   $disk"
if [ -n "$network" ]; then
	say "  network    keeps its fixed addresses: $(jq -r '[.cards[] | (.v4 + .v6)[] | .address] | join(", ")' <<<"$network")"
else
	say "  network    by DHCP"
fi
say "  becomes    a Galactus $role machine"
say ""
if [ "$yes" = 0 ]; then
	[ -t 0 ] || die "nobody here to confirm; --yes erases without asking"
	read -r -p "Everything on $disk will be lost. Type \"$host_name\" to go on: " answer
	[ "$answer" = "$host_name" ] || die "nothing was changed"
fi

# --- its configuration: /etc/nixos of the new system
files=$tmp/files
conf=$files/etc/nixos
mkdir -p "$conf"
chmod 755 "$files" "$files/etc" "$conf"
sed "s|\"github:megakuul/galactus\"|\"$flake_url\"|" "$template/flake.nix" >"$conf/flake.nix"
{
	say "# This machine's own settings, written by $name."
	say "{"
	say "  networking.hostName = \"$host_name\";"
	say "  nixpkgs.hostPlatform = \"$system\";"
	say "  galactus.machine = {"
	say "    disk = \"$disk\";"
	say "    authorizedKeys = ["
	for k in "${keys[@]}"; do say "      \"$k\""; done
	say "    ];"
	say "  };"
	if [ "$role" = fleet ]; then
		say "  services.galactus-node.enrolment.url = $(jq -n --arg u "$node_url" '$u' | sed 's/\$/\\$/g');"
	fi
	if [ -n "$network" ]; then
		say ""
		network_nix
	fi
	say ""
	say "  # The release this machine was installed with. Never change it."
	say "  system.stateVersion = \"$release\";"
	say "}"
} >"$conf/machine.nix"
# nixos-anywhere replaces this with what it finds on the machine.
say "{ }" >"$conf/hardware-configuration.nix"
nix=(nix --extra-experimental-features "nix-command flakes")
"${nix[@]}" flake lock "path:$conf"
chmod 644 "$conf"/*
if [ "$role" = fleet ]; then
	mkdir -p "$files/var/lib/galactus-node-enrolment"
	chmod 755 "$files/var" "$files/var/lib"
	printf '%s\n' "$token" >"$files/var/lib/galactus-node-enrolment/token"
fi

# --- the login of the installer
# The installer that nixos-anywhere starts in place of the running system lets
# in the keys of ~/.ssh/authorized_keys and /etc/ssh/authorized_keys.d, and no
# others. The sshd that lets us in now may read them anywhere else
# (AuthorizedKeysFile, AuthorizedKeysCommand), and then nobody could log in any
# more. ssh-copy-id, which nixos-anywhere runs, does not notice: the key works.
say "making sure the installer will accept the key"
placed=$(ssh "${ssh_options[@]}" ${login[@]+"${login[@]}"} -p "$port" "$target" "sh -s -- '${keys[0]}'" <<'THERE' 2>&1
key=$1
fail() { echo "$*"; exit 1; }
user=$(id -un)
as=
home=/root
if [ "$(id -u)" != 0 ]; then
	as=sudo
	command -v sudo >/dev/null || as=doas
	$as -n true 2>/dev/null || fail "$user is not root and may not use sudo without a password"
	case $user in *[!A-Za-z0-9._-]*) fail "the user name $user is not supported" ;; esac
	home=$(eval "echo ~$user")
fi
# At the start of a line: what is in front of a key can restrict it.
for f in "$home/.ssh/authorized_keys" "/etc/ssh/authorized_keys.d/$user"; do
	$as grep -qs "^$key" "$f" && exit 0
done
f=$home/.ssh/authorized_keys
umask 077
{
	mkdir -p "$home/.ssh" &&
		if [ -s "$f" ] && [ -n "$(tail -c 1 "$f")" ]; then echo >>"$f"; fi &&
		printf '%s galactus-install\n' "$key" >>"$f"
} || fail "cannot write $f"
chmod go-w "$home/.ssh" "$f" 2>/dev/null
command -v restorecon >/dev/null && restorecon -R "$home/.ssh" 2>/dev/null
$as grep -qs "^$key" "$f" || fail "root cannot read $f"
echo "the key was added to $f"
THERE
) || die "the installer could not be reached after it has started, so it was not started: ${placed:-no answer}. It needs the key in ~/.ssh/authorized_keys of ${target%@*}. Nothing was changed"
[ -z "$placed" ] || say "$placed"

# --- the installation

# ssh_reason FILE: what the errors of ssh in FILE mean.
ssh_reason() {
	local last words
	last=$(grep -v '^Warning: Permanently added' "$1" | grep . | tail -n 1 | tr -d '\r') || true
	case $(<"$1") in
	*"HOST IDENTIFICATION HAS CHANGED"* | *"Host key verification failed"*) words="the host key has changed" ;;
	*"Permission denied"* | *"Too many authentication failures"*) words="it answers, but rejects the key" ;;
	*"Connection refused"*) words="it is there, but nothing answers on the SSH port (refused)" ;;
	*"No route to host"* | *"Network is unreachable"*) words="no route to it" ;;
	*"timed out"*) words="no answer" ;;
	*"Could not resolve"*) words="its name has no address" ;;
	*) words="the SSH connection fails" ;;
	esac
	last=${last:-no error message}
	printf '%s: %s' "$words" "${last%.}"
}

# outcome: what has become of the machine, for the end of an error.
outcome() {
	if [ "$erased" = 1 ]; then
		say "The disk was erased already: a restart does not bring the old system back. Install the machine again, now if the installer on it still answers, otherwise from a rescue system"
	elif [ "$switched" = 1 ]; then
		say "The disk was not erased: a restart (at your provider, or with the power button) brings back the system the machine had"
	else
		say "The disk was not erased, and the machine still runs the system it had"
	fi
}

# Every login from here on is to a system that has just started. Its host key
# is a new one, and which one is known only when it is the right system, so
# none is remembered on the way.
address=root@${target#*@}
after_options=(-o "UserKnownHostsFile=$tmp/known_hosts.new" -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=accept-new -o ConnectTimeout=5 -o ServerAliveInterval=15 -o BatchMode=yes)
# shellcheck disable=SC2029 # the commands are fixed words
after() { ssh "${after_options[@]}" ${login[@]+"${login[@]}"} -p "$port_after" "$address" "$@"; }

# nixos-anywhere tries for ever to log in, so it is watched: `deadline` is set
# while it does nothing but that.
step=starting erased=0 switched=0 deadline=0 rebooting=0 line='' last=''
heard() {
	case $1 in
	"### Uploading install SSH keys ###") deadline=$((SECONDS + patience)) ;;
	"machine will boot into nixos"*) switched=1 deadline=$((SECONDS + patience)) step="waiting for the installer" ;;
	"### Gathering machine facts ###") deadline=0 ;;
	"### Formatting hard drive with disko ###") erased=1 ;;
	"### Waiting for the machine to become unreachable"*) rebooting=1 deadline=$((SECONDS + patience)) ;;
	esac
	if [[ $1 =~ ^"### "(.*)" ###"$ ]]; then step=${BASH_REMATCH[1]}; elif [[ $1 == *[![:space:]]* ]]; then last=$1; fi
}
mkfifo "$tmp/said"
nixos-anywhere \
	--flake "path:$conf#machine" \
	--generate-hardware-config nixos-generate-config "$conf/hardware-configuration.nix" \
	--extra-files "$files" \
	--ssh-port "$port" \
	--post-kexec-ssh-port "$port_after" \
	--ssh-option ServerAliveInterval=30 \
	--ssh-option ServerAliveCountMax=6 \
	${login[@]+"${login[@]}"} \
	${more[@]+"${more[@]}"} \
	"$target" >"$tmp/said" 2>&1 &
anywhere=$!
trap 'kill "$anywhere" 2>/dev/null; die "stopped while: $step. $(outcome)"' TERM INT
late=0
while :; do
	part=''
	if IFS= read -r -t 5 part <&3; then
		printf '%s\n' "$part"
		heard "$line$part"
		line=''
	elif [ $? -gt 128 ]; then
		# Nothing new, or half a line.
		printf '%s' "$part"
		line+=$part
		kill -0 "$anywhere" 2>/dev/null || break
	else
		[ -z "$part" ] || say "$part"
		heard "$line$part"
		break
	fi
	if [ "$deadline" != 0 ] && [ "$SECONDS" -ge "$deadline" ]; then
		late=1
		break
	fi
done 3<"$tmp/said"
if [ "$late" = 1 ]; then
	# Not waited for: it ends once the ssh it is in has ended.
	kill "$anywhere" 2>/dev/null || true
	trap - TERM INT
	if [ "$rebooting" = 1 ]; then
		say "the machine does not restart by itself"
	elif [ "$switched" = 0 ]; then
		die "$target does not let the installation in for $patience seconds: ${last:-no error message}. $(outcome)"
	elif after 'grep -q "VARIANT_ID=.*installer" /etc/os-release' 2>"$tmp/ssh.err"; then
		die "the installer runs and lets us in, but did not within $patience seconds. $(outcome)"
	elif [ $? != 255 ]; then
		die "the machine did not switch to the installer within $patience seconds; it still runs the system it had. $(outcome)"
	else
		die "the installer was started, but cannot be reached for $patience seconds. $(ssh_reason "$tmp/ssh.err"). $(outcome)"
	fi
else
	status=0
	wait "$anywhere" || status=$?
	trap - TERM INT
	[ "$status" = 0 ] || die "the installation failed (step: $step): ${last:-no error message}. $(outcome)"
fi

if [ -n "$save" ]; then
	umask 022
	mkdir -p "$save"
	cp "$conf"/* "$save/"
	say "the configuration is in $save"
fi

# --- the machine as it is afterwards
say "waiting for $host_name to start"
up=0 shown='' end=$((SECONDS + 2 * patience))
while :; do
	rm -f "$tmp/known_hosts.new"
	if now=$(after 'test -e /etc/nixos/machine.nix && echo installed || echo installer' 2>"$tmp/ssh.err"); then
		if [ "$now" = installed ]; then
			up=1
			break
		fi
		why="it still runs the installer"
	else
		why=$(ssh_reason "$tmp/ssh.err")
	fi
	[ "$why" = "$shown" ] || say "  not yet: $why"
	shown=$why
	[ "$SECONDS" -lt "$end" ] || break
	sleep 5
done
[ "$up" = 1 ] || die "the system is installed, but nobody can log in to it $((2 * patience)) seconds after the restart. $why. The disk was erased: a restart does not bring the old system back. Look at the machine's screen or console"
say "it runs NixOS $(after nixos-version); its host key from now on:"
say "  $(ssh-keygen -lf "$tmp/known_hosts.new" | head -n 1)"
if [ "$role" = fleet ]; then
	# shellcheck disable=SC2016 # runs over there
	if after 'for _ in $(seq 90); do
		grep -qs "\"connected\":true" /var/lib/galactus-node/.local/state/galactus-node/status.json && exit 0
		sleep 1
	done; exit 1'; then
		say "$host_name is connected to the control plane."
	else
		die "the node has not connected. On the machine: journalctl -u galactus-node-enrol; journalctl _SYSTEMD_USER_UNIT=galactus-node.service"
	fi
else
	after test -e /etc/galactus-cluster-machine || die "the machine runs, but not as a cluster machine: does $flake_url have one?"
	say "Next, unless the control panel installed it: Deploy, Clusters, Add a server, \"It is a cluster machine already\"."
fi
