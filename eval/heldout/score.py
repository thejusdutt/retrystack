"""Score the held-out labels (labels_A.csv, labels_B.csv) against findings.csv,
as eval/heldout/rubric.md says. Writes results.txt."""
import csv, os, re

H = os.path.dirname(os.path.abspath(__file__))


def load(name):
    return {r["id"]: r for r in csv.DictReader(open(os.path.join(H, name), encoding="utf-8"))}


def yn(v):
    v = (v or "").strip().upper()
    return v if v in ("Y", "N") else ""


def kappa(pairs):
    pairs = [(a, b) for a, b in pairs if a and b]
    n = len(pairs)
    if n == 0:
        return float("nan"), 0
    po = sum(a == b for a, b in pairs) / n
    pa = sum(a == "Y" for a, _ in pairs) / n
    pb = sum(b == "Y" for _, b in pairs) / n
    pe = pa * pb + (1 - pa) * (1 - pb)
    return (1.0 if pe == 1 else (po - pe) / (1 - pe)), n


def all_bounded(layers):
    """Every code layer has an exact count (the multiplication was checkable)."""
    for l in layers.split(" | "):
        kind = l.split(" ")[0]
        if kind not in ("code-loop", "code-wrapper", "library"):
            continue
        if not re.match(r"^\S+ x\d+ ", l):
            return False
    return True


F = load("findings.csv")
A, B = load("labels_A.csv"), load("labels_B.csv")
ids = sorted(F, key=int)
out = []
p = out.append
p(f"labelled rows: {len(ids)}")
for key, label in (("nesting_correct", "nesting-correct"), ("bound_correct", "bound-correct")):
    a = {i: yn(A.get(i, {}).get(key)) for i in ids}
    b = {i: yn(B.get(i, {}).get(key)) for i in ids}
    if key == "bound_correct":
        # judged only where both said the nesting is right
        scope = [i for i in ids if yn(A[i]["nesting_correct"]) == "Y" and yn(B[i]["nesting_correct"]) == "Y"]
    else:
        scope = ids
    both = sum(a[i] == "Y" and b[i] == "Y" for i in scope)
    ka, n = kappa([(a[i], b[i]) for i in scope])
    agree = sum(a[i] == b[i] and a[i] != "" for i in scope)
    p(f"{label}: both Y {both}/{len(scope)}; A {sum(a[i] == 'Y' for i in scope)}/{len(scope)}; B {sum(b[i] == 'Y' for i in scope)}/{len(scope)}; agree {agree}/{len(scope)}; kappa {ka:.2f}")
    p(f"  disagreements: {[i for i in scope if a[i] != b[i]]}")

good = [i for i in ids if all(yn(L[i][k]) == "Y" for L in (A, B) for k in ("nesting_correct", "bound_correct"))]
mult = [i for i in good if all_bounded(F[i]["layers"])]
p(f"both labels Y from both labellers: {len(good)} rows {good}")
p(f"multiplication check (every code layer exact, among those): {len(mult)} rows {mult}")
for i in mult:
    p(f"  {i}: {F[i]['repo']} {F[i]['anchor']} -> {F[i]['outbound_at']} = {F[i]['attempts']} ({F[i]['layers']})")
open(os.path.join(H, "results.txt"), "w", encoding="utf-8").write("\n".join(out) + "\n")
print("\n".join(out))
