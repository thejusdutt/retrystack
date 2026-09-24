#!/usr/bin/env bash
# T1d sweep: scan each repo with the default filter, 10-minute budget each.
# usage: eval/sweep.sh <dir with clones> <repo-name>...
set -uo pipefail
ROOT="$1"; shift
HERE="$(cd "$(dirname "$0")" && pwd)"
RS="${RS:-$HERE/../bin/retrystack.exe}"
OUT="${OUT:-$HERE/sweep}"
export GOPROXY=https://proxy.golang.org,direct
for name in "$@"; do
  start=$(date +%s)
  (cd "$ROOT/$name" && timeout 600 "$RS" -dir . -format json > "$OUT/$name.json" 2> "$OUT/$name.err")
  code=$?
  echo "$name exit=$code wall=$(( $(date +%s) - start ))s" | tee -a "$OUT/runs.txt"
done
