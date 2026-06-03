package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/repo"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Reservation implements the LLM pay-as-you-go reserve/settle/release flow.
//
// Idempotency for Reserve follows the same pattern as Consume:
//   - `(user_id, request_id)` UNIQUE serves as the claim
//   - `request_hash` (sha256 of user_id||canonicalized body) catches same-id /
//     different-body abuse → 422
//   - `response_status` + `response_body` cache the original response for
//     byte-identical replay across the reservation lifetime
//
// Settle and Release are identified by `reservation_id`; their idempotency
// comes from the reservation state machine (any non-`held` state replays the
// current row state).
type Reservation struct {
	repos      *repo.Repos
	defaultTTL time.Duration
}

func NewReservation(repos *repo.Repos, defaultTTL time.Duration) *Reservation {
	if defaultTTL == 0 {
		defaultTTL = 30 * time.Minute
	}
	return &Reservation{repos: repos, defaultTTL: defaultTTL}
}

// -------------------- Reserve --------------------

type ReserveRequest struct {
	RequestID  string `json:"request_id"`
	Service    string `json:"service"`
	MaxCredits int64  `json:"max_credits"`
	TTLSeconds int    `json:"ttl_seconds,omitempty"`
}

type ReserveResponse struct {
	ReservationID string    `json:"reservation_id"`
	Status        string    `json:"status"`
	MaxCredits    int64     `json:"max_credits"`
	ExpiresAt     time.Time `json:"expires_at"`
	BalanceAfter  int64     `json:"balance_after"`
}

func (s *Reservation) Reserve(ctx context.Context, userID string, rawBody []byte, req ReserveRequest) (Result, error) {
	if req.RequestID == "" || req.Service == "" || req.MaxCredits <= 0 {
		return Result{}, domain.ErrInvalidRequest
	}
	hash, err := hashRequest(userID, rawBody)
	if err != nil {
		return Result{}, fmt.Errorf("hash request: %w", err)
	}
	ttl := s.defaultTTL
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}

	var result Result
	txErr := s.repos.WithTx(ctx, func(tx pgx.Tx) error {
		reservationID := uuid.Must(uuid.NewV7()).String()
		expiresAt := time.Now().Add(ttl).UTC()

		// Claim (user_id, request_id) atomically. Hold ledger and balance
		// update follow if this is a new claim.
		res, isNew, err := s.repos.Reservations.InsertIfNew(ctx, tx, reservationID, repo.InsertReservationParams{
			UserID:      userID,
			RequestID:   req.RequestID,
			Service:     req.Service,
			MaxCredits:  req.MaxCredits,
			ExpiresAt:   expiresAt,
			RequestHash: hash,
		})
		if err != nil {
			return fmt.Errorf("claim reservation: %w", err)
		}
		if !isNew {
			if !bytes.Equal(res.RequestHash, hash) {
				return domain.ErrIdempotencyBodyMismatch
			}
			if res.ResponseStatus == nil || res.ResponseBody == nil {
				return fmt.Errorf("reservation %s in pre-commit state on replay", res.ID)
			}
			result = Result{
				Status:   int(*res.ResponseStatus),
				Body:     res.ResponseBody,
				Replayed: true,
			}
			return nil
		}

		// Lock account, check balance.
		acct, err := s.repos.Accounts.GetForUpdate(ctx, tx, userID)
		if err != nil {
			return fmt.Errorf("lock account: %w", err)
		}
		if acct.Balance < req.MaxCredits {
			body, _ := json.Marshal(map[string]any{
				"request_id": req.RequestID,
				"status":     "rejected",
				"error": map[string]any{
					"code":      "insufficient_credits",
					"message":   "insufficient credits to reserve",
					"available": acct.Balance,
					"requested": req.MaxCredits,
				},
			})
			if err := s.repos.Reservations.FinalizeRejected(ctx, tx, res.ID, http.StatusPaymentRequired, body); err != nil {
				return fmt.Errorf("finalize rejected: %w", err)
			}
			result = Result{Status: http.StatusPaymentRequired, Body: body}
			return nil
		}

		holdEntryID := uuid.Must(uuid.NewV7()).String()
		newBalance := acct.Balance - req.MaxCredits

		if err := s.repos.Ledger.InsertWithID(ctx, tx, holdEntryID, repo.InsertLedgerParams{
			UserID:        userID,
			AccountID:     acct.ID,
			Amount:        -req.MaxCredits,
			EntryType:     domain.LedgerHold,
			ReferenceType: domain.RefTypeReservation,
			ReferenceID:   res.ID,
			BalanceAfter:  newBalance,
		}); err != nil {
			return fmt.Errorf("insert hold ledger: %w", err)
		}
		if err := s.repos.Accounts.AddBalance(ctx, tx, acct.ID, -req.MaxCredits); err != nil {
			return fmt.Errorf("update balance: %w", err)
		}

		body, err := json.Marshal(ReserveResponse{
			ReservationID: res.ID,
			Status:        string(domain.ReservationHeld),
			MaxCredits:    req.MaxCredits,
			ExpiresAt:     expiresAt,
			BalanceAfter:  newBalance,
		})
		if err != nil {
			return err
		}
		if err := s.repos.Reservations.FinalizeReserved(ctx, tx, res.ID, holdEntryID, http.StatusCreated, body); err != nil {
			return fmt.Errorf("finalize reserved: %w", err)
		}
		result = Result{Status: http.StatusCreated, Body: body}
		return nil
	})
	if txErr != nil {
		return Result{}, txErr
	}
	return result, nil
}

