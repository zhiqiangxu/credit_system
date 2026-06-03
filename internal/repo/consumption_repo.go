package repo

import (
	"context"
	"errors"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/jackc/pgx/v5"
)

type ConsumptionRepo struct{}

type InsertConsumptionParams struct {
	UserID      string
	RequestID   string
	Service     string
	Credits     int64
	RequestHash []byte
	Metadata    []byte // raw JSON; nil → {}
}

// InsertIfNew claims a request_id atomically. Returns (record, true, nil) on
// insert, (existing, false, nil) on conflict. The existing record always has
// response_body/response_status populated because conflicting reads block on
// the prior TX's commit (Postgres row lock from the unique constraint).
func (r *ConsumptionRepo) InsertIfNew(ctx context.Context, db DBTX, p InsertConsumptionParams) (domain.ConsumptionRequest, bool, error) {
	if p.Metadata == nil {
		p.Metadata = []byte("{}")
	}
	const insertQ = `
		INSERT INTO service_consumption_requests
			(user_id, request_id, service, credits, request_hash, status, metadata)
		VALUES ($1, $2, $3, $4, $5, 'pending', $6)
		ON CONFLICT (user_id, request_id) DO NOTHING
		RETURNING id, user_id, request_id, service, credits, request_hash,
		          response_status, response_body, status, ledger_entry_id, reason, metadata, created_at
	`
	c, err := scanConsumption(db.QueryRow(ctx, insertQ,
		p.UserID, p.RequestID, p.Service, p.Credits, p.RequestHash, p.Metadata,
	))
	if err == nil {
		return c, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.ConsumptionRequest{}, false, err
	}

	existing, err := r.GetByUserAndRequestID(ctx, db, p.UserID, p.RequestID)
	if err != nil {
		return domain.ConsumptionRequest{}, false, err
	}
	return existing, false, nil
}

func (r *ConsumptionRepo) GetByUserAndRequestID(ctx context.Context, db DBTX, userID, requestID string) (domain.ConsumptionRequest, error) {
	const q = `
		SELECT id, user_id, request_id, service, credits, request_hash,
		       response_status, response_body, status, ledger_entry_id, reason, metadata, created_at
		  FROM service_consumption_requests
		 WHERE user_id = $1 AND request_id = $2
	`
	return scanConsumption(db.QueryRow(ctx, q, userID, requestID))
}

// FinalizeApproved writes the approved outcome + cached response in one go.
func (r *ConsumptionRepo) FinalizeApproved(ctx context.Context, db DBTX, id, ledgerEntryID string, responseStatus int16, responseBody []byte) error {
	const q = `
		UPDATE service_consumption_requests
		   SET status = 'approved',
		       ledger_entry_id = $2,
		       response_status = $3,
		       response_body   = $4
		 WHERE id = $1
	`
	_, err := db.Exec(ctx, q, id, ledgerEntryID, responseStatus, responseBody)
	return err
}

// FinalizeRejected writes the rejected outcome + cached response in one go.
func (r *ConsumptionRepo) FinalizeRejected(ctx context.Context, db DBTX, id, reason string, responseStatus int16, responseBody []byte) error {
	const q = `
		UPDATE service_consumption_requests
		   SET status = 'rejected',
		       reason = $2,
		       response_status = $3,
		       response_body   = $4
		 WHERE id = $1
	`
	_, err := db.Exec(ctx, q, id, reason, responseStatus, responseBody)
	return err
}

// scanConsumption populates a ConsumptionRequest from a pgx.Row.
type scannable interface {
	Scan(dest ...any) error
}

func scanConsumption(row scannable) (domain.ConsumptionRequest, error) {
	var c domain.ConsumptionRequest
	err := row.Scan(
		&c.ID, &c.UserID, &c.RequestID, &c.Service, &c.Credits, &c.RequestHash,
		&c.ResponseStatus, &c.ResponseBody, &c.Status, &c.LedgerEntryID, &c.Reason, &c.Metadata, &c.CreatedAt,
	)
	return c, err
}
