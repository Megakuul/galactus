# Takes the disks nobody uses for Galactus (decision D91) and says in
# DIR/report.json what became of each disk. Run by the NixOS module as root, at
# boot and every few minutes, so that a disk that is added, or one that is
# enlarged, is used without a restart.
#
#   galactus-disks DIR USER GROUP [IGNORED DEVICE...]
#
# A disk that grew, as volumes at a provider do, gets its file system enlarged
# while it is in use (decision D194), the one with the system as well.
# DATA_DIR names the directory with the database.
#
# Taken are disks that are blank, which get an ext4 file system, and disks with
# an ext4 or xfs file system that has no file in it, as providers deliver
# volumes. Everything else is left as it is: nothing here ever deletes a file.
# Each is mounted at DIR/<file system UUID>. The file .galactus-disk on it names
# the installation it belongs to, <disk>/galactus is the service's directory.

dir=$1 user=$2 group=$3
shift 3
mark=.galactus-disk

install -d -m 0755 "$dir"
exec 9>"$dir/.lock"
flock 9
[ -s "$dir/.id" ] || uuidgen >"$dir/.id"
id=$(<"$dir/.id")

ignored=" "
for d in "$@"; do
	ignored+="$(readlink -f "$d" || true) "
done

# What handle finds out about one disk.
state='' note='' mount='' erase=''

unused() {
	state=unused note=$1
}

