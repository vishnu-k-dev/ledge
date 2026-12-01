# Ledge API reference

Base URL: `http://localhost:8080/api/v1` (except `/health`, `/metrics`, `/debug/pprof/*`, which live at the root).
Amounts are integers in **paise** (₹1 = 100 paise). Currency is always `INR`.

Machine-readable spec: [`openapi.yaml`](openapi.yaml). Postman: [`ledge.postman_collection.json`](ledge.postman_collection.json).

## Conventions

**Envelope**

```json
{ "success": true,  "data": { ... } }
{ "success": false, "error": { "code": "INSUFFICIENT_FUNDS", "message": "..." } }
```

**Request IDs.** Every response carries `X-Request-ID`. Send your own and it is echoed back.

**Lists** return `{"items": [...], "limit": 50, "offset": 0}`. `limit` defaults to 50 (max 200), `offset` to 0.

**Validation.** `amount_paise` is an integer in `1..10000000000000`; `name` is 1–100 chars;
`status` is `ACTIVE` or `INACTIVE`; unknown JSON fields are rejected with `VALIDATION_ERROR`.

**Idempotency.** `Idempotency-Key` is required on the three `POST /transactions/*` endpoints.

| Situation | Result |
|---|---|
| Key missing | `400 IDEMPOTENCY_KEY_REQUIRED` |
| Same key, same payload | Original status and body replayed, header `Idempotent-Replayed: true`, no new effects |
| Same key, different payload | `409 IDEMPOTENCY_KEY_REUSED` |
| Same key sent concurrently | One request executes; the others wait, then replay its result |
| Original request failed with 4xx | Not stored: a retry with the same key is evaluated again |

### Error codes

| HTTP | Code | When |
|---|---|---|
| 400 | `VALIDATION_ERROR` | Bad JSON, unknown field, bad amount/name/status/query param |
| 400 | `IDEMPOTENCY_KEY_REQUIRED` | Missing `Idempotency-Key` |
| 400 | `SAME_ACCOUNT` | Transfer with `from_account_id == to_account_id` |
| 404 | `ACCOUNT_NOT_FOUND` | Unknown or malformed account id |
| 404 | `TRANSACTION_NOT_FOUND` | Unknown or malformed transaction id |
| 409 | `IDEMPOTENCY_KEY_REUSED` | Key reused with a different payload |
| 422 | `INSUFFICIENT_FUNDS` | Withdrawal/transfer larger than the balance |
| 422 | `ACCOUNT_INACTIVE` | Money movement on an `INACTIVE` account |
| 500 | `INTERNAL_ERROR` | Anything unexpected |

## Objects

**Account**

```json
{
  "id": "6f1c...", "name": "Alice", "currency": "INR", "balance_paise": 100000,
  "status": "ACTIVE", "created_at": "2026-12-01T10:00:00Z", "updated_at": "2026-12-01T10:00:00Z"
}
```

**Transaction** (`entries` present on create and `GET /transactions/:id`)

```json
{
  "id": "a3b9...", "reference": "TXN...", "type": "TRANSFER", "amount_paise": 2500,
  "status": "COMPLETED", "description": "rent",
  "from_account_id": "6f1c...", "to_account_id": "91de...",
  "created_at": "2026-12-01T10:05:00Z",
  "entries": [
    { "id": "...", "transaction_id": "a3b9...", "account_id": "6f1c...", "entry_type": "DEBIT",  "amount_paise": 2500, "created_at": "..." },
    { "id": "...", "transaction_id": "a3b9...", "account_id": "91de...", "entry_type": "CREDIT", "amount_paise": 2500, "created_at": "..." }
  ]
}
```

For a deposit only `to_account_id` is set (the customer); for a withdrawal only `from_account_id`.
The other side of the entry pair is the External Clearing account `00000000-0000-0000-0000-000000000001`.

## Accounts

### Create an account — `POST /accounts` → 201

```bash
curl -s -X POST localhost:8080/api/v1/accounts \
  -H 'Content-Type: application/json' \
  -d '{"name":"Alice","initial_balance_paise":100000}'
```

`initial_balance_paise` is optional. If present, it is booked as a `DEPOSIT` in the same database transaction.

### List accounts — `GET /accounts?status=&limit=&offset=` → 200

Customer accounts only, newest first.

```bash
curl -s 'localhost:8080/api/v1/accounts?status=ACTIVE&limit=20'
```

### Get an account — `GET /accounts/:id` → 200

```bash
curl -s localhost:8080/api/v1/accounts/$ALICE
```

