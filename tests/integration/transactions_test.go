package integration

import (
	"net/url"
	"testing"
	"time"

	tu "ledge/tests/testutil"
)

// wantEntries checks a txn has exactly the given (account -> DEBIT/CREDIT) entries for amt.
func wantEntries(t *testing.T, tx tu.Transaction, amt int64, want map[string]string) {
	t.Helper()
	if len(tx.Entries) != 2 {
		t.Fatalf("want 2 entries, got %+v", tx.Entries)
	}
	for _, en := range tx.Entries {
		if en.TransactionID != tx.ID || en.AmountPaise != amt || want[en.AccountID] != en.EntryType {
			t.Errorf("bad entry %+v, want %v amount %d", en, want, amt)
		}
		delete(want, en.AccountID)
	}
	if len(want) != 0 {
		t.Errorf("missing entries for %v", want)
	}
}

func ptr(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestDeposit(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 0)
	var tx tu.Transaction
	e.Do("POST", "/transactions/deposit", map[string]any{"account_id": a.ID, "amount_paise": 5_000, "description": "salary"},
		"Idempotency-Key", tu.Key()).Data(201, &tx)
	if tx.Type != "DEPOSIT" || tx.AmountPaise != 5_000 || tx.Status != "COMPLETED" || tx.Description != "salary" ||
		tx.FromAccountID != nil || ptr(tx.ToAccountID) != a.ID || tx.Reference == "" {
		t.Fatalf("bad txn %+v (from %s to %s)", tx, ptr(tx.FromAccountID), ptr(tx.ToAccountID))
	}
	wantEntries(t, tx, 5_000, map[string]string{tu.ClearingID: "DEBIT", a.ID: "CREDIT"})
	if b := e.Balance(a.ID); b != 5_000 {
		t.Fatalf("balance %d", b)
	}
}

func TestWithdraw(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	var tx tu.Transaction
	e.Withdraw(a.ID, 3_000).Data(201, &tx)
	if tx.Type != "WITHDRAWAL" || tx.AmountPaise != 3_000 || ptr(tx.FromAccountID) != a.ID || tx.ToAccountID != nil {
		t.Fatalf("bad txn %+v", tx)
	}
	wantEntries(t, tx, 3_000, map[string]string{a.ID: "DEBIT", tu.ClearingID: "CREDIT"})
	if b := e.Balance(a.ID); b != 7_000 {
		t.Fatalf("balance %d", b)
	}
	// Exact drain to zero is allowed.
	e.Withdraw(a.ID, 7_000).Data(201, nil)
	if b := e.Balance(a.ID); b != 0 {
		t.Fatalf("balance %d", b)
	}
}

func TestTransfer(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	b := e.CreateAccount("B", 0)
	var tx tu.Transaction
	e.Transfer(a.ID, b.ID, 4_000).Data(201, &tx)
	if tx.Type != "TRANSFER" || ptr(tx.FromAccountID) != a.ID || ptr(tx.ToAccountID) != b.ID {
		t.Fatalf("bad txn %+v", tx)
	}
	wantEntries(t, tx, 4_000, map[string]string{a.ID: "DEBIT", b.ID: "CREDIT"})
	if e.Balance(a.ID) != 6_000 || e.Balance(b.ID) != 4_000 {
		t.Fatalf("balances %d %d", e.Balance(a.ID), e.Balance(b.ID))
	}
}

func TestInsufficientFunds(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	b := e.CreateAccount("B", 0)
	txns, entries := e.Counts()
	e.Withdraw(a.ID, 10_001).WantErr(422, "INSUFFICIENT_FUNDS")
	e.Transfer(a.ID, b.ID, 10_001).WantErr(422, "INSUFFICIENT_FUNDS")
	e.Withdraw(b.ID, 1).WantErr(422, "INSUFFICIENT_FUNDS")
	if e.Balance(a.ID) != 10_000 || e.Balance(b.ID) != 0 {
		t.Fatal("balances changed")
	}
	if t2, e2 := e.Counts(); t2 != txns || e2 != entries {
		t.Fatalf("rows written on failure: txns %d->%d entries %d->%d", txns, t2, entries, e2)
	}
}

