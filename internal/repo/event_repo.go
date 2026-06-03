package repo

import (
	"context"
	"errors"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/jackc/pgx/v5"
)

type EventRepo struct{}

type InsertEventParams struct {
	EventID    string
	EventType  string
	PurchaseID *string
	Payload    []byte
	Signature  string
}

// InsertIfNew inserts a payment_event row. Returns (event, true, nil) on insert,
// (existing, false, nil) if the event_id already exists (duplicate webhook).
func (r *EventRepo) InsertIfNew(ctx context.Context, db DBTX, p InsertEventParams) (domain.PaymentEvent, bool, error) {
	const insertQ = `
		INSERT INTO payment_events (event_id, event_type, purchase_id, payload, signature)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (event_id) DO NOTHING
		RETURNING id, event_id, event_type, purchase_id, payload, signature, processed_at, created_at
	`
	var e domain.PaymentEvent
	err := db.QueryRow(ctx, insertQ, p.EventID, p.EventType, p.PurchaseID, p.Payload, p.Signature).
		Scan(&e.ID, &e.EventID, &e.EventType, &e.PurchaseID, &e.Payload, &e.Signature, &e.ProcessedAt, &e.CreatedAt)
	if err == nil {
		return e, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.PaymentEvent{}, false, err
	}

	// Conflict path: fetch the existing event.
	const selectQ = `
		SELECT id, event_id, event_type, purchase_id, payload, signature, processed_at, created_at
		  FROM payment_events
		 WHERE event_id = $1
	`
	if err := db.QueryRow(ctx, selectQ, p.EventID).
		Scan(&e.ID, &e.EventID, &e.EventType, &e.PurchaseID, &e.Payload, &e.Signature, &e.ProcessedAt, &e.CreatedAt); err != nil {
		return domain.PaymentEvent{}, false, err
	}
	return e, false, nil
}

// Finalize updates the event row at the end of webhook handling: optionally
// binds the discovered purchase_id and optionally stamps processed_at = now().
// Both writes target the same row, so this is one UPDATE (one RT) instead of
// the two separate UPDATEs the flow previously emitted.
//
// Semantics:
//   - purchaseID != nil    → set payment_events.purchase_id = *purchaseID
//   - purchaseID == nil    → leave purchase_id unchanged
//   - markProcessed = true → set processed_at = now() (idempotent on duplicate runs)
//   - markProcessed = false → leave processed_at unchanged (e.g. unknown event_type
//     that a later code release may re-process)
func (r *EventRepo) Finalize(ctx context.Context, db DBTX, id string, purchaseID *string, markProcessed bool) error {
	const q = `
		UPDATE payment_events
		   SET purchase_id  = COALESCE($2, purchase_id),
		       processed_at = CASE WHEN $3 THEN now() ELSE processed_at END
		 WHERE id = $1
	`
	_, err := db.Exec(ctx, q, id, purchaseID, markProcessed)
	return err
}
