package handler

import (
	"net/http"

	"github.com/credit-system/mvp/internal/api/middleware"
	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/service"
)

type Reservations struct {
	svc *service.Reservation
}

func NewReservations(svc *service.Reservation) *Reservations { return &Reservations{svc: svc} }

func (h *Reservations) Reserve(w http.ResponseWriter, r *http.Request) {
	user := middleware.UserFromCtx(r.Context())
	body, err := readBody(r, 1<<20)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var req service.ReserveRequest
	if err := decodeJSON(body, &req); err != nil {
		writeErr(w, r, domain.ErrInvalidRequest)
		return
	}
	res, err := h.svc.Reserve(r.Context(), user.ID, body, req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeResult(w, res)
}

func (h *Reservations) Settle(w http.ResponseWriter, r *http.Request) {
	user := middleware.UserFromCtx(r.Context())
	body, err := readBody(r, 1<<20)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var req service.SettleRequest
	if err := decodeJSON(body, &req); err != nil {
		writeErr(w, r, domain.ErrInvalidRequest)
		return
	}
	res, err := h.svc.Settle(r.Context(), user.ID, req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeResult(w, res)
}

func (h *Reservations) Release(w http.ResponseWriter, r *http.Request) {
	user := middleware.UserFromCtx(r.Context())
	body, err := readBody(r, 1<<20)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var req service.ReleaseRequest
	if err := decodeJSON(body, &req); err != nil {
		writeErr(w, r, domain.ErrInvalidRequest)
		return
	}
	res, err := h.svc.Release(r.Context(), user.ID, req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeResult(w, res)
}
