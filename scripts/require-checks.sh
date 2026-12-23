#!/usr/bin/env bash
# Wait for the required CI and CodeQL checks to succeed on one commit.
# Usage: scripts/require-checks.sh <commit-sha> [timeout-seconds]
#
# The release workflows call this script before they create a tag or publish
# artifacts. The script uses the GitHub CLI and its built-in jq support.
# Set GH_TOKEN and GITHUB_REPOSITORY in the environment.
set -euo pipefail

sha="${1:?usage: require-checks.sh <commit-sha> [timeout-seconds]}"
timeout="${2:-1800}"
: "${GITHUB_REPOSITORY:?set GITHUB_REPOSITORY, for example owner/repo}"

required=(
  "build & test (ubuntu-latest)"
  "build & test (windows-latest)"
  "go mod tidy"
  "coverage floors"
  "golangci-lint"
  "Analyze (go)"
)

results="$(mktemp)"
trap 'rm -f "$results"' EXIT

deadline=$((SECONDS + timeout))
while true; do
  # A re-run creates a new check run with a higher id. Keep the newest result
  # for each name. Paginate because a commit can have more than 100 runs.
  gh api --paginate "repos/${GITHUB_REPOSITORY}/commits/${sha}/check-runs?per_page=100" \
    --jq '.check_runs[] | [.id, .name, (.conclusion // "pending")] | @tsv' \
    >"$results"

  pending=0
  for name in "${required[@]}"; do
    conclusion="$(awk -F '\t' -v n="$name" '$2 == n && ($1 + 0) > max {max = $1 + 0; c = $3} END {print (max == 0 ? "missing" : c)}' "$results")"
    case "$conclusion" in
      success)
        ;;
      failure|cancelled|timed_out|action_required|startup_failure|stale)
        echo "required check failed: $name ($conclusion)" >&2
        exit 1
        ;;
      *)
        echo "waiting for check: $name ($conclusion)"
        pending=1
        ;;
    esac
  done

  if [ "$pending" -eq 0 ]; then
    echo "all required checks passed for $sha"
    exit 0
  fi
  if [ "$SECONDS" -ge "$deadline" ]; then
    echo "timed out after ${timeout}s waiting for checks on $sha" >&2
    exit 1
  fi
  sleep 30
done