func TestAmountValidation(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	b := e.CreateAccount("B", 0)
	bad := map[string]any{
		"zero":       0,
		"negative":   -100,
		"over max":   10_000_000_000_001,
		"overflow":   1e20,
		"fractional": 1.5,
		"string":     "100",
		"null":       nil,
	}
	for name, amt := range bad {
		t.Run(name, func(t *testing.T) {
			e.T = t
			e.Do("POST", "/transactions/deposit", map[string]any{"account_id": a.ID, "amount_paise": amt}, "Idempotency-Key", tu.Key()).WantErr(400, "VALIDATION_ERROR")
			e.Do("POST", "/transactions/withdraw", map[string]any{"account_id": a.ID, "amount_paise": amt}, "Idempotency-Key", tu.Key()).WantErr(400, "VALIDATION_ERROR")
			e.Do("POST", "/transactions/transfer", map[string]any{"from_account_id": a.ID, "to_account_id": b.ID, "amount_paise": amt}, "Idempotency-Key", tu.Key()).WantErr(400, "VALIDATION_ERROR")
		})
	}
	e.T = t
	e.Do("POST", "/transactions/deposit", map[string]any{"account_id": a.ID, "amount_paise": 1, "extra": true}, "Idempotency-Key", tu.Key()).WantErr(400, "VALIDATION_ERROR")
	if e.Balance(a.ID) != 10_000 || e.Balance(b.ID) != 0 {
		t.Fatal("balances changed by invalid requests")
	}
	// Upper bound is inclusive.
	e.Deposit(b.ID, 10_000_000_000_000).Data(201, nil)
	if e.Balance(b.ID) != 10_000_000_000_000 {
		t.Fatalf("max deposit balance %d", e.Balance(b.ID))
	}
}

func TestInactiveAccountRejected(t *testing.T) {
	e := tu.Setup(t)
	act := e.CreateAccount("Active", 10_000)
	in := e.CreateAccount("Inactive", 10_000)
	e.SetStatus(in.ID, "INACTIVE")
	txns, _ := e.Counts()

	e.Deposit(in.ID, 100).WantErr(422, "ACCOUNT_INACTIVE")
	e.Withdraw(in.ID, 100).WantErr(422, "ACCOUNT_INACTIVE")
	e.Transfer(in.ID, act.ID, 100).WantErr(422, "ACCOUNT_INACTIVE")
	e.Transfer(act.ID, in.ID, 100).WantErr(422, "ACCOUNT_INACTIVE")

	if e.Balance(act.ID) != 10_000 || e.Balance(in.ID) != 10_000 {
		t.Fatal("balances changed")
	}
	if t2, _ := e.Counts(); t2 != txns {
		t.Fatalf("txns %d -> %d", txns, t2)
	}
	// Reactivated account works again.
	e.SetStatus(in.ID, "ACTIVE")
	e.Deposit(in.ID, 100).Data(201, nil)
}

func TestSameAccountTransfer(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	e.Transfer(a.ID, a.ID, 100).WantErr(400, "SAME_ACCOUNT")
	if e.Balance(a.ID) != 10_000 {
		t.Fatal("balance changed")
	}
}

func TestTransferToMissingAccountRollsBack(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	missing := "7b0c3f6e-0000-4000-8000-000000000000"
	txns, entries := e.Counts()

	e.Transfer(a.ID, missing, 100).WantErr(404, "ACCOUNT_NOT_FOUND")
	e.Transfer(missing, a.ID, 100).WantErr(404, "ACCOUNT_NOT_FOUND")
	e.Deposit(missing, 100).WantErr(404, "ACCOUNT_NOT_FOUND")
	e.Withdraw(missing, 100).WantErr(404, "ACCOUNT_NOT_FOUND")

	if e.Balance(a.ID) != 10_000 {
		t.Fatalf("sender balance %d", e.Balance(a.ID))
	}
	if t2, e2 := e.Counts(); t2 != txns || e2 != entries {
		t.Fatalf("partial state: txns %d->%d entries %d->%d", txns, t2, entries, e2)
	}
}

