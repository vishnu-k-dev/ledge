// Package testutil boots Ledge in-process (real router, real Postgres) for the
// integration and concurrency suites.
package testutil

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ledge/internal/api"
	"ledge/internal/database"
	"ledge/internal/ledger"
)

const ClearingID = "00000000-0000-0000-0000-000000000001"

var (
	once    sync.Once
	pool    *pgxpool.Pool
	openErr error
)

type Env struct {
	T    *testing.T
	URL  string
	Pool *pgxpool.Pool
	HTTP *http.Client
}

// Setup skips without LEDGE_TEST_DATABASE_URL, wipes the DB and serves a fresh router.
func Setup(t *testing.T) *Env {
	t.Helper()
	url := os.Getenv("LEDGE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("LEDGE_TEST_DATABASE_URL not set")
	}
	once.Do(func() { pool, openErr = database.Open(context.Background(), url) })
	if openErr != nil {
		t.Fatalf("database.Open: %v", openErr)
	}
	Reset(t, pool)
	srv := httptest.NewServer(api.NewRouter(ledger.New(pool)))
	t.Cleanup(srv.Close)
	tr := &http.Transport{MaxIdleConns: 256, MaxIdleConnsPerHost: 256}
	t.Cleanup(tr.CloseIdleConnections)
	return &Env{T: t, URL: srv.URL + "/api/v1", Pool: pool, HTTP: &http.Client{Transport: tr, Timeout: 60 * time.Second}}
}

func Reset(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	for _, q := range []string{
		`TRUNCATE idempotency_keys, ledger_entries, transactions CASCADE`,
		`DELETE FROM accounts WHERE kind = 'CUSTOMER'`,
		`UPDATE accounts SET balance_paise = 0`,
	} {
		if _, err := p.Exec(context.Background(), q); err != nil {
			t.Fatalf("reset %q: %v", q, err)
		}
	}
}

// ---- wire types (CONTRACT.md "Objects") ----

type Account struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Currency     string    `json:"currency"`
	BalancePaise int64     `json:"balance_paise"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type Entry struct {
	ID            string    `json:"id"`
	TransactionID string    `json:"transaction_id"`
	AccountID     string    `json:"account_id"`
	EntryType     string    `json:"entry_type"`
	AmountPaise   int64     `json:"amount_paise"`
	CreatedAt     time.Time `json:"created_at"`
}

type Transaction struct {
	ID            string    `json:"id"`
	Reference     string    `json:"reference"`
	Type          string    `json:"type"`
	AmountPaise   int64     `json:"amount_paise"`
	Status        string    `json:"status"`
	Description   string    `json:"description"`
	FromAccountID *string   `json:"from_account_id"`
	ToAccountID   *string   `json:"to_account_id"`
	CreatedAt     time.Time `json:"created_at"`
	Entries       []Entry   `json:"entries"`
}

type List[T any] struct {
	Items  []T `json:"items"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

type ReconAccount struct {
	AccountID         string `json:"account_id"`
	Name              string `json:"name"`
	Kind              string `json:"kind"`
	StoredBalance     int64  `json:"stored_balance"`
	CalculatedBalance int64  `json:"calculated_balance"`
	Difference        int64  `json:"difference"`
	Status            string `json:"status"`
}

type Recon struct {
	Status                     string         `json:"status"`
	TotalDebits                int64          `json:"total_debits_paise"`
	TotalCredits               int64          `json:"total_credits_paise"`
	Accounts                   []ReconAccount `json:"accounts"`
	UnbalancedTransactions     []string       `json:"unbalanced_transactions"`
	TransactionsWithoutEntries []string       `json:"transactions_without_entries"`
	AmountMismatches           []string       `json:"amount_mismatches"`
	DuplicateEntries           []string       `json:"duplicate_entries"`
}

// ---- HTTP ----

type Resp struct {
	t      *testing.T
	Status int
	Header http.Header
	Body   []byte
}

type envelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Do sends body (string = raw, nil = none, else JSON) with header key/value pairs.
// Safe to call from multiple goroutines (uses Errorf, not Fatalf).
func (e *Env) Do(method, path string, body any, hdr ...string) *Resp {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = bytes.NewBufferString(b)
	default:
		j, err := json.Marshal(b)
		if err != nil {
			e.T.Errorf("marshal: %v", err)
		}
		rd = bytes.NewReader(j)
	}
	req, err := http.NewRequest(method, e.URL+path, rd)
	if err != nil {
		e.T.Errorf("new request: %v", err)
		return &Resp{t: e.T}
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := e.HTTP.Do(req)
	if err != nil {
		e.T.Errorf("%s %s: %v", method, path, err)
		return &Resp{t: e.T}
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return &Resp{t: e.T, Status: res.StatusCode, Header: res.Header, Body: b}
}

func (r *Resp) env() envelope {
	var v envelope
	if err := json.Unmarshal(r.Body, &v); err != nil {
		r.t.Errorf("bad envelope (status %d): %v: %s", r.Status, err, r.Body)
	}
	return v
}

// Data asserts the status and decodes the success payload into v.
func (r *Resp) Data(want int, v any) {
	r.t.Helper()
	if r.Status != want {
		r.t.Fatalf("status %d, want %d: %s", r.Status, want, r.Body)
	}
	en := r.env()
	if !en.Success {
		r.t.Fatalf("success=false: %s", r.Body)
	}
	if v != nil {
		if err := json.Unmarshal(en.Data, v); err != nil {
			r.t.Fatalf("decode data: %v: %s", err, en.Data)
		}
	}
}

// Code returns the error code (empty on success).
func (r *Resp) Code() string {
	en := r.env()
	if en.Error == nil {
		return ""
	}
	return en.Error.Code
}

// WantErr asserts an error status + code.
func (r *Resp) WantErr(status int, code string) {
	r.t.Helper()
	if r.Status != status || r.Code() != code {
		r.t.Errorf("got %d %q, want %d %q: %s", r.Status, r.Code(), status, code, r.Body)
	}
}

func Key() string { return rand.Text() }

// ---- domain helpers ----

func (e *Env) CreateAccount(name string, initial int64) Account {
	e.T.Helper()
	body := map[string]any{"name": name}
	if initial > 0 {
		body["initial_balance_paise"] = initial
	}
	var a Account
	e.Do("POST", "/accounts", body).Data(201, &a)
	return a
}

func (e *Env) Deposit(acct string, amt int64) *Resp {
	return e.Do("POST", "/transactions/deposit", map[string]any{"account_id": acct, "amount_paise": amt}, "Idempotency-Key", Key())
}

func (e *Env) Withdraw(acct string, amt int64) *Resp {
	return e.Do("POST", "/transactions/withdraw", map[string]any{"account_id": acct, "amount_paise": amt}, "Idempotency-Key", Key())
}

func (e *Env) Transfer(from, to string, amt int64) *Resp {
	return e.Do("POST", "/transactions/transfer", map[string]any{"from_account_id": from, "to_account_id": to, "amount_paise": amt}, "Idempotency-Key", Key())
}

func (e *Env) SetStatus(id, status string) {
	e.T.Helper()
	e.Do("PATCH", "/accounts/"+id+"/status", map[string]any{"status": status}).Data(200, nil)
}

// Balance reads balance_paise straight from the DB.
func (e *Env) Balance(id string) int64 {
	e.T.Helper()
	return e.Scalar(`SELECT balance_paise FROM accounts WHERE id = $1`, id)
}

func (e *Env) Scalar(sql string, args ...any) int64 {
	e.T.Helper()
	var n int64
	if err := e.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.T.Fatalf("%s: %v", sql, err)
	}
	return n
}

// Counts returns (#transactions, #ledger_entries).
func (e *Env) Counts() (int64, int64) {
	e.T.Helper()
	return e.Scalar(`SELECT count(*) FROM transactions`), e.Scalar(`SELECT count(*) FROM ledger_entries`)
}

func (e *Env) Reconcile() Recon {
	e.T.Helper()
	var r Recon
	e.Do("GET", "/ledger/reconciliation", nil).Data(200, &r)
	return r
}
