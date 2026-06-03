package repo

import (
	"context"

	"github.com/credit-system/mvp/internal/domain"
)

type AccountRepo struct{}

// Create inserts a brand-new account for a user. Called only from the signup
// service inside the same TX as the user INSERT — accounts are 1:1 with users
// and exist from the moment the user exists.
func (r *AccountRepo) Create(ctx context.Context, db DBTX, userID string) (domain.Account, error) {
	const q = `
		INSERT INTO credit_accounts (user_id)
		VALUES ($1)
		RETURNING id, user_id, balance, updated_at
	`
	var a domain.Account
	if err := db.QueryRow(ctx, q, userID).Scan(&a.ID, &a.UserID, &a.Balance, &a.UpdatedAt); err != nil {
		return domain.Account{}, err
	}
	return a, nil
}

// GetForUpdate acquires a FOR UPDATE row lock on the user's account. This is
// the linearization point for spends and grants. Returns pgx.ErrNoRows if the
// row doesn't exist — which would be a data-integrity bug (every user has an
// account from signup time), so callers should escalate rather than mask it.
func (r *AccountRepo) GetForUpdate(ctx context.Context, db DBTX, userID string) (domain.Account, error) {
	const q = `
		SELECT id, user_id, balance, updated_at
		  FROM credit_accounts
		 WHERE user_id = $1
		 FOR UPDATE
	`
	var a domain.Account
	if err := db.QueryRow(ctx, q, userID).Scan(&a.ID, &a.UserID, &a.Balance, &a.UpdatedAt); err != nil {
		return domain.Account{}, err
	}
	return a, nil
}

// GetByUser returns the cached balance without locking (read-only path).
func (r *AccountRepo) GetByUser(ctx context.Context, db DBTX, userID string) (domain.Account, error) {
	const q = `
		SELECT id, user_id, balance, updated_at
		  FROM credit_accounts
		 WHERE user_id = $1
	`
	var a domain.Account
	if err := db.QueryRow(ctx, q, userID).Scan(&a.ID, &a.UserID, &a.Balance, &a.UpdatedAt); err != nil {
		return domain.Account{}, err
	}
	return a, nil
}

// AddBalance updates the cached balance by `delta` (signed). The CHECK
// constraint will abort the TX if balance would go negative — but the service
// layer should always pre-check and never rely on this.
func (r *AccountRepo) AddBalance(ctx context.Context, db DBTX, accountID string, delta int64) error {
	const q = `
		UPDATE credit_accounts
		   SET balance = balance + $2, updated_at = now()
		 WHERE id = $1
	`
	_, err := db.Exec(ctx, q, accountID, delta)
	return err
}
