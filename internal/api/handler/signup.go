package handler

import (
	"net/http"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/service"
)

type Signup struct {
	svc *service.Signup
}

func NewSignup(svc *service.Signup) *Signup { return &Signup{svc: svc} }

func (h *Signup) Register(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r, 1<<20)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var req service.SignupRequest
	if err := decodeJSON(body, &req); err != nil {
		writeErr(w, r, domain.ErrInvalidRequest)
		return
	}
	res, err := h.svc.Register(r.Context(), req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeResult(w, res)
}
