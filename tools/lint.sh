#!/usr/bin/env bash
# golangci-lint over the module, tolerant of a tree that is mid-change.
#
# golangci-lint reports nothing but the type errors when any package fails to
# type-check. With fifteen people in the tree that is the normal state, so
# this wrapper drops the packages that do not compile, lints the rest, and
# lists the dropped ones at the end. It still exits non-zero for them: a
# package that does not compile is not clean.
#
#   tools/lint.sh [golangci-lint flags...]
#
# Needs go and golangci-lint on PATH (`just lint` provides both).
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
module=$(go list -m)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

mapfile -t pkgs < <(go list -e ./... | sed "s|^$module|.|")
broken=()

for _ in 1 2 3 4 5 6 7 8 9 10; do
	status=0
	golangci-lint run "$@" --output.text.path "$tmp/out.txt" \
		--output.json.path "$tmp/out.json" "${pkgs[@]}" >/dev/null 2>"$tmp/err" || status=$?
	# Directories of the files with type errors; each is one package.
	mapfile -t bad < <(jq -r '.Issues[]? | select(.FromLinter == "typecheck") | .Pos.Filename' "$tmp/out.json" 2>/dev/null |
		xargs -r -n1 dirname | sort -u)
	if [ "${#bad[@]}" -eq 0 ]; then
		break
	fi
	for d in "${bad[@]}"; do
		broken+=("./$d")
		grep -F "$d/" "$tmp/out.txt" | grep -F '(typecheck)' | sed 's/^/  /' >>"$tmp/typecheck" || true
	done
	keep=()
	for p in "${pkgs[@]}"; do
		skip=
		for d in "${bad[@]}"; do [ "$p" = "./$d" ] && skip=1; done
		[ -z "$skip" ] && keep+=("$p")
	done
	pkgs=("${keep[@]}")
done

if [ "$status" -ne 0 ] && [ ! -s "$tmp/out.txt" ]; then
	# golangci-lint itself failed (bad config, crash): show why.
	cat "$tmp/err" >&2
	exit "$status"
fi
cat "$tmp/out.txt"
# LINT_JSON=file keeps the machine-readable report (CI uploads it).
if [ -n "${LINT_JSON:-}" ]; then cp "$tmp/out.json" "$LINT_JSON"; fi

if [ "${#broken[@]}" -gt 0 ]; then
	echo >&2
	echo "lint: these packages do not type-check and were not linted:" >&2
	cat "$tmp/typecheck" >&2
	exit 1
fi
exit "$status"