// -------------------- Settle --------------------

type SettleRequest struct {
	ReservationID string `json:"reservation_id"`
	ActualCredits int64  `json:"actual_credits"`
}

type SettleResponse struct {
	ReservationID string `json:"reservation_id"`
	Status        string `json:"status"`
	MaxCredits    int64  `json:"max_credits"`
	ActualCredits int64  `json:"actual_credits"`
	Refunded      int64  `json:"refunded"`
	BalanceAfter  int64  `json:"balance_after"`
}

func (s *Reservation) Settle(ctx context.Context, userID string, req SettleRequest) (Result, error) {
	if req.ReservationID == "" || req.ActualCredits < 0 {
		return Result{}, domain.ErrInvalidRequest
	}

	var result Result
	txErr := s.repos.WithTx(ctx, func(tx pgx.Tx) error {
		res, err := s.repos.Reservations.GetByIDForUpdate(ctx, tx, req.ReservationID)
		if err != nil {
			return err
		}
		if res.UserID != userID {
			return domain.ErrReservationForeignUser
		}
		if res.Status != domain.ReservationHeld {
			r, err := replayCachedResponse(res)
			if err != nil {
				return err
			}
			result = r
			return nil
		}

		// Cap actual at max.
		actual := req.ActualCredits
		if actual > res.MaxCredits {
			actual = res.MaxCredits
		}
		refund := res.MaxCredits - actual

		acct, err := s.repos.Accounts.GetForUpdate(ctx, tx, userID)
		if err != nil {
			return fmt.Errorf("lock account: %w", err)
		}
		settleEntryID := uuid.Must(uuid.NewV7()).String()
		newBalance := acct.Balance + refund

		if err := s.repos.Ledger.InsertWithID(ctx, tx, settleEntryID, repo.InsertLedgerParams{
			UserID:        userID,
			AccountID:     acct.ID,
			Amount:        refund,
			EntryType:     domain.LedgerSettle,
			ReferenceType: domain.RefTypeReservation,
			ReferenceID:   res.ID,
			BalanceAfter:  newBalance,
		}); err != nil {
			return fmt.Errorf("insert settle ledger: %w", err)
		}
		if err := s.repos.Accounts.AddBalance(ctx, tx, acct.ID, refund); err != nil {
			return fmt.Errorf("update balance: %w", err)
		}

		body, err := json.Marshal(SettleResponse{
			ReservationID: res.ID,
			Status:        string(domain.ReservationSettled),
			MaxCredits:    res.MaxCredits,
			ActualCredits: actual,
			Refunded:      refund,
			BalanceAfter:  newBalance,
		})
		if err != nil {
			return err
		}
		if err := s.repos.Reservations.FinalizeSettled(ctx, tx, res.ID, actual, settleEntryID, http.StatusOK, body); err != nil {
			return fmt.Errorf("finalize settled: %w", err)
		}
		result = Result{Status: http.StatusOK, Body: body}
		return nil
	})
	if txErr != nil {
		return Result{}, txErr
	}
	return result, nil
}

