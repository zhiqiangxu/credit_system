package repo

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/jackc/pgx/v5"
)

type IdempotencyRepo struct{}

// AcquireXactLock takes a Postgres advisory transaction lock keyed by
// (scope, userID, key). Auto-released on COMMIT/ROLLBACK. This serializes
// concurrent requests with the same idempotency key, eliminating the need for
// any "in-flight" sentinel.
//
// We hash to two 32-bit ints to use Postgres' (int4,int4) variant — this gives
// 64 bits of key space (vs hashtext's 32) so cross-key collisions are negligible.
func (r *IdempotencyRepo) AcquireXactLock(ctx context.Context, db DBTX, scope, userID, key string) error {
	a, b := splitKey64(scope + ":" + userID + ":" + key)
	_, err := db.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, a, b)
	return err
}

// Get fetches a stored idempotency record. Returns (record, true, nil) on hit;
// (zero, false, nil) on miss.
func (r *IdempotencyRepo) Get(ctx context.Context, db DBTX, userID, scope, key string) (domain.IdempotencyKey, bool, error) {
	const q = `
		SELECT id, user_id, scope, key, request_hash, response_status, response_body, created_at, updated_at
		  FROM idempotency_keys
		 WHERE user_id = $1 AND scope = $2 AND key = $3
	`
	var k domain.IdempotencyKey
	err := db.QueryRow(ctx, q, userID, scope, key).Scan(
		&k.ID, &k.UserID, &k.Scope, &k.Key, &k.RequestHash, &k.ResponseStatus, &k.ResponseBody, &k.CreatedAt, &k.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.IdempotencyKey{}, false, nil
		}
		return domain.IdempotencyKey{}, false, err
	}
	return k, true, nil
}

type SaveIdempotencyParams struct {
	UserID         string
	Scope          string
	Key            string
	RequestHash    []byte
	ResponseStatus int16
	ResponseBody   []byte
}

func (r *IdempotencyRepo) Save(ctx context.Context, db DBTX, p SaveIdempotencyParams) error {
	const q = `
		INSERT INTO idempotency_keys
			(user_id, scope, key, request_hash, response_status, response_body)
		VALUES ($1, $2, $3, $4, $5, $6)
	`
	_, err := db.Exec(ctx, q,
		p.UserID, p.Scope, p.Key, p.RequestHash, p.ResponseStatus, p.ResponseBody,
	)
	return err
}

// splitKey64 maps an arbitrary string to two int32 advisory-lock keys using
// the first 8 bytes of sha256. Collision probability is cryptographically
// negligible at any realistic key cardinality (vs. FNV-1a's birthday-bound
// 2³² danger). The `int32(uint32)` conversions are intentional
// bit-reinterpretation — Postgres `pg_advisory_xact_lock(int4, int4)` accepts
// any bit pattern; the locks are identity-compared, not value-compared.
//
// TODO(prod): pair with `idempotency_keys.created_at` TTL + cleanup job
// (24h cap, per DESIGN.md §6) so the table doesn't grow unboundedly.
func splitKey64(s string) (int32, int32) {
	sum := sha256.Sum256([]byte(s))
	high := binary.BigEndian.Uint32(sum[0:4])
	low := binary.BigEndian.Uint32(sum[4:8])
	return int32(high), int32(low) //nolint:gosec // intentional bit reinterpretation
}
