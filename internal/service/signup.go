package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/repo"
	"github.com/jackc/pgx/v5"
)

// Signup creates a user + their account in a single transaction. Accounts are
// 1:1 with users and never created lazily anywhere else — that invariant is
// what lets the rest of the system trust that any authenticated user has an
// account row to lock.
type Signup struct {
	repos *repo.Repos
}

func NewSignup(repos *repo.Repos) *Signup {
	return &Signup{repos: repos}
}

type SignupRequest struct {
	ExternalID string `json:"external_id"`
}

type SignupResponse struct {
	UserID     string `json:"user_id"`
	ExternalID string `json:"external_id"`
}

func (s *Signup) Register(ctx context.Context, req SignupRequest) (Result, error) {
	if req.ExternalID == "" || len(req.ExternalID) > 256 {
		return Result{}, domain.ErrInvalidRequest
	}

	var resp SignupResponse
	err := s.repos.WithTx(ctx, func(tx pgx.Tx) error {
		u, err := s.repos.Users.Create(ctx, tx, req.ExternalID)
		if err != nil {
			return err
		}
		if _, err := s.repos.Accounts.Create(ctx, tx, u.ID); err != nil {
			return fmt.Errorf("create account: %w", err)
		}
		resp = SignupResponse{UserID: u.ID, ExternalID: u.ExternalID}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	body, err := json.Marshal(resp)
	if err != nil {
		return Result{}, err
	}
	return Result{Status: http.StatusCreated, Body: body}, nil
}
