"""Match each labelled row against the post-fix sweep (eval/sweep-postfix).
A row survives when a nested finding with the same repo, anchor, outbound
site and the same set of code-layer locations is still reported."""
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

def sig_json(f):
    return frozenset(l["where"] for l in f["layers"] or [])

def sig_row(r):
    return frozenset(re.sub(r" \(loop .*\)$", "", l.split(" @")[-1].strip()) for l in r["layers"].split(" | "))

post = {}
counts = {}
for repo in ("caddy", "thanos", "tempo", "traefik", "minio", "consul"):
    d = json.load(open(os.path.join(H, "sweep-postfix", repo + ".json")))
    fs = [f for f in d["findings"] or [] if nested(f)]
    counts[repo] = (len(d["findings"] or []), len(fs), d["meta"]["sys_mem_mb"], round(d["meta"]["elapsed_s"]))
    for f in fs:
        post.setdefault((repo, f["anchor"], f["outbound_at"]), []).append(sig_json(f))

print("post-fix per repo (findings, nested, MB, s):", counts)
for name in ("pre", "explore"):
    rows = list(csv.DictReader(open(os.path.join(H, f"labels_{name}.csv"), encoding="utf-8")))
    kept = [r for r in rows if sig_row(r) in post.get((r["repo"], r["anchor"], r["outbound_at"]), [])]
    gone = [(i, r["nesting_correct"]) for i, r in enumerate(rows) if r not in kept]
    y = sum(r["nesting_correct"] == "Y" for r in kept)
    print(f"{name}: {len(kept)} of {len(rows)} rows still reported, {y} Y -> post-hoc precision {y}/{len(kept)}")
    print("  gone (row, label):", gone)
