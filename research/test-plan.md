# Proof plan (Round 3, revised after call 1)

Three evidence tiers, matching design.md. Each says what it can and cannot claim.

## Tier 1: real repos, code-nesting detection

**T1a goclaw @ `4d342a81` (pre-fix).** Pass criteria as fixed in design.md: both layers found with file:line, anchored at the `ExecuteWithChain` call site in `create_image.go`; product 3 (defaults) and 6 with `--values max_retries=2`.

**T1b goclaw, dynamic reproduction of the original failure.** A Go test dropped into the goclaw checkout calls `ExecuteWithChain` with the real `CreateImageTool.callProvider` and a real `CodexProvider` pointed at an `httptest` server that always returns 500, `max_retries: 2`. It counts the requests. Expected: 6 (the issue's number). Tool prediction must be ≥ measured. Then the same test at `b4f38676` (post-fix) expects 2 measured. The tool still says 6 plus `conditional-on-context`. That's reported as a known over-prediction, not hidden. If wiring a real CodexProvider needs credentials/registry that can't be faked, I say so and drop T1b.

**T1c loki HEAD.** `poolDo` found as a retry region with bound `Unknown(len(addrs))` wrapping the gRPC call.

**T1d precision sweep on real Go repos I haven't looked at.** Run on 8 repos picked *before* running, by a rule: top Go repos by stars in the observability/infra area with a go.mod at root and `./...` that loads without cgo errors on Windows: prometheus/prometheus, grafana/loki, traefik/traefik, caddyserver/caddy, hashicorp/consul, minio/minio, etcd-io/etcd, jaegertracing/jaeger. Every nested finding (product > 1 from ≥ 2 code layers) is listed. I label up to 40 of them (all, if fewer) TP/FP by reading the code, with file:line in `eval/labels.csv` so anyone can re-check. Metric: precision of "nested retry" findings. **Recall isn't measured here.** There's no ground truth beyond T1a/T1c, and I'll say that.

## Tier 2: synthetic harness, code × Envoy composition (Docker)

Topology: `client` (Go) → `envoy` (sidecar, static config) → `mid` (Go, itself calls `leaf` with its own retry code) → `leaf` (Go counting server, fault switchable: 503 / 500 / connection refused / slow).

Every service is real Go code using real libraries (hand-rolled loop, `hashicorp/go-retryablehttp` with its real defaults). Envoy is the real `envoyproxy/envoy` image. Counts come from the leaf's own request counter, reset per scenario.

Scenario matrix (~14), each with the tool's prediction written down **before** measurement (the tool runs on the harness source + envoy.yaml, and its JSON is saved first):

| # | Client layer | Envoy route retry | mid→leaf layer | Fault | Why |
|---|---|---|---|---|---|
| 1 | none | none | none | 503 | baseline 1 |
| 2 | loop ×3 | none | none | 503 | single code layer |
| 3 | loop ×3 | `5xx`, num_retries 2 | none | 503 | code × mesh = 9 |
| 4 | loop ×3 | `5xx`, 2 | none | conn refused at leaf | class split |
| 5 | loop ×3 | `connect-failure`, 2 | none | 503 | mesh doesn't retry 503 → 3 |
| 6 | loop ×3 | `connect-failure`, 2 | none | conn refused | → 9 |
| 7 | loop ×3 | `5xx`, 2 | retryablehttp default | 500 at leaf | 3 layers, retryablehttp default RetryMax 4 → 3×3×5 at leaf |
| 8 | wrapper fn(RetryDo-style) ×3 around fn with inner loop ×2 | none | none | 503 | wrapper call-site anchoring |
| 9 | loop ×3 | policy present, **no retry_on** | none | 503 | cilium #46432 shape → mesh inert → 3 |
| 10 | loop ×3 | `5xx`, num_retries unset | none | 503 | Envoy default num_retries=1 → 6 |
| 11 | `for {}` until success, with ctx timeout 2 s | none | none | 503 | Unbounded predicted; measured finite, time-bounded |
| 12 | loop ×3, per-try 1 s, client total 2 s | `5xx`, 2, per_try 1 s | mid slow 1.5 s | slow | timeout check: predicted flag "inner worst case 3 s > outer 2 s"; measured: leaf keeps receiving after client gave up |
| 13 (fix of 3) | loop ×3 | none (retries removed) | none | 503 | before/after: 9 → 3 |
| 14 (fix of 7) | loop ×1 | `5xx`, 2 | retryablehttp RetryMax 0 | 500 | before/after: 45 → 3 |

Metrics:
- **Upper-bound violations**: scenarios where measured > predicted. Target 0. Any violation is a bug and gets reported, not tuned away.
- **Exact-match rate**: scenarios where predicted == measured.
- **Over-prediction list**: every predicted > measured case with its reason (expected for 11 and 12).
- Before/after pairs: predicted and measured both drop.

What Tier 2 can't claim: that real systems use these shapes, or that host resolution works on real code (the harness uses constant URLs).

## Tier 3: Istio defaults

Source reading only (design.md cites the pilot files per release). The tool's VS parser gets unit tests with VS YAML fixtures and the version flag. No measurement claim.

## Comparison against existing tools (same inputs)

- **meshscan**: run on the harness's Istio-equivalent VS fixtures. It flags "retries without timeout" only; count how many of the 14 multiplied scenarios it reports and whether any give a number.
- **istioctl analyze** (if the binary runs offline on files with `--use-kube=false`): same fixtures.
- **thunderstruck** (the only tool that looks at stacked retries in code): run it on goclaw @ `4d342a81` and on the harness repo through `claude -p` in an isolated config dir, if the plugin installs headless. Record whether it names the 2×3 stack in create_image and whether it sees any Envoy layer (by design it can't). It's an LLM tool, so I run it 3 times and report each run. If it can't be run headless, I say so and compare on its documented scope only.
- **Per-file single-layer baseline**: what you'd get by taking the max single-layer count per finding (what any one-file linter could report at best). Shows the product is the thing being added.

## Other measurements

Runtime and peak memory on goclaw and loki (whole-module SSA + VTA is the expensive part).


---

## Revisions after Round 3, call 1

### Per-edge measurement (blocking fix 1)

The tool reports per **edge** (v1 has no multi-hop). So the harness measures per edge:
- client→mid edge: **mid's inbound counter**, fault injected **at mid** (the direct callee): mid returns 503/500, mid is stopped (connection refused), or mid is slow.
- mid→leaf edge: leaf's counter ÷ mid's inbound count, fault at leaf.
- End-to-end product (e.g. 45) is reported only as *derived* (edge × edge), with the caveat that the tool doesn't compose hops in v1.

### Static parameters (blocking fix 2)

One directory per scenario under `harness/scenarios/NN-name/` with its own `client/main.go` (and `mid/main.go` where needed) and `envoy.yaml`, all counts as literals. No env or flags for retry counts. The tool runs on each scenario dir as its own module path. The only runtime inputs are the fault mode (env `FAULT=503|500|refuse|slow`) and ports, which don't touch retry bounds.

### Measurement points (blocking fix 3)

- Go counters in mid and leaf (`/count` endpoint, reset per run).
- Envoy admin `/stats`: `cluster.mid.upstream_rq_total`, `cluster.mid.upstream_rq_retry`, `cluster.mid.upstream_cx_connect_fail`. Independent measurement of the mesh layer, and the only one when mid is down.
- Client's own attempt log (stdout) as a third cross-check.

### gRPC outbound sites (blocking fix 4)

`(*grpc.ClientConn).Invoke` and `(*grpc.ClientConn).NewStream` are outbound sites (generated stubs call these; VTA walks through the stub). T1c then expects a finding: `poolDo` region, bound `Unknown(len(addrs))`, outbound = gRPC Invoke. Host for gRPC = unresolved unless it's a constant target.

### Scenario changes

- **6**: fault = mid **stopped** (conn refused at Envoy→mid) → Envoy `connect-failure` fires → 3×3 = 9 attempts measured on Envoy `upstream_rq_total`/`upstream_cx_connect_fail` (mid counter can't see refused connections).
- **7 (count)**: retryablehttp with `RetryWaitMin/Max = 1ms` set as literals, Envoy route timeout set explicitly to 60 s. Edges measured separately: client→mid 3×3 = 9, mid→leaf 5 (RetryMax default 4, checked against library source before use).
- **7b (timeout collision)**: retryablehttp defaults (RetryWaitMin 1 s, RetryWaitMax 30 s, RetryMax 4 → waits 1+2+4+8 = 15 s) behind an Envoy route with no timeout set (15 s default). Tool flags "inner worst case ≥ 15 s ≥ outer 15 s". Measured: Envoy returns 504 before the inner retries finish, and leaf keeps receiving after the 504.
- **9**: Envoy `retry_policy` with empty `retry_on` → the tool's rule says no retries → predicted 3 (client loop only).
- **11**: `for {}` with `ctx, _ := context.WithTimeout(2s)` visible in the same function → predicted **TimeBounded(2s)** → product Unbounded for the count; measured is finite. Listed as expected over-prediction.
- **12 (reworked)**: orphaned work from Go code that ignores ctx. mid has a retry loop ×3 with `time.Sleep(500ms)` and no `ctx.Done()`; leaf slow (1 s); client timeout 1 s. Tool flags "retry loop does not observe context". Measured: leaf keeps receiving requests from mid after the client gave up (leaf timestamps vs client exit).

### Additions

- **FP controls (no finding expected)**: 15 cursor pagination; 16 per-item iteration (one request per item); 17 reconnect loop that is `for { conn := dial(); serve(conn) }`, which *is* a retry in effect. Expected: finding with Unbounded, documented as correct. 18 poll-on-status ignoring err: the known miss, expected **no** finding, logged as a miss.
- **19 unresolved host**: URL from `os.Getenv("MID_URL")` → `host: unresolved`, mesh layer = max over declared routes, CI flag set.
- **Pre-registered rubric** `eval/rubric.md`, written before T1d runs: a retry = the same logical request re-issued after a failure; nested = inner region reached from the outer loop body for the same logical request; labels per finding = nesting-correct (Y/N) and bound-correct (Y/N). Sample: all findings if ≤ 40, else 40 picked by `sha256(repo+file+line)` sort order.
- **VTA budget**: 10 min and 8 GB per repo. Failures are recorded; replacements are taken by the same rule (next repo by stars in the list), and swaps are reported.
- **Determinism**: every T1/T2 run twice, JSON diffed.
- **thunderstruck fairness**: default scan *and* `--path internal/tools --path internal/providers` on goclaw; 3 runs each if budget allows. Report every run.
- **Order**: T1b first. Fake token source, `apiBase` = httptest URL; 1-hour cap, then drop it and say so.

---

## Final edits (Round 3, call 2)

1. **Per-class comparison.** With an Envoy layer the tool emits one product per class. The harness compares against the class the injected fault exercises: 503 fault → `5xx-503`; 500 → `5xx-other`; callee stopped → `connect`; slow → `timeout`.
2. **Scenario 4**: fault = mid **stopped**. Prediction `connect` = 3 (Envoy policy is `5xx` only), `5xx-503` = 9 (not exercised).
3. **Scenario 14 per edge**: (client→mid 9, mid→leaf 5) → (3, 1).
4. **Detection misses** counted separately from upper-bound violations: expected finding + tool emits none = miss.
5. **Predictions committed before measurement**: `harness/predictions/*.json` goes into git before the first harness run. Git history is the evidence of order.
6. **7b**: both outcomes acceptable (ctx propagated → retries stop at Envoy's 504; ctx ignored → leaf keeps receiving). Record which happened.
7. **VS ↔ Envoy consistency**: every scenario also gets an Istio VS equivalent; the VS parser's Layer must equal the Envoy parser's Layer for the same scenario. Consistency only, not ground truth.
8. **Recall proxy in the sweep**: grep for `retryablehttp.NewClient`, `retry.Do(`, `backoff.Retry(` sites and check the tool produced a region at each.
9. **Peak memory**: `runtime.MemStats.Sys` printed at exit.

### Minimal RESULTS.md (must exist even if time runs out)

T1a, T1b, scenarios 1-10 + 13, determinism. Everything else is second-tier; README lists what ran and what didn't.

### Build order

T1b (no tool needed) → loop detector + wrapper anchoring + VTA walk until T1a passes (**if T1a fails: stop and re-plan before the harness**) → Envoy/VS parsers + harness → sweep + comparisons.
