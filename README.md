# retrystack

Finds retry layers that stack on the same outbound call: a hand-rolled loop, a retry helper, a retrying HTTP library, the Envoy/Istio sidecar. It multiplies them into a worst-case attempt count per call, before an incident.

It's a static tool for Go code plus Envoy static config and Istio VirtualServices. The number it prints is meant as an **upper bound over the layers it detects**, not an estimate. It isn't an upper bound for the call: retry libraries it doesn't know (see "What doesn't work") add attempts it can't see.

With `-value max_retries=2` (the value from the issue; without it the tool prints `worst case 3 with seen defaults, depends on max_retries [unresolved]`):

```
internal/tools/create_image.go:314  worst case 6 attempt(s) per call
  1. code-wrapper x 2   tools.ExecuteWithChain  create_image.go:314 (loop media_provider_chain.go:207)  (no backoff)
  2. code-wrapper x 3   providers.RetryDo       codex_native_image.go:41 (loop retry.go:107)
  -> net/http (*Client).Do at internal/providers/codex_build.go:166
```

That's goclaw issue #254, found from source. The issue author found it from a production trace.

## The problem

Retries are configured one layer at a time, and they multiply. Three layers of "retry 3 times" is 27 requests per logical call, and it only shows up once the downstream is already failing. Under normal load, traces show zero retries.

