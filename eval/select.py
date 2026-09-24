"""Pick nested findings for labelling, per eval/rubric.md.
Pre-registered set: repos inside the 8 GB / 10 min budget (all nested findings if <= 40).
Exploratory set: over-budget repos, 40 by sha256(repo+anchor+outbound_at)."""
import csv, glob, hashlib, json, os, re

H = os.path.dirname(os.path.abspath(__file__))
BUDGET_MB, BUDGET_S = 8192, 600

def nested(f):
    n = 0
    for l in f["layers"] or []:
        if l["kind"] not in ("code-loop", "code-wrapper", "library"):
            continue
        m = re.match(r"^(\d+)", l["attempts"])
        if m is None or int(m.group(1)) > 1:
            n += 1
    return n >= 2

rows = {"pre": [], "explore": []}
status = []
for p in sorted(glob.glob(os.path.join(H, "sweep", "*.json"))):
    repo = os.path.basename(p)[:-5]
    d = json.load(open(p)); m = d["meta"]
    ok = m["sys_mem_mb"] <= BUDGET_MB and m["elapsed_s"] <= BUDGET_S and m["load_errors"] == 0
    why = "in budget" if ok else ("load errors" if m["load_errors"] else "over budget")
    ns = [f for f in d["findings"] or [] if nested(f)]
    status.append(f"{repo}: {why} ({m['sys_mem_mb']} MB, {m['elapsed_s']:.0f}s, load_errors {m['load_errors']}), nested {len(ns)}")
    for f in ns:
        rows["pre" if ok else "explore"].append((repo, f))

def pick(rs, n=40):
    if len(rs) <= n:
        return rs
    return sorted(rs, key=lambda r: hashlib.sha256((r[0] + r[1]["anchor"] + r[1]["outbound_at"]).encode()).hexdigest())[:n]

print("\n".join(status))
for kind in ("pre", "explore"):
    sel = pick(rows[kind])
    print(f"{kind}: {len(rows[kind])} nested, labelling {len(sel)}")
    with open(os.path.join(H, f"labels_{kind}.csv"), "w", newline="") as fh:
        w = csv.writer(fh)
        w.writerow(["repo", "anchor", "outbound_at", "attempts", "layers", "path", "assumptions", "nesting_correct", "bound_correct", "note"])
        for repo, f in sel:
            layers = " | ".join(f"{l['kind']} x{l['attempts']} {l.get('func','')} @{l['where']}" + (f" (loop {l['loop']})" if l.get("loop") else "") for l in f["layers"])
            w.writerow([repo, f["anchor"], f["outbound_at"], f["attempts"], layers, " -> ".join(f["path"]), "; ".join(f.get("assumptions") or []), "", "", ""])
