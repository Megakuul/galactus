#!/usr/bin/env bash
# Bring the serious Galactus look back, the one from before Barack Obama (D200).
#
#   tools/serious-look.sh
#
# The backup is the history of this repository: the commit before the one
# that added lib/name.js has the serious look, and the one before this script
# was added has the other. What changed between the two is taken out of
# today's tree, so everything built since stays. It makes one commit, ready to
# ship; `git revert` of that commit brings Barack Obama back.
#
# When somebody changed the same lines since, it names the files and stops.
# Run again after that, it only tidies up and says what is left.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
js=internal/web/ui/static/js
subject="feat(web)!: bring the serious look back"
# The record of what was asked for and decided is not part of the look.
record=(docs/DECISIONS.md docs/REQUESTS.md docs/REQUIREMENTS.md docs/STATUS.md)

die() {
	echo "serious-look: $*" >&2
	exit 1
}
before() { # the commit before the one that first added file $1
	local added
	added=$(git log --diff-filter=A --format=%H -- "$1" | tail -1)
	[ -n "$added" ] || die "the history of $1 is missing here; a full clone has it (git fetch --unshallow)"
	git rev-parse "$added^"
}

# The other look brought three helpers: major in ui/kit.js, NAME and
# windowTitle in lib/name.js. Code written since may use them anywhere, so the
# merge keeps them, with plain words, and every import of them. What nobody
# needs goes afterwards. The other way round a screen would lose its import
# and break, and every changed import line would be a conflict.
plain_name() {
	cat <<-'EOF'
		// What the console calls itself.

		export const NAME = 'Galactus';

		/** The title of the browser tab. */
		export const windowTitle = (what) => (what ? `${what} · ${NAME}` : NAME);
	EOF
}
plain_major='/** The words of a title or a tab. */
export function major(what) { return what; }
'
imports() { # first and last line of the imports of the module on stdin
	awk '/^import / { if (!a) a = NR; open = 1 } open && /;$/ { b = NR; open = 0 } END { print a + 0, b + 0 }'
}
serious_module() { # module $3 as it was in commit $1, with the imports it has in commit $2
	local a b c d
	read -r a b < <(git show "$1:$3" | imports)
	read -r c d < <(git show "$2:$3" | imports)
	if [ "$a" = 0 ] || [ "$c" = 0 ]; then
		git show "$1:$3"
		return
	fi
	git show "$1:$3" | awk -v a="$a" 'NR < a'
	git show "$2:$3" | awk -v c="$c" -v d="$d" 'NR >= c && NR <= d'
	git show "$1:$3" | awk -v b="$b" -v kit="$([ "$3" = "$js/ui/kit.js" ] && echo 1)" -v major="$plain_major" \
		'NR > b { if (kit && /^export function section\(/) print major; print }'
}

[ -z "$(git status --porcelain)" ] || die "commit or stash your changes first"

if grep -qs "Barack Obama" "$js/lib/name.js"; then
	serious=$(before "$js/lib/name.js")
	funny=$(before tools/serious-look.sh)

	# One commit that turns the last funny tree into the serious one.
	index=$(mktemp -u)
	trap 'rm -f "$index"' EXIT
	put() { # stdin becomes file $1 of that commit
		local blob
		blob=$(git hash-object -w --stdin)
		GIT_INDEX_FILE=$index git update-index --add --cacheinfo "100644,$blob,$1"
	}
	GIT_INDEX_FILE=$index git read-tree "$serious"
	git ls-tree "$funny" -- "${record[@]}" | GIT_INDEX_FILE=$index git update-index --index-info
	changed=$(git diff --name-only --diff-filter=M --no-renames "$serious" "$funny" -- "$js")
	while IFS= read -r f; do serious_module "$serious" "$funny" "$f" | put "$f"; done <<<"$changed"
	plain_name | put "$js/lib/name.js"
	back=$(git commit-tree "$(GIT_INDEX_FILE=$index git write-tree)" -p "$funny" -m "$subject" \
		-m "Words, pictures and colours are those from before Barack Obama; everything built since stays.")

	git cherry-pick "$back" >/dev/null 2>&1 || true
	# Pictures are never merged, and what draws them goes with them.
	whole=$(git diff --name-only --no-renames "$serious" "$funny" -- internal/web/ui/static/icons tools "$js/lib/name.js")
	while IFS= read -r f; do
		if git cat-file -e "$back:$f" 2>/dev/null; then git checkout -q "$back" -- "$f"; else git rm -qf --ignore-unmatch -- "$f"; fi
	done <<<"$whole"

	left=$(git diff --name-only --diff-filter=U)
	if [ -n "$left" ]; then
		cat >&2 <<-EOF
			serious-look: not done. These files were changed since in the same places:

			$left

			Settle the marked places (the side "$(git log -1 --format=%h "$back")" is the serious one), then
			  git add -A && git -c core.editor=true cherry-pick --continue && tools/serious-look.sh
			or leave everything as it was with
			  git cherry-pick --abort
		EOF
		exit 1
	fi
	if git rev-parse -q --verify CHERRY_PICK_HEAD >/dev/null; then
		git -c core.editor=true cherry-pick --continue >/dev/null
	else
		git diff --cached --quiet || git commit -q --amend --no-edit
	fi
