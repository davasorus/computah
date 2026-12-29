#!/usr/bin/env bash
# Report the Conventional Commits reason for the next svu version.
# Usage: scripts/next-release.sh [--dry-run]
#
# Prints shell-compatible key=value lines. The prepare-release workflow passes
# these values to GITHUB_OUTPUT. This script does not create tags.
set -euo pipefail

dry_run=0
if [[ "${1:-}" == "--dry-run" ]]; then
  dry_run=1
elif [[ $# -gt 0 ]]; then
  echo "usage: $0 [--dry-run]" >&2
  exit 2
fi

# svu is pinned as a go.mod tool directive. Keep the script independent of
# a separately installed binary: prefer one on PATH for fixture tests, then
# fall back to the module tool.
if command -v svu >/dev/null 2>&1; then
  SVU=(svu)
else
  SVU=(go tool svu)
fi

current="$("${SVU[@]}" current)"
raw="$("${SVU[@]}" next --verbose 2>&1)"
next="$(printf '%s\n' "$raw" | tail -n 1)"

# svu --verbose names the highest-priority commit that caused a bump. Also
# inspect the full range so the report explains no-bump and mixed cases.
reason="$(printf '%s\n' "$raw" | sed -n 's/^found [a-z]* change: /svu: /p' | tail -n 1)"

prev_tag="$(git describe --tags --abbrev=0 --match 'v*' 2>/dev/null || true)"
if [[ -n "$prev_tag" ]]; then
  range="${prev_tag}..HEAD"
else
  range="HEAD"
fi

commits="$(git log --no-merges --format='%h %s' "$range" 2>/dev/null || true)"
# svu v3.4.4 bumps only for feat and fix, plus any type with ! or a
# BREAKING CHANGE footer. Keep this list aligned with the pinned svu version.
release_worthy="$(printf '%s\n' "$commits" | grep -E '^[0-9a-f]+ (feat|fix)(\([^)]*\))?!?:' || true)"
breaking_footer="$(git log --no-merges --format='%h %s%n%b' "$range" 2>/dev/null | grep -B1 -E '^BREAKING[ -]CHANGE:' | grep -E '^[0-9a-f]+ ' || true)"
if [[ -n "$breaking_footer" ]]; then
  release_worthy="${release_worthy}${release_worthy:+$'\n'}${breaking_footer}"
fi
if [[ -n "$release_worthy" ]]; then
  release_worthy="$(printf '%s\n' "$release_worthy" | sort -u)"
  reason="${reason:+${reason}; }release commits since ${prev_tag:-start}: $(printf '%s' "$release_worthy" | tr '\n' ';')"
fi

bump=none
if [[ "$next" != "$current" ]]; then
  current_core="${current#v}"
  next_core="${next#v}"
  IFS=. read -r cur_major cur_minor cur_patch <<<"$current_core"
  IFS=. read -r next_major next_minor next_patch <<<"$next_core"
  if [[ "$next_major" != "$cur_major" ]]; then
    bump="major"
  elif [[ "$next_minor" != "$cur_minor" ]]; then
    bump="minor"
  elif [[ "$next_patch" != "$cur_patch" ]]; then
    bump="patch"
  else
    echo "cannot classify version change: ${current} -> ${next}" >&2
    exit 1
  fi
fi

# A dry run reports a real proposal, but tells the workflow not to release it.
# Only a genuine no-bump result sets skip=true here.
skip=false
if [[ "$next" == "$current" ]]; then
  skip=true
  commit_list="$(printf '%s' "${commits:-no commits}" | tr '\n' ';')"
  commit_list="${commit_list%;}"
  reason="no release-worthy commits since ${prev_tag:-start}; ${commit_list}"
elif git rev-parse "$next" >/dev/null 2>&1; then
  echo "tag $next already exists" >&2
  exit 1
fi

if [[ "$dry_run" -eq 1 ]]; then
  reason="${reason:+${reason}; }dry run"
fi

printf 'current=%s\n' "$current"
printf 'next=%s\n' "$next"
printf 'bump=%s\n' "$bump"
printf 'reason=%s\n' "$reason"
printf 'skip=%s\n' "$skip"
printf 'dry_run=%s\n' "$dry_run"
