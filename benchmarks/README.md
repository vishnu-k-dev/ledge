# Ledge benchmarks (k6)

Load scripts live in [`k6/`](k6/). Every script creates its own accounts via the API in `setup()`,
runs the load, then in `teardown()` checks that the ledger still reconciles
(`GET /api/v1/ledger/reconciliation` → `status: OK`) and, where it applies, that money was conserved.

`422 INSUFFICIENT_FUNDS` is an expected outcome under contention, so the scripts treat `200/201/422`
as non-failures (`http.expectedStatuses`). Anything else counts toward `http_req_failed`.

| Script | Workload | Correctness check in teardown |
|---|---|---|
| `mixed.js` | 100 VUs, 60 s: 30% deposit, 20% withdraw, 35% transfer, 15% balance read over 200 accounts | reconciliation OK |
| `burst.js` | 500 VUs × 5 transfers at once, then 1,000 VUs × 5 transfers at once | pool total conserved, reconciliation OK |
| `deposits_withdrawals.js` | 50 VUs depositing + 50 VUs withdrawing on 5 hot accounts, 30 s | reconciliation OK, 422s are `INSUFFICIENT_FUNDS` |
| `transfers.js` | 100 VUs, 60 s, random transfers among 50 accounts (both directions → lock ordering) | pool total conserved, reconciliation OK |
| `idempotency_storm.js` | 200 VUs send the same `Idempotency-Key` + payload together, for 20 keys | balance == 20 × amount (one effect per key), reconciliation OK |

Knobs (env): `BASE_URL` (default `http://localhost:8080`), `VUS`, `DURATION`, `ACCOUNTS`, `KEYS`.

## Running

Start the stack first: `docker compose up --build -d`. Compose names its network `ledge_default`,
so k6 can reach the app at `http://app:8080`:

```powershell
docker run --rm -i --network ledge_default -v "${PWD}/benchmarks/k6:/scripts" -e BASE_URL=http://app:8080 grafana/k6 run /scripts/mixed.js
```

Or with make: `make bench SCRIPT=transfers`.

Reset between runs for comparable numbers: `docker compose down -v; docker compose up --build -d`.

## Results

Measured 2026-12-01 with `./scripts/bench.ps1` (fresh `docker compose down -v` stack, scenarios run back to back).
Raw k6 summaries: [`results/`](results/). Latencies in ms, from `http_req_duration` (includes setup/teardown requests).

| Script | VUs | Requests | RPS | p50 | p95 | p99 | Error rate | Reconciled |
|---|---|---|---|---|---|---|---|---|
| mixed | 100 | 249,122 | 4,034 | 22.4 | 41.1 | 55.5 | 0.00% | ✓ |
| burst (500 then 1,000 VUs, one script) | 500 / 1,000 | 7,701 | 233¹ | 271.5 | 302.0 | 332.2 | 0.00% | ✓ |
| deposits_withdrawals (5 hot accounts) | 100 | 54,214 | 1,716 | 39.2 | 131.2 | 234.5 | 0.00% | ✓ |
| transfers (both directions, 50 accounts) | 100 | 168,799 | 2,680 | 26.4 | 76.6 | 191.0 | 0.00% | ✓ |
| idempotency_storm (200 VUs × same key) | 200 | 4,003 | 1,394 | 13.4 | 31.3 | 48.6 | 0.00% | ✓ |

¹ Burst RPS is averaged over the whole script including the gap between waves; the latency columns are the meaningful figures.
Error rate counts only unexpected statuses — `422 INSUFFICIENT_FUNDS` under contention is an expected outcome.

Environment: Intel Core i5-11400H (6C/12T), 23.7 GB RAM, Windows 11, Docker Desktop (12 vCPU, 11.7 GB to the VM).
App and Postgres 16 in the same Docker VM, k6 in a third container on the compose network.
`DB_MAX_CONNS=50`, Postgres `max_connections=200`, `shared_buffers=256MB`, `synchronous_commit=on`.
App logs every request as JSON to stdout during the run.
