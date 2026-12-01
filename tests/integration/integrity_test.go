package integration

import (
	"context"
	"errors"
	"testing"

	"ledge/internal/ledger"
	tu "ledge/tests/testutil"
)

func TestLedgerIsAppendOnly(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	ctx := context.Background()
	for _, q := range []string{
		`UPDATE ledger_entries SET amount_paise = amount_paise + 1`,
		`DELETE FROM ledger_entries`,
		`UPDATE transactions SET amount_paise = amount_paise + 1`,
		`DELETE FROM transactions`,
	} {
		if _, err := e.Pool.Exec(ctx, q); err == nil {
			t.Errorf("%s succeeded, want append-only error", q)
		}
	}
	if n := e.Scalar(`SELECT count(*) FROM ledger_entries WHERE account_id = $1`, a.ID); n != 1 {
		t.Fatalf("entries %d", n)
	}
}

func TestDBRejectsUnbalancedTxnAndNegativeBalance(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 0)
	ctx := context.Background()

	tx, err := e.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO transactions (id, reference, type, amount_paise, to_account_id)
		VALUES ('11111111-1111-4111-8111-111111111111', 'TEST-UNBAL', 'DEPOSIT', 100, $1)`, a.ID)
	if err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO ledger_entries (id, transaction_id, account_id, entry_type, amount_paise)
			VALUES ('22222222-2222-4222-8222-222222222222', '11111111-1111-4111-8111-111111111111', $1, 'CREDIT', 100)`, a.ID)
	}
	if err == nil {
		err = tx.Commit(ctx)
	} else {
		_ = tx.Rollback(ctx)
	}
	if err == nil {
		t.Error("unbalanced txn committed")
	}

	if _, err := e.Pool.Exec(ctx, `UPDATE accounts SET balance_paise = -1 WHERE id = $1`, a.ID); err == nil {
		t.Error("negative customer balance accepted")
	}
}

func TestFailpointRollback(t *testing.T) {
	steps := []string{"after_lock", "after_balance_update", "after_transaction_insert", "after_entries_insert"}
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	b := e.CreateAccount("B", 10_000)
	t.Cleanup(func() { ledger.Failpoint = nil })

	ops := map[string]func(key string) *tu.Resp{
		"deposit": func(k string) *tu.Resp {
			return e.Do("POST", "/transactions/deposit", map[string]any{"account_id": a.ID, "amount_paise": 100}, "Idempotency-Key", k)
		},
		"withdraw": func(k string) *tu.Resp {
			return e.Do("POST", "/transactions/withdraw", map[string]any{"account_id": a.ID, "amount_paise": 100}, "Idempotency-Key", k)
		},
		"transfer": func(k string) *tu.Resp {
			return e.Do("POST", "/transactions/transfer", map[string]any{"from_account_id": a.ID, "to_account_id": b.ID, "amount_paise": 100}, "Idempotency-Key", k)
		},
	}
	for _, step := range steps {
		for name, op := range ops {
			t.Run(name+"/"+step, func(t *testing.T) {
				e.T = t
				hit := false
				ledger.Failpoint = func(s string) error {
					if s == step {
						hit = true
						return errors.New("injected failure at " + s)
					}
					return nil
				}
				balA, balB := e.Balance(a.ID), e.Balance(b.ID)
				txns, entries := e.Counts()
				keys := e.Scalar(`SELECT count(*) FROM idempotency_keys WHERE response_status IS NOT NULL`)
				key := tu.Key()

				op(key).WantErr(500, "INTERNAL_ERROR")
				ledger.Failpoint = nil
				if !hit {
					t.Errorf("failpoint %q never fired", step)
				}
				if e.Balance(a.ID) != balA || e.Balance(b.ID) != balB {
					t.Errorf("balances changed: A %d->%d B %d->%d", balA, e.Balance(a.ID), balB, e.Balance(b.ID))
				}
				if t2, e2 := e.Counts(); t2 != txns || e2 != entries {
					t.Errorf("partial state: txns %d->%d entries %d->%d", txns, t2, entries, e2)
				}
				if k2 := e.Scalar(`SELECT count(*) FROM idempotency_keys WHERE response_status IS NOT NULL`); k2 != keys {
					t.Errorf("a 500 was stored as an idempotent response")
				}
				// Inferred from CONTRACT (only success is stored): the key is usable after the failure.
				if r := op(key); r.Status != 201 {
					t.Errorf("retry with same key after 500: %d %s", r.Status, r.Body)
				}
			})
		}
	}
	e.T = t
	if r := e.Reconcile(); r.Status != "OK" {
		t.Errorf("reconciliation after failpoints: %+v", r)
	}
}