// -------------------- Release --------------------

type ReleaseRequest struct {
	ReservationID string `json:"reservation_id"`
	Reason        string `json:"reason,omitempty"`
}

type ReleaseResponse struct {
	ReservationID string `json:"reservation_id"`
	Status        string `json:"status"`
	Refunded      int64  `json:"refunded"`
	BalanceAfter  int64  `json:"balance_after"`
}

func (s *Reservation) Release(ctx context.Context, userID string, req ReleaseRequest) (Result, error) {
	if req.ReservationID == "" {
		return Result{}, domain.ErrInvalidRequest
	}

	var result Result
	txErr := s.repos.WithTx(ctx, func(tx pgx.Tx) error {
		res, err := s.repos.Reservations.GetByIDForUpdate(ctx, tx, req.ReservationID)
		if err != nil {
			return err
		}
		if res.UserID != userID {
			return domain.ErrReservationForeignUser
		}
		if res.Status != domain.ReservationHeld {
			r, err := replayCachedResponse(res)
			if err != nil {
				return err
			}
			result = r
			return nil
		}

		acct, err := s.repos.Accounts.GetForUpdate(ctx, tx, userID)
		if err != nil {
			return fmt.Errorf("lock account: %w", err)
		}
		releaseEntryID := uuid.Must(uuid.NewV7()).String()
		newBalance := acct.Balance + res.MaxCredits

		if err := s.repos.Ledger.InsertWithID(ctx, tx, releaseEntryID, repo.InsertLedgerParams{
			UserID:        userID,
			AccountID:     acct.ID,
			Amount:        res.MaxCredits,
			EntryType:     domain.LedgerRelease,
			ReferenceType: domain.RefTypeReservation,
			ReferenceID:   res.ID,
			BalanceAfter:  newBalance,
		}); err != nil {
			return fmt.Errorf("insert release ledger: %w", err)
		}
		if err := s.repos.Accounts.AddBalance(ctx, tx, acct.ID, res.MaxCredits); err != nil {
			return fmt.Errorf("update balance: %w", err)
		}

		body, err := json.Marshal(ReleaseResponse{
			ReservationID: res.ID,
			Status:        string(domain.ReservationReleased),
			Refunded:      res.MaxCredits,
			BalanceAfter:  newBalance,
		})
		if err != nil {
			return err
		}
		if err := s.repos.Reservations.FinalizeReleased(ctx, tx, res.ID, releaseEntryID, false, http.StatusOK, body); err != nil {
			return fmt.Errorf("finalize released: %w", err)
		}
		result = Result{Status: http.StatusOK, Body: body}
		return nil
	})
	if txErr != nil {
		return Result{}, txErr
	}
	return result, nil
}

// replayCachedResponse returns the byte-identical response cached at first
// finalize. If the cache is absent (a reservation reached a terminal state
// without writing a response — which shouldn't happen with current code),
// the caller surfaces an internal error rather than rebuilding from row state.
func replayCachedResponse(r domain.Reservation) (Result, error) {
	if r.ResponseStatus == nil || r.ResponseBody == nil {
		return Result{}, fmt.Errorf("reservation %s in terminal state %q without cached response", r.ID, r.Status)
	}
	return Result{Status: int(*r.ResponseStatus), Body: r.ResponseBody, Replayed: true}, nil
}
