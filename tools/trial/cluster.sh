#!/usr/bin/env bash
# Tries deployments on a real cluster, from a session of this project:
#
#   tools/trial/cluster.sh good CLUSTER NAME     a version that works
#   tools/trial/cluster.sh broken CLUSTER        one that never gets healthy
#
# What is deployed is the small service in tools/trial/service instead of this
# repository, as a commit of its own. Sessions may deploy only what is on their
# branch, so the branch leads to it until the deployment is over; the files
# stay as they are. Do not commit meanwhile. Removing the service again is for
# the user: Deploy > Clusters, the menu of "trial", Remove.
#
# The cluster has other projects in it: ask its owner first.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

commit() { # version
  local index tree
  index=$(mktemp -u)
  trap 'rm -f "$index"' RETURN
  export GIT_INDEX_FILE=$index
  git read-tree --empty
  (cd tools/trial/service && find . -type f | sort) | while read -r f; do
    f=${f#./}
    mode=100644
    [ -x "tools/trial/service/$f" ] && mode=100755
    git update-index --add --cacheinfo "$mode,$(git hash-object -w "tools/trial/service/$f"),$f"
  done
  jq -n --arg v "$1" '{version: 1, cluster: {services: {trial: {
    memory_mb: 64, public: true, persistent: true,
    health_path: "/cgi-bin/healthz", health_timeout_seconds: 20,
    env: {TRIAL_VERSION: $v}}}}}' >"$index.json"
  git update-index --add --cacheinfo "100644,$(git hash-object -w "$index.json"),galactus.json"
  rm -f "$index.json"
  tree=$(git write-tree)
  unset GIT_INDEX_FILE
  git commit-tree -m "chore: trial deployment ($1)" "$tree"
}

deploy() { # version, then the arguments of galactus deploy
  local trial branch head with
  trial=$(commit "$1")
  shift
  branch=$(git symbolic-ref HEAD)
  head=$(git rev-parse HEAD)
  with=$(git commit-tree -m "chore: trial deployment" -p "$head" -p "$trial" "$head^{tree}")
  # shellcheck disable=SC2064 # these very commits
  trap "git update-ref '$branch' '$head' '$with'" EXIT
  git update-ref "$branch" "$with" "$head"
  galactus deploy "$@" --allow-dirty --ref "$trial"
}

case ${1-}:$# in
good:3) deploy "$3" "$2" --address galactus-trial ;;
broken:2) deploy broken "$2" ;;
*) sed -n '2,15s/^# \{0,1\}//p' "$0" >&2; exit 2 ;;
esac
