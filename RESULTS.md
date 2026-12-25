# Results

Three evidence tiers, kept apart on purpose (research/test-plan.md). Each says what it shows and what it doesn't.

Binary: `go1.27.1`, retrystack HEAD at the time of each run (commits cited). Machine: Windows 11, 32 GB RAM, Docker Desktop 29.7.2, Envoy 1.35.13.

---

## Tier 1: real repositories

### T1b: reproducing goclaw #254 with goclaw's own code (dynamic, no retrystack involved)

A Go test copied into a goclaw checkout (`eval/t1b/`) runs the real `ExecuteWithChain` → `CreateImageTool.callProvider` → `CodexProvider` path against an `httptest` server that always answers 500, and counts backend hits.

| commit | max_retries=1 | max_retries=2 | max_retries=3 |
|---|---|---|---|
| `4d342a81` (pre-fix) | 3 | **6** | 9 |
| `b4f38676` (fix: `WithSingleAttempt(ctx)`) | 1 | 2 | 3 |

6 is the number in the issue ("config says max_retries: 2 but the real backend hit count is 6").

### T1a: does retrystack find that stack? (pre-registered pass criteria in research/design.md)

`retrystack -dir goclaw` at `4d342a81` (full output in `eval/t1a/`):

```
internal/tools/create_image.go:314  worst case 3 with seen defaults, depends on max_retries  [unresolved]
  1. code-wrapper x ?MediaProviderEntry.MaxRetries(config max_retries; seen 1)  tools.ExecuteWithChain
       internal/tools/create_image.go:314 (loop internal/tools/media_provider_chain.go:207)  (no backoff)
  2. code-wrapper x 3   providers.RetryDo[io.ReadCloser]  internal/providers/codex_native_image.go:41 (loop internal/providers/retry.go:107)
  -> net/http (*Client).Do at internal/providers/codex_build.go:166
```

With `-value max_retries=2` the same finding reads **worst case 6**. Both layers, correct file:line, anchored at the call site. **Pass.**

At the fix commit `b4f38676` the tool prints the same bound with the inner layer marked `3 [conditional-on-context]`. This is the predicted, documented over-prediction: the fix works through a context value, and the tool reports the bound without it (T1b measured 2).

It also surfaced a layer the issue mentions only in passing ("× pool failover members"): on the `ChatGPTOAuthRouter` path there is a third layer, a failover loop over pool members (`chatgpt_oauth_router_image.go:37`, bound `len(...)`).

### T1c: loki #24051

At loki `9e2f79fa` (`eval/t1c/`): `pkg/indexgateway/client.go:466`, `GatewayClient.poolDoWithMaxRetries`, found as a **failover** region with bound `unknown, depends on len(addrs)`, wrapping `grpc (*ClientConn).Invoke`. It reports one finding per generated RPC stub (7). The guarded `maxRetries >= 0 && errCount > maxRetries` exit is correctly *not* used as a bound, because loki passes −1 on six of seven RPCs. **Pass**, against the expectation written before the run. But the failover rule was added while implementing, *because* loki's loop wasn't found without it (README, "Design deviations"). So T1c is a development target, not a test.

Cost: 75-100 s, **11.4 GB** peak (`runtime.MemStats.Sys`), which is over the 8 GB budget I set for the sweep. One load error (see T1d notes).

### T1d: precision sweep

See "T1d in detail" at the end. Short version: **pre-registered set 3/3 nesting-correct, exploratory set 9/40 (22.5%)**. After the Round-4 fixes (post-hoc, seen data, labels not blind): 9 of the 17 labelled rows still reported are correct, and 18 of the 29 new nested findings are. That's 27 of 46, but only 5 distinct retry loops. Held-out sweep (10 new repos, two independent labellers): only 3 nested findings, 2 correct, and none that tests the multiplication with bounded layers.

---

## Tier 2: Docker harness, code × Envoy, predicted vs measured

`harness/`: real Go clients and services, real `hashicorp/go-retryablehttp` v0.7.8, real Envoy 1.35.13. Every retry count is a literal in the scenario's code or `envoy.yaml`. The tool's predictions were committed (`453d8ec`) **before** the first harness run. `harness/check_predictions.sh` re-derives them with the final binary: 23 files, 0 differ in anchor/outbound/attempts. Each scenario ran twice; both runs agreed everywhere.

