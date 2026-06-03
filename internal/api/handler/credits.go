package handler

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/credit-system/mvp/internal/api/middleware"
	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/repo"
	"github.com/credit-system/mvp/internal/service"
)

type Credits struct {
	svc *service.Credit
}

func NewCredits(svc *service.Credit) *Credits { return &Credits{svc: svc} }

func (h *Credits) Balance(w http.ResponseWriter, r *http.Request) {
	user := middleware.UserFromCtx(r.Context())
	res, err := h.svc.Balance(r.Context(), user.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeResult(w, res)
}

func (h *Credits) Consume(w http.ResponseWriter, r *http.Request) {
	user := middleware.UserFromCtx(r.Context())
	body, err := readBody(r, 1<<20)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var req service.ConsumeRequest
	if err := decodeJSON(body, &req); err != nil {
		writeErr(w, r, domain.ErrInvalidRequest)
		return
	}
	res, err := h.svc.Consume(r.Context(), user.ID, body, req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeResult(w, res)
}

func (h *Credits) Ledger(w http.ResponseWriter, r *http.Request) {
	user := middleware.UserFromCtx(r.Context())
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if v, err := strconv.Atoi(l); err == nil && v > 0 && v <= 200 {
			limit = v
		}
	}
	var cursor *repo.Cursor
	if c := r.URL.Query().Get("cursor"); c != "" {
		parts := strings.SplitN(c, "|", 2)
		if len(parts) != 2 || parts[1] == "" {
			writeErr(w, r, domain.ErrInvalidRequest)
			return
		}
		ts, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			writeErr(w, r, domain.ErrInvalidRequest)
			return
		}
		cursor = &repo.Cursor{CreatedAt: ts, ID: parts[1]}
	}
	res, err := h.svc.Ledger(r.Context(), user.ID, limit, cursor)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeResult(w, res)
}
