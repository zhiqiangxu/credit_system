package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/gateway/mock"
	"github.com/google/uuid"
)

// TestGateway exposes endpoints that the mock gateway uses to drive webhook
// events back into our own server. Only mounted when ENV != production.
//
// publicBaseURL is the URL of the public listener where /webhooks/payment-gateway
// lives. Required because in production the test fixture is on the internal
// port while the webhook handler is on the public port — they're different
// hostnames/ports.
type TestGateway struct {
	mock          *mock.Mock
	secret        []byte
	publicBaseURL string
	http          *http.Client
}

func NewTestGateway(m *mock.Mock, secret []byte, publicBaseURL string) *TestGateway {
	return &TestGateway{
		mock:          m,
		secret:        secret,
		publicBaseURL: publicBaseURL,
		http:          &http.Client{Timeout: 10 * time.Second},
	}
}

type FireWebhookRequest struct {
	PaymentID string `json:"payment_id"`
	EventType string `json:"event_type"`
	EventID   string `json:"event_id,omitempty"` // optional, generated if absent
}

type FireWebhookResponse struct {
	EventID         string `json:"event_id"`
	UpstreamStatus  int    `json:"upstream_status"`
	UpstreamReplay  bool   `json:"upstream_replay"`
}

func (h *TestGateway) Fire(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r, 1<<20)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var req FireWebhookRequest
	if err := decodeJSON(body, &req); err != nil {
		writeErr(w, r, domain.ErrInvalidRequest)
		return
	}
	if req.PaymentID == "" || req.EventType == "" {
		writeErr(w, r, domain.ErrInvalidRequest)
		return
	}
	if req.EventID == "" {
		req.EventID = "mock_evt_" + uuid.NewString()
	}

	evt := map[string]any{
		"event_id":   req.EventID,
		"event_type": req.EventType,
		"data":       map[string]any{"gateway_payment_id": req.PaymentID},
	}
	payload, _ := json.Marshal(evt)
	ts := time.Now()
	sig := mock.Sign(h.secret, ts, payload)

	httpReq, err := http.NewRequestWithContext(r.Context(), "POST",
		h.publicBaseURL+"/webhooks/payment-gateway", bytes.NewReader(payload))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set(domain.HeaderWebhookTimestamp, strconv.FormatInt(ts.Unix(), 10))
	httpReq.Header.Set(domain.HeaderWebhookSignature, sig)
	resp, err := h.http.Do(httpReq)
	if err != nil {
		writeErr(w, r, fmt.Errorf("call webhook: %w", err))
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	out, _ := json.Marshal(FireWebhookResponse{
		EventID:        req.EventID,
		UpstreamStatus: resp.StatusCode,
		UpstreamReplay: resp.Header.Get(domain.HeaderIdempotentReplay) == "true",
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}
