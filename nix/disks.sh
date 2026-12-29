# Takes the disks nobody uses for Galactus (decision D91) and says in
# DIR/report.json what became of each disk. Run by the NixOS module as root, at
# boot and every few minutes, so that a disk that is added, or one that is
# enlarged, is used without a restart.
#
#   galactus-disks DIR USER GROUP [IGNORED DEVICE...]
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

# grow DEVICE TYPE DIR: gives the file system mounted there the space of a disk
# that was enlarged; it stays in use meanwhile. An older kernel or a full disk
# is no reason not to use it as it is. Without a change it does nothing.
grow() {
	local out rescan=/sys/class/block/${1##*/}/device/rescan
	# A SCSI disk is asked for its size only when somebody wants to know.
	if [ -w "$rescan" ]; then
		echo 1 >"$rescan" || true
	fi
	if [ "$2" = ext4 ]; then
		out=$(resize2fs "$1" 2>&1) || echo "galactus-disks: $1 cannot be enlarged: $out"
	else
		out=$(xfs_growfs "$3" 2>&1) || echo "galactus-disks: $1 cannot be enlarged: $out"
	fi
}

prepare() {
	grow "$1" "$2" "$mount"
	[ -e "$mount/$mark" ] || echo "$id" >"$mount/$mark" || return 1
	install -d -m 0700 -o "$user" -g "$group" "$mount/galactus"
}

# handle: decides about one disk, described by lsblk's JSON.
handle() {
	local json=$1 dev mounts rc=0 found type
	dev=$(jq -r .name <<<"$json")
	mounts=$(jq -r '[.. | .mountpoints? // empty | .[] | select(. != null)] | .[]' <<<"$json")
	while IFS= read -r m; do
		if [[ $m == "$dir"/* ]]; then
			state=used mount=$m
			type=$(findmnt -n -o FSTYPE --mountpoint "$m") || type=''
			case $type in
			ext4 | xfs) grow "$dev" "$type" "$m" ;;
			esac
			return
		fi
	done <<<"$mounts"
	if [ -n "$mounts" ]; then
		state=system mount=$(head -n 1 <<<"$mounts")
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
	report=$(jq -c --argjson disk "$disk" --argjson size "$size" --arg state "$state" --arg note "$note" --arg mount "$mount" --arg erase "$erase" \
		'. + [{device: $disk.name, model: (($disk.model // "") | gsub("^ +| +$"; "")), size: $size, state: $state, mount: $mount, note: $note, erase: $erase}]' <<<"$report")
done < <(lsblk --json --bytes --paths --exclude 1,2,7,11,43 --output NAME,TYPE,SIZE,MODEL,MOUNTPOINTS,RO,RM,TRAN |
	jq -c '.blockdevices[] | select(.type == "disk" and .size > 0 and (.name | test("^/dev/(zram|nbd|mtd|drbd)") | not))')
echo "$report" >"$dir/report.json.new"
chmod 0644 "$dir/report.json.new"
mv "$dir/report.json.new" "$dir/report.json"
