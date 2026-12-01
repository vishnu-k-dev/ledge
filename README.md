# Ledge

[![CI](https://github.com/vishnu-k-dev/ledge/actions/workflows/ci.yml/badge.svg)](https://github.com/vishnu-k-dev/ledge/actions/workflows/ci.yml)

**Go-powered financial transaction engine implementing double-entry bookkeeping, atomic transfers,
idempotent APIs, concurrency-safe balance management and ledger reconciliation on PostgreSQL.**

Go 1.25 · PostgreSQL 16 · Gin · pgx/v5 · Docker · k6

Every rupee that moves is two ledger entries that must balance, written in one database
transaction, behind row locks taken in a fixed order, and keyed so that a retry can never charge
twice. PostgreSQL enforces the rules too, so a bug in the Go code can't corrupt the books.

## Guarantees

| Guarantee | How |
|---|---|
| **Double-entry** | Every transaction is exactly one DEBIT + one CREDIT of equal amount. A deferred constraint trigger rejects any COMMIT whose entries don't balance. |
| **Atomicity** | Lock, balance update, transaction row, entries and idempotency key all go in one DB transaction. Failpoint tests inject errors between each step and check that nothing leaks. |
| **No overdrafts under concurrency** | `SELECT … FOR UPDATE` on customer rows before checking funds, plus `CHECK (balance_paise >= 0)` as a backstop. |
| **No deadlocks** | Rows are locked in ascending id order, so A→B and B→A transfers queue instead of deadlocking. |
| **Exactly-once effects** | `Idempotency-Key` is stored in the same transaction as the movement. A replay returns the original response; concurrent duplicates wait and replay; a reused key with a different payload gets `409`. |
| **Immutable history** | Triggers reject UPDATE/DELETE on `transactions` and `ledger_entries`. |
| **Provable books** | `GET /api/v1/ledger/reconciliation` recomputes every balance from the ledger and checks that assets equal liabilities. |
| **No float money** | All amounts are `BIGINT` paise. |

## Quickstart

```bash
docker compose up --build
```

That starts PostgreSQL 16 and the app. Migrations run on boot, and the API is on `http://localhost:8080`.

Open **http://localhost:8080/** for the console: an overview with total balance and recent activity,
accounts with per-account history and ledger entries, filterable transactions with a DEBIT/CREDIT drawer,
deposit/withdraw/transfer forms, and a live reconciliation view. Every money form sends one `Idempotency-Key`
per intended operation, so double clicks and retries after a timeout can't move money twice.
It's three embedded files in [internal/api/ui/](internal/api/ui/) (vanilla JS, hash routing): no build step, no dependencies.
There's no authentication yet; everything runs as a fixed demo workspace.

```bash
# Open two accounts (Alice starts with ₹1,000.00)
ALICE=$(curl -s -X POST localhost:8080/api/v1/accounts -H 'Content-Type: application/json' \
  -d '{"name":"Alice","initial_balance_paise":100000}' | jq -r .data.id)
BOB=$(curl -s -X POST localhost:8080/api/v1/accounts -H 'Content-Type: application/json' \
  -d '{"name":"Bob"}' | jq -r .data.id)

# Deposit ₹500
curl -s -X POST localhost:8080/api/v1/transactions/deposit \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: dep-1' \
  -d '{"account_id":"'$ALICE'","amount_paise":50000}'

# Transfer ₹250 Alice → Bob (run it twice: the second call is a replay, not a second transfer)
curl -si -X POST localhost:8080/api/v1/transactions/transfer \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: xfer-1' \
  -d '{"from_account_id":"'$ALICE'","to_account_id":"'$BOB'","amount_paise":25000}'

# Check the books
curl -s localhost:8080/api/v1/ledger/reconciliation | jq .data.status   # "OK"
```

## Accounting model

Customer accounts are **liabilities** (credit-normal). The built-in **External Clearing** account is
an **asset** (debit-normal) and stands for money outside the platform.

| Operation | DEBIT | CREDIT |
|---|---|---|
| Deposit | External Clearing | Customer |
| Withdrawal | Customer | External Clearing |
| Transfer | Sender | Receiver |

Clearing's stored balance is deliberately not updated on every movement: that would make one hot row
serialize every deposit and withdrawal. Its balance is derived from the ledger instead. See
[architecture](docs/architecture.md#the-clearing-hot-row-decision).

## API

| Method | Path |
|---|---|
| POST / GET | `/api/v1/accounts` |
| GET | `/api/v1/accounts/:id`, `/:id/balance`, `/:id/ledger` |
| PATCH | `/api/v1/accounts/:id/status` |
| POST | `/api/v1/transactions/deposit`, `/withdraw`, `/transfer` (require `Idempotency-Key`) |
| GET | `/api/v1/transactions`, `/api/v1/transactions/:id`, `/:id/ledger` |
| GET | `/api/v1/ledger/reconciliation` |
| GET | `/health`, `/metrics`, `/debug/pprof/*` |

Full reference with curl examples: [docs/api.md](docs/api.md). Also available as
[OpenAPI 3.1](docs/openapi.yaml) and a [Postman collection](docs/ledge.postman_collection.json).

## Testing

Go runs inside the `golang:1.25` container, so you don't need Go installed locally. The tests need
the dev Postgres container `ledge-db` on the Docker network `ledge-net`.

```bash
make test     # go test ./...
make race     # go test -race ./...
make lint     # go vet ./...
```

On Windows without make: `./scripts/go.ps1 test -race ./...`

The suite covers concurrent withdrawals racing for the same balance, opposite-direction transfers
(the deadlock check), concurrent duplicate idempotency keys, rollback at every failpoint, DB-level
rejection of unbalanced or mutated entries, and reconciliation after every scenario.

## Benchmarks

k6 scripts in [`benchmarks/`](benchmarks/README.md): a 100-VU mixed workload, 500 and 1,000
concurrent request bursts, deposit/withdrawal contention on hot accounts, transfers across an account
pool, and a duplicate-idempotency-key storm. Each run ends by checking that money was conserved and
that the ledger reconciles.

```bash
make up
make bench SCRIPT=mixed
```

**Measured** on a laptop (i5-11400H, app + Postgres 16 + k6 all in Docker Desktop, `synchronous_commit=on`):

| Workload | RPS | p50 | p95 | p99 | Errors |
|---|---|---|---|---|---|
| 100 VUs mixed (deposit/withdraw/transfer/read) | 4,034 | 22 ms | 41 ms | 56 ms | 0% |
| 100 VUs transfers, both directions | 2,680 | 26 ms | 77 ms | 191 ms | 0% |
| 1,000-VU burst | — | 272 ms | 302 ms | 332 ms | 0% |

The ledger reconciled after every run. Full table, environment and raw summaries:
[benchmarks/README.md](benchmarks/README.md#results). Reproduce with `./scripts/bench.ps1`.

## Docs

- [Architecture](docs/architecture.md): module layout, request flow, locking and lock ordering, idempotency, failpoints, reconciliation
- [API reference](docs/api.md)
- [OpenAPI spec](docs/openapi.yaml)
- [Postman collection](docs/ledge.postman_collection.json)

## Configuration

| Env | Default | |
|---|---|---|
| `DATABASE_URL` | (required) | PostgreSQL connection string |
| `PORT` | `8080` | HTTP port |
| `DB_MAX_CONNS` | `50` | pgx pool size |

## Roadmap

- **v2: Budgets.** Per-account spending limits and categories, checked inside the same locked transaction.
- **v3: AI copilot.** Natural-language questions over the ledger ("where did my money go last month?") and anomaly explanations, read-only.
- **v4: Scaling.** Read replicas for history and reconciliation, partitioned `ledger_entries`, checkpointed clearing balances, and sharding customers by id.
