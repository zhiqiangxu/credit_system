package repo

import (
	"context"
	"errors"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/jackc/pgx/v5"
)

type UserRepo struct{}

// Create inserts a new user row. Returns ErrUserAlreadyExists on conflict —
// callers should map that to 409. There is no upsert path; auth middleware
// looks up only, and signup is the only entrypoint that creates.
func (r *UserRepo) Create(ctx context.Context, db DBTX, externalID string) (domain.User, error) {
	const q = `
		INSERT INTO users (external_id)
		VALUES ($1)
		ON CONFLICT (external_id) DO NOTHING
		RETURNING id, external_id, created_at
	`
	var u domain.User
	err := db.QueryRow(ctx, q, externalID).Scan(&u.ID, &u.ExternalID, &u.CreatedAt)
	if err == nil {
		return u, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, domain.ErrUserAlreadyExists
	}
	return domain.User{}, err
}

// GetByExternalID returns the user with the given external_id. Returns
// ErrUserNotFound if absent — callers map that to 401.
func (r *UserRepo) GetByExternalID(ctx context.Context, db DBTX, externalID string) (domain.User, error) {
	const q = `
		SELECT id, external_id, created_at
		  FROM users
		 WHERE external_id = $1
	`
	var u domain.User
	err := db.QueryRow(ctx, q, externalID).Scan(&u.ID, &u.ExternalID, &u.CreatedAt)
	if err == nil {
		return u, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, domain.ErrUserNotFound
	}
	return domain.User{}, err
}
