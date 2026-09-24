#!/usr/bin/env bash
# Print the first load error for repos already cloned in /work (text mode shows it).
export GOPROXY=https://proxy.golang.org,direct GOTOOLCHAIN=auto
for name in "$@"; do
  (cd "/work/$name" && /rs/retrystack-heldout-70fb55a-linux -dir . 2>&1 | grep -o "load errors (first: .*" | head -1 | sed "s|^|$name: |")
done
