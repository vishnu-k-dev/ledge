package ledger

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type AccountCheck struct {
	AccountID         string `json:"account_id"`
	Name              string `json:"name"`
	Kind              string `json:"kind"`
	StoredBalance     int64  `json:"stored_balance"`
	CalculatedBalance int64  `json:"calculated_balance"`
	Difference        int64  `json:"difference"`
	Status            string `json:"status"`
}

type Report struct {
	Status                     string         `json:"status"`
	CheckedAt                  time.Time      `json:"checked_at"`
	TotalDebitsPaise           int64          `json:"total_debits_paise"`
	TotalCreditsPaise          int64          `json:"total_credits_paise"`
	Accounts                   []AccountCheck `json:"accounts"`
	UnbalancedTransactions     []string       `json:"unbalanced_transactions"`
	TransactionsWithoutEntries []string       `json:"transactions_without_entries"`
	AmountMismatches           []string       `json:"amount_mismatches"`
	DuplicateEntries           []string       `json:"duplicate_entries"`
}

// Reconcile recomputes every balance from the ledger inside one read-only
// snapshot and reports discrepancies. It never writes.
// ponytail: full scans of the ledger; add per-account checkpoints when the ledger is large.
func (s *Service) Reconcile(ctx context.Context) (Report, error) {
	r := Report{CheckedAt: time.Now().UTC()}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return r, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `SELECT a.id, a.name, a.kind, a.balance_paise,
		COALESCE(SUM(CASE e.entry_type WHEN 'CREDIT' THEN e.amount_paise ELSE -e.amount_paise END), 0)
		FROM accounts a LEFT JOIN ledger_entries e ON e.account_id = a.id
		WHERE a.kind = 'SYSTEM' OR a.owner_id = $1
		GROUP BY a.id ORDER BY a.kind, a.created_at`, demoOwner)
	if err != nil {
		return r, err
	}
	var customerStored int64
	var clearing *AccountCheck
	for rows.Next() {
		var c AccountCheck
		var creditMinusDebit int64
		if err := rows.Scan(&c.AccountID, &c.Name, &c.Kind, &c.StoredBalance, &creditMinusDebit); err != nil {
			return r, err
		}
		if c.Kind == "SYSTEM" {
			c.CalculatedBalance = -creditMinusDebit // asset: debit-normal
		} else {
			c.CalculatedBalance = creditMinusDebit // liability: credit-normal
			customerStored += c.StoredBalance
		}
		r.Accounts = append(r.Accounts, c)
	}
	if err := rows.Err(); err != nil {
		return r, err
	}
	for i := range r.Accounts {
		c := &r.Accounts[i]
		if c.Kind == "SYSTEM" && c.AccountID == ClearingAccountID {
			clearing = c
		}
	}
	if clearing != nil {
		// Clearing isn't stored (hot row); its expected balance is what customers hold.
		clearing.StoredBalance = customerStored
	}

	r.Status = "OK"
	for i := range r.Accounts {
		c := &r.Accounts[i]
		c.Difference = c.StoredBalance - c.CalculatedBalance
		c.Status = "MATCH"
		if c.Difference != 0 {
			c.Status, r.Status = "MISMATCH", "MISMATCH"
		}
	}

	if err := tx.QueryRow(ctx, `SELECT
		COALESCE(SUM(amount_paise) FILTER (WHERE entry_type = 'DEBIT'), 0),
		COALESCE(SUM(amount_paise) FILTER (WHERE entry_type = 'CREDIT'), 0)
		FROM ledger_entries`).Scan(&r.TotalDebitsPaise, &r.TotalCreditsPaise); err != nil {
		return r, err
	}
	checks := []struct {
		dst *[]string
		sql string
	}{
		{&r.UnbalancedTransactions, `SELECT transaction_id::text FROM ledger_entries GROUP BY transaction_id
			HAVING SUM(CASE entry_type WHEN 'DEBIT' THEN amount_paise ELSE -amount_paise END) <> 0`},
		{&r.TransactionsWithoutEntries, `SELECT t.id::text FROM transactions t
			WHERE NOT EXISTS (SELECT 1 FROM ledger_entries e WHERE e.transaction_id = t.id)`},
		{&r.AmountMismatches, `SELECT t.id::text FROM transactions t JOIN ledger_entries e ON e.transaction_id = t.id
			GROUP BY t.id, t.amount_paise
			HAVING COALESCE(SUM(e.amount_paise) FILTER (WHERE e.entry_type = 'DEBIT'), 0) <> t.amount_paise`},
		{&r.DuplicateEntries, `SELECT unnest((array_agg(id::text ORDER BY id))[2:]) FROM ledger_entries
			GROUP BY transaction_id, account_id, entry_type HAVING count(*) > 1`},
	}
	for _, c := range checks {
		rows, err := tx.Query(ctx, c.sql)
		if err != nil {
			return r, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return r, err
		}
		*c.dst = append([]string{}, ids...)
		if len(ids) > 0 {
			r.Status = "MISMATCH"
		}
	}
	if r.TotalDebitsPaise != r.TotalCreditsPaise {
		r.Status = "MISMATCH"
	}
	recordReconciliation(r)
	return r, nil
}
