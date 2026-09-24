#!/usr/bin/env bash
# T1d sweep: scan each repo with the default filter, 10-minute budget each.
# usage: eval/sweep.sh <dir with clones> <repo-name>...
set -uo pipefail
ROOT="$1"; shift
HERE="$(cd "$(dirname "$0")" && pwd)"
RS="$HERE/../bin/retrystack.exe"
export GOPROXY=https://proxy.golang.org,direct
for name in "$@"; do
  start=$(date +%s)
  (cd "$ROOT/$name" && timeout 600 "$RS" -dir . -format json > "$HERE/sweep/$name.json" 2> "$HERE/sweep/$name.err")
  code=$?
  echo "$name exit=$code wall=$(( $(date +%s) - start ))s" | tee -a "$HERE/sweep/runs.txt"
done