func TestReconciliation(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 50_000)
	b := e.CreateAccount("B", 20_000)
	c := e.CreateAccount("C", 0)
	e.Deposit(c.ID, 7_000).Data(201, nil)
	e.Withdraw(a.ID, 3_000).Data(201, nil)
	e.Transfer(a.ID, b.ID, 10_000).Data(201, nil)
	e.Transfer(b.ID, c.ID, 5_000).Data(201, nil)
	e.Withdraw(a.ID, 999_999).WantErr(422, "INSUFFICIENT_FUNDS")

	r := e.Reconcile()
	if r.Status != "OK" || r.TotalDebits != r.TotalCredits || r.TotalDebits == 0 {
		t.Fatalf("clean ledger report: %+v", r)
	}
	if len(r.UnbalancedTransactions)+len(r.TransactionsWithoutEntries)+len(r.AmountMismatches)+len(r.DuplicateEntries) != 0 {
		t.Fatalf("anomalies on clean ledger: %+v", r)
	}
	seen := map[string]tu.ReconAccount{}
	for _, ra := range r.Accounts {
		seen[ra.AccountID] = ra
		if ra.Status != "MATCH" || ra.Difference != 0 || ra.StoredBalance != ra.CalculatedBalance {
			t.Errorf("clean account not MATCH: %+v", ra)
		}
	}
	if seen[a.ID].StoredBalance != 37_000 || seen[b.ID].StoredBalance != 25_000 || seen[c.ID].StoredBalance != 12_000 {
		t.Errorf("stored balances %+v", seen)
	}
	// Clearing invariant: ledger balance == sum of customer balances.
	if cl, ok := seen[tu.ClearingID]; !ok || cl.Kind != "SYSTEM" || cl.CalculatedBalance != 74_000 {
		t.Errorf("clearing row %+v (present=%v), want SYSTEM calculated 74000", cl, ok)
	}

	// Tamper one balance directly.
	ctx := context.Background()
	if _, err := e.Pool.Exec(ctx, `UPDATE accounts SET balance_paise = balance_paise + 1 WHERE id = $1`, b.ID); err != nil {
		t.Fatal(err)
	}
	txns, entries := e.Counts()
	for i := 0; i < 2; i++ { // twice: reconciliation must not "fix" anything
		r = e.Reconcile()
		if r.Status != "MISMATCH" {
			t.Fatalf("tampered report status %s", r.Status)
		}
		for _, ra := range r.Accounts {
			switch ra.AccountID {
			case b.ID:
				if ra.Status != "MISMATCH" || ra.StoredBalance != 25_001 || ra.CalculatedBalance != 25_000 || (ra.Difference != 1 && ra.Difference != -1) {
					t.Errorf("tampered account: %+v", ra)
				}
			case a.ID, c.ID:
				if ra.Status != "MATCH" {
					t.Errorf("untouched account flagged: %+v", ra)
				}
			}
		}
	}
	if e.Balance(b.ID) != 25_001 {
		t.Errorf("reconciliation modified the tampered balance: %d", e.Balance(b.ID))
	}
	if t2, e2 := e.Counts(); t2 != txns || e2 != entries {
		t.Errorf("reconciliation wrote rows: txns %d->%d entries %d->%d", txns, t2, entries, e2)
	}
}

func TestHealth(t *testing.T) {
	e := tu.Setup(t)
	res, err := e.HTTP.Get(e.URL[:len(e.URL)-len("/api/v1")] + "/health")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("X-Request-ID") == "" {
		t.Fatalf("health %d, X-Request-ID %q", res.StatusCode, res.Header.Get("X-Request-ID"))
	}
	r := e.Do("GET", "/accounts", nil, "X-Request-ID", "req-123")
	if r.Header.Get("X-Request-ID") != "req-123" {
		t.Errorf("X-Request-ID not echoed: %q", r.Header.Get("X-Request-ID"))
	}
}