- **GitHub, 2026-08-17, 7 h 47 m outage.** A client retry loop amplified Copilot Token Service traffic about 10× (7-9k → 70-100k RPS). The mitigation included "temporarily reducing gateway retries", and the follow-up is "consistent retry limits, retry budgets … across service-to-service interactions". [GitHub](https://github.blog/news-insights/company-news/the-august-17-outage-and-the-work-ahead/), [The Register](https://www.theregister.com/saas/2026/08/19/github-blames-8-hour-outage-on-autoscaling-fail-and-vs-code-retry-storm/5289547). Caveat: the retry bug was in VS Code, a desktop client that a scanner of GitHub's own repos wouldn't see.
- **goclaw #254 (2026-06-09):** "operator config says max_retries: 2 but the real backend hit count is 6". A YAML-driven chain loop wraps a hard-coded `RetryDo{Attempts: 3}`; 6-15 minute hangs in production. [issue](https://github.com/dataplanelabs/goclaw/issues/254)
- **grafana/loki #24051 (2026-08-18):** index-gateway `poolDo` walks every replica (`maxRetries = -1` on six of seven RPCs) while the pool is shedding. [issue](https://github.com/grafana/loki/issues/24051)
- **arXiv 2608.25403 (Aug 2026):** across 113 retry configurations in Python microservices, 60.9% had no backoff, 1 had jitter, and "no project coordinates retry decisions across a service boundary". [paper](https://arxiv.org/html/2608.25403)

All sources: `research/notes.md`. How the problem was chosen: `research/unsolved-check.md` and `research/debate.md`.

## What existing tools leave out

| Tool | What it does | What it doesn't do |
|---|---|---|
| [meshscan](https://github.com/n0rm4l-me/meshscan) | 8 Istio checks | One retry check: "retries without timeout" on one VirtualService. No numbers, no code layers. |
| `istioctl analyze`, [Kiali validations](https://kiali.io/docs/features/validations/) | Istio config validation | No rule about retries or timeouts at all. |
| [thunderstruck](https://github.com/tomstagl/thunderstruck) | LLM Claude Code plugin; finds stacked retries in one code path | No config, no library defaults, no cross-function composition of mesh + code; detectors for TS/JS/Python/Java only. Its own issue #19: "retry amplification across layers cannot be seen from one file". |
| [WASABI](https://github.com/bastoica/wasabi) (SOSP'24) | Retry *bugs* inside one Java codebase | Doesn't compose layers. |
| Envoy/Istio/Linkerd retry budgets, AWS SDK retry quota | Cap retries at runtime | Mitigations, not analysis. Nothing tells you which edges lack them. |
| Tracing, chaos tools (Gremlin, Steadybit, Filibuster) | Show amplification during an incident or experiment | Normal-load traces show 0 retries. You have to know where to inject. |

The gap: no tool inventories retry layers across app code, library defaults and mesh config, composes them along each outbound call, and prints a worst-case count per call before an incident.

## How it works

1. Loads the whole Go module (`go/packages`), builds SSA and a VTA call graph. VTA needs `main` wiring loaded to see which concrete types flow through interfaces.
2. Finds natural loops from dominators and classifies a loop as a **retry region** when an `err` check on a call sends control back to the loop header, and either success leaves the loop (retry or failover) or the call's inputs don't change per iteration. Pagination and one-request-per-item loops aren't retries.
3. Reads the bound from a counter exit that runs on every trip (`i < N`, `i <= N`, a test after the call, `range` offsets). Guarded exits are ignored. Values resolve through constants, parameters at call sites, struct fields (every store to the field, or stores on the constructed object for library clients), and config-tagged fields (`json`/`yaml`/… → reported as config-driven, with the defaults seen in code).
4. A **retry wrapper** (a loop around a func-typed parameter, like `RetryDo(ctx, cfg, fn)`) is anchored at each of its call sites, with the bound resolved from that call's arguments.
5. Walks from every loop body to **outbound calls** (`net/http`, `go-retryablehttp`, `grpc.ClientConn.Invoke/NewStream`, aws-sdk-go-v2 operations), skipping `go`/`defer`, at most 6 hops. Library defaults are layers too (retryablehttp `RetryMax` 4 → 5 attempts; AWS standard retryer 3).
6. With a routes file, adds the Envoy route or Istio VirtualService layer for the call's host. Istio's default policy is version-aware. Retries multiply per failure class (connect / 503 / other 5xx / timeout); code layers count as retrying every error.

## Run it

```bash
go build -o retrystack ./cmd/retrystack          # needs Go ≥ the target module's version (built here with 1.27.1)

retrystack -dir path/to/module                   # stacks of ≥ 2 layers, and unbounded loops
retrystack -dir . -all                           # also single-layer findings
retrystack -dir . -value max_retries=2           # fill in a config-driven count
retrystack -dir . -routes routes.yaml -istio-version 1.26
retrystack -dir . -format json
retrystack -dir . -max-attempts 4 -fail-on-unresolved -fail-on-unbounded   # CI gate
```

`routes.yaml`:

```yaml
routes:
  - url: http://envoy:10000      # URL prefix the code calls
    envoy: envoy.yaml            # static config; the route on that port
  - url: http://payments
    istio: virtualservices.yaml
    host: payments               # VirtualService host; attaches at the *caller's* sidecar
```

Flags on findings: `nested-retries`, `unbounded`, `no-backoff`, `retry-ignores-context` (sleeps between tries, never checks ctx, so work continues after the caller gave up), `mesh-retries-exceed-route-timeout`, `inner-retries-exceed-outer-timeout`. `assumes:` lines say where the number rests on an assumption, including every over-approximated call edge (`via interface/func value: N candidates`, `via CHA fallback`, `via callback traced through call sites`).

## Results

Full numbers and caveats: **RESULTS.md**.

- **Real bug, dynamic:** goclaw #254 reproduced with goclaw's own code: 6 backend hits pre-fix, 2 post-fix (`eval/t1b`).
- **Real bug, static:** retrystack finds that stack with correct file:line for both layers and prints 6 with `max_retries=2` (`eval/t1a`). It finds loki's `poolDo` failover with bound `len(addrs)` over the gRPC stubs (`eval/t1c`). loki was a development target: the failover rule was added to catch it, so T1c is not an independent test.
- **Harness (real Envoy, real libraries, predictions committed before measuring):** 17 measured edges, 15 exact, 2 over-predictions (both flagged), **0 upper-bound violations, 0 misses**; 4/4 false-positive controls.
- **Against existing tools on the same inputs:** meshscan flags 6 of 10 VirtualServices with no numbers and misses the 3-layer case; `istioctl analyze` reports nothing; the best single-layer count is below the measured count on 8 of 17 edges; thunderstruck has no Go detectors.
- **Precision on unseen repos (T1d), hand-labelled:** 3/3 nested findings correct on the two repos inside the budget (2 distinct stacks), but only **9/40 (22.5%)** on the large repos, and those 9 are 3 distinct retry loops. Every correct finding has an `unbounded` outer layer, so the multiplication itself was never checked on unseen code. The largest group of false positives (11 of 31) is event/worker loops that log an error and carry on. After the Round-4 fixes (post-hoc, same data, labels not blind): 27 of 46 labelled findings are correct, but that's 5 distinct loops, and 18 of the 27 are two consul `retryLoopBackoff` sites that F3 found. See RESULTS.md.

## What doesn't work

- **Go only.** Python, Java and TS aren't supported. Gateway API HTTPRoute, gRPC service config, Linkerd, nginx and HAProxy layers aren't parsed.
- **One edge at a time.** A→B and B→C are reported separately; the tool doesn't multiply across hops.
- **Upper bound, sometimes loose.** Retry limits carried in a context value (goclaw's actual fix) are shown as `conditional-on-context` but still counted. Timeouts that cut a retry sequence short aren't subtracted (harness 12b: predicted 3, measured 2). A v1.1 could bound the timeout class by `ceil(route timeout / per-try)`.
- **Code layers count every error as retryable.** `IsRetryableError`-style filters aren't read.
- **Known misses:** loops that ignore `err` and re-poll on a status field; retry libraries not in the table (`avast/retry-go`, `cenkalti/backoff`, grpc-go retry policy, SDKs that retry internally like openai-go); hosts built from runtime config (reported as unresolved and matched to the worst route).
- **Event loops look like retries.** `for { select { … } }` loops that log an error and `continue` pass the retry test (11 of the 31 false positives in T1d). Read loops that tolerated an EOF error also looked like retries before the Round-4 fixes. A `goto` retry cycle is still reported twice: once from its header and once from the event loop inside it (consul `leaderLoop` `:162` and `:211`).
- **Over-approximation.** Interface and func-value calls can connect a retry loop to calls it never makes on that request. Every such edge is listed under `assumes:`.
- **Cost.** Whole-program SSA + VTA: goclaw 4.7 GB and ~50 s; loki 11.4 GB; 7 of 10 sweep repos went past 8 GB (consul: 25 GB, 5 min). `go.work` multi-module repos (etcd) load only a few packages.
- **Determinism needs one P.** Parallel loading made findings vary between runs (109-125 on goclaw), so the tool pins `GOMAXPROCS=1` by default.

**Known bugs from the Round-4 review, not fixed** (research/debate.md). Each has an input that shows it:

- A call result made inside the loop from invariant values counts as invariant (`job := q.Pop()`). Treating it as varying would break `req, _ := http.NewRequest(...)` inside a retry loop, which is far more common.
- A summary can be memoized while one of its callers is still being computed, so the result can depend on visit order. `GOMAXPROCS=1` hides this. It doesn't fix it.
- Any `select` in the loop marks it as having backoff, so `no-backoff` is missed on loops that `select` on a channel with no timer.
- A count-down loop from a non-constant start (`for n := cfg.Retries; n > 0; n--`) gets no bound from its counter and is reported as unbounded.
- Past 64 summaries per function, more are dropped without a warning.
- Periodic re-runs and "the outer loop runs different work" can't be told apart from retries by the current test. The false-positive table in RESULTS.md shows how often.

## Design deviations from the plan

Recorded in `research/debate.md` ("Implementation checkpoint"):

- Failover loops (success leaves the loop, a different target each try) count as retries. Added for loki, which makes loki a tuning target.
- Counters with offsets; guarded exits ignored.
- Fallbacks where VTA saw no types: promoted-method wrappers, callback parameters traced through call sites, CHA for empty interface calls. All marked in the output.
- For the CI threshold, an unknown count uses its largest seen default rather than 1. It's more useful and still flagged `unresolved`.

## Layout

```
cmd/retrystack       CLI
internal/goscan      loops, retry regions, bounds, call-graph walk, outbound calls
internal/mesh        Envoy static routes, Istio VirtualServices, routes file
internal/model       attempts arithmetic, layers, findings, flags
harness/             Docker harness: scenarios, predictions, results, scorer
eval/                goclaw (t1a, t1b), loki (t1c), sweep, comparisons, determinism
research/            notes, unsolved check, debate, design, test plan
```
