package integration

import (
	"strings"
	"testing"

	tu "ledge/tests/testutil"
)

func TestCreateAccountWithInitialBalance(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("Alice", 100_000)
	if a.ID == "" || a.Name != "Alice" || a.Currency != "INR" || a.Status != "ACTIVE" || a.BalancePaise != 100_000 {
		t.Fatalf("bad account: %+v", a)
	}
	// Initial balance is a DEPOSIT in the same DB tx.
	var l tu.List[tu.Transaction]
	e.Do("GET", "/transactions?account_id="+a.ID, nil).Data(200, &l)
	if len(l.Items) != 1 || l.Items[0].Type != "DEPOSIT" || l.Items[0].AmountPaise != 100_000 {
		t.Fatalf("want one initial DEPOSIT, got %+v", l.Items)
	}
	if n := e.Scalar(`SELECT count(*) FROM ledger_entries WHERE transaction_id = $1`, l.Items[0].ID); n != 2 {
		t.Fatalf("initial deposit entries = %d, want 2", n)
	}
}

func TestCreateAccountZeroBalance(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("Bob", 0)
	if a.BalancePaise != 0 {
		t.Fatalf("balance %d", a.BalancePaise)
	}
	if txns, entries := e.Counts(); txns != 0 || entries != 0 {
		t.Fatalf("zero-balance account created %d txns / %d entries", txns, entries)
	}
}

func TestCreateAccountValidation(t *testing.T) {
	e := tu.Setup(t)
	for name, body := range map[string]any{
		"empty name":       map[string]any{"name": ""},
		"name too long":    map[string]any{"name": strings.Repeat("x", 101)},
		"negative initial": map[string]any{"name": "x", "initial_balance_paise": -1},
		"huge initial":     map[string]any{"name": "x", "initial_balance_paise": 10_000_000_000_001},
		"unknown field":    map[string]any{"name": "x", "nope": 1},
		"bad json":         "{",
	} {
		t.Run(name, func(t *testing.T) {
			e.T = t
			e.Do("POST", "/accounts", body).WantErr(400, "VALIDATION_ERROR")
		})
	}
	e.T = t
	if n := e.Scalar(`SELECT count(*) FROM accounts WHERE kind='CUSTOMER'`); n != 0 {
		t.Fatalf("%d accounts created by invalid requests", n)
	}
}

func TestGetAccountAndBalance(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("Carol", 4_200)

	var got tu.Account
	e.Do("GET", "/accounts/"+a.ID, nil).Data(200, &got)
	if got.ID != a.ID || got.BalancePaise != 4_200 {
		t.Fatalf("got %+v", got)
	}

	var bal struct {
		AccountID    string `json:"account_id"`
		BalancePaise int64  `json:"balance_paise"`
		Currency     string `json:"currency"`
	}
	e.Do("GET", "/accounts/"+a.ID+"/balance", nil).Data(200, &bal)
	if bal.AccountID != a.ID || bal.BalancePaise != 4_200 || bal.Currency != "INR" {
		t.Fatalf("balance %+v", bal)
	}

	e.Do("GET", "/accounts/7b0c3f6e-0000-4000-8000-000000000000", nil).WantErr(404, "ACCOUNT_NOT_FOUND")
	e.Do("GET", "/accounts/not-a-uuid", nil).WantErr(404, "ACCOUNT_NOT_FOUND")
	e.Do("GET", "/accounts/not-a-uuid/balance", nil).WantErr(404, "ACCOUNT_NOT_FOUND")
}

func TestListAccounts(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 0)
	b := e.CreateAccount("B", 0)
	c := e.CreateAccount("C", 0)

	var l tu.List[tu.Account]
	e.Do("GET", "/accounts", nil).Data(200, &l)
	if len(l.Items) != 3 {
		t.Fatalf("want 3 customer accounts (no clearing), got %d", len(l.Items))
	}
	if l.Items[0].ID != c.ID || l.Items[2].ID != a.ID {
		t.Fatalf("want newest first, got %s %s %s", l.Items[0].Name, l.Items[1].Name, l.Items[2].Name)
	}
	if l.Limit != 50 || l.Offset != 0 {
		t.Fatalf("default limit/offset = %d/%d, want 50/0", l.Limit, l.Offset)
	}

	e.Do("GET", "/accounts?limit=1&offset=1", nil).Data(200, &l)
	if len(l.Items) != 1 || l.Items[0].ID != b.ID || l.Limit != 1 || l.Offset != 1 {
		t.Fatalf("paging got %+v", l)
	}

	e.SetStatus(b.ID, "INACTIVE")
	e.Do("GET", "/accounts?status=INACTIVE", nil).Data(200, &l)
	if len(l.Items) != 1 || l.Items[0].ID != b.ID {
		t.Fatalf("status=INACTIVE got %+v", l.Items)
	}
	e.Do("GET", "/accounts?status=ACTIVE", nil).Data(200, &l)
	if len(l.Items) != 2 {
		t.Fatalf("status=ACTIVE got %d", len(l.Items))
	}
}

func TestAccountStatus(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("D", 0)

	var got tu.Account
	e.Do("PATCH", "/accounts/"+a.ID+"/status", map[string]any{"status": "INACTIVE"}).Data(200, &got)
	if got.Status != "INACTIVE" {
		t.Fatalf("status %s", got.Status)
	}
	e.Do("PATCH", "/accounts/"+a.ID+"/status", map[string]any{"status": "ACTIVE"}).Data(200, &got)
	if got.Status != "ACTIVE" {
		t.Fatalf("status %s", got.Status)
	}
	e.Do("PATCH", "/accounts/"+a.ID+"/status", map[string]any{"status": "FROZEN"}).WantErr(400, "VALIDATION_ERROR")
	e.Do("PATCH", "/accounts/7b0c3f6e-0000-4000-8000-000000000000/status", map[string]any{"status": "ACTIVE"}).WantErr(404, "ACCOUNT_NOT_FOUND")
}

func TestAccountLedger(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("E", 1_000)
	e.Deposit(a.ID, 500).Data(201, nil)
	e.Withdraw(a.ID, 200).Data(201, nil)

	var l tu.List[tu.Entry]
	e.Do("GET", "/accounts/"+a.ID+"/ledger", nil).Data(200, &l)
	if len(l.Items) != 3 {
		t.Fatalf("want 3 entries, got %d", len(l.Items))
	}
	// newest first: withdrawal DEBIT 200, deposit CREDIT 500, initial CREDIT 1000
	want := []struct {
		typ string
		amt int64
	}{{"DEBIT", 200}, {"CREDIT", 500}, {"CREDIT", 1_000}}
	for i, w := range want {
		if g := l.Items[i]; g.AccountID != a.ID || g.EntryType != w.typ || g.AmountPaise != w.amt {
			t.Errorf("entry %d = %+v, want %s %d", i, g, w.typ, w.amt)
		}
	}
	e.Do("GET", "/accounts/"+a.ID+"/ledger?limit=1&offset=2", nil).Data(200, &l)
	if len(l.Items) != 1 || l.Items[0].AmountPaise != 1_000 {
		t.Fatalf("paged ledger %+v", l.Items)
	}
}
