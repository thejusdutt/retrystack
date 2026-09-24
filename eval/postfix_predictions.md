# Predicted effect of the Round-4 fixes on the 43 labelled rows (written before re-running)

Fixes (from the Round-4 review, research/debate.md):

- F1 `variesPerIteration`: a value received in a `select` case varies per iteration.
- F2 `loopsAround`: a loop only wraps a call site that runs before (or is) the loop's tested call in the same iteration. A call after the tested call isn't re-run when that call fails.
- F3 `wrapperCall`: when the wrapper's func argument is a parameter, trace it up the call sites (as other callbacks already are) instead of dropping the wrapper layer.

Predicted flips (row numbers are 0-based rows in labels_explore.csv):

| rows | now | predicted | why |
|---|---|---|---|
| 19, 20 (BatchJobPool.AddWorker) | N | gone | F1: StartFromSource args come from `job := <-jobCh` in a select |
| 13 (expiryState.Worker) | N | gone | F1: args come from `v := <-input` |
| 8, 21 (decom/rebalance range 3 × Encode) | N | gone (single layer left) | F2: Encode's tested call is `io.ReadFull`; `writer.Write` runs after it |
| 14, 32 (PutObjectPart × Encode, scanner × Encode) | N | gone | F2, same |
| 9, 22 (decom × PutObjectPart pool × Encode) | N | still N, Encode layer gone | F2 removes Encode; PutObjectPart pool loop stays |
| everything else | unchanged | unchanged | not touched by F1-F3 |

Expected: exploratory 9 Y of 34 remaining (26%), pre-registered unchanged. These are post-hoc numbers on seen data; they don't replace the originals.

F3 is a soundness fix; it may add findings, which are not labelled.
