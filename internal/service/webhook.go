package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/gateway/mock"
	"github.com/credit-system/mvp/internal/repo"
	"github.com/jackc/pgx/v5"
)

// Webhook implements POST /webhooks/payment-gateway.
type Webhook struct {
	repos     *repo.Repos
	secret    []byte
	tolerance time.Duration
	log       *slog.Logger
}

func NewWebhook(repos *repo.Repos, secret []byte, tolerance time.Duration, log *slog.Logger) *Webhook {
	return &Webhook{repos: repos, secret: secret, tolerance: tolerance, log: log}
}

type WebhookEvent struct {
	EventID   string           `json:"event_id"`
	EventType string           `json:"event_type"`
	Data      WebhookEventData `json:"data"`
}

type WebhookEventData struct {
	GatewayPaymentID string `json:"gateway_payment_id"`
}


// Process verifies signature + timestamp, then runs the state machine.
//   - 401: signature or timestamp verification fails
//   - 503: event references a purchase we don't yet know about (race with
//          purchase TX); gateway should retry. The event is NOT recorded as
//          processed so retries still get a chance to find the purchase.
//   - 500: any other processing error; gateway should retry (event_id dedup
//          guarantees exactly-once semantics across retries)
//   - 200: signature OK and either processed cleanly OR a known idempotent no-op
func (s *Webhook) Process(ctx context.Context, rawBody []byte, signature, timestamp string) (Result, error) {
	if err := s.verifySignature(rawBody, signature, timestamp); err != nil {
		return Result{}, err
	}
	var evt WebhookEvent
	if err := json.Unmarshal(rawBody, &evt); err != nil {
		return Result{}, fmt.Errorf("parse event: %w", err)
	}
	if evt.EventID == "" || evt.EventType == "" {
		return Result{}, domain.ErrInvalidRequest
	}

	txErr := s.repos.WithTx(ctx, func(tx pgx.Tx) error {
		event, isNew, err := s.repos.Events.InsertIfNew(ctx, tx, repo.InsertEventParams{
			EventID:   evt.EventID,
			EventType: evt.EventType,
			Payload:   rawBody,
			Signature: signature,
		})
		if err != nil {
			return fmt.Errorf("insert event: %w", err)
		}
		if !isNew {
			// Truly already processed (state machine completed) → 200 no-op.
			// If processed_at IS NULL, a previous attempt left the row behind
			// without finalizing (e.g. unknown event_type that a later code
			// release now understands). Fall through to re-attempt.
			if event.ProcessedAt != nil {
				s.log.Info("webhook duplicate (already processed)", "event_id", evt.EventID)
				return nil
			}
			s.log.Info("webhook duplicate (deferred); re-attempting", "event_id", evt.EventID)
		}

		gwID := evt.Data.GatewayPaymentID
		if gwID == "" {
			s.log.Warn("webhook missing gateway_payment_id", "event_id", evt.EventID)
			// Mark processed (no purchase to bind): missing field is a
			// contract violation that retrying won't fix.
			return s.repos.Events.Finalize(ctx, tx, event.ID, nil, true)
		}

		purchase, err := s.repos.Purchases.GetByGatewayPaymentIDForUpdate(ctx, tx, gwID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				// Orphan event — likely arrived before purchase TX committed.
				// Returning an error rolls back the event insert too, so a
				// retry has a clean slate to try again.
				s.log.Warn("orphan webhook event; will retry",
					"event_id", evt.EventID, "gateway_payment_id", gwID)
				return domain.ErrOrphanWebhook
			}
			return fmt.Errorf("lookup purchase: %w", err)
		}

		processed, err := s.applyStateMachine(ctx, tx, &purchase, evt)
		if err != nil {
			return err
		}
		// One UPDATE for both: bind the discovered purchase_id and (when the
		// state machine recognized the event) stamp processed_at. Unknown
		// event types leave processed_at NULL so a future release can replay.
		return s.repos.Events.Finalize(ctx, tx, event.ID, &purchase.ID, processed)
	})
	if txErr != nil {
		return Result{}, txErr
	}
	return Result{Status: http.StatusOK, Body: []byte("{}")}, nil
}

func (s *Webhook) verifySignature(body []byte, sigHex, tsHeader string) error {
	if sigHex == "" || tsHeader == "" {
		return domain.ErrBadSignature
	}
	tsInt, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil {
		return domain.ErrBadSignature
	}
	now := time.Now().Unix()
	delta := now - tsInt
	if delta < 0 {
		delta = -delta
	}
	if time.Duration(delta)*time.Second > s.tolerance {
		return domain.ErrStaleTimestamp
	}
	if err := mock.Verify(s.secret, tsHeader, body, sigHex); err != nil {
		return domain.ErrBadSignature
	}
	return nil
}

// applyStateMachine returns processed=true if a recognized transition was
// applied (or was a known idempotent no-op like succeeded→succeeded).
// Returns processed=false only for unknown event types — caller leaves
// processed_at NULL so future code can replay.
func (s *Webhook) applyStateMachine(ctx context.Context, tx pgx.Tx, p *domain.CreditPurchase, evt WebhookEvent) (bool, error) {
	switch evt.EventType {
	case domain.EventPaymentSucceeded:
		if p.Status != domain.PurchasePending {
			s.log.Info("webhook succeeded on non-pending purchase; idempotent no-op",
				"purchase_id", p.ID, "status", p.Status)
			return true, nil
		}
		if err := s.repos.Purchases.SetStatus(ctx, tx, p.ID, domain.PurchaseSucceeded); err != nil {
			return false, fmt.Errorf("set succeeded: %w", err)
		}
		// Account exists from signup; missing here is a data-integrity bug.
		acct, err := s.repos.Accounts.GetForUpdate(ctx, tx, p.UserID)
		if err != nil {
			return false, fmt.Errorf("account lock for user %s: %w", p.UserID, err)
		}
		newBalance := acct.Balance + p.Credits
		if _, err := s.repos.Ledger.Insert(ctx, tx, repo.InsertLedgerParams{
			UserID:        p.UserID,
			AccountID:     acct.ID,
			Amount:        p.Credits,
			EntryType:     domain.LedgerGrant,
			ReferenceType: domain.RefTypePurchase,
			ReferenceID:   p.ID,
			BalanceAfter:  newBalance,
		}); err != nil {
			return false, fmt.Errorf("insert grant ledger: %w", err)
		}
		if err := s.repos.Accounts.AddBalance(ctx, tx, acct.ID, p.Credits); err != nil {
			return false, fmt.Errorf("update account balance: %w", err)
		}
		return true, nil

	case domain.EventPaymentFailed:
		if p.Status != domain.PurchasePending {
			s.log.Info("webhook failed on non-pending purchase; idempotent no-op",
				"purchase_id", p.ID, "status", p.Status)
			return true, nil
		}
		if err := s.repos.Purchases.SetStatus(ctx, tx, p.ID, domain.PurchaseFailed); err != nil {
			return false, fmt.Errorf("set failed: %w", err)
		}
		return true, nil

	default:
		s.log.Warn("webhook unknown event type; deferring",
			"event_id", evt.EventID, "event_type", evt.EventType)
		return false, nil
	}
}
