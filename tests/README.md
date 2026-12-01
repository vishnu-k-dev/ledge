# Ledge tests

In-process suites: real router (`api.NewRouter`) on `httptest`, real Postgres (`ledge_test`).
Every test wipes the DB first, so packages must not run in parallel against the same DB — hence `-p 1`.

```powershell
./scripts/go.ps1 test -race -count=1 -p 1 ./tests/...
```

- `integration/` — accounts, deposits/withdrawals/transfers, validation, idempotency, failpoint rollback, append-only, reconciliation, listing.
- `concurrency/` — same-key races, double spend, 100 concurrent withdrawals, opposite transfers (deadlock check).
- `testutil/` — setup/reset and HTTP helpers.

Tests skip when `LEDGE_TEST_DATABASE_URL` is unset (`scripts/go.ps1` sets it).