# erasable DEVICE: unused, but the owner can hand it over by emptying it.
erasable() {
	local link name=$1
	for link in /dev/disk/by-id/*; do
		if [ "$(readlink -f "$link")" = "$1" ]; then
			name=$link
			break
		fi
	done
	erase="wipefs --all $name && dd if=/dev/zero of=$name bs=1M count=16 conv=fsync"
}

# empty DIR: whether the file system mounted there has no files.
empty() {
	local found
	found=$(find "$1" -mindepth 1 -maxdepth 1 ! -name lost+found -print -quit) || return 1
	[ -z "$found" ]
}

# ours DIR: whether it may be used; otherwise says why not.
ours() {
	if [ -e "$1/$mark" ]; then
		[ "$(cat "$1/$mark")" = "$id" ] && return 0
		unused "It holds the files of another Galactus installation."
		return 1
	fi
	empty "$1" && return 0
	unused "It has files on it."
	return 1
}

# adopt DEVICE TYPE: mounts a file system and uses it if it is empty or ours.
adopt() {
	local dev=$1 type=$2 uuid look=/run/galactus-disks-look ok=0
	uuid=$(blkid -p -s UUID -o value "$dev") || uuid=''
	if [[ ! $uuid =~ ^[0-9a-fA-F-]{36}$ ]]; then
		unused "Its file system has no usable identity."
		return
	fi
	# First without writing anything, not even a journal.
	mkdir -p "$look"
	local how=ro,nosuid,nodev,noexec,noload
	[ "$type" = xfs ] && how=ro,nosuid,nodev,noexec,norecovery
	if ! mount -t "$type" -o "$how" "$dev" "$look"; then
		unused "Its $type file system cannot be mounted; see the log of galactus-disks.service."
		return
	fi
	ours "$look" || ok=1
	umount "$look"
	[ $ok = 0 ] || return

	mount=$dir/$uuid
	if [ "$type" = ext4 ]; then
		local rc=0
		e2fsck -p "$dev" || rc=$?
		if [ $rc -gt 1 ]; then
			unused "Its file system is damaged; run e2fsck $dev."
			return
		fi
	fi
	mkdir -p "$mount"
	if ! mount -t "$type" -o nosuid,nodev,noatime "$dev" "$mount"; then
		unused "Its $type file system cannot be mounted; see the log of galactus-disks.service."
		return
	fi
	# Again: the journal could have brought files back.
	if ! ours "$mount"; then
		umount "$mount"
		return
	fi
	if ! prepare "$dev" "$type"; then
		umount "$mount" || true
		unused "It cannot be written; see the log of galactus-disks.service."
		return
	fi
	state=used
	echo "galactus-disks: using $dev at $mount"
}

prepare() {
	# A volume can have grown while it was not used. An older kernel or a full
	# disk is no reason not to use it as it is.
	if [ "$2" = ext4 ]; then
		resize2fs "$1" || true
	else
		xfs_growfs "$mount" || true
	fi
	[ -e "$mount/$mark" ] || echo "$id" >"$mount/$mark" || return 1
	install -d -m 0700 -o "$user" -g "$group" "$mount/galactus"
}

# grow DISK MOUNT: enlarges the file system mounted there, and the partition it
# is in if that is the last one of the disk, to all of the disk. Nothing moves
# and nothing is unmounted; what cannot be done that way is only said.
grow() {
	local disk=$1 at=$2 source type size before after part rc=0
	[[ $ignored != *" $disk "* ]] || return 0
	source=$(findmnt -nvo SOURCE -M "$at") && type=$(findmnt -nvo FSTYPE -M "$at") || return 0
	source=$(readlink -f "$source")
	before=$(findmnt -bnvo SIZE -M "$at") || return 0
	# The kernel hears of a larger disk by itself or when it is asked.
	if [ -w "/sys/class/block/${disk##*/}/device/rescan" ]; then
		echo 1 >"/sys/class/block/${disk##*/}/device/rescan" || true
	fi
	size=$(blockdev --getsize64 "$disk") || return 0
	# A file system needs some of the space itself, at most about a tenth.
	[ $((size - size / 10)) -gt "$before" ] || [ "$source" = "$disk" ] || return 0
	if [ "$source" != "$disk" ]; then
		part=$(cat "/sys/class/block/${source##*/}/partition" 2>/dev/null) || part=''
		if [ -z "$part" ] || [ "$(lsblk -dnpo PKNAME "$source")" != "$disk" ]; then
			return 0 # LVM, encryption: whoever set it up knows how
		fi
		# 1 says that the partition cannot grow: it is not the last, or full.
		growpart "$disk" "$part" >/dev/null || rc=$?
		if [ $rc -gt 1 ]; then
			note="The disk is larger than its partition, which could not be enlarged; see the log of galactus-disks.service."
			return
		fi
		udevadm settle --timeout=10 || true
	fi
	size=$(blockdev --getsize64 "$source") || return 0
	rc=0
	case $type in
	ext4) resize2fs "$source" >/dev/null 2>&1 || rc=$? ;;
	xfs) xfs_growfs "$at" >/dev/null 2>&1 || rc=$? ;;
	*) [ $((size - size / 10)) -le "$before" ] || note="The disk is larger than its $type file system, which Galactus does not enlarge." ;;
	esac
	if [ $rc != 0 ]; then
		note="The disk is larger than its file system, which could not be enlarged; see the log of galactus-disks.service."
		echo "galactus-disks: enlarging $source at $at failed ($rc)" >&2
		return
	fi
	after=$(findmnt -bnvo SIZE -M "$at") || return 0
	if [ "$after" -gt $((before + before / 100)) ]; then
		echo "galactus-disks: $source at $at grew from $before to $after bytes"
		echo "$disk $before $after $(date +%s)" >>"$dir/.grown"
	fi
}

# growSystem DISK: the same for what the system and the database are on.
growSystem() {
	local at p done=" "
	for p in / /nix/store "${DATA_DIR:-/}"; do
		at=$(findmnt -nvo TARGET -T "$p" | tail -n 1) || continue
		[[ $done != *" $at "* ]] || continue
		done+="$at "
		# Whether it is on this disk, whatever lies between.
		if lsblk -snlpo NAME "$(findmnt -nvo SOURCE -M "$at" | tail -n 1)" 2>/dev/null | grep -qxF "$1"; then
			grow "$1" "$at"
		fi
	done
}

