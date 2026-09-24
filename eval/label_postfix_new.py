"""Label the nested findings that the Round-4 fixes added (post-fix sweep,
not in the original sweep). Post-hoc and not blind: I read the code after
seeing the findings. Same rubric and CSV format as labels_explore.csv."""
import csv, json, os, re, sys
sys.path.insert(0, os.path.dirname(__file__))
H = os.path.dirname(os.path.abspath(__file__))

def nested(f):
    n = 0
    for l in f["layers"] or []:
        if l["kind"] not in ("code-loop", "code-wrapper", "library"):
            continue
        m = re.match(r"^(\d+)", l["attempts"])
        if m is None or int(m.group(1)) > 1:
            n += 1
    return n >= 2

def sig(f):
    return (f["anchor"], f["outbound_at"], tuple(l["where"] for l in f["layers"] or []))

# Label by outer layer; every path under each outer layer was checked by hand.
LABELS = {
    "agent/consul/leader.go:211": ("N", "", "for-select at :211 calls establishLeadership only on a reassertLeaderCh event; the retry cycle is the goto at :162, reported separately"),
    "agent/consul/leader_connect.go:254": ("Y", "Y", "retryLoopBackoff in secondaryCARootWatch: on secondaryUpdateRoots error it re-sends the same roots query (MinQueryIndex not advanced) and re-runs the AWS calls; until ctx ends x SDK 3"),
    "agent/consul/leader_connect.go:258": ("Y", "Y", "retryLoopBackoffAbortOnSuccess(c.Initialize) in backgroundCAInitialization: retries Initialize until success; until ctx ends x SDK 3"),
}

rows = []
for repo in ("caddy", "thanos", "tempo", "traefik", "minio", "consul"):
    old = {sig(f) for f in json.load(open(os.path.join(H, "sweep", repo + ".json")))["findings"] or [] if nested(f)}
    for f in json.load(open(os.path.join(H, "sweep-postfix", repo + ".json")))["findings"] or []:
        if nested(f) and sig(f) not in old:
            rows.append((repo, f))

with open(os.path.join(H, "labels_postfix_new.csv"), "w", newline="", encoding="utf-8") as fh:
    w = csv.writer(fh)
    w.writerow(["repo", "anchor", "outbound_at", "attempts", "layers", "path", "assumptions", "nesting_correct", "bound_correct", "note"])
    counts = {}
    for repo, f in rows:
        outer = f["layers"][0]["where"]
        if outer in LABELS:
            nc, bc, note = LABELS[outer]
        else:
            # minio decom/rebalance x PutObjectPart: rows 9 and 22 of labels_explore.csv with the Encode layer gone
            nc, bc, note = "N", "", "explore rows 9/22 without the Encode layer; PutObjectPart pool loop is a lookup for the pool holding the upload, not a retry"
        counts[nc] = counts.get(nc, 0) + 1
        layers = " | ".join(f"{l['kind']} x{l['attempts']} {l.get('func','')} @{l['where']}" + (f" (loop {l['loop']})" if l.get("loop") else "") for l in f["layers"])
        w.writerow([repo, f["anchor"], f["outbound_at"], f["attempts"], layers, " -> ".join(f["path"]), "; ".join(f.get("assumptions") or []), nc, bc, note])
print(f"{len(rows)} new nested findings; labels {counts}")
