package domain

import "errors"

// Sentinel errors. Mapped to HTTP status codes by api/errors.go.
// Service layer returns these; handlers translate.

var (
	// 400-class
	ErrMissingUserID         = errors.New("missing X-User-Id header")
	ErrMissingIdempotencyKey = errors.New("missing Idempotency-Key header")
	ErrInvalidRequest        = errors.New("invalid request")

	// 401-class
	ErrUserNotFound   = errors.New("user not found")
	ErrBadSignature   = errors.New("webhook signature verification failed")
	ErrStaleTimestamp = errors.New("webhook timestamp outside tolerance window")

	// 409 — duplicate signup
	ErrUserAlreadyExists = errors.New("user already exists")

	// 402: payment required (consume reject)
	ErrInsufficientCredits = errors.New("insufficient credits")

	// 404
	ErrPackageNotFound  = errors.New("credit package not found")
	ErrPurchaseNotFound = errors.New("purchase not found")

	// 409 — very rare; only when advisory lock held by another in-flight req
	ErrIdempotencyInFlight = errors.New("idempotent request still in flight")

	// 422 — semantic
	ErrIdempotencyBodyMismatch = errors.New("idempotency key reused with different body")

	// 413 — request body exceeds the per-endpoint cap
	ErrBodyTooLarge = errors.New("request body too large")

	// 503 — webhook event arrived before purchase TX committed; gateway should retry
	ErrOrphanWebhook = errors.New("webhook references unknown purchase; retry later")

	// 404 / 409 — reservation lifecycle
	ErrReservationNotFound    = errors.New("reservation not found")
	ErrReservationNotHeld     = errors.New("reservation is not in held state")
	ErrReservationForeignUser = errors.New("reservation belongs to another user")
)
