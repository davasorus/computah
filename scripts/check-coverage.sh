#!/bin/sh
# Enforce minimum statement coverage for security-sensitive packages.
# Usage: scripts/check-coverage.sh
#
# Thresholds sit below the measured baseline so normal refactors do not fail
# the build, while a large untested addition still does. Raise them as the
# suites improve.
set -eu

fail=0
check() {
	pkg=$1
	min=$2
	pct=$(go test -count=1 -cover "./internal/$pkg" 2>/dev/null \
		| sed -n 's/.*coverage: \([0-9.]*\)% of statements.*/\1/p')
	if [ -z "$pct" ]; then
		echo "coverage: no result for internal/$pkg" >&2
		return 1
	fi
	awk -v pkg="$pkg" -v pct="$pct" -v min="$min" 'BEGIN {
		printf "internal/%-6s %5s%% (minimum %s%%)\n", pkg, pct, min
		exit !(pct + 0 >= min + 0)
	}' || fail=1
}

check agent 55
check core 60
check web 60

exit "$fail"
