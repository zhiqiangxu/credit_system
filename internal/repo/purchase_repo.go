package repo

import (
	"context"

	"github.com/credit-system/mvp/internal/domain"
)

type PurchaseRepo struct{}

// InsertPurchaseParams now carries gateway_payment_id directly because the
// gateway call happens BEFORE the row is created — single INSERT writes all
// the data the row will ever hold (except the status transitions that the
// webhook drives later).
type InsertPurchaseParams struct {
	UserID           string
	PackageID        string
	Credits          int64
	AmountCents      int64
	Currency         string
	GatewayPaymentID string
	IdempotencyKey   string
}

func (r *PurchaseRepo) Insert(ctx context.Context, db DBTX, p InsertPurchaseParams) (domain.CreditPurchase, error) {
	const q = `
		INSERT INTO credit_purchases
			(user_id, package_id, credits, amount_cents, currency, gateway_payment_id, idempotency_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, status, created_at, updated_at
	`
	out := domain.CreditPurchase{
		UserID:           p.UserID,
		PackageID:        p.PackageID,
		Credits:          p.Credits,
		AmountCents:      p.AmountCents,
		Currency:         p.Currency,
		GatewayPaymentID: &p.GatewayPaymentID,
		IdempotencyKey:   p.IdempotencyKey,
	}
	if err := db.QueryRow(ctx, q,
		p.UserID, p.PackageID, p.Credits, p.AmountCents, p.Currency, p.GatewayPaymentID, p.IdempotencyKey,
	).Scan(&out.ID, &out.Status, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return domain.CreditPurchase{}, err
	}
	return out, nil
}

func (r *PurchaseRepo) SetStatus(ctx context.Context, db DBTX, id string, s domain.PurchaseStatus) error {
	const q = `UPDATE credit_purchases SET status = $2, updated_at = now() WHERE id = $1`
	_, err := db.Exec(ctx, q, id, s)
	return err
}

// GetByGatewayPaymentIDForUpdate locks the purchase row by its gateway id.
// Used by the webhook handler to make the state transition atomic.
func (r *PurchaseRepo) GetByGatewayPaymentIDForUpdate(ctx context.Context, db DBTX, gwPaymentID string) (domain.CreditPurchase, error) {
	const q = `
		SELECT id, user_id, package_id, credits, amount_cents, currency, status,
		       gateway_payment_id, idempotency_key, created_at, updated_at
		  FROM credit_purchases
		 WHERE gateway_payment_id = $1
		 FOR UPDATE
	`
	var p domain.CreditPurchase
	if err := db.QueryRow(ctx, q, gwPaymentID).Scan(
		&p.ID, &p.UserID, &p.PackageID, &p.Credits, &p.AmountCents, &p.Currency, &p.Status,
		&p.GatewayPaymentID, &p.IdempotencyKey, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return domain.CreditPurchase{}, err
	}
	return p, nil
}

func (r *PurchaseRepo) GetByID(ctx context.Context, db DBTX, id string) (domain.CreditPurchase, error) {
	const q = `
		SELECT id, user_id, package_id, credits, amount_cents, currency, status,
		       gateway_payment_id, idempotency_key, created_at, updated_at
		  FROM credit_purchases
		 WHERE id = $1
	`
	var p domain.CreditPurchase
	if err := db.QueryRow(ctx, q, id).Scan(
		&p.ID, &p.UserID, &p.PackageID, &p.Credits, &p.AmountCents, &p.Currency, &p.Status,
		&p.GatewayPaymentID, &p.IdempotencyKey, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return domain.CreditPurchase{}, err
	}
	return p, nil
}
