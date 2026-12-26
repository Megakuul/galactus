#!/bin/sh
# Galactus end-of-turn memory check (requirement R3.3). Installed per session
# by galactusd; runs inside the session's sandbox with the working tree as
# current directory.
#
#   hook.sh base            record the state of the working tree (turn start)
#   hook.sh check           print "nag" if the turn changed files without
#                           touching a memory file, else "ok"; "nag" is
#                           printed at most once per recorded base
#                           "brief", also at most once, if it changed files
#                           for a message whose brief is still due
#   hook.sh base due        the same as base, and a brief is due from now on
#   hook.sh edit <cli>      before the agent CLI edits a file: refuses one in
#                           the working tree while a brief is due
#   hook.sh stop <word>     the agent CLI's own end-of-turn hook: runs check
#                           and answers in the CLI's hook protocol, using
#                           <word> as the decision that keeps the agent going
#
# The working tree is compared as a whole (committed, uncommitted and
# untracked files, honouring .gitignore) by writing it into a private index.
# The user's index, HEAD and stash are never touched.

state=@STATE@
self=${0%/*}
mode=${1:-}

tree() {
	real=$(git rev-parse --git-path index 2>/dev/null) || return 1
	# Seeding from the real index keeps git from re-hashing unchanged files.
	if [ ! -f "$state/index" ]; then
		if [ -f "$real" ]; then
			cp "$real" "$state/index" 2>/dev/null || :
		fi
	fi
	GIT_INDEX_FILE="$state/index" git add -A . >/dev/null 2>&1 || return 1
	GIT_INDEX_FILE="$state/index" git write-tree 2>/dev/null
}

# own lists the files the agent itself changed since turn-head, one per line
# and between empty lines: not what a merge brought in.
own() {
	IFS= read -r head <"$state/turn-head" 2>/dev/null || head=
	echo .
	if [ -n "$head" ] && git merge-base --is-ancestor "$head" HEAD 2>/dev/null; then
		git log --first-parent --no-merges --format= --name-only "$head..HEAD" 2>/dev/null
		git diff --name-only HEAD "$after" 2>/dev/null
	else
		git diff --name-only "$before" "$after" 2>/dev/null
	fi
	echo .
}

check() {
	[ -f "$state/turn-base" ] || { echo ok; return; }
	IFS= read -r before <"$state/turn-base" || { echo ok; return; }
	after=$(tree) || { echo ok; return; }
	[ -n "$before" ] && [ -n "$after" ] || { echo ok; return; }
	[ "$before" != "$after" ] || { echo ok; return; }
	memory=0
	other=0
	# A here-document instead of a pipe: the loop must set these variables
	# in this shell, not in a subshell.
	own=$(own)
	while IFS= read -r path; do
		case "$own" in
		*"
$path
"*) ;;
		*) continue ;; # came with a merge of the default branch
		esac
		case $path in
		@MEMORY_PATTERN@) memory=1 ;;
		'') ;;
		*) other=1 ;;
		esac
	done <<LIST
$(git diff --name-only "$before" "$after" 2>/dev/null)
LIST
	if [ "$other" = 1 ] && [ -e "$state/brief-due" ] && [ ! -e "$state/brief-nagged" ]; then
		# One reminder per turn: this one names the memory too.
		: >"$state/brief-nagged"
		: >"$state/nagged"
		echo brief
	elif [ "$other" = 1 ] && [ "$memory" = 0 ] && [ ! -e "$state/nagged" ]; then
		: >"$state/nagged"
		echo nag
	else
		echo ok
	fi
}

case $mode in
base)
	rm -f "$state/nagged" "$state/brief-nagged" "$state/hook-ran" 2>/dev/null
	if [ "${2:-}" = due ]; then : >"$state/brief-due"; fi
	# An empty base (not a git repository) makes check answer "ok".
	tree >"$state/turn-base" 2>/dev/null || : >"$state/turn-base"
	git rev-parse -q --verify HEAD >"$state/turn-head" 2>/dev/null || : >"$state/turn-head"
	;;
check)
	check
	;;
edit)
	if [ -e "$state/brief-due" ]; then
		here=$(pwd -P)
		held=
		# The CLI's JSON; only files of the working tree are held back.
		case ${2:-claude} in
		claude)
			case $(cat) in
			*"_path\":\"$here/"* | *"_path\": \"$here/"* | *"_path\":\"$PWD/"* | *"_path\": \"$PWD/"*) held=1 ;;
			esac
			;;
		codex)
			# A patch, which names files relative to the working tree.
			case $(cat) in
			*"*** Add File: "[!/]* | *"*** Update File: "[!/]* | *"*** Delete File: "[!/]* | *" File: $here/"* | *" File: $PWD/"*) held=1 ;;
			esac
			;;
		antigravity)
			case $(cat) in
			*"\"Path\":\""[!/]* | *"\"Path\": \""[!/]* | *"\"Path\":\"$here/"* | *"\"Path\": \"$here/"* | *"\"Path\":\"$PWD/"* | *"\"Path\": \"$PWD/"*) held=1 ;;
			esac
			;;
		esac
		if [ -n "$held" ]; then
			cat "$self/edit-${2:-claude}.json"
			exit 0
		fi
	fi
	if [ "${2:-}" = antigravity ]; then echo '{}'; fi
	;;
stop)
	: >"$state/hook-ran"
	case $(check) in
	nag) file=stop ;;
	brief) file=brief ;;
	*) file= ;;
	esac
	if [ -n "$file" ] && IFS= read -r answer <"$self/$file-${2:-block}.json"; then
		printf '%s\n' "$answer"
	else
		echo '{}'
	fi
	;;
*)
	echo "usage: hook.sh base [due]|check|edit <cli>|stop <decision>" >&2
	exit 64
	;;
esac
exit 0