### Get a balance — `GET /accounts/:id/balance` → 200

```bash
curl -s localhost:8080/api/v1/accounts/$ALICE/balance
# {"success":true,"data":{"account_id":"...","balance_paise":100000,"currency":"INR"}}
```

### Change status — `PATCH /accounts/:id/status` → 200

```bash
curl -s -X PATCH localhost:8080/api/v1/accounts/$ALICE/status \
  -H 'Content-Type: application/json' -d '{"status":"INACTIVE"}'
```

Inactive accounts reject deposits, withdrawals and transfers with `422 ACCOUNT_INACTIVE`.

### Account ledger — `GET /accounts/:id/ledger?limit=&offset=` → 200

The account's entries, newest first.

```bash
curl -s 'localhost:8080/api/v1/accounts/'$ALICE'/ledger?limit=10'
```

## Transactions

### Deposit — `POST /transactions/deposit` → 201

```bash
curl -s -X POST localhost:8080/api/v1/transactions/deposit \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: dep-001' \
  -d '{"account_id":"'$ALICE'","amount_paise":50000,"description":"salary"}'
```

Entries: DEBIT clearing, CREDIT customer.

### Withdraw — `POST /transactions/withdraw` → 201

```bash
curl -s -X POST localhost:8080/api/v1/transactions/withdraw \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: wd-001' \
  -d '{"account_id":"'$ALICE'","amount_paise":20000}'
```

Entries: DEBIT customer, CREDIT clearing. `422 INSUFFICIENT_FUNDS` if the balance is too low.

### Transfer — `POST /transactions/transfer` → 201

```bash
curl -s -X POST localhost:8080/api/v1/transactions/transfer \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: xfer-001' \
  -d '{"from_account_id":"'$ALICE'","to_account_id":"'$BOB'","amount_paise":2500,"description":"rent"}'
```

Entries: DEBIT sender, CREDIT receiver. Replaying the same command returns the same body with
`Idempotent-Replayed: true`:

```bash
curl -si -X POST localhost:8080/api/v1/transactions/transfer \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: xfer-001' \
  -d '{"from_account_id":"'$ALICE'","to_account_id":"'$BOB'","amount_paise":2500,"description":"rent"}' | grep -i replayed
```

### List transactions — `GET /transactions` → 200

| Param | Meaning |
|---|---|
| `account_id` | Transactions where the account is sender or receiver |
| `type` | `DEPOSIT`, `WITHDRAWAL` or `TRANSFER` |
| `from`, `to` | RFC 3339 time bounds on `created_at` |
| `sort` | `desc` (default) or `asc` |
| `limit`, `offset` | Paging |

```bash
curl -s "localhost:8080/api/v1/transactions?account_id=$ALICE&type=TRANSFER&from=2026-12-01T00:00:00Z&sort=asc"
```

### Get a transaction — `GET /transactions/:id` → 200

Includes `entries`.

```bash
curl -s localhost:8080/api/v1/transactions/$TXN
```

### Transaction ledger — `GET /transactions/:id/ledger` → 200

```bash
curl -s localhost:8080/api/v1/transactions/$TXN/ledger
# {"success":true,"data":{"items":[{...DEBIT...},{...CREDIT...}]}}
```

## Ledger

### Reconciliation — `GET /ledger/reconciliation` → 200

Read-only audit of the whole ledger.

```bash
curl -s localhost:8080/api/v1/ledger/reconciliation
```

```json
{
  "status": "OK",
  "checked_at": "2026-12-01T10:10:00Z",
  "total_debits_paise": 172500,
  "total_credits_paise": 172500,
  "accounts": [
    { "account_id": "...", "name": "Alice", "kind": "CUSTOMER",
      "stored_balance": 127500, "calculated_balance": 127500, "difference": 0, "status": "MATCH" }
  ],
  "unbalanced_transactions": [],
  "transactions_without_entries": [],
  "amount_mismatches": [],
  "duplicate_entries": []
}
```

For the SYSTEM clearing row, `stored_balance` is the sum of customer stored balances and
`calculated_balance` is its ledger-derived balance. Any non-empty list or any `MISMATCH` account
makes the top-level `status` `MISMATCH`.

## Operational

| Endpoint | Purpose |
|---|---|
| `GET /health` | `200 {"status":"ok"}`, or `503` if the database is unreachable |
| `GET /metrics` | Prometheus text format |
| `GET /debug/pprof/*` | Go pprof profiles |

```bash
curl -s localhost:8080/health
curl -s localhost:8080/metrics | head
```