# handle: decides about one disk, described by lsblk's JSON.
handle() {
	local json=$1 dev mounts rc=0 found type
	dev=$(jq -r .name <<<"$json")
	mounts=$(jq -r '[.. | .mountpoints? // empty | .[] | select(. != null)] | .[]' <<<"$json")
	while IFS= read -r m; do
		if [[ $m == "$dir"/* ]]; then
			state=used mount=$m
			grow "$dev" "$m"
			return
		fi
	done <<<"$mounts"
	if [ -n "$mounts" ]; then
		state=system mount=$(head -n 1 <<<"$mounts")
		growSystem "$dev"
		return
	fi
	if [[ $ignored == *" $dev "* ]]; then
		unused "The server's configuration tells Galactus to leave it alone."
		return
	fi
	if [ "$(jq -r .ro <<<"$json")" = true ]; then
		unused "It is read-only."
		return
	fi
	if [ "$(jq -r '.rm or .tran == "usb"' <<<"$json")" = true ]; then
		unused "It is removable."
		return
	fi
	if [ "$(jq '.children // [] | length' <<<"$json")" != 0 ]; then
		unused "It has partitions or volumes on it."
		erasable "$dev"
		return
	fi
	found=$(blkid -p -o export "$dev") || rc=$?
	case $rc in
	0)
		type=$(sed -n 's/^TYPE=//p' <<<"$found")
		case $type in
		ext4 | xfs)
			adopt "$dev" "$type"
			;;
		'')
			unused "It has a partition table."
			;;
		*)
			unused "It is formatted as $type."
			;;
		esac
		;;
	2)
		# No signature is not the same as empty: an encrypted disk without a
		# header looks like this too.
		found=$(wipefs --no-act --parsable "$dev") || found=unknown
		if [ -n "$found" ] || ! cmp -s -n 16777216 "$dev" /dev/zero; then
			unused "It has data on it whose format is not known."
		# Without -F it refuses if it finds something after all.
		elif mkfs.ext4 -q -m 0 -L galactus "$dev" </dev/null; then
			adopt "$dev" ext4
		else
			unused "It could not be formatted; see the log of galactus-disks.service."
		fi
		;;
	*)
		unused "It has data on it whose format is not clear."
		;;
	esac
	if [ "$state" = unused ] && [[ $note != *galactus-disks.service* ]]; then
		erasable "$dev"
	fi
}

udevadm settle --timeout=30 || true

# Mount points of disks that are gone. A directory with files in it stays: it
# may come from a backup.
for d in "$dir"/*/; do
	[ -d "$d" ] && ! mountpoint -q "$d" && rmdir --ignore-fail-on-non-empty "$d"
done

report='[]'
# Without RAM disks, floppies, loop and network block devices and CD drives.
while IFS= read -r disk; do
	state='' note='' mount='' erase=''
	# One disk that fails must not keep the others from being used.
	handle "$disk" || unused "Looking at it failed; see the log of galactus-disks.service."
	size=$(blockdev --getsize64 "$(jq -r .name <<<"$disk")") || size=$(jq -r .size <<<"$disk")
	# "device from to when" of the last time it grew.
	grown=$(grep "^$(jq -r .name <<<"$disk") " "$dir/.grown" 2>/dev/null | tail -n 1) || grown=''
	report=$(jq -c --arg grown "$grown" --argjson disk "$disk" --argjson size "$size" --arg state "$state" --arg note "$note" --arg mount "$mount" --arg erase "$erase" \
		'. + [{device: $disk.name, model: (($disk.model // "") | gsub("^ +| +$"; "")), size: $size, state: $state, mount: $mount, note: $note, erase: $erase}
			+ ($grown | split(" ") | if length == 4 then {grown_from: (.[1] | tonumber), grown_to: (.[2] | tonumber), grown_at: (.[3] | tonumber)} else {} end)]' <<<"$report")
done < <(lsblk --json --bytes --paths --exclude 1,2,7,11,43 --output NAME,TYPE,SIZE,MODEL,MOUNTPOINTS,RO,RM,TRAN |
	jq -c '.blockdevices[] | select(.type == "disk" and .size > 0 and (.name | test("^/dev/(zram|nbd|mtd|drbd)") | not))')
echo "$report" >"$dir/report.json.new"
chmod 0644 "$dir/report.json.new"
mv "$dir/report.json.new" "$dir/report.json"
