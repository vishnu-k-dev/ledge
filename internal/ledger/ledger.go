// Package ledger is the double-entry transaction engine: accounts, money
// movement, idempotency, history and reconciliation, all on PostgreSQL.
package ledger

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ClearingAccountID is the SYSTEM asset account representing money outside the platform.
const ClearingAccountID = "00000000-0000-0000-0000-000000000001"

// demoOwner scopes every customer account and idempotency key until auth exists.
const demoOwner = "demo-user"

// MaxAmountPaise caps a single movement (₹1 lakh crore) far below int64 overflow.
const MaxAmountPaise = 10_000_000_000_000

const (
	TypeDeposit    = "DEPOSIT"
	TypeWithdrawal = "WITHDRAWAL"
	TypeTransfer   = "TRANSFER"
)

// Failpoint, when set, is called between the steps of a money movement; a
// non-nil return aborts the DB transaction. Tests only.
var Failpoint func(step string) error

// Error is a business error with a stable machine-readable code.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func errf(code, format string, a ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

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
	Entries       []Entry   `json:"entries,omitempty"`
}

// Move describes a deposit (To only), withdrawal (From only) or transfer (both).
type Move struct {
	Type        string `json:"type"`
	From        string `json:"from,omitempty"`
	To          string `json:"to,omitempty"`
	AmountPaise int64  `json:"amount_paise"`
	Description string `json:"description,omitempty"`
}

type Service struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

func (s *Service) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Service) PoolStat() *pgxpool.Stat { return s.pool.Stat() }

// ValidID reports whether s looks like a canonical UUID.
func ValidID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
				return false
			}
		}
	}
	return true
}

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func newReference() string {
	var b [8]byte
	rand.Read(b[:])
	return "LDG-" + strings.ToUpper(hex.EncodeToString(b[:]))
}

func fail(step string) error {
	if Failpoint != nil {
		return Failpoint(step)
	}
	return nil
}

func (m Move) validate() error {
	if m.AmountPaise <= 0 || m.AmountPaise > MaxAmountPaise {
		return errf("VALIDATION_ERROR", "amount_paise must be between 1 and %d", int64(MaxAmountPaise))
	}
	if len(m.Description) > 500 {
		return errf("VALIDATION_ERROR", "description must be at most 500 characters")
	}
	switch m.Type {
	case TypeDeposit:
		if m.From != "" || !ValidID(m.To) {
			return errf("VALIDATION_ERROR", "account_id must be a valid UUID")
		}
	case TypeWithdrawal:
		if m.To != "" || !ValidID(m.From) {
			return errf("VALIDATION_ERROR", "account_id must be a valid UUID")
		}
	case TypeTransfer:
		if !ValidID(m.From) || !ValidID(m.To) {
			return errf("VALIDATION_ERROR", "from_account_id and to_account_id must be valid UUIDs")
		}
		if strings.EqualFold(m.From, m.To) {
			return errf("SAME_ACCOUNT", "cannot transfer to the same account")
		}
	default:
		return errf("VALIDATION_ERROR", "unknown transaction type %q", m.Type)
	}
	return nil
}

// Execute performs a money movement atomically. With a non-empty idempotency
// key, a repeat of the same request returns the original transaction and
// replayed=true; a different request under the same key is rejected.
func (s *Service) Execute(ctx context.Context, m Move, idemKey string) (t Transaction, replayed bool, err error) {
	m.From, m.To = strings.ToLower(m.From), strings.ToLower(m.To)
	if err := m.validate(); err != nil {
		return t, false, err
	}
	start := time.Now()
	defer func() { observeMove(m.Type, start, replayed, err) }()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return t, false, err
	}
	defer tx.Rollback(ctx)

	var hash string
	if idemKey != "" {
		body, _ := json.Marshal(m)
		sum := sha256.Sum256(body)
		hash = hex.EncodeToString(sum[:])
		// Blocks while another in-flight tx holds the same key; once it commits
		// we see the conflict and replay its stored response.
		tag, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (scope, key, request_hash)
			VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, demoOwner, idemKey, hash)
		if err != nil {
			return t, false, err
		}
		if tag.RowsAffected() == 0 {
			var storedHash string
			var body []byte
			if err := tx.QueryRow(ctx, `SELECT request_hash, response_body FROM idempotency_keys
				WHERE scope = $1 AND key = $2`, demoOwner, idemKey).Scan(&storedHash, &body); err != nil {
				return t, false, err
			}
			if storedHash != hash {
				return t, false, errf("IDEMPOTENCY_KEY_REUSED", "idempotency key was already used with a different request")
			}
			err := json.Unmarshal(body, &t)
			return t, err == nil, err
		}
	}

	t, err = move(ctx, tx, m)
	if err != nil {
		return t, false, err
	}
	if idemKey != "" {
		body, _ := json.Marshal(t)
		if _, err := tx.Exec(ctx, `UPDATE idempotency_keys
			SET response_status = 201, response_body = $3, transaction_id = $4
			WHERE scope = $1 AND key = $2`, demoOwner, idemKey, body, t.ID); err != nil {
			return t, false, err
		}
	}
	return t, false, tx.Commit(ctx)
}

