package integration

import (
	"bytes"
	"testing"

	tu "ledge/tests/testutil"
)

func TestIdempotencyKeyRequired(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	b := e.CreateAccount("B", 0)
	e.Do("POST", "/transactions/deposit", map[string]any{"account_id": a.ID, "amount_paise": 1}).WantErr(400, "IDEMPOTENCY_KEY_REQUIRED")
	e.Do("POST", "/transactions/withdraw", map[string]any{"account_id": a.ID, "amount_paise": 1}).WantErr(400, "IDEMPOTENCY_KEY_REQUIRED")
	e.Do("POST", "/transactions/transfer", map[string]any{"from_account_id": a.ID, "to_account_id": b.ID, "amount_paise": 1}).WantErr(400, "IDEMPOTENCY_KEY_REQUIRED")
	if e.Balance(a.ID) != 10_000 || e.Balance(b.ID) != 0 {
		t.Fatal("balances changed")
	}
}

func TestIdempotentReplay(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	b := e.CreateAccount("B", 0)
	txns, entries := e.Counts()
	key := tu.Key()
	body := map[string]any{"from_account_id": a.ID, "to_account_id": b.ID, "amount_paise": 1_000}

	r1 := e.Do("POST", "/transactions/transfer", body, "Idempotency-Key", key)
	r2 := e.Do("POST", "/transactions/transfer", body, "Idempotency-Key", key)
	var tx1, tx2 tu.Transaction
	r1.Data(201, &tx1)
	r2.Data(201, &tx2)
	if tx1.ID != tx2.ID {
		t.Fatalf("replay returned a different txn: %s vs %s", tx1.ID, tx2.ID)
	}
	if r1.Header.Get("Idempotent-Replayed") == "true" {
		t.Error("first request marked as replayed")
	}
	if r2.Header.Get("Idempotent-Replayed") != "true" {
		t.Errorf("replay header = %q", r2.Header.Get("Idempotent-Replayed"))
	}
	if !bytes.Equal(r1.Body, r2.Body) {
		t.Errorf("replay body differs:\n%s\n%s", r1.Body, r2.Body)
	}
	if t2, e2 := e.Counts(); t2 != txns+1 || e2 != entries+2 {
		t.Fatalf("txns %d->%d entries %d->%d, want +1/+2", txns, t2, entries, e2)
	}
	if e.Balance(a.ID) != 9_000 || e.Balance(b.ID) != 1_000 {
		t.Fatalf("balances %d %d", e.Balance(a.ID), e.Balance(b.ID))
	}
}

func TestIdempotencyKeyReusedWithDifferentPayload(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	key := tu.Key()
	e.Do("POST", "/transactions/deposit", map[string]any{"account_id": a.ID, "amount_paise": 100}, "Idempotency-Key", key).Data(201, nil)
	e.Do("POST", "/transactions/deposit", map[string]any{"account_id": a.ID, "amount_paise": 200}, "Idempotency-Key", key).WantErr(409, "IDEMPOTENCY_KEY_REUSED")
	if e.Balance(a.ID) != 10_100 {
		t.Fatalf("balance %d", e.Balance(a.ID))
	}
}

// CONTRACT: "Business failures (4xx) are not stored; a retry re-evaluates."
func TestIdempotencyBusinessFailureNotStored(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 1_000)
	key := tu.Key()
	body := map[string]any{"account_id": a.ID, "amount_paise": 5_000}
	e.Do("POST", "/transactions/withdraw", body, "Idempotency-Key", key).WantErr(422, "INSUFFICIENT_FUNDS")
	e.Deposit(a.ID, 10_000).Data(201, nil)
	r := e.Do("POST", "/transactions/withdraw", body, "Idempotency-Key", key)
	r.Data(201, nil)
	if r.Header.Get("Idempotent-Replayed") == "true" {
		t.Error("retry after 422 was replayed instead of re-evaluated")
	}
	if e.Balance(a.ID) != 6_000 {
		t.Fatalf("balance %d", e.Balance(a.ID))
	}
}