| scenario | edge | predicted | measured (2 runs) | outcome |
|---|---|---|---|---|
| 01 no retries | client→mid | 1 | 1, 1 | exact |
| 02 loop×3 | client→mid | 3 | 3, 3 | exact |
| 03 loop×3 + Envoy `5xx`×2, mid 503 | client→mid | 9 | 9, 9 | exact |
| 04 same, mid refusing connections | client→mid | 9 (connect) | 9, 9 (`upstream_cx_connect_fail`) | exact |
| 05 loop×3 + Envoy `connect-failure`×2, mid 503 | client→mid | 3 (503 class) | 3, 3 | exact |
| 06 same, mid refusing | client→mid | 9 (connect) | 9, 9 | exact |
| 07 loop×3 + Envoy `5xx`×2 → mid(retryablehttp default) → leaf 500 | client→mid | 9 | 9, 9 | exact |
| 07 | mid→leaf | 5 | 5.0, 5.0 per mid request | exact |
| 08 wrapper(3) around a loop(2) | client→mid | 6 | 6, 6 | exact |
| 09 Envoy policy with no `retry_on` (cilium #46432 shape) | client→mid | 3 | 3, 3 | exact |
| 10 Envoy `5xx`, `num_retries` unset (default 1) | client→mid | 6 | 6, 6 | exact |
| 11 retry until a 2 s context ends | client→mid | unbounded (time-bounded 2 s) | 39, 39 | over (expected) |
| 12 mid retries×3 with sleep, ignores ctx; client gives up at 1 s | mid→leaf | flag `retry-ignores-context` | 2, 2 leaf requests *after* the client exited | flag confirmed |
| 12b Envoy `5xx`×2, per-try 2 s, route timeout 3 s, mid slow 2.5 s | client→mid | 3 + flag `mesh-retries-exceed-route-timeout` | 2, 2 | over (flag explains it) |
| 13 fix of 03 (Envoy retries removed) | client→mid | 3 | 3, 3 | exact |
| 14 fix of 07 (loop×1, `RetryMax = 0`) | client→mid | 3 | 3, 3 | exact |
| 14 | mid→leaf | 1 | 1.0, 1.0 | exact |
| 19 URL from env (host unresolved → worst route) | client→mid | 9 | 9, 9 | exact |

**Totals over 17 count edges: 15 exact, 2 over-predictions (both expected, both flagged), 0 upper-bound violations, 0 misses.**

Before/after pairs: 03 → 13: 9 → 3 predicted, 9 → 3 measured. 07 → 14: (9, 5) → (3, 1) predicted and measured.

False-positive controls (tool only): cursor pagination, one-request-per-item and poll-ignoring-err produce no finding. The last is a *known miss*, documented. A reconnect loop is reported as unbounded, as intended. 4/4.

Measurement independence: mid/leaf counters, Envoy's own `/stats` (`upstream_rq_total`, `upstream_rq_retry`, `upstream_cx_connect_fail`), and the client's own round-trip count agreed in every scenario where more than one applies.

One harness bug, fixed and disclosed: scenario 12's first run used a leaf whose "slow" mode answered 200, so mid never retried and the flag couldn't be tested. The leaf was changed to slow-then-503 and the scenario re-run. The superseded runs are in `harness/results/superseded/`.

What Tier 2 does **not** show: that real systems use these shapes, or that host resolution works on real code (the harness uses constant URLs, plus one env-var case). Multi-hop composition isn't a v1 feature; the 45 at the leaf in 07 is the product of two separately reported edges (9 × 5), not a number the tool prints.

---

## Tier 3: Istio defaults, by source reading only

Pilot's `DefaultPolicy()` differs by version: ≤ 1.26 retries 503 by default (unless `Exclude503FromDefaultRetries`); 1.27+ does not. The tool takes `--istio-version`. The only test here is unit tests plus a consistency check: all 10 harness scenarios with a faithful Istio equivalent parse to the same layer as their `envoy.yaml`. No pilot ran, so nothing about Istio was measured.

---

## Against existing tools, same inputs

| | retrystack | meshscan (`CheckRetryWithoutTimeout`) | `istioctl analyze` 1.27.1 | single-layer max (best any one-file linter could report) |
|---|---|---|---|---|
| Harness edges with a correct worst-case number (17) | 15 exact, 2 bounded above | no numbers | no numbers | 8 match, **8 below measured**, 1 above (12b) |
| 10 VirtualServices: anything flagged | multiplied numbers per class | 6 × "retries but no timeout" | 0 ("No validation issues") | n/a |
| 07 (3 layers, 9 at mid, 5× per mid request) | 9 and 5, exact | **nothing** (route has a timeout) | nothing | 3 |
| 12b (per-try × attempts > route timeout) | flagged | **nothing** | nothing | n/a |
| Code-only stacks (08, goclaw, loki) | found | out of scope (mesh only) | out of scope | inner or outer layer only |

How each was run: meshscan's published repo has no `cmd/meshscan` (its `.gitignore` excludes the binary name), so I called its own `checks.CheckRetryWithoutTimeout` from a small driver inside its module (`eval/compare/meshscan-rsdriver.go.txt`) on the harness VirtualServices. istioctl ran offline with `--use-kube=false`. Outputs are in `eval/compare/`.

**thunderstruck** (the only tool that looks at stacked retries in code): its README says "Detectors ship for TypeScript, JavaScript, Python and Java". Every target in this evaluation is Go, so it has no detector for any of them. That is the comparison result. I also didn't install it: it's a Claude Code plugin that installs hooks and runs LLM agents, and I didn't want that in this environment. Its documented scope (one code path, no config, no library defaults) doesn't include the code × mesh composition in Tier 2.

---

## Determinism

`eval/determinism.txt`. goclaw, three runs: identical findings JSON. Before the fix, three runs gave 125 / 109 / 119 findings. Parallel package loading and SSA building leaked into the call graph. The tool now pins `GOMAXPROCS=1` unless you set it (goclaw 33 s → 44-55 s). VTA's edge count still varies by 3 edges between runs; those edges changed no finding in these runs, but that's not a guarantee.

---

## Cost

| repo | wall | peak Sys memory |
|---|---|---|
| goclaw (94 pkgs) | 44-55 s | 4.7 GB |
| loki (379 pkgs) | 75-100 s | 11.4 GB |
| sweep repos | see T1d | see T1d |

Whole-program SSA + VTA is the expensive part. Big monorepos go past 8 GB.

---

## T1d in detail: precision on repos the tool was never tuned on

Rubric: `eval/rubric.md`, committed (`2b46fee`) before the sweep ran. Labels: `eval/labels_pre.csv`, `eval/labels_explore.csv`, written by `eval/apply_labels.py`, each with a note that says what the code does. I labelled by reading the source at the cloned commit. One labeller (me), no second opinion, and I wrote the tool. Treat the numbers with that in mind.

### Runs

Final binary, one repo at a time, `GOMAXPROCS` unset (so pinned to 1). Output: `eval/sweep/`.

| repo | pkgs | wall | peak Sys | load errors | findings | nested | in budget (10 min, 8 GB) |
|---|---|---|---|---|---|---|---|
| caddy | 49 | 29 s | 4.3 GB | 0 | 3 | 1 | yes |
| consul | 355 | 312 s | 25.0 GB | 0 | 39 | 25 | no (memory) |
| minio | 84 | 94 s | 8.2 GB | 0 | 70 | 29 | no (just over) |
| prometheus | 113 | 229 s | 16.4 GB | 0 | 6 | 0 | no |
| traefik | 151 | 125 s | 16.4 GB | 0 | 3 | 1 | no |
| jaeger | 246 | 80 s | 8.3 GB | 0 | 0 | 0 | no (just over) |
| etcd | 6 | 24 s | 2.4 GB | 2 | 0 | 0 | yes, but **not really scanned**: `go.work` multi-module layout, only 6 packages loaded |
| tempo (replacement) | 145 | 148 s | 11.3 GB | 0 | 17 | 10 | no |
| cortex (replacement) | 131 | 128 s | 9.5 GB | 1 | 6 | 0 | no |
| thanos (replacement) | 129 | 158 s | 6.9 GB | 0 | 5 | 2 | yes |

Deviation from the rubric: it said to replace failed repos from the list in order. Five of the seven non-loki repos went over the 8 GB budget and a sixth (etcd) didn't load properly, so replacements would have run out on the first three. I ran all three replacements anyway and split the labelling into two sets instead of dropping repos:

- **pre-registered**: nested findings from repos that stayed inside the budget (caddy, thanos). 3 findings, all labelled.
- **exploratory**: nested findings from the over-budget repos. 65 findings, 40 sampled by `sha256(repo + anchor + outbound_at)` as the rubric says (`eval/select.py`).

loki is not in the sweep: it was used during development (T1c).

### Precision

| set | labelled | nesting-correct | bound-correct (of nesting-correct) |
|---|---|---|---|
| pre-registered | 3 | **3 (100%)** | 1 of 3 |
| exploratory | 40 | **9 (22.5%)** | 9 of 9 |

The bound label is only judged where the nesting is right; a count on a loop that isn't a retry has no right answer. The two thanos bound misses are the same thing: `runutil.RetryWithLog` stops on a `stopc` channel that is `applyCtx.Done()`, so the layer is time-bounded by `watchInterval`, and the tool printed plain `unbounded`.

What the true positives are:

- caddy `caddy.go:640`: the `LoadDelay` loop retries `LoadConfig` on error, and `doHttpCallWithRetries` retries 10 times inside it. Unbounded × 10.
- thanos reloader: `Watch` re-applies after an error, around `RetryWithLog`.
- tempo `backendworker.running` → `callSchedulerWithBackoff` → `Next`: unbounded outer loop around an inner backoff loop (`backoff-retries` default 0 = unlimited).
- minio `streamMetadataParts`: a retry loop around a per-disk failover.
- consul `leaderLoop` `RECONCILE`: re-runs `establishLeadership` every 5 s on failure, and that reaches the AWS PCA client with the SDK's standard retryer (3). 6 findings, one per AWS call.

### Why the exploratory set is so bad

31 false positives, grouped by cause (a finding can have more than one):

| cause | rows | what goes wrong |
|---|---|---|
| outer loop is an event, timer or worker loop | 11 | `for { select { case <-ch: … } }` with `err` logged and `continue` passes the retry test. The loop re-runs because a new event came, not because the call failed. |
| `Erasure.Encode` counted as a retry | 6 | `if err != nil { if !ignored(err) { return } }` falls through on EOF and goes back to the header. A read loop with a tolerated error looks like a retry. |
| a second layer from the same `goto` cycle | 6 | consul `leaderLoop` `:162` and `:211` are one retry cycle built from `goto`; the tool sees two nested natural loops. |
| call-graph artefact | 5 | minio `GetObjectNInfo` → `getObjectHandler$1` through an 8-candidate func value. The HTTP handler closure is never called from there. The edge *is* listed under `assumes:`, but the finding still prints. |
| outer loop re-runs different work | 4 | tempo `processJobs` fetches a new job each time; it never re-sends the failed `UpdateJob`. |
| iteration / pagination | 2 | `FindNextFile` loop on Windows, traefik ECS paginator. |

Rows are not independent. The 9 exploratory Y rows are 3 distinct retry loops (consul `RECONCILE`, tempo `running`, whose two branches at `:198`/`:215` I count as one, and minio `streamMetadataParts`). The false positives repeat the same way: 6 rows from the `goto` cycle, 6 from `Encode`. And every Y row, in both sets, has an `unbounded` outer layer, so "bound-correct" there is close to trivial and the multiplication was not tested on unseen code.

The pre-registered set is 3 findings. That's too few to claim a precision number for the tool; the exploratory number (22.5%) is the more honest estimate on large repos.

I did not fix any of these before labelling, so these numbers are for the tool as it ran. The fixes made after labelling are measured below as post-hoc numbers. They don't replace these.

### Round-4 review

After T1d was committed, the code and this write-up got a hostile review from a reviewer with no context from the build (an LLM agent, not a person). It found:

- The weakest claim was "upper bound, not an estimate". It's only an upper bound over the layers the tool detects. README now says so.
- Overstated numbers, all corrected here and in README: consul had 6 true-positive rows, not 5; five of seven repos went over budget and etcd didn't load, not "six of seven"; "most false positives" was 11 of 31; T1c is a tuning target; every correct finding has an unbounded outer layer; the 9 Y rows are 3 distinct loops.
- Eight bugs, each with a failing input. Three were fixed (F1-F3, described in `eval/postfix_predictions.md`). The first version of F2 was wrong and was corrected as F2b. The other five are listed in README under "Known bugs".

### After the Round-4 fixes (post-hoc, seen data)

Fixes F1-F3 and F2b. Predicted flips were committed before each run (`eval/postfix_predictions.md`). Frozen binary `bin/frozen/retrystack-f2b.exe` (`4da1acc`), same 6 repos. Output: `eval/sweep-postfix/`, scored by `eval/postfix_compare.py` into `eval/postfix_results.txt`. A row counts as still reported only when a nested finding with the same anchor, outbound site and set of layers is in the output.

| set | rows still reported | nesting-correct |
|---|---|---|
| pre-registered | 3 of 3 | 3 of 3 |
| exploratory | 17 of 40 | 9 of 17 |

Against the predictions:

- **Held:** the 6 consul `RECONCILE` Y rows came back after F2b (the first run, `41520db`, lost them). F1 removed 13, 19, 20. F2 removed the `Encode` layer from 8, 9, 14, 21, 22, 32.
- **Not quite as predicted:** I said 9 and 22 would stay as N with the `Encode` layer gone. They do, but their layer set changed, so the scorer counts them as gone. With them the exploratory number is 9 of 19. Rows 8 and 21 turned into the same finding as 9 and 22.
- **Not predicted, all N:** the consul `loadServices` layer is gone from 23, 24, 27, 33. The minio IAM inner loops are gone from 6 and 7. The `FindNextFile` loop (10) and the logger queue (28) are gone completely. I found causes by reading the code, not by turning each fix off. `loadServices` and `FindNextFile` look like F2: the outbound call runs after the tested call. The logger loop receives its entry in a `select`, so that's F1.
- **Not really fixed:** the 6 `goto` rows (5, 12, 26, 31, 34, 37) don't show up as 3-layer findings any more. But the `:211` loop is now reported as a finding of its own, `leader.go:211` × AWS retryer, 9 of them, all N (see below). The false positive is still there in a different shape.

New nested findings: 29 (`eval/labels_postfix_new.csv`, from `eval/label_postfix_new.py`). I labelled them after the run with the same rubric. That's post-hoc and not blind.

| new findings | count | label | why |
|---|---|---|---|
| `retryLoopBackoff` (`leader_connect.go:254`) × AWS retryer | 9 | Y | `secondaryCARootWatch`: when `secondaryUpdateRoots` fails, it sends the same roots query again (the index isn't advanced) and re-runs the AWS calls. Until ctx ends × 3. |
| `retryLoopBackoffAbortOnSuccess` (`:258`) × AWS retryer | 9 | Y | `backgroundCAInitialization` retries `c.Initialize` until it succeeds. Until ctx ends × 3. |
| `leader.go:211` × AWS retryer | 9 | N | The `for { select }` at `:211` only calls `establishLeadership` on a `reassertLeaderCh` event. That's an event loop. The retry is the `goto` cycle at `:162`, which is already reported. |
| minio decom/rebalance × `PutObjectPart` | 2 | N | Rows 9 and 22 in their new shape. The pool loop looks up the pool that holds the upload. It isn't a retry. |

With them, the post-fix labelled set is 27 Y of 46. Don't read that as precision. The 18 new Y rows are two loops in one repo, all going through one library, and all 27 Y rows are 5 distinct retry loops. F3 is the only fix that found new true positives: an under-count the review reported (C4).

Every Y row still has an `unbounded` outer layer. The fixes don't change what the multiplication was tested on.

Cost at `4da1acc`: consul 22.3 GB peak and 253 s, minio 8.6 GB and 71 s. Both are still over the 8 GB budget.

T1a at the same binary: `create_image.go:314` still has both goclaw layers (`MaxRetries` wrapper and `codex_native_image.go:41` ×3). The goclaw checkout used for the sweep isn't the T1a commit, so this is a smoke check, not a re-run of T1a.

## Held-out sweep (repos never seen, labels by two independent labellers)

Rubric, repo rule and every change to the procedure were committed before the results: `eval/heldout/rubric.md`. Frozen source `58bd9ea` (with retry-go and backoff support), run on Linux in `golang:1.26` because cgo packages don't load on the Windows host. Repos: the most-starred Go repos whose `go.mod` requires go-retryablehttp, retry-go or backoff (GitHub code search sample, 787 repos), excluding everything used before.

| repo | result | peak | time | nested findings |
|---|---|---|---|---|
| dagger/dagger | timed out at 600 s, replaced | | | |
| ory/kratos | ok | 5.9 GB | 67 s | 1 |
| replicate/cog | ok | 2.9 GB | 35 s | 0 |
| kubevela/kubevela | ok | 9.4 GB | 99 s | 2 |
| openbao/openbao | 222 load errors, replaced | 4.7 GB | 63 s | |
| ory/keto | ok | 4.0 GB | 38 s | 0 |
| knqyf263/pet | ok | 1.1 GB | 13 s | 0 |
| GoogleCloudPlatform/golang-samples | ok (12 packages; most of the repo is in separate modules) | 3.7 GB | 43 s | 0 |
| purpleidea/mgmt | 47 load errors, replaced | 4.7 GB | 59 s | |
| marmotedu/iam | ok | 2.8 GB | 23 s | 0 |
| hashicorp/boundary (rank 11) | ok | 4.7 GB | 73 s | 0 |
| roboll/helmfile (rank 12) | ok | 2.3 GB | 17 s | 0 |
| ory/oathkeeper (rank 13) | ok | 4.9 GB | 56 s | 0 |

Load errors: mgmt's `augeas` cgo package needs C headers the image doesn't have. openbao needs Go 1.27, and a retrystack built with Go 1.26 can't type-check the Go 1.27 standard library. **Build retrystack with a Go at least as new as the code you scan.**

Only 3 nested findings in 10 repos, so there's no precision number worth quoting here. Both labellers labelled all 3, independently (`labels_A.csv`, `labels_B.csv`, scored by `score.py` into `results.txt`). They're LLM agents with no context from the build, not people.

| row | finding | nesting | bound |
|---|---|---|---|
| 0 | kratos `courier.go:100`: `backoff.Retry` × retryablehttp | N (both) | |
| 1 | kubevela `installDependency`: registry failover × mirror-URL failover | Y (both) | Y (both) |
| 2 | kubevela `resolvePinnedVersion`: registry failover × mirror-URL failover | Y (both) | Y (both) |

Agreement 3/3 on nesting and 2/2 on bound (kappa 1.0). The 2 correct rows are 2 distinct outer loops around the same inner mirror loop.

**The multiplication check is still empty.** Both correct rows have data-dependent counts (`len(registries)`, `len(URLs)`), so no finding with every layer bounded was confirmed on unseen code. Picking repos that use bounded retry libraries didn't produce one. That claim rests on the Docker harness alone.

Both labellers found the same three defects on their own:

- **kratos (row 0):** `backoff.Retry` only re-runs when `DispatchQueue` returns an error, and that happens only when `failOnDispatchError` is set, which only tests do. In production it's a queue worker that logs and re-queues. The inner count is also wrong: `http_channel.go` builds its client with `ResilientClientWithMaxRetry(0)`, so RetryMax is 0 (1 attempt), not the "seen 5" the tool printed. The tool doesn't follow a retryablehttp client configured through a helper, and over-counts.
- **kubevela (row 1): the printed count is one short.** The registry loop at `addon.go:1112` runs after a first attempt at `:1098`, so the real count is 1 + len(registries). The tool prints len(registries). It's an under-count, which breaks the upper-bound claim for this finding. Both labellers still marked the bound Y because the count is data-dependent. I'm reporting it as a defect anyway. *Fixed in v0.2.0: the same commit now prints `(len(registries)+1)*len(URLs)`. The numbers in this section are from the frozen binary.*
- **Anchor lines can be off:** row 1 prints `:1071` (inside a different loop) and row 2 prints `:573` (one line above its loop). The tool anchors at the position of the loop's `err` value, not at the `for` statement.

### Recall proxy (library only, weak)

`retryablehttp.NewClient(` outside vendor and tests: one site in all 10 repos, `traefik/cmd/traefik/plugins.go:37`. It sets `RetryMax = 3` but then passes only `httpClient.HTTPClient` (the plain `*http.Client`) to the downloader, so those retries never run. The tool reports no library layer there, which is correct. One data point; it says nothing about hand-rolled loops.

Known misses seen while labelling: traefik's `backoff.RetryNotify` around providers (`cenkalti/backoff` isn't in the library table) and consul's AWS `pollLoop` (a status poll that ignores `err`).
