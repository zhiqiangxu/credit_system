package repo

import (
	"context"
	"strconv"
	"time"

	"github.com/credit-system/mvp/internal/domain"
)

type LedgerRepo struct{}

type InsertLedgerParams struct {
	UserID        string
	AccountID     string
	Amount        int64
	EntryType     domain.LedgerEntryType
	ReferenceType string
	ReferenceID   string
	BalanceAfter  int64
	Metadata      []byte // raw JSON, nil = '{}'
}

// InsertWithID inserts a ledger entry using a caller-supplied id. Useful when
// downstream rows need to reference the entry id without a RETURNING round-trip
// (e.g. reservation flows that pre-generate hold/settle/release IDs in Go).
func (r *LedgerRepo) InsertWithID(ctx context.Context, db DBTX, id string, p InsertLedgerParams) error {
	if p.Metadata == nil {
		p.Metadata = []byte("{}")
	}
	const q = `
		INSERT INTO ledger_entries
			(id, user_id, account_id, amount, entry_type, reference_type, reference_id, balance_after, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`
	_, err := db.Exec(ctx, q,
		id, p.UserID, p.AccountID, p.Amount, p.EntryType, p.ReferenceType, p.ReferenceID, p.BalanceAfter, p.Metadata,
	)
	return err
}

// Insert appends a ledger entry. The schema's partial unique indexes prevent
// double-grants and double-consumes; this method surfaces the unique violation
// as a regular error and lets the caller decide what to do.
func (r *LedgerRepo) Insert(ctx context.Context, db DBTX, p InsertLedgerParams) (domain.LedgerEntry, error) {
	if p.Metadata == nil {
		p.Metadata = []byte("{}")
	}
	const q = `
		INSERT INTO ledger_entries
			(user_id, account_id, amount, entry_type, reference_type, reference_id, balance_after, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, created_at
	`
	var e domain.LedgerEntry
	e.UserID = p.UserID
	e.AccountID = p.AccountID
	e.Amount = p.Amount
	e.EntryType = p.EntryType
	e.ReferenceType = p.ReferenceType
	e.ReferenceID = p.ReferenceID
	e.BalanceAfter = p.BalanceAfter
	e.Metadata = p.Metadata
	err := db.QueryRow(ctx, q,
		p.UserID, p.AccountID, p.Amount, p.EntryType, p.ReferenceType, p.ReferenceID, p.BalanceAfter, p.Metadata,
	).Scan(&e.ID, &e.CreatedAt)
	if err != nil {
		return domain.LedgerEntry{}, err
	}
	return e, nil
}

// ListByUser returns entries newest-first. Cursor pagination by created_at + id.
func (r *LedgerRepo) ListByUser(ctx context.Context, db DBTX, userID string, limit int, cursor *Cursor) ([]domain.LedgerEntry, *Cursor, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	args := []any{userID}
	q := `
		SELECT id, user_id, account_id, amount, entry_type, reference_type, reference_id, balance_after, created_at
		  FROM ledger_entries
		 WHERE user_id = $1`
	if cursor != nil {
		q += ` AND (created_at, id) < ($2, $3)`
		args = append(args, cursor.CreatedAt, cursor.ID)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT $` + strconv.Itoa(len(args)+1)
	args = append(args, limit+1)

	rows, err := db.Query(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := make([]domain.LedgerEntry, 0, limit+1)
	for rows.Next() {
		var e domain.LedgerEntry
		if err := rows.Scan(&e.ID, &e.UserID, &e.AccountID, &e.Amount, &e.EntryType,
			&e.ReferenceType, &e.ReferenceID, &e.BalanceAfter, &e.CreatedAt); err != nil {
			return nil, nil, err
		}
		out = append(out, e)
	}
	var next *Cursor
	if len(out) > limit {
		last := out[limit-1]
		next = &Cursor{CreatedAt: last.CreatedAt, ID: last.ID}
		out = out[:limit]
	}
	return out, next, rows.Err()
}

// SumByUser is used by the invariant test to verify SUM(amount) == account.balance.
func (r *LedgerRepo) SumByUser(ctx context.Context, db DBTX, userID string) (int64, error) {
	const q = `SELECT COALESCE(SUM(amount), 0) FROM ledger_entries WHERE user_id = $1`
	var sum int64
	if err := db.QueryRow(ctx, q, userID).Scan(&sum); err != nil {
		return 0, err
	}
	return sum, nil
}

// MinBalanceAfterByUser checks for any row that violated the non-negative
// invariant. Used as a stress-test assertion.
func (r *LedgerRepo) MinBalanceAfterByUser(ctx context.Context, db DBTX, userID string) (int64, error) {
	const q = `SELECT COALESCE(MIN(balance_after), 0) FROM ledger_entries WHERE user_id = $1`
	var v int64
	if err := db.QueryRow(ctx, q, userID).Scan(&v); err != nil {
		return 0, err
	}
	return v, nil
}

type Cursor struct {
	CreatedAt time.Time
	ID        string
}
