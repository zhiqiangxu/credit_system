package handler

import (
	"net/http"

	"github.com/credit-system/mvp/internal/api/middleware"
	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/service"
)

type Purchases struct {
	svc *service.Purchase
}

func NewPurchases(svc *service.Purchase) *Purchases { return &Purchases{svc: svc} }

func (h *Purchases) Create(w http.ResponseWriter, r *http.Request) {
	user := middleware.UserFromCtx(r.Context())
	idemKey := r.Header.Get(domain.HeaderIdempotencyKey)
	body, err := readBody(r, 1<<20)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var req service.CreatePurchaseRequest
	if err := decodeJSON(body, &req); err != nil {
		writeErr(w, r, domain.ErrInvalidRequest)
		return
	}
	res, err := h.svc.Create(r.Context(), user.ID, idemKey, body, req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeResult(w, res)
}
