# Design v2: retrystack (after Round 2, call 1)

Working name `retrystack`. One job: for each outbound call a service makes, list every layer that retries it, multiply them per failure class, and say whether the timeouts fit. Static, before an incident. The number is a **worst-case upper bound**.

## Scope

**In**
- Go source (go/packages + go/ssa, typed).
  - Known libraries, with a defaults table: `hashicorp/go-retryablehttp` (RetryMax default 4 → 5 attempts), `avast/retry-go` (Attempts default 10), `cenkalti/backoff` v4/v5 (default MaxElapsedTime 15m → time-bounded, count unbounded), `aws-sdk-go-v2` (standard retryer, 3 attempts; `RetryMaxAttempts`), grpc-go service-config `retryPolicy` (maxAttempts, capped at 5 by grpc).
  - Hand-rolled retry loops: a `for` loop whose body calls something returning `error` and, on error, goes round again (continue / fall through to the next iteration), usually with a sleep. The bound is a const, a struct field (config-driven), or absent (unbounded).
  - Retry *wrappers*: functions that contain such a loop and call a func-typed parameter (goclaw's `RetryDo(ctx, cfg, fn)`). Call sites inherit the layer. Attempts come from the argument; resolve cheap cases (constructor returns a literal, like `DefaultRetryConfig()` → 3).
  - Nesting across functions: if retry region R1's body reaches (via the SSA call graph) a function holding retry region R2, then R2 is nested under R1 and attempts multiply.
- Config
  - Istio `VirtualService` `http[].retries` / `timeout`. **No `retries` stanza ≠ zero**: Istio's default is 2 retries on `connect-failure,refused-stream,unavailable,cancelled,retriable-status-codes(503)`. `attempts: 0` disables.
  - Envoy static `route.retry_policy` (`num_retries` defaults to 1 when the policy is present; `retry_on`; `per_try_timeout`) and `route.timeout` (default 15 s).
  - Gateway API `HTTPRoute` `rules[].retry` (attempts, codes, backoff) and `timeouts`.
  - gRPC service config JSON.
- Topology: a small `retrystack.yaml` listing services (name, code dir, which mesh/gateway config applies, outbound host → service). Without it, the tool reports per-call-site stacks for a single repo.

**Out (said in README)**: Python, Java, TS; Linkerd, nginx, HAProxy, resilience4j; retry budgets beyond noting "budget present: yes/no"; circuit breakers; dynamic config (flag services, env at runtime).

## Data model

```
Layer   { kind: code-loop|code-lib|mesh|gateway|envoy|grpc-sc,
          attempts: N | Unbounded | Unknown(field ref, default?),
          retryOn: set of failure classes {connect, 503, 5xx, 429, timeout, any-error},
          perTry, overall timeout, backoff(bool), jitter(bool), budget(bool),
          evidence: file:line or resource name, source: declared|library-default|mesh-default }
Stack   = ordered []Layer from outermost to innermost for one outbound call
Edge    = caller service → callee (host) with Stack
Path    = chain of Edges through services
```

Failure classes matter. Istio's default retries 503 but not 500, and hand-rolled Go loops usually retry on any error. So the report gives the product per class:

`attempts(path, class) = Π over layers that retry `class` of layer.attempts`

For a multi-hop path (A→B→C), B's inner stack is counted once per attempt that reaches B. What B returns upstream when C is exhausted isn't knowable statically. The default assumption is that B passes the failure on as a retryable class; the report marks that assumption on the finding.

**Timeout check.** For each layer, worst-case wall time = attempts × perTry + Σbackoff. Flag when an inner stack's worst case is longer than the enclosing layer's timeout (the inner retries get orphaned, or the outer gives up while inner work keeps going), and flag a Go retry loop that uses no context timeout.

## Output

Text table, JSON, SARIF. Each finding has: path, class, worst-case attempts, the layers with evidence, and assumptions. Exit code for CI when a threshold is crossed (`--max-attempts 4` default).

## Stack

Go 1.24, `golang.org/x/tools/go/packages`, `go/ssa`, `go/callgraph/vta`, `gopkg.in/yaml.v3`. Single binary.

## Rejected designs

1. **Trace-based** (count spans per trace id). Needs an incident or a fault-injection run, and under normal load it sees 0 retries. That's the gap, not a fix. I use it for *validation* instead.
2. **LLM extraction** (thunderstruck-style). Covers any language, but it's non-deterministic, can't be a CI gate, and I can't measure its precision cheaply.
3. **Regex extraction** (arXiv 2608.25403). 33% false negatives on hand-rolled loops, and it can't see nesting across functions.
4. **Semgrep rules**. Intraprocedural. Can't multiply through a call graph.
5. **Python first** (the arXiv corpus is Python). Both real ground-truth repos (goclaw, loki) are Go, and Go gives me types and SSA for free. Python is out for v1.

## Risks

- Hand-rolled loop detection: polling and pagination loops look like retries (false positives). A reconnect loop may be `for {}` with select (unbounded, and real).
- Config-driven counts: goclaw's `entry.MaxRetries` comes from YAML. The tool can only say "config field `MaxRetries`" unless it can see the YAML. Plan: report Unknown(field), multiply symbolically ("2 × MaxRetries"), and resolve when a value file is given.
- Context-carried overrides: goclaw's fix is `WithSingleAttempt(ctx)`, a context value that collapses inner retries to 1. Statically seeing that is hard. v1 will *miss* the fix and still report 6 post-fix unless I special-case it. That's an honest limitation.
- Call-graph imprecision: interface calls through VTA may over-connect, producing false nesting.
- Cross-hop "B returns retryable" assumption over-predicts.


---

## Changes after Round 2, call 1

### Call-graph experiment (goclaw pre-fix `4d342a81`, parent of fix `b4f38676`)

Loaded with go/packages, built SSA, then BFS from `tools.ExecuteWithChain` to any `providers.RetryDo[...]` (generic, so match on the name prefix).

| Load set | Graph | Reachable fns | RetryDo hits | True path found? |
|---|---|---|---|---|
| `./internal/tools/` only | CHA | 30,940 | 2 | yes (plus the ReadVideoTool sibling) |
| `./internal/tools/` only | VTA | 21,850 | 0 | **no**: the registry wiring lives in `cmd/`, which wasn't loaded, so no concrete provider flows into the interface |
| `./...` (whole program) | CHA | 78,161 | 6 | yes, buried in junk: CHA sends the `fn(...)` call to *every* func with a matching signature (`maybeSummarize$1`, zalo channel start, …) |
| `./...` (whole program) | VTA | 54,258 | 5 | **yes**: `ExecuteWithChain → CreateImageTool.callProvider$bound → callProvider → CodexProvider.GenerateImage → RetryDo[io.ReadCloser]` |

Also seen: a VTA path of 17 hops through `bus.Broadcast$1` (goroutine), and one through `ResolveProviderType`, which is called *before* the loop, not inside it.

**Rules adopted**
1. Load the whole module (`./...`) so `main` wiring is visible. Otherwise VTA misses flows.
2. VTA, not CHA. CHA is useless for func values.
3. Only follow calls from **inside the loop's blocks** (natural loop from SSA back edges), not the whole enclosing function.
4. Don't follow `go` or `defer` edges. A goroutine's failure doesn't return to the loop.
5. Depth cap K=6 hops from the loop body to the inner retry region. Every finding prints its path as evidence.
6. Multiple possible targets → max over targets (upper bound), and the report says "via interface/func value: N candidates".
7. Module download: use `GOPROXY=https://proxy.golang.org,direct`. With `direct`, goclaw's go.sum failed on a re-tagged dependency (checksum mismatch on charmbracelet/x/ansi).

### goclaw reframed

goclaw is a **detection** case, not before/after. At `4d342a81` the tool must report `MaxRetries(config) × 3` on the create_image path with file:line evidence for both layers. The fix `b4f38676` works through a context value. The tool will report the same product there, with the inner layer marked `conditional on context value (singleAttemptKey)`. Before/after numbers come from the synthetic harness, where fixes are structural.

Generic handling of ctx overrides: if a retry region's bound depends on a value that flows from `ctx.Value(...)`, annotate the layer `conditional-on-context`. No goclaw special case.

### Scope cut (v1)

- In: Go code (hand-rolled loops, wrapper functions, `go-retryablehttp`, `aws-sdk-go-v2`), Istio VirtualService, Envoy static routes.
- Out → v2: Gateway API HTTPRoute, gRPC service config, multi-hop `Path` (v1 = one service's outbound `Edge` with its full stack), `retry-go`/`backoff`/grpc-go unless time remains.
- Library defaults get checked against the library source before they go in the table.

### Attempts value

`N | Unbounded | TimeBounded(d) | Unknown(ref, default?)`. If any layer that retries a failure class is Unbounded or TimeBounded, the product for that class is **Unbounded**. A poll-until-done loop is a real load source in an outage, so that's the honest answer, not a false positive.

### Layer order and where mesh config attaches

For one service's outbound call: hand-rolled loop (outermost) → retry wrapper/library → caller's sidecar (Istio VS for the *destination host*, applied at the **calling** service) → Envoy/gateway → wire. The product doesn't depend on order; the timeout check does. Each layer's per-attempt timeout is compared against the worst-case wall time of everything inside it.

### Threshold and unresolved factors

For `--max-attempts`, an Unknown factor counts as 1, and the finding gets `unresolved: true`. `--fail-on-unresolved` fails CI on those separately, so config-driven counts (the goclaw shape) don't pass silently. `--values file.yaml` resolves config fields when given.

---

## Changes after Round 2, call 2

### Code → config join (the composition)

- An **Edge is anchored at an outbound call site**: `(*net/http.Client).Do/Get/Post/PostForm/Head`, `http.Get/Post/...` (DefaultClient), `(*retryablehttp.Client).Do/Get/Post/...`, aws-sdk-go-v2 operation methods (`(*<svc>.Client).<Op>(ctx, *Input, ...optFns)`). A retry region whose loop body reaches no outbound call site produces no finding.
- A **finding** is one (outermost retry region, outbound call site) pair. The code layers are the chain of nested retry regions between them, then the library layer at the call site, then the mesh layers.
- **Wrapper anchoring.** When the outermost region is a retry *wrapper* (loop over a func-typed parameter, like `ExecuteWithChain` or `RetryDo`), the finding anchors at each **call site of the wrapper**. The concrete argument there (`t.callProvider` → `MakeClosure` / bound method) is resolved directly from SSA, and the inner walk starts from that function. So goclaw reports at `create_image.go:314`, not as "max over 7 closures" on the shared helper. VTA is still used for interface dispatch further in.
- **Host resolution.** The destination host comes from string constants reaching the request URL (`http.NewRequest*` URL arg, `http.Get(url)`): constants and constant-folded `+` / `fmt.Sprintf` with constant args, parsed with `net/url`. Unresolved host → mesh layer = **max over the service's declared routes**, and the finding gets `host: unresolved` (counts as max for the number, separate CI flag, same as Unknown attempts).
- Topology file: `services: [{name, dir, mesh: istio|envoy|none, configs: [paths]}]`, plus optional `hosts: {"http://c:8080": c}`.

### Mesh defaults, checked against the docs (2026-09-24)

- Istio VirtualService docs: when `retries` isn't set, the default is **attempts 2, retryOn `connect-failure,refused-stream,unavailable,cancelled`**. Round-1 notes had "503 via retriable-status-codes". That was wrong, and the docs don't list it. So Istio's default does **not** retry a plain HTTP 503/500 from the app; it retries connect failures and gRPC unavailable/cancelled. Default route timeout: **disabled**. Mesh-wide override: MeshConfig `defaultHttpRetryPolicy`.
- A host in the mesh with **no VirtualService at all** still gets the default policy at the caller's sidecar.
- Standalone Envoy: route timeout default **15 s**. `num_retries` / `per_try_timeout` / backoff defaults aren't stated in the fetched excerpt; I believe num_retries=1 and backoff base 25 ms. **The harness measures these** instead of trusting either of us.
- Flags: `--istio-default-retries` (default 2) and `--istio-default-timeout` (default 0 = none). Output says `source: mesh-default (assumed)`.

### Failure classes

The classes are `connect`, `5xx-503`, `5xx-other`, `timeout`. Code layers can't be read semantically (`IsRetryableError` etc.), so **every code layer counts as "any error"** for the upper bound. The per-class breakdown only differs through mesh/Envoy layers. The report prints one number per class only when a mesh/Envoy layer is in the stack; code-only stacks get one number.

### goclaw expected output (detection test)

`applyDefaults()` sets `MaxRetries = 1` when ≤ 0, and the loop is `attempt <= MaxRetries`. So the tool should say: outer layer `MaxRetries` (config field `max_retries`, code default 1) × inner `RetryDo` `DefaultRetryConfig().Attempts = 3` → **3 with defaults, 6 with the issue's `max_retries: 2`** (via `--values`). That matches the number the issue author wrote.

### Known misses (v1)

- Poll loops that ignore `err` and re-poll on `status != done`.
- Retry bounds carried in context values → layer annotated `conditional-on-context`, bound still counted.
- Hosts built from runtime config.

---

## Changes after Round 2, call 3 (defaults from raw source, not summaries)

### Istio default retry policy: version-dependent (read from pilot source 2026-09-24)

| Istio | File | Default when VS has no `retries` (or no VS) |
|---|---|---|
| ≤ 1.26 | `pilot/pkg/networking/core/route/retry/retry.go` (1.20: `core/v1alpha3/route/retry/retry.go`) | 2 retries, `connect-failure,refused-stream,unavailable,cancelled,retriable-status-codes`, **RetriableStatusCodes = [503]** unless feature `Exclude503FromDefaultRetries` is on |
| 1.27 and master | same | 2 retries, same RetryOn string, **RetriableStatusCodes not set** → a plain 503 is *not* retried |

Sources: https://raw.githubusercontent.com/istio/istio/release-1.26/pilot/pkg/networking/core/route/retry/retry.go , https://raw.githubusercontent.com/istio/istio/release-1.27/pilot/pkg/networking/core/route/retry/retry.go , https://raw.githubusercontent.com/istio/istio/master/pilot/pkg/networking/core/route/retry/retry.go

So the Round-1 note ("503 via retriable-status-codes") was right for ≤1.26, and the VS doc-page summary ("no 503") was right for ≥1.27. Flag: `--istio-version` (default `1.27`); `<=1.26` adds 503 to the default classes. The output names the version assumption.

**This layer can't be measured in the harness** (no pilot in standalone Envoy). It's verified by source reading only, and README will say so.

### Envoy defaults (from `api/envoy/config/route/v3/route_components.proto`, main)

- `RouteAction.timeout`: 15 s if unset (docs).
- `RetryPolicy.num_retries`: "optional and defaults to 1".
- `per_try_timeout`: unset → uses the route timeout; with a `5xx` policy "a request that times out will not be retried as the total timeout budget would have been exhausted".
- `retry_back_off.base_interval`: required *if* `retry_back_off` is set; `max_interval` defaults to 10 × base. The default when `retry_back_off` is absent (25 ms) is documented in the router filter docs, not this proto. The harness checks the retry *count*; backoff timing isn't claimed.

### Field-bound resolution

For a bound like `p.retryConfig.Attempts`, collect every store to that field program-wide: SSA `Store` to a `FieldAddr` of the same field, plus composite literals of the struct type, following one level into constructor functions that return a composite literal. Resolve each to a constant.
- All resolved → max, with candidates listed.
- Any unresolved → `Unknown(Type.field, candidates: [...])`.

### goclaw detection test: pass criteria (fixed now)

Pass = both layers are found with correct file:line (outer: `media_provider_chain.go` loop over `entry.MaxRetries`; inner: `RetryDo` inside `CodexProvider.GenerateImage`, `codex_native_image.go`), and the finding is anchored at the `ExecuteWithChain` call site in `create_image.go`. The product is `1×3 = 3` or `1×Unknown(candidates incl. 3)`. The number is a bonus; the stack is the test. With `--values` setting `max_retries: 2`, the product must be 6.

### loki expectation

`poolDo` with `maxRetries = -1` walks the address set → `Unknown(len(addrs))`, not Unbounded.

### Evidence tiers (README must keep them separate)

1. Code-nesting detection → real repos (goclaw pre-fix, loki).
2. Code × Envoy composition + timeout check → synthetic harness, predicted vs measured, including a 503 vs connection-refused split.
3. Istio defaults → source reading only, no measurement.
