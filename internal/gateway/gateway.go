package gateway

import "context"

// Gateway is the abstraction over a payment processor. The MVP ships a mock
// implementation; a real Stripe adapter can be added later without touching
// service code.
type Gateway interface {
	CreatePaymentIntent(ctx context.Context, req CreateIntentRequest) (CreateIntentResponse, error)
}

type CreateIntentRequest struct {
	AmountCents int64
	Currency    string
	Metadata    map[string]string

	// IdempotencyKey is sent to the gateway (Stripe-Idempotency-Key in real
	// Stripe). The gateway returns the cached intent for repeated calls with
	// the same key. This defends against the failure mode where our TX rolls
	// back AFTER the gateway succeeded — the next retry produces the same
	// payment_id rather than a second intent.
	IdempotencyKey string
}

type CreateIntentResponse struct {
	PaymentID    string
	ClientSecret string
}
