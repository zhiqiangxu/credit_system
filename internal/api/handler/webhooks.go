package handler

import (
	"net/http"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/service"
)

type Webhooks struct {
	svc *service.Webhook
}

func NewWebhooks(svc *service.Webhook) *Webhooks { return &Webhooks{svc: svc} }

func (h *Webhooks) Receive(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r, 1<<20)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	sig := r.Header.Get(domain.HeaderWebhookSignature)
	ts := r.Header.Get(domain.HeaderWebhookTimestamp)
	res, err := h.svc.Process(r.Context(), body, sig, ts)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeResult(w, res)
}
