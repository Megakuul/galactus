#!/usr/bin/env bash
# Starts a run of the "Node release" workflow again when one of its jobs never
# got a machine: GitHub gives up after 15 minutes without a free one, which
# happens to macOS, and until the next change of the helper nothing would be
# published. A test that failed is not run again.
#
#   GH_REPO=owner/name rerun-unstarted.sh RUN_ID ATTEMPT
set -euo pipefail
run=${1:?run ID} attempt=${2:?attempt}

unstarted=$(gh api "repos/$GH_REPO/actions/runs/$run/attempts/$attempt/jobs" --jq '.jobs[] | select(.conclusion == "cancelled" and (.steps | length) == 0) | .name')
if [ -z "$unstarted" ]; then
  echo "every job had a machine: nothing to repeat"
  exit 0
fi
echo "never got a machine: $unstarted"
if [ "$attempt" -ge 8 ]; then
  echo "::error::No machine in $attempt attempts: the helper is not published. Start the run again by hand."
  exit 1
fi
# An older release must not be published over a newer one.
newest=$(gh api "repos/$GH_REPO/actions/workflows/node-release.yml/runs?branch=main&per_page=1" --jq '.workflow_runs[0].id')
if [ "$newest" != "$run" ]; then
  echo "run $newest is newer: left alone"
  exit 0
fi
gh api --method POST "repos/$GH_REPO/actions/runs/$run/rerun"
echo "started again"
