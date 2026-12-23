# The body of install-fleet-machine, install-cluster-machine and
# install-deployment-machine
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
  --port PORT           SSH port now (afterwards it is 22)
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

target='' key='' node_url='' token=${GALACTUS_ENROL_TOKEN:-} host_name='' disk='' port=22 save='' yes=0 look=0 host_key=''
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

say ""
say "  machine    $target ($system), will be called $host_name"
say "  host key   $seen"
say "  disks      ${disks//$'\n'/$'\n'             }"
say "  to erase   $disk"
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

# --- the installation
nixos-anywhere \
	--flake "path:$conf#machine" \
	--generate-hardware-config nixos-generate-config "$conf/hardware-configuration.nix" \
	--extra-files "$files" \
	--ssh-port "$port" \
	${login[@]+"${login[@]}"} \
	${more[@]+"${more[@]}"} \
	"$target"

if [ -n "$save" ]; then
	umask 022
	mkdir -p "$save"
	cp "$conf"/* "$save/"
	say "the configuration is in $save"
fi

# --- the machine as it is afterwards
say "waiting for $host_name to start"
target=root@${target#*@}
ssh_options=(-o "UserKnownHostsFile=$tmp/known_hosts.new" -o StrictHostKeyChecking=accept-new -o ConnectTimeout=5 -o BatchMode=yes)
# shellcheck disable=SC2029 # the commands are fixed words
after() { ssh "${ssh_options[@]}" ${login[@]+"${login[@]}"} "$target" "$@"; }
up=0
for _ in $(seq 60); do
	if after test -e /run/current-system/sw/bin/nixos-version 2>/dev/null; then
		up=1
		break
	fi
	sleep 5
done
[ "$up" = 1 ] || die "the system is installed, but the machine has not come back within 5 minutes. Look at its screen or console"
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
elif [ "$role" = cluster ]; then
	after test -e /etc/galactus-cluster-machine || die "the machine runs, but not as a cluster machine: does $flake_url have one?"
	say "Next, unless the control panel installed it: Deploy, Cluster, Add a server, \"It is a cluster machine already\"."
else
	say "Next: in the control panel, Deploy, Targets, add $host_name with this address, user root and your key; then Check."
	say "The project's flake describes this machine from the first deployment on: docs/machines.md."
fi
