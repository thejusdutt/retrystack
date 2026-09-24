#!/usr/bin/env bash
# Clone (shallow, default branch) and scan held-out repos with the frozen binary.
# usage: eval/heldout/run.sh <clone dir> <owner/repo>...
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$1"; shift
RS="$HERE/../../bin/frozen/retrystack-heldout-58bd9ea.exe"
OUT="$HERE/sweep"
mkdir -p "$ROOT" "$OUT"
export GOPROXY=https://proxy.golang.org,direct
for full in "$@"; do
  name="${full#*/}"
  if [ ! -d "$ROOT/$name" ]; then
    git clone -q --depth 1 "https://github.com/$full" "$ROOT/$name" || { echo "$full clone-failed" | tee -a "$OUT/runs.txt"; continue; }
  fi
  sha=$(git -C "$ROOT/$name" rev-parse --short HEAD)
  # Download modules first, untimed, so the 10-minute budget measures the scan.
  (cd "$ROOT/$name" && timeout 1800 go mod download > /dev/null 2>&1)
  start=$(date +%s)
  (cd "$ROOT/$name" && timeout 600 "$RS" -dir . -format json > "$OUT/$name.json" 2> "$OUT/$name.err")
  code=$?
  echo "$full $sha exit=$code wall=$(( $(date +%s) - start ))s" | tee -a "$OUT/runs.txt"
done
