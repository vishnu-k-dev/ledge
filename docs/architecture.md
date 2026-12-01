# Ledge architecture

Ledge is a modular monolith: one Go binary, one PostgreSQL database. PostgreSQL is the source of
truth for every guarantee. The Go code takes the locks and writes the rows; the schema refuses
anything that would break the books.

## Module layout

```
cmd/server/            main: config from env, open DB (runs migrations), HTTP server, graceful shutdown
internal/database/     pgxpool setup (DB_MAX_CONNS) + embedded migration runner (advisory-locked)
internal/ledger/       the engine: accounts, Execute (deposit/withdraw/transfer), idempotency,
                       history queries, reconciliation, Prometheus metrics, test failpoints
internal/api/          Gin router: envelope, X-Request-ID, validation, error-code → HTTP mapping
migrations/            001_init.sql (schema, constraints, triggers), embedded with go:embed
tests/                 integration + concurrency tests against a real Postgres
benchmarks/k6/         load scripts
```

Dependencies point one way: `api → ledger → database`. `ledger` knows nothing about HTTP.

## Request flow

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant A as api (Gin)
    participant L as ledger.Service
    participant P as PostgreSQL

    C->>A: POST /api/v1/transactions/transfer<br/>Idempotency-Key: k1
    A->>A: X-Request-ID, decode JSON (unknown fields rejected), require key
    A->>L: Execute(Move, "k1")
    L->>L: validate (amount range, UUIDs, SAME_ACCOUNT)
    L->>P: BEGIN (READ COMMITTED)
    L->>P: INSERT idempotency_keys (k1, sha256(move)) ON CONFLICT DO NOTHING
    alt key already committed
        P-->>L: 0 rows
        L->>P: SELECT request_hash, response_body
        L-->>A: same hash → stored txn, replayed=true / different hash → IDEMPOTENCY_KEY_REUSED
    else new key
        L->>P: SELECT ... FROM accounts WHERE id = ANY(ids) ORDER BY id FOR UPDATE
        L->>L: exists? ACTIVE? balance >= amount?
        L->>P: UPDATE accounts SET balance_paise = balance_paise + delta
        L->>P: INSERT transactions
        L->>P: INSERT ledger_entries (DEBIT, CREDIT)
        L->>P: UPDATE idempotency_keys SET response_body
        L->>P: COMMIT (deferred balance trigger runs here)
    end
    A-->>C: 201 {success, data} (+ Idempotent-Replayed: true)
