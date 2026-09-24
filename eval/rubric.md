# T1d labelling rubric (written before the sweep ran)

## Repos (fixed before running)

prometheus/prometheus, grafana/loki, traefik/traefik, caddyserver/caddy, hashicorp/consul, minio/minio, etcd-io/etcd, jaegertracing/jaeger. Shallow clone of the default branch on 2026-09-24. Scan: `retrystack -dir <repo> -format json` (default filter: two or more retrying layers, or unbounded).

Budget per repo: 10 minutes wall time, 8 GB. A repo that fails to load or runs out of budget is recorded as a failure and replaced by the next one from this list, in order: grafana/tempo, cortexproject/cortex, thanos-io/thanos. Swaps are reported.

## What is being labelled

Only **nested** findings: at least two *code* layers (code-loop / code-wrapper / library) with more than one attempt each. Unbounded single-layer findings are counted but not labelled; they are a different claim.

## Labels per finding

1. **nesting-correct (Y/N)**: every code layer listed is a retry, and the inner one is reached from the outer loop body **for the same logical request**.
   - A retry = the same logical request is sent again after a failure. Failover to another replica or provider counts.
   - Not a retry: pagination (cursor advances), one request per item, a poll that re-sends because of a status field while ignoring `err` (known miss, not an FP if absent), a loop that retries something other than the network call on the listed path (e.g. a local parse).
   - "Reached from the outer loop body": the call path printed in the finding is a real path in the code, not an artefact of interface or func-value over-approximation. One wrong hop makes the finding N.
2. **bound-correct (Y/N)**: each layer's printed count is what the code does, reading the code by hand, allowing "unknown (config key)" when the value really comes from config. A number that is too *high* because of a merged store (field-insensitive fallback) is N. Unknown where a constant was readable is N.

## Sample

All nested findings if there are ≤ 40 in total across repos. Otherwise 40, picked by sorting `sha256(repo + anchor + outbound_at)` ascending and taking the first 40. No re-picking.

## Recall proxy (weak, library-only)

For each repo, grep for `retryablehttp.NewClient(` and check that at least one finding or region exists at each client's use sites. Report counts; this says nothing about hand-rolled loops.

## Reporting

`eval/labels.csv`: repo, anchor, outbound_at, layers, nesting_correct, bound_correct, note. Precision = Y / labelled, reported separately for the two labels.
