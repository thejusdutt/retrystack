"""Writes the hand labels (read from source, see notes) into the label CSVs."""
import csv

PRE = {
    0: ("Y", "Y", "LoadDelay loop retries LoadConfig on error (caddy.go:644); doHttpCallWithRetries const maxAttempts = 10"),
    1: ("Y", "N", "Watch re-applies after an apply error (forceReload stays set); inner RetryWithLog stops on applyCtx (watchInterval), so it is time-bounded, printed plain unbounded"),
    2: ("Y", "N", "same as above, PIDReloader tracker path; both reloader types are real config choices"),
}

N_ENCODE = "Erasure.Encode loop is a stream-chunk read loop, not a retry (ignored EOF err falls through to the header)"
N_ARTEFACT = "path goes GetObjectNInfo -> getObjectHandler$1 (an HTTP handler closure) via an 8-candidate func value: not a real path"
N_211 = "leader.go:211 is the WAIT event loop of the same goto cycle as :162; listed as a second nested layer, double counts one retry"
N_EVENT = "outer is an event/signal loop (config reload), not a retry; inner is one call per service file"
N_WORKER = "outer is a channel worker loop, not a retry of the same request"
N_TEMPO_UPD = "outer loop re-runs processJobs, which fetches a new job; it never re-sends this UpdateJob"

EXP = {
    0: ("Y", "Y", "running retries processJobs -> Next after backoff; inner callSchedulerWithBackoff, backoff-retries default 0 = unlimited"),
    1: ("N", "", N_ARTEFACT + "; also range over legacy configs"),
    2: ("Y", "Y", "as row 0, sharded branch"),
    3: ("Y", "Y", "outer retries reading metadata (retries counter, sleeps); inner is disk failover (continue on err, break on success)"),
    4: ("Y", "Y", "RECONCILE goto retries establishLeadership after 5 s; AWS CA provider is a real config choice; LoadDefaultConfig -> standard retryer 3"),
    5: ("N", "", N_211),
    6: ("N", "", N_ARTEFACT + "; periodicRoutines is a timer loop that only logs errors"),
    7: ("N", "", N_ARTEFACT),
    8: ("N", "", "decom for range 3 is a real retry; " + N_ENCODE),
    9: ("N", "", N_ENCODE + "; PutObjectPart pool loop is a lookup for the pool holding the upload"),
    10: ("N", "", "FindNextFile directory iteration, counted twice"),
    11: ("Y", "Y", "as row 4"),
    12: ("N", "", N_211),
    13: ("N", "", N_WORKER + "; path via PutObjectRetentionHandler$1 closure is an artefact"),
    14: ("N", "", N_ENCODE),
    15: ("N", "", N_TEMPO_UPD),
    16: ("N", "", N_TEMPO_UPD),
    17: ("N", "", N_TEMPO_UPD),
    18: ("N", "", N_TEMPO_UPD),
    19: ("N", "", N_WORKER + "; inner BatchJobRetry.Attempts loop is real"),
    20: ("N", "", N_WORKER + "; inner BatchJobRetry.Attempts loop is real"),
    21: ("N", "", "rebalance for range 3 is a real retry; " + N_ENCODE),
    22: ("N", "", N_ENCODE),
    23: ("N", "", N_EVENT),
    24: ("N", "", N_EVENT),
    25: ("Y", "Y", "as row 4"),
    26: ("N", "", N_211),
    27: ("N", "", N_EVENT),
    28: ("N", "", "outer is the queue loop (moves to the next batch after giving up); inner goto retry with MaxRetry is real"),
    29: ("N", "", "timer loop; loadMRF is a real per-drive failover but always returns nil err, so the outer never retries it"),
    30: ("Y", "Y", "as row 4"),
    31: ("N", "", N_211),
    32: ("N", "", N_ENCODE),
    33: ("N", "", N_EVENT),
    34: ("N", "", N_211),
    35: ("N", "", "paginator; DescribeTasks error only logged. Missed: backoff.RetryNotify at ecs.go:147 (cenkalti/backoff not in table)"),
    36: ("Y", "Y", "as row 4"),
    37: ("N", "", N_211),
    38: ("N", "", N_ARTEFACT),
    39: ("Y", "Y", "as row 4"),
}


def apply(path, labels):
    rows = list(csv.DictReader(open(path, newline="", encoding="utf-8")))
    assert len(rows) == len(labels), (path, len(rows))
    for i, r in enumerate(rows):
        r["nesting_correct"], r["bound_correct"], r["note"] = labels[i]
    with open(path, "w", newline="", encoding="utf-8") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0].keys()))
        w.writeheader()
        w.writerows(rows)
    ny = sum(r["nesting_correct"] == "Y" for r in rows)
    by = sum(r["bound_correct"] == "Y" for r in rows)
    print(f"{path}: nesting {ny}/{len(rows)}, bound {by}/{ny} of nesting-correct")


apply("eval/labels_pre.csv", PRE)
apply("eval/labels_explore.csv", EXP)
