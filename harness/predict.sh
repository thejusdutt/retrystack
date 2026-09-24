#!/usr/bin/env bash
# Run retrystack on every scenario and save its JSON. Commit the output before
# running the harness: git history is the evidence predictions came first.
set -euo pipefail
cd "$(dirname "$0")"
RS=../bin/retrystack.exe
for d in scenarios/*/; do
  id=$(basename "$d")
  for part in client mid; do
    [ -d "$d$part" ] || continue
    args=(-dir . -format json -all)
    if [ "$part" = client ] && [ -f "$d/routes.yaml" ]; then args+=(-routes "$d/routes.yaml"); fi
    "$RS" "${args[@]}" "./scenarios/$id/$part" > "predictions/$id.$part.json"
  done
done
echo done
