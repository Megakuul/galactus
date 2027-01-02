#!/usr/bin/env bash
# Go back to the look and the name from before the rain frogs (D207): the painted
# backdrop, the ring as the app icon, and the name Galactus. Without them, this does
# nothing.
#
#   tools/former-look.sh
#
# The backup is the history of this repository. This turns the shown name back
# and takes what the commit that added the landing page changed out of today's
# tree, so everything built since stays. It makes one commit, ready to ship;
# reverting that commit brings the frogs and the name Raincall again.
#
# Where somebody changed the same lines since, it names the files and stops.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
ui=internal/web/ui
js=$ui/static/js
me=tools/former-look.sh
# The record of what was asked for and decided stays as it is.
record=(docs/IDEA.md docs/DECISIONS.md docs/REQUESTS.md docs/REQUIREMENTS.md docs/STATUS.md docs/VERIFIED.md)
outside=(":!$me")
for f in "${record[@]}"; do outside+=(":!$f"); done

die() {
	echo "former-look: $*" >&2
	exit 1
}

[ -e "$ui/welcome.html" ] || { echo "The former look is already there."; exit 0; }
[ -z "$(git status --porcelain)" ] || die "commit or stash your changes first"
look=$(git log --diff-filter=A --format=%H -- "$ui/welcome.html" | tail -1)
[ -n "$look" ] || die "the history of the look is missing here; a full clone has it (git fetch --unshallow)"
start=$(git rev-parse HEAD)

# 1. The name. Only whole words: nothing technical was ever renamed.
while IFS= read -r f; do
	sed -i 's/\bRaincall\b/Galactus/g' "$f"
done < <(git grep -lIw Raincall -- . "${outside[@]}" || true)
git add -u
git diff --cached --quiet || git commit -qm "refactor: show the name Galactus again"

# 2. The look.
git revert --no-commit "$look" >/dev/null 2>&1 || true
# Pictures, and what belongs to one look alone, are never merged.
while IFS= read -r f; do
	case $f in
	*.png | *.ico | *.webp | *.woff2 | *.svg | tools/* | "$js/ui/presence.js" | "$js/ui/photos.js" | "$ui/static/css/presence.css" | "$ui/static/css/welcome.css" | "$ui"/*.html)
		[ "$f" != "$ui/index.html" ] || continue
		if git cat-file -e "$look^:$f" 2>/dev/null; then
			git checkout -q "$look^" -- "$f"
		else
			git rm -qf --ignore-unmatch -- "$f"
		fi
		;;
	esac
done < <(git diff --name-only --no-renames "$look^" "$look")
git rm -rqf --ignore-unmatch -- "$ui/static/photos" # also those added since

# 3. Code written since may ask for a frog. It gets none, and keeps working.
if git grep -qE "/photos\.js['\"]" -- "$js"; then
	{
		echo "// There are no photographs in this look; code that asks for one gets none."
		echo
		{ git show "$start:$js/ui/photos.js" | sed -nE 's/^export (const|function) ([A-Za-z]+).*/\2/p'; } |
			while IFS= read -r name; do echo "export const $name = () => null;"; done
	} >"$js/ui/photos.js"
	git add -- "$js/ui/photos.js"
fi
if git grep -qw sessionMark -- "$js" && ! grep -q "export function sessionMark" "$js/ui/kit.js"; then
	cat >>"$js/ui/kit.js" <<-'EOF'

		/** The mark of a session: that of its agent. */
		export function sessionMark(sess, { small = false, label: named = false } = {}) {
		  return avatar(sess.agent, { small, label: named });
		}
	EOF
	git add -- "$js/ui/kit.js"
fi

# What describes the look goes back with it; the rest of these documents is merged.
for f in internal/web/DESIGN.md internal/web/VENDORED.md; do
	[ -n "$(git diff --name-only --diff-filter=U -- "$f")" ] || continue
	tmp=$(mktemp -d)
	git show "HEAD:$f" >"$tmp/now"
	git show "$look:$f" >"$tmp/look"
	git show "$look^:$f" >"$tmp/former"
	git merge-file -p --theirs "$tmp/now" "$tmp/look" "$tmp/former" >"$f"
	rm -r "$tmp"
	git add -- "$f"
done

left=$(git diff --name-only --diff-filter=U)
if [ -n "$left" ]; then
	cat >&2 <<-EOF
		former-look: not done yet. These files were changed since in the same places:

		$left

		Settle the marked places (the side "parent of" is the former look), then
		  git add -A && git commit
		or leave everything as it was with
		  git revert --abort; git reset --hard $(git rev-parse --short "$start")
	EOF
	exit 1
fi
git reset -q --soft "$start"
git revert --quit 2>/dev/null || true
git commit -qm "feat(web)!: bring the former look and name back" \
	-m "Pictures, colours and the name are those from before the rain frogs; everything built since stays."
echo "The former look and the name Galactus are back and committed. Write it down in docs/IDEA.md,"
echo "docs/REQUIREMENTS.md (R9.11) and docs/DECISIONS.md, run the tests, and ship."
echo "An installed app may keep its icon until it is added again."
