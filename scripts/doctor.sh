#!/bin/sh
# Report stale worktrees and local backup files. This script deletes nothing.
# Usage: scripts/doctor.sh
set -u

status=0

echo "== git worktrees =="
git worktree list
count=$(git worktree list --porcelain | grep -c '^worktree ')
if [ "$count" -gt 1 ]; then
	echo "NOTE: $count worktrees exist. Remove stale ones with 'git worktree remove <path>'."
	status=1
fi

echo
echo "== backup files =="
backups=$(find . -path ./.git -prune -o -name '*.bak' -print)
if [ -n "$backups" ]; then
	echo "$backups"
	echo "NOTE: Backup files are local artifacts. Delete them after a final comparison."
	status=1
else
	echo "none"
fi

echo
echo "== module tidiness =="
if command -v go >/dev/null 2>&1; then
	if go mod tidy -diff >/dev/null 2>&1; then
		echo "go.mod and go.sum are tidy"
	else
		echo "NOTE: go.mod or go.sum needs 'go mod tidy'."
		status=1
	fi
else
	echo "go is not installed"
fi

exit "$status"