```

## Accounting model

Every money movement is one `transactions` row plus exactly two `ledger_entries` rows of equal
amount: one DEBIT and one CREDIT. Amounts are `BIGINT` paise, so there is no floating point anywhere.

| Account | Kind | Type | Normal balance | DEBIT | CREDIT |
|---|---|---|---|---|---|
| Customer account | `CUSTOMER` | Liability (money Ledge owes the customer) | Credit | decreases | increases |
| External Clearing `00000000-0000-0000-0000-000000000001` | `SYSTEM` | Asset (money held outside the platform) | Debit | increases | decreases |

| Operation | DEBIT | CREDIT |
|---|---|---|
| Deposit X | Clearing X | Customer X |
| Withdrawal X | Customer X | Clearing X |
| Transfer X | Sender X | Receiver X |
| Account opened with initial balance X | Booked as a Deposit X in the same DB transaction | |

Because every transaction balances, the books always satisfy
**assets = liabilities**: the clearing account's ledger balance (debits − credits) equals the sum of
all customer balances (credits − debits).

### What the database enforces

| Rule | Mechanism |
|---|---|
| Every transaction balances | `DEFERRABLE INITIALLY DEFERRED` constraint trigger on `ledger_entries`: debits = credits per transaction at COMMIT |
| History is immutable | `BEFORE UPDATE OR DELETE` triggers on `ledger_entries` and `transactions` raise an error |
| No negative customer balance | `CHECK (kind = 'SYSTEM' OR balance_paise >= 0)` |
| Positive amounts | `CHECK (amount_paise > 0)` on transactions and entries |
| No self-transfer | `CHECK (from_account_id IS DISTINCT FROM to_account_id)` |
| INR only | `CHECK (currency = 'INR')` |

The application checks the same things first so it can return clean error codes. The constraints are
the backstop if a bug ever slips through.

## Concurrency: locking and isolation

- **Isolation:** `READ COMMITTED`. Correctness comes from explicit row locks, not from
  `SERIALIZABLE` retries.
- **Pessimistic row locks:** the customer rows touched by a movement are read with
  `SELECT ... FOR UPDATE` before the balance check. Two withdrawals on one account serialize on
  that row, so the second sees the first's debit and fails with `INSUFFICIENT_FUNDS` instead of
  overdrawing.
- **Lock ordering:** both ids of a transfer are sorted and locked in **ascending id order** with one
  `ORDER BY id FOR UPDATE` query. A→B and B→A transfers therefore always take locks in the same
  order and cannot deadlock.
- **Single UPDATE:** balances change via one `UPDATE ... FROM unnest(ids, deltas)`, inside the same
  transaction that holds the locks.
- **Connection pool:** `pgxpool`, size `DB_MAX_CONNS` (default 50). Postgres in compose allows 200
  connections so tests and tools still fit alongside the app.

### The clearing hot-row decision

Every deposit and withdrawal touches External Clearing. Locking and updating its `balance_paise`
would put every one of them in a single queue behind one row. So Ledge **never updates the clearing
row's stored balance**. Its balance is derived from the ledger when needed (reconciliation). Customer
rows are the only rows locked, so contention is per customer, and deposits to different customers run
in parallel.

The cost is that reading the clearing balance means aggregating its entries. That is fine for an
audit endpoint. If it ever becomes hot, a periodically checkpointed balance would fix it.

## Idempotency

Table `idempotency_keys (scope, key)` is the primary key; `scope` is the owner (`demo-user` until
auth exists). The key is written **in the same DB transaction** as the money movement:

1. `INSERT (scope, key, sha256(request)) ON CONFLICT DO NOTHING`.
2. Inserted → run the movement, store the response body, COMMIT. Key and effect land atomically:
   there is never a key without its effect, or an effect without its key.
3. Conflict on a committed key → load it. Same hash: return the stored transaction with
   `Idempotent-Replayed: true`. Different hash: `409 IDEMPOTENCY_KEY_REUSED`.

**Concurrent same key.** Request B's `INSERT` hits the uncommitted unique-index entry of request A
and **blocks** until A finishes:

- A commits → B's insert does nothing → B reads A's stored response and replays it.
- A rolls back (e.g. `INSUFFICIENT_FUNDS`, crash) → the key vanishes with it → B's insert succeeds
  and B runs the movement itself. That is why business failures are never "stored": a retry is
  evaluated again.

The request hash covers the movement type, accounts, amount and description, so the same key on a
different endpoint or with a different amount is rejected.

## Atomicity and rollback (failpoints)

A movement is a single DB transaction: lock → balance update → transaction row → entries →
idempotency row → COMMIT. Any error on the way returns before COMMIT, and the deferred
`tx.Rollback` discards everything, the idempotency key included.

Tests prove this with `ledger.Failpoint`, a hook called between steps:
`after_lock`, `after_balance_update`, `after_transaction_insert`, `after_entries_insert`.
Injecting an error at each point must leave balances, transactions, entries and keys unchanged,
and reconciliation still `OK`.

## Reconciliation

`GET /api/v1/ledger/reconciliation` is a read-only audit that recomputes everything from the ledger:

| Check | Finding |
|---|---|
| Customer `stored_balance` vs. credits − debits from entries | per-account `MATCH` / `MISMATCH` |
| Clearing: sum of customer stored balances vs. clearing ledger balance (debits − credits) | assets = liabilities |
| Global debits vs. credits | `total_debits_paise == total_credits_paise` |
| Transactions whose entries don't balance | `unbalanced_transactions` |
| Transactions with no entries | `transactions_without_entries` |
| Entries whose amount differs from their transaction's amount | `amount_mismatches` |
| Duplicate entries | `duplicate_entries` |

Any finding flips the top-level `status` to `MISMATCH`. Every k6 benchmark calls it in `teardown()`.

## Observability

- `X-Request-ID` on every response (generated, or echoed from the request).
- `GET /metrics`: Prometheus metrics, plus the Go runtime and process collectors:

  | Metric | What |
  |---|---|
  | `ledge_http_requests_total{method,route,status}` | HTTP requests |
  | `ledge_http_request_duration_seconds{method,route}` | HTTP latency histogram |
  | `ledge_transactions_total{type,result}` | Money movements by type and outcome |
  | `ledge_db_transaction_duration_seconds` | Time inside the DB transaction of a movement |
  | `ledge_idempotency_replays_total` | Requests answered from a stored idempotency key |
  | `ledge_reconciliation_mismatches` | Findings from the last reconciliation run |
  | `ledge_db_pool_*` | pgx pool: total/acquired/idle/max conns, acquire wait, empty acquires |

- `GET /debug/pprof/`: Go profiles.
- `GET /health`: pings the database; `503` when it is unreachable.

## Migrations

`database.Open` applies every embedded `migrations/*.sql` file once, in name order, each in its own
transaction, recorded in `schema_migrations`. A Postgres advisory lock means several app instances
can start at once safely. In Docker the app migrates on start, so `docker compose up --build` is the
whole setup.
