# Ledge — build contract (lead-owned, read-only for other sessions)

Ledge = FinCore PRD renamed. Go module: `ledge`. Go 1.25 via Docker (Go is NOT installed on Windows).

## File ownership (shared folder, no worktrees — touch ONLY your files)

| Owner | Files |
|---|---|
| Lead | `go.mod`, `go.sum`, `cmd/`, `internal/`, `migrations/`, `CONTRACT.md`, `scripts/` |
| Tests session | `tests/` |
| Infra/docs session | `Dockerfile`, `docker-compose.yml`, `.dockerignore`, `Makefile`, `README.md`, `docs/`, `benchmarks/` |

Need a change outside your files (new dep, API tweak)? Message the lead; don't edit.

## Running Go

```powershell
./scripts/go.ps1 test -race ./...      # any go subcommand; runs golang:1.25 in Docker on network ledge-net
```

Dev Postgres: container `ledge-db` on docker network `ledge-net` (host port 5434), user/pass/db `ledge`.
- App DB:  `postgres://ledge:ledge@ledge-db:5432/ledge?sslmode=disable`
- Test DB: `postgres://ledge:ledge@ledge-db:5432/ledge_test?sslmode=disable` (env `LEDGE_TEST_DATABASE_URL`, set by scripts/go.ps1)

## Go API (for in-process tests)

```go
import (
    "ledge/internal/database" // database.Open(ctx, url) (*pgxpool.Pool, error) — connects AND runs migrations
    "ledge/internal/ledger"   // ledger.New(pool) *ledger.Service ; ledger.ClearingAccountID
    "ledge/internal/api"      // api.NewRouter(svc *ledger.Service) http.Handler
)
// Failpoint for rollback tests (set serially, reset to nil after):
// ledger.Failpoint = func(step string) error
// steps, in order: "after_lock", "after_balance_update", "after_transaction_insert", "after_entries_insert"
```

Env: `DATABASE_URL`, `PORT` (default 8080), `DB_MAX_CONNS` (default 50).

## Accounting model

- Customer accounts are **liabilities** (credit-normal): CREDIT increases balance, DEBIT decreases.
- External Clearing (`00000000-0000-0000-0000-000000000001`, kind SYSTEM) is an **asset** (debit-normal).
- Deposit X: DEBIT clearing X, CREDIT customer X. Withdrawal X: DEBIT customer X, CREDIT clearing X.
- Transfer X: DEBIT sender X, CREDIT receiver X.
- Initial balance on account creation = a DEPOSIT transaction in the same DB tx.
- Clearing row's `balance_paise` is NOT maintained (avoids a global hot-row lock); its balance is ledger-derived.
  Invariant: clearing ledger balance == sum of customer balances.
- Isolation: READ COMMITTED + `SELECT ... FOR UPDATE` on customer rows, locked in ascending id order.
- DB enforces: append-only `ledger_entries`/`transactions` (triggers), balanced txns at commit (deferred trigger),
  customer balance >= 0 (CHECK), amounts > 0.

## HTTP API — base `/api/v1` (except `/health`, `/metrics`, `/debug/pprof/*` at root)

Envelope: success `{"success":true,"data":<obj>}`; error `{"success":false,"error":{"code":"...","message":"..."}}`.
Every response carries `X-Request-ID` (echoed if sent).

### Objects
- Account: `{id, name, currency:"INR", balance_paise, status:"ACTIVE"|"INACTIVE", created_at, updated_at}`
- Transaction: `{id, reference, type:"DEPOSIT"|"WITHDRAWAL"|"TRANSFER", amount_paise, status:"COMPLETED", description, from_account_id|null, to_account_id|null, created_at, entries?:[Entry]}`
  - deposit: to_account_id=customer; withdrawal: from_account_id=customer; transfer: both.
- Entry: `{id, transaction_id, account_id, entry_type:"DEBIT"|"CREDIT", amount_paise, created_at}`
- List payload: `{items:[...], limit, offset}` (limit default 50, max 200; offset default 0)

### Endpoints
| Method | Path | Body / query | Success |
|---|---|---|---|
| POST | /accounts | `{name, initial_balance_paise?}` | 201 Account |
| GET | /accounts | `?status=&limit=&offset=` (customers only, newest first) | 200 list |
| GET | /accounts/:id | | 200 Account |
| GET | /accounts/:id/balance | | 200 `{account_id, balance_paise, currency}` |
| PATCH | /accounts/:id/status | `{status}` | 200 Account |
| GET | /accounts/:id/ledger | `?limit=&offset=` | 200 list of Entry (newest first) |
| POST | /transactions/deposit | `{account_id, amount_paise, description?}` + header `Idempotency-Key` | 201 Transaction (with entries) |
| POST | /transactions/withdraw | `{account_id, amount_paise, description?}` + `Idempotency-Key` | 201 Transaction (with entries) |
| POST | /transactions/transfer | `{from_account_id, to_account_id, amount_paise, description?}` + `Idempotency-Key` | 201 Transaction (with entries) |
| GET | /transactions | `?account_id=&type=&from=&to=` (RFC3339) `&sort=desc\|asc&limit=&offset=` | 200 list |
| GET | /transactions/:id | | 200 Transaction (with entries) |
| GET | /transactions/:id/ledger | | 200 `{items:[Entry]}` |
| GET | /ledger/reconciliation | | 200 Report |
| GET | /health | | 200 `{status:"ok"}` / 503 if DB down |
| GET | /metrics | | Prometheus text |

Reconciliation Report (read-only):
```json
{"status":"OK"|"MISMATCH","checked_at":"...","total_debits_paise":0,"total_credits_paise":0,
 "accounts":[{"account_id","name","kind","stored_balance","calculated_balance","difference","status":"MATCH"|"MISMATCH"}],
 "unbalanced_transactions":["txn-id"],"transactions_without_entries":["txn-id"],
 "amount_mismatches":["txn-id"],"duplicate_entries":["entry-id"]}
```
(SYSTEM clearing row: stored_balance = sum of customer stored balances; calculated = ledger-derived.)

### Idempotency
- `Idempotency-Key` header REQUIRED on the 3 POST /transactions/* endpoints (400 `IDEMPOTENCY_KEY_REQUIRED`).
- Same key + same payload → original status/body replayed, header `Idempotent-Replayed: true`, no new effects.
- Same key + different payload → 409 `IDEMPOTENCY_KEY_REUSED`.
- Concurrent same key → one executes, the other waits and replays.
- Business failures (4xx) are not stored; a retry re-evaluates.

### Error codes
| HTTP | code |
|---|---|
| 400 | `VALIDATION_ERROR`, `IDEMPOTENCY_KEY_REQUIRED`, `SAME_ACCOUNT` |
| 404 | `ACCOUNT_NOT_FOUND`, `TRANSACTION_NOT_FOUND` (also for malformed UUIDs in path) |
| 409 | `IDEMPOTENCY_KEY_REUSED` |
| 422 | `INSUFFICIENT_FUNDS`, `ACCOUNT_INACTIVE` |
| 500 | `INTERNAL_ERROR` |

Validation: amount_paise integer 1..10_000_000_000_000; name 1–100 chars; status ACTIVE|INACTIVE; unknown JSON fields rejected.
