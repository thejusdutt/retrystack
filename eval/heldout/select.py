"""Pick the held-out findings to label, per eval/heldout/rubric.md.
All nested findings if there are <= 40, else 40 by sha256(repo+anchor+outbound_at).
Writes findings.csv (what the labellers see)."""
import csv, glob, hashlib, json, os, re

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


def runs():
    out = {}
    for line in open(os.path.join(H, "sweep", "runs.txt"), encoding="utf-8"):
        parts = line.split()
        if len(parts) >= 3:
            out[parts[0].split("/")[1]] = (parts[0], parts[1], parts[2])
    return out


rows, status = [], []
for repo, (full, sha, code) in sorted(runs().items()):
    p = os.path.join(H, "sweep", repo + ".json")
    try:
        d = json.load(open(p, encoding="utf-8"))
    except (OSError, ValueError):
        status.append(f"{full}: {code}, no output")
        continue
    m = d["meta"]
    fs = d["findings"] or []
    ns = [f for f in fs if nested(f)]
    status.append(f"{full} @{sha}: {code}, {m['sys_mem_mb']} MB, {m['elapsed_s']:.0f}s, load_errors {m['load_errors']}, findings {len(fs)}, nested {len(ns)}")
    for f in ns:
        rows.append((full, sha, f))

if len(rows) > 40:
    rows = sorted(rows, key=lambda r: hashlib.sha256((r[0] + r[2]["anchor"] + r[2]["outbound_at"]).encode()).hexdigest())[:40]

print("\n".join(status))
print(f"labelling {len(rows)}")
with open(os.path.join(H, "findings.csv"), "w", newline="", encoding="utf-8") as fh:
    w = csv.writer(fh)
    w.writerow(["id", "repo", "commit", "anchor", "outbound", "outbound_at", "attempts", "layers", "path", "assumptions"])
    for i, (full, sha, f) in enumerate(rows):
        layers = " | ".join(f"{l['kind']} x{l['attempts']} {l.get('func', '')} @{l['where']}" + (f" (loop {l['loop']})" if l.get("loop") else "") for l in f["layers"])
        w.writerow([i, full, sha, f["anchor"], f["outbound"], f["outbound_at"], f["attempts"], layers, " -> ".join(f["path"]), "; ".join(f.get("assumptions") or [])])
