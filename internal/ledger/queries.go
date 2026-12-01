package ledger

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const accountCols = `id, name, currency, balance_paise, status, created_at, updated_at`

func scanAccount(r pgx.Row) (Account, error) {
	var a Account
	err := r.Scan(&a.ID, &a.Name, &a.Currency, &a.BalancePaise, &a.Status, &a.CreatedAt, &a.UpdatedAt)
	return a, err
}

func getAccount(ctx context.Context, q querier, id string) (Account, error) {
	if !ValidID(id) {
		return Account{}, errf("ACCOUNT_NOT_FOUND", "account %s not found", id)
	}
	a, err := scanAccount(q.QueryRow(ctx, `SELECT `+accountCols+` FROM accounts
		WHERE id = $1 AND owner_id = $2 AND kind = 'CUSTOMER'`, id, demoOwner))
	if isNoRows(err) {
		return a, errf("ACCOUNT_NOT_FOUND", "account %s not found", id)
	}
	return a, err
}

func (s *Service) GetAccount(ctx context.Context, id string) (Account, error) {
	return getAccount(ctx, s.pool, id)
}

// Page is limit/offset pagination, already clamped by the caller via Clamp.
type Page struct{ Limit, Offset int }

func (p Page) Clamp() Page {
	if p.Limit <= 0 {
		p.Limit = 50
	}
	if p.Limit > 200 {
		p.Limit = 200
	}
	if p.Offset < 0 {
		p.Offset = 0
	}
	return p
}

func (s *Service) ListAccounts(ctx context.Context, status string, p Page) ([]Account, error) {
	p = p.Clamp()
	rows, err := s.pool.Query(ctx, `SELECT `+accountCols+` FROM accounts
		WHERE owner_id = $1 AND kind = 'CUSTOMER' AND ($2 = '' OR status = $2)
		ORDER BY created_at DESC, id DESC LIMIT $3 OFFSET $4`, demoOwner, status, p.Limit, p.Offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Account, error) { return scanAccount(r) })
}

const txnCols = `id, reference, type, amount_paise, status, description, from_account_id, to_account_id, created_at`

func scanTxn(r pgx.Row) (Transaction, error) {
	var t Transaction
	err := r.Scan(&t.ID, &t.Reference, &t.Type, &t.AmountPaise, &t.Status, &t.Description,
		&t.FromAccountID, &t.ToAccountID, &t.CreatedAt)
	return t, err
}

type TxnFilter struct {
	AccountID string
	Type      string
	From, To  *time.Time
	Asc       bool
	Page
}

// ownedTxn restricts transactions to those touching the demo owner's accounts.
const ownedTxn = `EXISTS (SELECT 1 FROM accounts o WHERE o.owner_id = $1
	AND o.id IN (t.from_account_id, t.to_account_id))`

func (s *Service) ListTransactions(ctx context.Context, f TxnFilter) ([]Transaction, error) {
	p := f.Page.Clamp()
	where := []string{ownedTxn}
	args := []any{demoOwner}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.AccountID != "" {
		if !ValidID(f.AccountID) {
			return []Transaction{}, nil
		}
		add("$%[1]d IN (t.from_account_id, t.to_account_id)", f.AccountID)
	}
	if f.Type != "" {
		add("t.type = $%d", f.Type)
	}
	if f.From != nil {
		add("t.created_at >= $%d", *f.From)
	}
	if f.To != nil {
		add("t.created_at <= $%d", *f.To)
	}
	order := "DESC"
	if f.Asc {
		order = "ASC"
	}
	args = append(args, p.Limit, p.Offset)
	sql := fmt.Sprintf(`SELECT %s FROM transactions t WHERE %s
		ORDER BY t.created_at %s, t.id %s LIMIT $%d OFFSET $%d`,
		txnCols, strings.Join(where, " AND "), order, order, len(args)-1, len(args))
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Transaction, error) { return scanTxn(r) })
}

func (s *Service) GetTransaction(ctx context.Context, id string) (Transaction, error) {
	if !ValidID(id) {
		return Transaction{}, errf("TRANSACTION_NOT_FOUND", "transaction %s not found", id)
	}
	t, err := scanTxn(s.pool.QueryRow(ctx, `SELECT `+txnCols+` FROM transactions t
		WHERE id = $2 AND `+ownedTxn, demoOwner, id))
	if isNoRows(err) {
		return t, errf("TRANSACTION_NOT_FOUND", "transaction %s not found", id)
	}
	if err != nil {
		return t, err
	}
	t.Entries, err = s.entries(ctx, `transaction_id = $1 ORDER BY entry_type DESC LIMIT 1000 OFFSET 0`, id)
	return t, err
}

func (s *Service) TransactionEntries(ctx context.Context, id string) ([]Entry, error) {
	t, err := s.GetTransaction(ctx, id)
	return t.Entries, err
}

func (s *Service) AccountEntries(ctx context.Context, id string, p Page) ([]Entry, error) {
	if _, err := s.GetAccount(ctx, id); err != nil {
		return nil, err
	}
	p = p.Clamp()
	return s.entries(ctx, `account_id = $1 ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`, id, p.Limit, p.Offset)
}

func (s *Service) entries(ctx context.Context, where string, args ...any) ([]Entry, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, transaction_id, account_id, entry_type, amount_paise, created_at
		FROM ledger_entries WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := r.Scan(&e.ID, &e.TransactionID, &e.AccountID, &e.EntryType, &e.AmountPaise, &e.CreatedAt)
		return e, err
	})
}
