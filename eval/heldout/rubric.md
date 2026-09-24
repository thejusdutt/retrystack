# Held-out sweep: rubric (written before any scan)

Written 2026-09-24, before any of these repos was cloned or scanned. Everything in this file is fixed. Deviations get reported, not fixed quietly.

## Why a second sweep

The first sweep (RESULTS.md, T1d) has two gaps. The post-fix numbers were measured on data I had already labelled. And every correct finding had an unbounded outer layer, so the multiplication itself was never checked on real code. This sweep uses repos the tool has never seen, picked so that bounded library layers are likely.

## Binary

`bin/frozen/retrystack-heldout-58bd9ea.exe`, built at `58bd9ea` (retry-go and backoff support included). sha256 `fa1dc49bb163792e498d6567d00ead3879bcbd84121bd32c5a1a711a9477ee74`. The tool isn't changed during the sweep or the labelling.

## Repos

The rule, applied mechanically (`candidates.txt` and `repos.txt`):

1. GitHub code search for `"<lib>" filename:go.mod`, first 3 pages (300 results) each, for `github.com/hashicorp/go-retryablehttp`, `github.com/avast/retry-go` and `github.com/cenkalti/backoff`. That gave 787 repos. It's a sample, not every user of these libraries.
2. Keep repos that aren't forks, aren't archived, have Go as their primary language, and weren't used before (goclaw, loki and the 11 T1d repos). Drop the retry libraries themselves.
3. Sort by stars, descending, and take the top 10 in order.

Shallow clone of the default branch. The commit is recorded in `runs.txt`.

A repo is **replaced** by the next one on the list (rank 11, 12, …) only when the scan doesn't finish in 10 minutes or reports load errors. Memory is recorded but isn't a reason to replace a repo this time: the first sweep showed most real repos go over 8 GB, and dropping them would bias the sample toward small repos.

Scan: `retrystack -dir <repo> -format json` (default filter).

## What is labelled

Nested findings only (two or more code layers with more than one attempt each), as in the T1d rubric. All of them if there are 40 or fewer in total. Otherwise 40, picked by sorting `sha256(repo + anchor + outbound_at)` ascending. No re-picking.

## Labels

The same definitions as `eval/rubric.md`:

- **nesting-correct (Y/N):** every code layer listed is a retry of the same logical request after a failure (failover counts; pagination, per-item loops, polls on a status field and event loops that just log and carry on don't), and the call path printed is a real path in the code. One wrong hop makes it N.
- **bound-correct (Y/N)**, only where nesting is Y: each layer's printed count is what the code does, read by hand. "Unknown (config key)" is right when the value really comes from config.

## Who labels

Two labellers, independent of each other and of the build: fresh subagents with no context from building the tool. Each gets this rubric, the findings CSV and the source checkouts. Neither sees the other's labels or my expectations. Neither is blind in the strict sense, since both see the tool's claim, but neither built the tool.

## What gets reported

- Precision = rows **both** labellers mark nesting-correct Y, over rows labelled. Each labeller's own number too, and the agreement (raw and Cohen's kappa).
- The same for bound-correct.
- **Multiplication check:** among rows both mark Y on both labels, how many have every code layer bounded (an exact count). This is the number the first sweep couldn't give.
- Distinct retry loops behind the Y rows, not only row counts.
- Cost per repo (wall time, peak memory).

No threshold is set in advance for "good". The numbers get reported as they are.

## Changes after writing this file (before any result)

- 2026-09-24, before the first scan finished: the first run on dagger was spending its 10 minutes downloading modules. `run.sh` now runs `go mod download` first, untimed, so the budget measures the scan. The aborted run produced no findings; its two lines in runs.txt (dagger stopped by hand at 131 s, kratos clone interrupted) were removed.
- Same evening: stopping that first run didn't stop its shell loop, so it kept going (cog, then kubevela) alongside the restarted run. Two scans at once would distort memory and time, so I stopped both, deleted every clone and every output (including a cog result from the first loop), and started one clean run.
- Same evening, after dagger and cog had run on Windows: both reported load errors (162 and 195). The first error in cog is `go-tree-sitter ... undefined: Node`. It's a cgo package, and this Windows machine has no C compiler, so cgo is off and cgo-defined types go missing. That's the machine, not the repos. Replacing every repo with a cgo dependency would bias the sample, so the sweep moved to Linux: `run_docker.sh` runs `run_linux.sh` in `golang:1.26` (gcc present) with a Linux build of the same frozen source (`bin/frozen/retrystack-heldout-58bd9ea-linux`, sha256 `602bedaf161664215d90765104fd995e1771f89e7127d656819ed3013c1fa733`, built with go1.26.0, as was the Windows binary). The Docker VM has 16.5 GB. A scan killed for running out of memory counts as not finishing, like a timeout. The Windows outputs are kept in `sweep-windows/`. I saw their finding counts (dagger 41, cog 2) but no finding contents. The kratos clone failed on Windows (path too long). On Linux that doesn't happen.
- openbao needs Go 1.27, and the `golang:1.26` image sets `GOTOOLCHAIN=local`, so `go list` refused to run (exit 2 after 1 s, no findings). That's the image, not the repo, so `run_linux.sh` now sets `GOTOOLCHAIN=auto` and openbao was re-run. dagger timed out at 600 s, a real failure under this rubric, so it's replaced by rank 11, hashicorp/boundary.

## Note added before publication

The repository's history was rewritten before it went public, to drop process notes. Commit hashes in this file and in RESULTS.md were updated to the new ones. The sha256 values above are for binaries built before the rewrite; Go embeds the VCS revision, so a rebuild at the new hash gives a different checksum from the same source.
