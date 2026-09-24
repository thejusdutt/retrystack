#!/usr/bin/env bash
# T1b: dynamic reproduction of goclaw #254 using goclaw's own code.
# usage: eval/t1b/run.sh /path/to/goclaw-checkout
set -euo pipefail
G="$1"; HERE="$(cd "$(dirname "$0")" && pwd)"
export GOPROXY=https://proxy.golang.org,direct
for rev in 4d342a81 b4f38676; do
  git -C "$G" checkout -q "$rev"
  cp "$HERE/zz_retrystack_t1b_test.go.txt" "$G/internal/tools/zz_retrystack_t1b_test.go"
  cp "$HERE/prefix_ctx.go.txt" "$G/internal/tools/zz_retrystack_ctx_test.go"
  for mr in 1 2 3; do
    (cd "$G" && T1B_MAX_RETRIES=$mr go test ./internal/tools/ -run TestRetrystackT1B -v -count=1 2>&1 | grep -o "RESULT.*backend_hits=[0-9]*" | sed "s/^/$rev /")
  done
  rm "$G"/internal/tools/zz_retrystack_*
done
