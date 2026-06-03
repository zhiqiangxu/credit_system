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
	"github.com/jackc/pgx/v5"
)

// Credit implements /credits/balance, /credits/consume, /credits/ledger.
type Credit struct {
	repos *repo.Repos
}

func NewCredit(repos *repo.Repos) *Credit {
	return &Credit{repos: repos}
}

type BalanceResponse struct {
	Balance int64 `json:"balance"`
}

func (s *Credit) Balance(ctx context.Context, userID string) (Result, error) {
	acct, err := s.repos.Accounts.GetByUser(ctx, s.repos.Pool, userID)
	if err != nil {
		return Result{}, err
	}
	body, err := json.Marshal(BalanceResponse{Balance: acct.Balance})
	if err != nil {
		return Result{}, err
	}
	return Result{Status: http.StatusOK, Body: body}, nil
}

type ConsumeRequest struct {
	RequestID string          `json:"request_id"`
	Service   string          `json:"service"`
	Credits   int64           `json:"credits"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
}

type ConsumeResponse struct {
	RequestID     string `json:"request_id"`
	Status        string `json:"status"`
	BalanceAfter  int64  `json:"balance_after"`
	LedgerEntryID string `json:"ledger_entry_id,omitempty"`
}

type RejectedResponse struct {
	RequestID string `json:"request_id"`
	Status    string `json:"status"`
	Error     struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Available int64  `json:"available"`
		Requested int64  `json:"requested"`
	} `json:"error"`
}

// Consume atomically debits credits. Idempotent on (user_id, request_id) with
// a server-side body hash check: same request_id + different body ⇒ 422.
// Concurrent spends serialize on the account row's FOR UPDATE lock.
func (s *Credit) Consume(ctx context.Context, userID string, rawBody []byte, req ConsumeRequest) (Result, error) {
	if req.RequestID == "" || req.Service == "" || req.Credits <= 0 {
		return Result{}, domain.ErrInvalidRequest
	}
	hash, err := hashRequest(userID, rawBody)
	if err != nil {
		return Result{}, fmt.Errorf("hash request: %w", err)
	}

	var result Result
	txErr := s.repos.WithTx(ctx, func(tx pgx.Tx) error {
		consumption, isNew, err := s.repos.Consumption.InsertIfNew(ctx, tx, repo.InsertConsumptionParams{
			UserID:      userID,
			RequestID:   req.RequestID,
			Service:     req.Service,
			Credits:     req.Credits,
			RequestHash: hash,
			Metadata:    req.Metadata,
		})
		if err != nil {
			return fmt.Errorf("claim request_id: %w", err)
		}
		if !isNew {
			// Replay path: enforce server-side body-hash verification.
			if !bytes.Equal(consumption.RequestHash, hash) {
				return domain.ErrIdempotencyBodyMismatch
			}
			if consumption.ResponseStatus == nil || consumption.ResponseBody == nil {
				// Should be unreachable: row is only visible post-commit.
				return fmt.Errorf("consumption %s in pre-commit state on replay", consumption.ID)
			}
			result = Result{
				Status:   int(*consumption.ResponseStatus),
				Body:     consumption.ResponseBody,
				Replayed: true,
			}
			return nil
		}

		// New path: serialize this user's spends on the account row.
		acct, err := s.repos.Accounts.GetForUpdate(ctx, tx, userID)
		if err != nil {
			return fmt.Errorf("lock account: %w", err)
		}

		if acct.Balance < req.Credits {
			body, err := marshalRejected(req.RequestID, acct.Balance, req.Credits)
			if err != nil {
				return err
			}
			if err := s.repos.Consumption.FinalizeRejected(ctx, tx, consumption.ID, "insufficient_credits",
				http.StatusPaymentRequired, body); err != nil {
				return fmt.Errorf("finalize rejected: %w", err)
			}
			result = Result{Status: http.StatusPaymentRequired, Body: body}
			return nil
		}

		newBalance := acct.Balance - req.Credits
		entry, err := s.repos.Ledger.Insert(ctx, tx, repo.InsertLedgerParams{
			UserID:        userID,
			AccountID:     acct.ID,
			Amount:        -req.Credits,
			EntryType:     domain.LedgerConsume,
			ReferenceType: domain.RefTypeConsumption,
			ReferenceID:   consumption.ID,
			BalanceAfter:  newBalance,
		})
		if err != nil {
			return fmt.Errorf("insert consume ledger: %w", err)
		}
		if err := s.repos.Accounts.AddBalance(ctx, tx, acct.ID, -req.Credits); err != nil {
			return fmt.Errorf("update balance: %w", err)
		}

		body, err := json.Marshal(ConsumeResponse{
			RequestID:     req.RequestID,
			Status:        string(domain.ConsumptionApproved),
			BalanceAfter:  newBalance,
			LedgerEntryID: entry.ID,
		})
		if err != nil {
			return err
		}
		if err := s.repos.Consumption.FinalizeApproved(ctx, tx, consumption.ID, entry.ID,
			http.StatusOK, body); err != nil {
			return fmt.Errorf("finalize approved: %w", err)
		}
		result = Result{Status: http.StatusOK, Body: body}
		return nil
	})
	if txErr != nil {
		return Result{}, txErr
	}
	return result, nil
}

func marshalRejected(requestID string, available, requested int64) ([]byte, error) {
	r := RejectedResponse{
		RequestID: requestID,
		Status:    string(domain.ConsumptionRejected),
	}
	r.Error.Code = "insufficient_credits"
	r.Error.Message = "insufficient credits"
	r.Error.Available = available
	r.Error.Requested = requested
	return json.Marshal(r)
}

type LedgerPageResponse struct {
	Entries    []ledgerEntryDTO `json:"entries"`
	NextCursor *string          `json:"next_cursor"`
}

type ledgerEntryDTO struct {
	ID            string                 `json:"id"`
	Amount        int64                  `json:"amount"`
	EntryType     domain.LedgerEntryType `json:"entry_type"`
	ReferenceType string                 `json:"reference_type"`
	ReferenceID   string                 `json:"reference_id"`
	BalanceAfter  int64                  `json:"balance_after"`
	CreatedAt     time.Time              `json:"created_at"`
}

func (s *Credit) Ledger(ctx context.Context, userID string, limit int, cursor *repo.Cursor) (Result, error) {
	entries, next, err := s.repos.Ledger.ListByUser(ctx, s.repos.Pool, userID, limit, cursor)
	if err != nil {
		return Result{}, err
	}
	out := LedgerPageResponse{Entries: make([]ledgerEntryDTO, 0, len(entries))}
	for _, e := range entries {
		out.Entries = append(out.Entries, ledgerEntryDTO{
			ID: e.ID, Amount: e.Amount, EntryType: e.EntryType,
			ReferenceType: e.ReferenceType, ReferenceID: e.ReferenceID,
			BalanceAfter: e.BalanceAfter, CreatedAt: e.CreatedAt,
		})
	}
	if next != nil {
		c := next.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + next.ID
		out.NextCursor = &c
	}
	body, err := json.Marshal(out)
	if err != nil {
		return Result{}, err
	}
	return Result{Status: http.StatusOK, Body: body}, nil
}
