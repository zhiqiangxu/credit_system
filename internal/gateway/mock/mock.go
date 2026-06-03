package mock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"

	"github.com/credit-system/mvp/internal/gateway"
)

// Mock is an in-memory stand-in for Stripe. It generates payment IDs and
// records every intent it creates so the test webhook fire endpoint can find
// them later.
//
// Supports outbound idempotency: a second CreatePaymentIntent with the same
// IdempotencyKey returns the cached response (matches real Stripe behavior).
type Mock struct {
	mu              sync.Mutex
	intents         map[string]gateway.CreateIntentRequest // payment_id -> request
	idempotencyKeys map[string]gateway.CreateIntentResponse // idempotency_key -> response
}

func New() *Mock {
	return &Mock{
		intents:         make(map[string]gateway.CreateIntentRequest),
		idempotencyKeys: make(map[string]gateway.CreateIntentResponse),
	}
}

func (m *Mock) CreatePaymentIntent(_ context.Context, req gateway.CreateIntentRequest) (gateway.CreateIntentResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if req.IdempotencyKey != "" {
		if cached, ok := m.idempotencyKeys[req.IdempotencyKey]; ok {
			return cached, nil
		}
	}

	resp := gateway.CreateIntentResponse{
		PaymentID:    "mock_pi_" + randHex(12),
		ClientSecret: "mock_cs_" + randHex(16),
	}
	m.intents[resp.PaymentID] = req
	if req.IdempotencyKey != "" {
		m.idempotencyKeys[req.IdempotencyKey] = resp
	}
	return resp, nil
}

func (m *Mock) LookupIntent(paymentID string) (gateway.CreateIntentRequest, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.intents[paymentID]
	return r, ok
}

// Reset clears all in-memory state. Test-only: integration tests share one
// Mock across all tests in a package; Reset is called from cleanTables to
// prevent unbounded growth across the test session.
func (m *Mock) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.intents = make(map[string]gateway.CreateIntentRequest)
	m.idempotencyKeys = make(map[string]gateway.CreateIntentResponse)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
