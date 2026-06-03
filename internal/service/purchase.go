package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/gateway"
	"github.com/credit-system/mvp/internal/repo"
	"github.com/jackc/pgx/v5"
)

// Purchase implements POST /credit-purchases with full Idempotency-Key handling.
type Purchase struct {
	repos *repo.Repos
	gw    gateway.Gateway
}

func NewPurchase(repos *repo.Repos, gw gateway.Gateway) *Purchase {
	return &Purchase{repos: repos, gw: gw}
}

type CreatePurchaseRequest struct {
	CreditPackageID string `json:"credit_package_id"`
}

type PurchaseResponse struct {
	PurchaseID       string `json:"purchase_id"`
	Status           string `json:"status"`
	GatewayPaymentID string `json:"gateway_payment_id"`
	ClientSecret     string `json:"client_secret"`
	Package          struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Credits    int64  `json:"credits"`
		PriceCents int64  `json:"price_cents"`
		Currency   string `json:"currency"`
	} `json:"package"`
}

// Create runs the full purchase flow with advisory-lock-based idempotency.
// rawBody is the original request body (used to compute request_hash).
func (s *Purchase) Create(ctx context.Context, userID, idempotencyKey string, rawBody []byte, req CreatePurchaseRequest) (Result, error) {
	if idempotencyKey == "" {
		return Result{}, domain.ErrMissingIdempotencyKey
	}
	hash, err := hashRequest(userID, rawBody)
	if err != nil {
		return Result{}, fmt.Errorf("hash request: %w", err)
	}

	var result Result
	txErr := s.repos.WithTx(ctx, func(tx pgx.Tx) error {
		// Serialize concurrent same-key requests at the DB level.
		if err := s.repos.Idempotency.AcquireXactLock(ctx, tx, domain.IdempotencyScopePurchase, userID, idempotencyKey); err != nil {
			return fmt.Errorf("advisory lock: %w", err)
		}

		// Replay if we've seen this key before.
		existing, found, err := s.repos.Idempotency.Get(ctx, tx, userID, domain.IdempotencyScopePurchase, idempotencyKey)
		if err != nil {
			return err
		}
		if found {
			if !bytes.Equal(existing.RequestHash, hash) {
				return domain.ErrIdempotencyBodyMismatch
			}
			result = Result{Status: int(existing.ResponseStatus), Body: existing.ResponseBody, Replayed: true}
			return nil
		}

		// New request: do the work.
		pkg, err := s.repos.Packages.GetByID(ctx, tx, req.CreditPackageID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrPackageNotFound
			}
			return err
		}
		if !pkg.Active {
			return domain.ErrPackageNotFound
		}

		// Outbound idempotency key MUST be stable across retries (otherwise a
		// TX rollback after a successful gateway call leaks duplicate intents).
		// (userID, idempotencyKey) is the natural stable key: tied to the
		// caller's intent and namespaced per-user so two users with the same
		// header don't collide at the gateway.
		outboundKey := userID + ":" + idempotencyKey

		// Call the gateway BEFORE any DB INSERT. On failure we simply return
		// — TX rollback leaves no rows, so retries see a clean slate AND get
		// the same gateway intent back (outboundKey is stable).
		intent, gwErr := s.gw.CreatePaymentIntent(ctx, gateway.CreateIntentRequest{
			AmountCents:    pkg.PriceCents,
			Currency:       pkg.Currency,
			Metadata:       map[string]string{"user_id": userID, "idempotency_key": idempotencyKey},
			IdempotencyKey: outboundKey,
		})
		if gwErr != nil {
			return fmt.Errorf("gateway create intent: %w", gwErr)
		}

		// Single INSERT credit_purchases with gateway_payment_id pre-filled.
		purchase, err := s.repos.Purchases.Insert(ctx, tx, repo.InsertPurchaseParams{
			UserID:           userID,
			PackageID:        pkg.ID,
			Credits:          pkg.Credits,
			AmountCents:      pkg.PriceCents,
			Currency:         pkg.Currency,
			GatewayPaymentID: intent.PaymentID,
			IdempotencyKey:   idempotencyKey,
		})
		if err != nil {
			return fmt.Errorf("insert purchase: %w", err)
		}

		// Single INSERT payment_gateway_attempts with request + response in one shot.
		attemptReq, _ := json.Marshal(map[string]any{
			"amount_cents":    pkg.PriceCents,
			"currency":        pkg.Currency,
			"metadata":        map[string]string{"purchase_id": purchase.ID, "user_id": userID},
			"idempotency_key": outboundKey,
		})
		attemptResp, _ := json.Marshal(map[string]any{
			"payment_id":    intent.PaymentID,
			"client_secret": intent.ClientSecret,
		})
		if _, err := s.repos.Attempts.Insert(ctx, tx, repo.InsertAttemptParams{
			PurchaseID: purchase.ID,
			AttemptNo:  1,
			Request:    attemptReq,
			Response:   attemptResp,
			HTTPStatus: http.StatusOK,
			Error:      "",
		}); err != nil {
			return fmt.Errorf("insert attempt: %w", err)
		}

		// Build, marshal, cache, return.
		resp := PurchaseResponse{
			PurchaseID:       purchase.ID,
			Status:           string(domain.PurchasePending),
			GatewayPaymentID: intent.PaymentID,
			ClientSecret:     intent.ClientSecret,
		}
		resp.Package.ID = pkg.ID
		resp.Package.Name = pkg.Name
		resp.Package.Credits = pkg.Credits
		resp.Package.PriceCents = pkg.PriceCents
		resp.Package.Currency = pkg.Currency

		body, err := json.Marshal(resp)
		if err != nil {
			return err
		}

		if err := s.repos.Idempotency.Save(ctx, tx, repo.SaveIdempotencyParams{
			UserID:         userID,
			Scope:          domain.IdempotencyScopePurchase,
			Key:            idempotencyKey,
			RequestHash:    hash,
			ResponseStatus: http.StatusCreated,
			ResponseBody:   body,
		}); err != nil {
			return fmt.Errorf("save idempotency: %w", err)
		}

		result = Result{Status: http.StatusCreated, Body: body, Replayed: false}
		return nil
	})
	if txErr != nil {
		return Result{}, txErr
	}
	return result, nil
}