func TestGetTransaction(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 10_000)
	b := e.CreateAccount("B", 0)
	var created, got tu.Transaction
	e.Transfer(a.ID, b.ID, 2_500).Data(201, &created)

	e.Do("GET", "/transactions/"+created.ID, nil).Data(200, &got)
	if got.ID != created.ID || got.Reference != created.Reference || got.AmountPaise != 2_500 {
		t.Fatalf("got %+v", got)
	}
	wantEntries(t, got, 2_500, map[string]string{a.ID: "DEBIT", b.ID: "CREDIT"})

	var led struct {
		Items []tu.Entry `json:"items"`
	}
	e.Do("GET", "/transactions/"+created.ID+"/ledger", nil).Data(200, &led)
	if len(led.Items) != 2 {
		t.Fatalf("txn ledger %+v", led.Items)
	}

	e.Do("GET", "/transactions/7b0c3f6e-0000-4000-8000-000000000000", nil).WantErr(404, "TRANSACTION_NOT_FOUND")
	e.Do("GET", "/transactions/garbage", nil).WantErr(404, "TRANSACTION_NOT_FOUND")
	e.Do("GET", "/transactions/garbage/ledger", nil).WantErr(404, "TRANSACTION_NOT_FOUND")
}

func ids(l tu.List[tu.Transaction]) []string {
	out := make([]string, len(l.Items))
	for i, x := range l.Items {
		out[i] = x.ID
	}
	return out
}

func mid(a, b time.Time) string {
	return url.QueryEscape(a.Add(b.Sub(a) / 2).UTC().Format(time.RFC3339Nano))
}

func TestListTransactions(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 0)
	b := e.CreateAccount("B", 0)
	var t1, t2, t3, t4 tu.Transaction
	e.Deposit(a.ID, 10_000).Data(201, &t1)
	e.Withdraw(a.ID, 1_000).Data(201, &t2)
	e.Transfer(a.ID, b.ID, 2_000).Data(201, &t3)
	e.Deposit(b.ID, 500).Data(201, &t4)
	all := []string{t4.ID, t3.ID, t2.ID, t1.ID} // desc

	var l tu.List[tu.Transaction]
	check := func(q string, want ...string) {
		t.Helper()
		e.Do("GET", "/transactions"+q, nil).Data(200, &l)
		got := ids(l)
		if len(got) != len(want) {
			t.Errorf("%s: got %v, want %v", q, got, want)
			return
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: got %v, want %v", q, got, want)
				return
			}
		}
	}

	check("", all...)
	check("?sort=desc", all...)
	check("?sort=asc", t1.ID, t2.ID, t3.ID, t4.ID)
	check("?account_id="+b.ID, t4.ID, t3.ID)
	check("?account_id="+a.ID, t3.ID, t2.ID, t1.ID)
	check("?type=DEPOSIT", t4.ID, t1.ID)
	check("?type=WITHDRAWAL", t2.ID)
	check("?type=TRANSFER&account_id="+b.ID, t3.ID)
	check("?limit=2", t4.ID, t3.ID)
	check("?limit=2&offset=2", t2.ID, t1.ID)
	check("?limit=2&offset=4")
	check("?sort=asc&limit=1&offset=1", t2.ID)
	check("?from="+mid(t1.CreatedAt, t2.CreatedAt), t4.ID, t3.ID, t2.ID)
	check("?to="+mid(t2.CreatedAt, t3.CreatedAt), t2.ID, t1.ID)
	check("?from="+mid(t1.CreatedAt, t2.CreatedAt)+"&to="+mid(t3.CreatedAt, t4.CreatedAt), t3.ID, t2.ID)

	e.Do("GET", "/transactions?limit=2&offset=1", nil).Data(200, &l)
	if l.Limit != 2 || l.Offset != 1 {
		t.Errorf("echoed limit/offset %d/%d", l.Limit, l.Offset)
	}
	// list items are plain transactions; entries are optional, so not asserted here.
}
