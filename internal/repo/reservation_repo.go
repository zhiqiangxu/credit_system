package repo

import (
	"context"
	"errors"
	"time"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/jackc/pgx/v5"
)

type ReservationRepo struct{}

type InsertReservationParams struct {
	UserID      string
	RequestID   string
	Service     string
	MaxCredits  int64
	ExpiresAt   time.Time
	RequestHash []byte
}

// InsertIfNew atomically claims (user_id, request_id). Status starts 'held'
// with no hold_entry_id and no cached response — those are set at finalize.
// Returns (record, true, nil) on insert, (existing, false, nil) on conflict.
func (r *ReservationRepo) InsertIfNew(ctx context.Context, db DBTX, id string, p InsertReservationParams) (domain.Reservation, bool, error) {
	const insertQ = `
		INSERT INTO credit_reservations
			(id, user_id, request_id, service, max_credits, expires_at, request_hash, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'held')
		ON CONFLICT (user_id, request_id) DO NOTHING
		RETURNING id, user_id, request_id, service, max_credits, actual_credits,
		          request_hash, response_status, response_body,
		          status, hold_entry_id, settle_entry_id, expires_at, created_at, updated_at
	`
	res, err := scanReservation(db.QueryRow(ctx, insertQ,
		id, p.UserID, p.RequestID, p.Service, p.MaxCredits, p.ExpiresAt, p.RequestHash))
	if err == nil {
		return res, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.Reservation{}, false, err
	}

	existing, err := r.GetByUserAndRequestID(ctx, db, p.UserID, p.RequestID)
	if err != nil {
		return domain.Reservation{}, false, err
	}
	return existing, false, nil
}

func (r *ReservationRepo) GetByUserAndRequestID(ctx context.Context, db DBTX, userID, requestID string) (domain.Reservation, error) {
	const q = `
		SELECT id, user_id, request_id, service, max_credits, actual_credits,
		       request_hash, response_status, response_body,
		       status, hold_entry_id, settle_entry_id, expires_at, created_at, updated_at
		  FROM credit_reservations
		 WHERE user_id = $1 AND request_id = $2
	`
	return scanReservation(db.QueryRow(ctx, q, userID, requestID))
}

// GetByIDForUpdate locks the reservation row. Used by settle/release.
func (r *ReservationRepo) GetByIDForUpdate(ctx context.Context, db DBTX, id string) (domain.Reservation, error) {
	const q = `
		SELECT id, user_id, request_id, service, max_credits, actual_credits,
		       request_hash, response_status, response_body,
		       status, hold_entry_id, settle_entry_id, expires_at, created_at, updated_at
		  FROM credit_reservations
		 WHERE id = $1
		 FOR UPDATE
	`
	res, err := scanReservation(db.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Reservation{}, domain.ErrReservationNotFound
	}
	return res, err
}

// FinalizeReserved completes a successful Reserve: links the hold ledger
// entry and caches the response bytes. Called inside the same TX as the
// hold ledger INSERT + balance UPDATE.
func (r *ReservationRepo) FinalizeReserved(ctx context.Context, db DBTX, id, holdEntryID string, responseStatus int16, responseBody []byte) error {
	const q = `
		UPDATE credit_reservations
		   SET hold_entry_id = $2, response_status = $3, response_body = $4, updated_at = now()
		 WHERE id = $1
	`
	_, err := db.Exec(ctx, q, id, holdEntryID, responseStatus, responseBody)
	return err
}

// FinalizeRejected marks a Reserve attempt that failed the balance check.
// No ledger / balance change happened; only the cached response is stored
// so retries with the same request_id replay byte-identically.
func (r *ReservationRepo) FinalizeRejected(ctx context.Context, db DBTX, id string, responseStatus int16, responseBody []byte) error {
	const q = `
		UPDATE credit_reservations
		   SET status = 'rejected', response_status = $2, response_body = $3, updated_at = now()
		 WHERE id = $1
	`
	_, err := db.Exec(ctx, q, id, responseStatus, responseBody)
	return err
}

// FinalizeSettled records settle outcome and caches the response body so
// subsequent replays return byte-identical bytes (matches Reserve/Consume).
func (r *ReservationRepo) FinalizeSettled(ctx context.Context, db DBTX, id string, actualCredits int64, settleEntryID string, responseStatus int16, responseBody []byte) error {
	const q = `
		UPDATE credit_reservations
		   SET status = 'settled', actual_credits = $2, settle_entry_id = $3,
		       response_status = $4, response_body = $5, updated_at = now()
		 WHERE id = $1
	`
	_, err := db.Exec(ctx, q, id, actualCredits, settleEntryID, responseStatus, responseBody)
	return err
}

// FinalizeReleased records release outcome (manual or by reaper) and caches
// the response body for byte-identical replay.
//
// PG can't auto-cast string literals inside CASE to the reservation_status
// enum, so we cast explicitly.
func (r *ReservationRepo) FinalizeReleased(ctx context.Context, db DBTX, id, releaseEntryID string, expired bool, responseStatus int16, responseBody []byte) error {
	const q = `
		UPDATE credit_reservations
		   SET status = (CASE WHEN $3 THEN 'expired' ELSE 'released' END)::reservation_status,
		       settle_entry_id = $2,
		       response_status = $4,
		       response_body   = $5,
		       updated_at = now()
		 WHERE id = $1
	`
	_, err := db.Exec(ctx, q, id, releaseEntryID, expired, responseStatus, responseBody)
	return err
}

func scanReservation(row scannable) (domain.Reservation, error) {
	var r domain.Reservation
	err := row.Scan(
		&r.ID, &r.UserID, &r.RequestID, &r.Service, &r.MaxCredits, &r.ActualCredits,
		&r.RequestHash, &r.ResponseStatus, &r.ResponseBody,
		&r.Status, &r.HoldEntryID, &r.SettleEntryID, &r.ExpiresAt, &r.CreatedAt, &r.UpdatedAt,
	)
	return r, err
}
