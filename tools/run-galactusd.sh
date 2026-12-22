#!/usr/bin/env bash
# Start galactusd from the working tree with a throwaway data directory and
# print the URL and the first-run setup token.
#
#   tools/run-galactusd.sh [PORT]        (default 8420; nodes on PORT+1)
#
# GALACTUS_RUN_KEEP=1 keeps the data directory after exit.
# GALACTUS_RUN_NOSANDBOX=1 runs agents without bubblewrap (development only),
# for machines where unprivileged user namespaces are disabled.
# Needs go on PATH (`just run` provides it).
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
port=${1:-8420}
node_port=$((port + 1))

tmp=$(mktemp -d "${TMPDIR:-/tmp}/galactus-run.XXXXXX")
cleanup() {
	if [ -n "${GALACTUS_RUN_KEEP:-}" ]; then
		echo "data directory kept: $tmp/data" >&2
	else
		rm -rf "$tmp"
	fi
}
trap cleanup EXIT

echo "building galactusd and galactus..." >&2
CGO_ENABLED=0 go build -o "$tmp/bin/" ./cmd/galactusd ./cmd/galactus

sandbox_disabled=false
[ -n "${GALACTUS_RUN_NOSANDBOX:-}" ] && sandbox_disabled=true

# WebAuthn accepts plain http only for localhost, hence the public URL.
url="http://localhost:$port"
cat >"$tmp/config.json" <<EOF
{
  "data_dir": "$tmp/data",
  "listen": "127.0.0.1:$port",
  "node_listen": "127.0.0.1:$node_port",
  "public_url": "$url",
  "node_url": "https://localhost:$node_port",
  "galactus_bin": "$tmp/bin/galactus",
  "sandbox": { "disabled": $sandbox_disabled }
}
EOF

echo "data directory: $tmp/data (removed on exit)" >&2
"$tmp/bin/galactusd" -config "$tmp/config.json" 2>&1 | while IFS= read -r l; do
	printf '%s\n' "$l"
	if [[ $l == *setup_token=* ]]; then
		token=${l##*setup_token=}
		token=${token%% *}
		printf '\n  Galactus is running at %s\n  Setup token: %s\n  (register a passkey with it; Ctrl-C stops and deletes everything)\n\n' "$url" "$token"
	fi
done
