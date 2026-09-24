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

At loki `9e2f79fa` (`eval/t1c/`): `pkg/indexgateway/client.go:466`, `GatewayClient.poolDoWithMaxRetries`, found as a **failover** region with bound `unknown, depends on len(addrs)`, wrapping `grpc (*ClientConn).Invoke`. It reports one finding per generated RPC stub (7). The guarded `maxRetries >= 0 && errCount > maxRetries` exit is correctly *not* used as a bound, because loki passes −1 on six of seven RPCs. **Pass**, against the expectation written before the run.

Cost: 75-100 s, **11.4 GB** peak (`runtime.MemStats.Sys`), which is over the 8 GB budget I set for the sweep. One load error (see T1d notes).

### T1d: precision sweep

See the section at the end. Filled in after labelling.

---

## Tier 2: Docker harness, code × Envoy, predicted vs measured

`harness/`: real Go clients and services, real `hashicorp/go-retryablehttp` v0.7.8, real Envoy 1.35.13. Every retry count is a literal in the scenario's code or `envoy.yaml`. The tool's predictions were committed (`a7c0c95`) **before** the first harness run. `harness/check_predictions.sh` re-derives them with the final binary: 23 files, 0 differ in anchor/outbound/attempts. Each scenario ran twice; both runs agreed everywhere.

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
| Harness edges with a correct worst-case number (17) | 15 exact, 2 bounded above | no numbers | no numbers | 10 match; **7 below measured** |
| 10 VirtualServices: anything flagged | multiplied numbers per class | 6 × "retries but no timeout" | 0 ("No validation issues") | n/a |
| 07 (3 layers, 9 at mid, 5× per mid request) | 9 and 5, exact | **nothing** (route has a timeout) | nothing | 3 |
| 12b (per-try × attempts > route timeout) | flagged | **nothing** | nothing | n/a |
| Code-only stacks (08, goclaw, loki) | found | out of scope (mesh only) | out of scope | inner or outer layer only |

How each was run: meshscan's published repo has no `cmd/meshscan` (its `.gitignore` excludes the binary name), so I called its own `checks.CheckRetryWithoutTimeout` from a small driver inside its module (`eval/compare/meshscan-rsdriver.go.txt`) on the harness VirtualServices. istioctl ran offline with `--use-kube=false`. Outputs are in `eval/compare/`.

**thunderstruck** (the only tool that looks at stacked retries in code): its README says "Detectors ship for TypeScript, JavaScript, Python and Java". Every target in this evaluation is Go, so it has no detector for any of them. That is the comparison result. I also did not install it: it's a third-party Claude Code plugin with hooks that runs LLM subagents on the user's account, and I didn't do that without asking. Its documented scope (one code path, no config, no library defaults) doesn't include the code × mesh composition in Tier 2.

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
