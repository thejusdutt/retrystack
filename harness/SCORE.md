| scenario | edge | predicted | measured (per run) | class | outcome |
|---|---|---|---|---|---|
| 01-baseline | client->mid | 1 | [1, 1] | 5xx-503 | exact |
| 02-loop3 | client->mid | 3 | [3, 3] | 5xx-503 | exact |
| 03-loop3-envoy5xx2 | client->mid | 9 | [9, 9] | 5xx-503 | exact |
| 04-loop3-envoy5xx2-refused | client->mid | 9 | [9, 9] | connect | exact |
| 05-loop3-envoyconnect2-503 | client->mid | 3 | [3, 3] | 5xx-503 | exact |
| 06-loop3-envoyconnect2-refused | client->mid | 9 | [9, 9] | connect | exact |
| 07-three-layers | client->mid | 9 | [9, 9] | 5xx-other | exact |
| 07-three-layers | mid->leaf | 5 | [5.0, 5.0] | 5xx-other | exact |
| 08-wrapper3-inner2 | client->mid | 6 | [6, 6] | 5xx-503 | exact |
| 09-envoy-no-retry-on | client->mid | 3 | [3, 3] | 5xx-503 | exact |
| 10-envoy-default-num-retries | client->mid | 6 | [6, 6] | 5xx-503 | exact |
| 11-time-bounded | client->mid | unbounded | [39, 39] | 5xx-503 | over (unbounded predicted) |
| 12-mid-ignores-ctx | mid->leaf | flag retry-ignores-context | leaf requests after client exit: [2, 2] | timeout | flag confirmed |
| 12b-mesh-timeout | client->mid | 3 | [2, 2] | timeout | over |
| 13-fix-of-03 | client->mid | 3 | [3, 3] | 5xx-503 | exact |
| 14-fix-of-07 | client->mid | 3 | [3, 3] | 5xx-other | exact |
| 14-fix-of-07 | mid->leaf | 1 | [1.0, 1.0] | 5xx-other | exact |
| 15-fp-pagination | (tool only) | no-finding | findings with a retry layer: 0 |  | pass |
| 16-fp-per-item | (tool only) | no-finding | findings with a retry layer: 0 |  | pass |
| 17-reconnect | (tool only) | finding-unbounded | findings with a retry layer: 1 |  | pass |
| 18-poll-ignores-err | (tool only) | no-finding | findings with a retry layer: 0 |  | pass |
| 19-unresolved-host | client->mid | 9 | [9, 9] | 5xx-503 | exact |

Totals over measured count edges: exact 15, over 2, VIOLATION 0, MISS 0
