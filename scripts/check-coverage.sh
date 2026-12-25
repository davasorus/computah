#!/bin/sh
# Enforce per-package statement coverage from an existing profile.
# Usage: scripts/check-coverage.sh cover.out
set -eu
profile=${1:?usage: check-coverage.sh <coverprofile>}
awk '
	BEGIN { floor["agent"]=62; floor["core"]=62; floor["web"]=68; floor["tui"]=65; floor["tools_ext"]=55; floor["md"]=85 }
	NR == 1 { next }
	{
		split($1, at, ":"); n = split(at[1], seg, "/"); pkg = seg[n-1]
		if (!($1 in stmts)) { stmts[$1] = $2; total[pkg] += $2 }
		if ($3 > 0 && !($1 in hit)) { hit[$1] = 1; covered[pkg] += $2 }
	}
	END {
		for (p in floor) {
			if (!total[p]) { printf "%-10s no coverage data\n", p; bad = 1; continue }
			pct = 100 * covered[p] / total[p]
			printf "%-10s %5.1f%% (minimum %d%%)\n", p, pct, floor[p]
			if (pct < floor[p]) bad = 1
		}
		exit bad
	}
' "$profile"
