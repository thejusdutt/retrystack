#!/usr/bin/env bash
# Runs inside golang:1.26 (Linux, cgo on). Clone (shallow, default branch) and
# scan each repo with the frozen Linux binary. Output goes to /out/sweep.
# usage (from the repo root, see run_docker.sh): run_linux.sh <owner/repo>...
set -uo pipefail
RS=/rs/retrystack-heldout-58bd9ea-linux
OUT=/out/sweep
mkdir -p /work "$OUT"
export GOPROXY=https://proxy.golang.org,direct GOTOOLCHAIN=auto
for full in "$@"; do
  name="${full#*/}"
  if [ ! -d "/work/$name" ]; then
    git clone -q --depth 1 "https://github.com/$full" "/work/$name" || { echo "$full clone-failed" >> "$OUT/runs.txt"; continue; }
  fi
  sha=$(git -C "/work/$name" rev-parse --short HEAD)
  # Download modules first, untimed, so the 10-minute budget measures the scan.
  (cd "/work/$name" && timeout 1800 go mod download > /dev/null 2>&1)
  start=$(date +%s)
  (cd "/work/$name" && timeout 600 "$RS" -dir . -format json > "$OUT/$name.json" 2> "$OUT/$name.err")
  code=$?
  echo "$full $sha exit=$code wall=$(( $(date +%s) - start ))s" >> "$OUT/runs.txt"
done
