#!/usr/bin/env bash
# Re-run the current retrystack on every scenario and compare anchors and
# numbers with the predictions committed before measurement. Writes
# predictions_check.txt. Any difference means the tool changed its answer
# after the harness ran.
set -euo pipefail
cd "$(dirname "$0")"
TMP=$(mktemp -d)
for d in scenarios/*/; do
  id=$(basename "$d")
  for part in client mid; do
    [ -d "$d$part" ] || continue
    args=(-dir . -format json -all)
    if [ "$part" = client ] && [ -f "$d/routes.yaml" ]; then args+=(-routes "$d/routes.yaml"); fi
    ../bin/retrystack.exe "${args[@]}" "./scenarios/$id/$part" > "$TMP/$id.$part.json"
  done
done
python - "$TMP" <<'PY' | tee predictions_check.txt
import json, glob, os, sys, subprocess
tmp = sys.argv[1]
rev = subprocess.run(["git", "rev-parse", "--short", "HEAD"], capture_output=True, text=True).stdout.strip()
key = lambda d: [(f["anchor"], f["outbound_at"], f["attempts"], json.dumps(f.get("attempts_by_class"), sort_keys=True))
                 for f in d["findings"] or []]
diff = 0
files = sorted(glob.glob("predictions/*.json"))
for p in files:
    a = json.load(open(p)); b = json.load(open(os.path.join(tmp, os.path.basename(p))))
    if key(a) != key(b):
        diff += 1
        print("DIFF", p)
print(f"checked at HEAD {rev}: {len(files)} prediction files, {diff} differ in anchor/outbound/attempts")
PY