// move runs inside tx: lock customer rows in id order, check, update
// balances, write the transaction and its two balanced entries.
func move(ctx context.Context, tx pgx.Tx, m Move) (Transaction, error) {
	var t Transaction
	ids := slices.DeleteFunc([]string{m.From, m.To}, func(s string) bool { return s == "" })
	slices.Sort(ids) // consistent lock order prevents deadlocks between opposite transfers

	rows, err := tx.Query(ctx, `SELECT id, status, balance_paise FROM accounts
		WHERE id = ANY($1::uuid[]) AND kind = 'CUSTOMER' AND owner_id = $2
		ORDER BY id FOR UPDATE`, ids, demoOwner)
	if err != nil {
		return t, err
	}
	type locked struct {
		status  string
		balance int64
	}
	accts := map[string]locked{}
	for rows.Next() {
		var id string
		var l locked
		if err := rows.Scan(&id, &l.status, &l.balance); err != nil {
			return t, err
		}
		accts[id] = l
	}
	if err := rows.Err(); err != nil {
		return t, err
	}
	for _, id := range ids {
		a, ok := accts[id]
		if !ok {
			return t, errf("ACCOUNT_NOT_FOUND", "account %s not found", id)
		}
		if a.status != "ACTIVE" {
			return t, errf("ACCOUNT_INACTIVE", "account %s is inactive", id)
		}
	}
	if m.From != "" && accts[m.From].balance < m.AmountPaise {
		return t, errf("INSUFFICIENT_FUNDS", "account %s has insufficient funds", m.From)
	}
	if err := fail("after_lock"); err != nil {
		return t, err
	}

	var deltaIDs []string
	var deltas []int64
	if m.From != "" {
		deltaIDs, deltas = append(deltaIDs, m.From), append(deltas, -m.AmountPaise)
	}
	if m.To != "" {
		deltaIDs, deltas = append(deltaIDs, m.To), append(deltas, m.AmountPaise)
	}
	// ponytail: clearing row balance is never updated (hot-row lock would serialize
	// every deposit/withdrawal); its balance is derived from the ledger.
	if _, err := tx.Exec(ctx, `UPDATE accounts a
		SET balance_paise = a.balance_paise + v.delta, updated_at = now()
		FROM (SELECT unnest($1::uuid[]) AS id, unnest($2::bigint[]) AS delta) v
		WHERE a.id = v.id`, deltaIDs, deltas); err != nil {
		return t, err
	}
	if err := fail("after_balance_update"); err != nil {
		return t, err
	}

	t = Transaction{
		ID: newID(), Reference: newReference(), Type: m.Type, AmountPaise: m.AmountPaise,
		Status: "COMPLETED", Description: m.Description,
	}
	if m.From != "" {
		t.FromAccountID = &m.From
	}
	if m.To != "" {
		t.ToAccountID = &m.To
	}
	if err := tx.QueryRow(ctx, `INSERT INTO transactions
		(id, reference, type, amount_paise, description, from_account_id, to_account_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING created_at`,
		t.ID, t.Reference, t.Type, t.AmountPaise, t.Description, t.FromAccountID, t.ToAccountID,
	).Scan(&t.CreatedAt); err != nil {
		return t, err
	}
	if err := fail("after_transaction_insert"); err != nil {
		return t, err
	}

	debit, credit := m.From, m.To
	if debit == "" {
		debit = ClearingAccountID // deposit: clearing (asset) up
	}
	if credit == "" {
		credit = ClearingAccountID // withdrawal: clearing (asset) down
	}
	t.Entries = []Entry{
		{ID: newID(), TransactionID: t.ID, AccountID: debit, EntryType: "DEBIT", AmountPaise: m.AmountPaise, CreatedAt: t.CreatedAt},
		{ID: newID(), TransactionID: t.ID, AccountID: credit, EntryType: "CREDIT", AmountPaise: m.AmountPaise, CreatedAt: t.CreatedAt},
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ledger_entries
		(id, transaction_id, account_id, entry_type, amount_paise, created_at) VALUES
		($1, $3, $4, 'DEBIT', $6, $7), ($2, $3, $5, 'CREDIT', $6, $7)`,
		t.Entries[0].ID, t.Entries[1].ID, t.ID, debit, credit, m.AmountPaise, t.CreatedAt); err != nil {
		return t, err
	}
	if err := fail("after_entries_insert"); err != nil {
		return t, err
	}
	return t, nil
}

// CreateAccount opens a customer account; a positive initial balance is booked
// as a DEPOSIT in the same DB transaction so the ledger stays the source of truth.
func (s *Service) CreateAccount(ctx context.Context, name string, initialPaise int64) (Account, error) {
	var a Account
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 100 {
		return a, errf("VALIDATION_ERROR", "name must be 1-100 characters")
	}
	if initialPaise < 0 || initialPaise > MaxAmountPaise {
		return a, errf("VALIDATION_ERROR", "initial_balance_paise must be between 0 and %d", int64(MaxAmountPaise))
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return a, err
	}
	defer tx.Rollback(ctx)
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO accounts (owner_id, name) VALUES ($1, $2) RETURNING id`,
		demoOwner, name).Scan(&id); err != nil {
		return a, err
	}
	if initialPaise > 0 {
		if _, err := move(ctx, tx, Move{Type: TypeDeposit, To: id, AmountPaise: initialPaise, Description: "Initial balance"}); err != nil {
			return a, err
		}
	}
	a, err = getAccount(ctx, tx, id)
	if err != nil {
		return a, err
	}
	return a, tx.Commit(ctx)
}

func (s *Service) SetStatus(ctx context.Context, id, status string) (Account, error) {
	if status != "ACTIVE" && status != "INACTIVE" {
		return Account{}, errf("VALIDATION_ERROR", "status must be ACTIVE or INACTIVE")
	}
	if !ValidID(id) {
		return Account{}, errf("ACCOUNT_NOT_FOUND", "account %s not found", id)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE accounts SET status = $3, updated_at = now()
		WHERE id = $1 AND owner_id = $2 AND kind = 'CUSTOMER'`, id, demoOwner, status)
	if err != nil {
		return Account{}, err
	}
	if tag.RowsAffected() == 0 {
		return Account{}, errf("ACCOUNT_NOT_FOUND", "account %s not found", id)
	}
	return s.GetAccount(ctx, id)
}

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
