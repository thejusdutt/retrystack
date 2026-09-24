"""Score harness measurements against the committed predictions.

For each edge: predicted = the largest worst case among findings in the
scanned package whose host is the edge's target (or unresolved), taken for
the failure class the injected fault exercises. measured = what the callee,
the leaf, or Envoy's stats saw. Outcomes:
  exact      predicted == measured
  over       predicted > measured (an upper bound that did not bind)
  VIOLATION  measured > predicted (the bound is wrong)
  MISS       measured > 1 but the tool reported nothing that retries
"""
import glob
import json
import os
import re
import sys

H = os.path.dirname(os.path.abspath(__file__))


def num(s):
    """Parse an attempts string. Returns (int or None for unbounded, unresolved)."""
    if s is None:
        return None, False
    s = str(s)
    if s.startswith("unbounded") or s.startswith("time-bounded"):
        return None, False
    m = re.match(r"^(\d+)", s)
    if m:
        return int(m.group(1)), "depends on" in s
    return None, True


def predicted(sid, edge, scen):
    p = os.path.join(H, "predictions", f"{sid}.{edge['scan']}.json")
    if not os.path.exists(p):
        return None, "no prediction file"
    d = json.load(open(p))
    fs = d["findings"] or []
    if edge["scan"] == "client":
        want = "http://envoy:10000" if scen.get("has_envoy") else "http://mid:8080"
    else:
        want = "http://leaf:8080"
    best, best_s, found = 0, "", False
    for f in fs:
        host = f.get("host", "")
        if host and host != want:
            continue
        cls = edge["cls"]
        byc = f.get("attempts_by_class") or {}
        s = byc.get(cls, f["attempts"])
        n, _ = num(s)
        found = True
        if n is None:
            return None, s  # unbounded wins
        if n > best:
            best, best_s = n, s
    if not found:
        return 1, "no finding (1 attempt)"
    return best, best_s


def measured(edge, r):
    m = edge["measure"]
    env = r.get("envoy") or {}
    if m == "mid":
        return (r.get("mid") or {}).get("count")
    if m == "envoy_connect_fail":
        return env.get("upstream_cx_connect_fail")
    if m == "mid_inbound":
        return env.get("upstream_rq_total")
    if m == "leaf_per_mid":
        leaf = (r.get("leaf") or {}).get("count") or 0
        mid = env.get("upstream_rq_total") or 1
        return round(leaf / mid, 2)
    if m == "leaf_after_client_exit":
        times = (r.get("leaf") or {}).get("times") or []
        exit_ms = (r.get("client") or {}).get("exit_unix_ms") or 0
        return sum(1 for t in times if t > exit_ms)
    return None


def main():
    rows = []
    counts = {"exact": 0, "over": 0, "VIOLATION": 0, "MISS": 0}
    for sj in sorted(glob.glob(os.path.join(H, "scenarios", "*", "scenario.json"))):
        scen = json.load(open(sj))
        sid = scen["id"]
        if scen.get("docker") is False:
            p = os.path.join(H, "predictions", f"{sid}.client.json")
            fs = json.load(open(p))["findings"] or []
            retrying = [f for f in fs if f.get("layers")]
            exp = scen.get("expect")
            if exp == "no-finding":
                ok = not retrying
            else:
                ok = any(not f["bounded"] for f in retrying)
            rows.append((sid, "(tool only)", exp, "findings with a retry layer: %d" % len(retrying), "", "pass" if ok else "FAIL"))
            continue
        runs = sorted(glob.glob(os.path.join(H, "results", f"{sid}.run*.json")))
        for edge in scen.get("edges", []):
            pn, ps = predicted(sid, edge, scen)
            ms = []
            for rp in runs:
                ms.append(measured(edge, json.load(open(rp))))
            if not ms:
                rows.append((sid, edge["edge"], ps, "not run", edge["cls"], "-"))
                continue
            mx = max(m for m in ms if m is not None) if any(m is not None for m in ms) else None
            if edge["measure"] == "leaf_after_client_exit":
                pf = json.load(open(os.path.join(H, "predictions", f"{sid}.{edge['scan']}.json")))["findings"] or []
                flagged = any("retry-ignores-context" in (f.get("flags") or []) for f in pf)
                outcome = "flag confirmed" if flagged and mx and mx > 0 else ("flag missed" if mx else "flag not exercised")
                rows.append((sid, edge["edge"], "flag retry-ignores-context" if flagged else "no flag", f"leaf requests after client exit: {ms}", edge["cls"], outcome))
                continue
            if pn is None:
                outcome = "over (unbounded predicted)"
                counts["over"] += 1
            elif mx is None:
                outcome = "?"
            elif mx > pn:
                outcome = "MISS" if ps.startswith("no finding") else "VIOLATION"
                counts[outcome] += 1
            elif mx == pn:
                outcome = "exact"
                counts["exact"] += 1
            else:
                outcome = "over"
                counts["over"] += 1
            rows.append((sid, edge["edge"], ps, ms, edge["cls"], outcome))
    out = ["| scenario | edge | predicted | measured (per run) | class | outcome |", "|---|---|---|---|---|---|"]
    for r in rows:
        out.append("| " + " | ".join(str(x) for x in r) + " |")
    out.append("")
    out.append("Totals over measured count edges: " + ", ".join(f"{k} {v}" for k, v in counts.items()))
    text = "\n".join(out)
    print(text)
    open(os.path.join(H, "SCORE.md"), "w").write(text + "\n")


if __name__ == "__main__":
    main()
