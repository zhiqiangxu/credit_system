package repo

import "context"

// AttemptRepo records each outbound call we make to the gateway, one row per
// attempt. The MVP code path always uses attempt_no=1 (no retry loop inside
// the purchase TX). The UNIQUE (purchase_id, attempt_no) defense is reserved
// for a future production retry/outbox worker.
//
// The attempt row is INSERTed AFTER the gateway call returns, with the
// response captured in the same statement. Inside a single TX, pre-INSERTing
// then UPDATEing on failure offers no real audit guarantee — the failed-call
// row would roll back together with the TX. For real out-of-TX audit, an
// outbox is required (future work).
type AttemptRepo struct{}

type InsertAttemptParams struct {
	PurchaseID string
	AttemptNo  int
	Request    []byte
	Response   []byte // nil if gateway call failed; rare in MVP since call precedes INSERT
	HTTPStatus int    // 0 if no response
	Error      string // "" on success
}

func (r *AttemptRepo) Insert(ctx context.Context, db DBTX, p InsertAttemptParams) (string, error) {
	const q = `
		INSERT INTO payment_gateway_attempts
			(purchase_id, attempt_no, request, response, http_status, error)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''))
		RETURNING id
	`
	var id string
	if err := db.QueryRow(ctx, q,
		p.PurchaseID, p.AttemptNo, p.Request, p.Response, p.HTTPStatus, p.Error,
	).Scan(&id); err != nil {
		return "", err
	}
	return id, nil
}