fi

# Drop the helpers where nobody uses them. In doubt they stay: an import too
# many does no harm.
imported() { # does module $2 import the name $1?
	tr '\n' ' ' <"$2" | grep -oE "import \{[^}]*\} from" | grep -E "[{, ]$1[,} ]" >/dev/null
}
used() { # does module $2 mention the name $1 outside of imports, comments and its definition?
	awk '/^import / { open = 1 } !open { print } open && /;$/ { open = 0 }' "$2" |
		grep -vE "^[[:space:]]*(//|/?\*)|^export (const|function) $1[^[:alnum:]_]" |
		grep -E "(^|[^[:alnum:]_\$])$1([^[:alnum:]_\$]|\$)" >/dev/null
}
drop() { # takes the name $1 out of the imports of module $2
	awk -v n="$1" '
		!open && /^import \{/ { open = 1; s = "" }
		!open { print; next }
		{ s = s (s == "" ? "" : "\n") $0 }
		!/;$/ { next }
		{
			open = 0
			if (s ~ "^import \\{[ \n]*" n ",?[ \n]*\\}") next
			if (!sub(" " n ",", "", s)) sub(",[ \n]*" n " ", " ", s)
			print s
		}' "$2" >"$2.new"
	cat "$2.new" >"$2"
	rm "$2.new"
}
modules=$(git ls-files -- "$js/*.js")
while IFS= read -r f; do
	for name in major NAME windowTitle; do
		if imported "$name" "$f" && ! used "$name" "$f"; then drop "$name" "$f"; fi
	done
done <<<"$modules"
if [ -e "$js/lib/name.js" ] && ! git grep -qE "/name\.js['\"]" -- "$js"; then git rm -qf -- "$js/lib/name.js"; fi
if grep -q "^export function major(what) { return what; }" "$js/ui/kit.js"; then
	keep=
	while IFS= read -r f; do
		[ -e "$f" ] || continue
		if used major "$f" && { imported major "$f" || grep -q "kit\.js" "$f" || [ "$f" = "$js/ui/kit.js" ]; }; then keep=1; fi
	done <<<"$modules"
	if [ -z "$keep" ]; then
		awk '/^\/\*\* The words of a title or a tab\. \*\/$/ { skip = 3 } skip > 0 { skip--; next } { print }' "$js/ui/kit.js" >"$js/ui/kit.js.new"
		cat "$js/ui/kit.js.new" >"$js/ui/kit.js"
		rm "$js/ui/kit.js.new"
	fi
fi
if [ -n "$(git status --porcelain)" ]; then
	git add -A -- "$js"
	if [ "$(git log -1 --format=%s)" = "$subject" ]; then
		git commit -q --amend --no-edit
	else
		git commit -q -m "refactor(web): drop what only the other look needed"
	fi
fi

left=$(git grep -il "obama" -- . ':!docs' ':!tools/serious-look.sh' || true)
[ -z "$left" ] || die "the serious look is back, but these still mention him; change them by hand:
$left"
echo "The serious look is back and committed. Left to do: say so in docs/STATUS.md, docs/REQUIREMENTS.md (R9.11)"
echo "and docs/DECISIONS.md (D200), then ship. An installed app may keep its icon until it is added again."
