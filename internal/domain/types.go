package domain

import "time"

// Enum mirrors. Keep in sync with migrations/0001_init.up.sql.

type LedgerEntryType string

const (
	LedgerGrant      LedgerEntryType = "grant"
	LedgerConsume    LedgerEntryType = "consume"
	LedgerRefund     LedgerEntryType = "refund"
	LedgerAdjustment LedgerEntryType = "adjustment"
	LedgerHold       LedgerEntryType = "hold"
	LedgerSettle     LedgerEntryType = "settle"
	LedgerRelease    LedgerEntryType = "release"
)

type PurchaseStatus string

const (
	PurchasePending   PurchaseStatus = "pending"
	PurchaseSucceeded PurchaseStatus = "succeeded"
	PurchaseFailed    PurchaseStatus = "failed"
	PurchaseExpired   PurchaseStatus = "expired"
)

type ConsumptionStatus string

const (
	ConsumptionPending  ConsumptionStatus = "pending"
	ConsumptionApproved ConsumptionStatus = "approved"
	ConsumptionRejected ConsumptionStatus = "rejected"
)

// ReservationStatus mirrors the LLM-pay-as-you-go reservation lifecycle.
type ReservationStatus string

const (
	ReservationHeld     ReservationStatus = "held"
	ReservationSettled  ReservationStatus = "settled"
	ReservationReleased ReservationStatus = "released"
	ReservationExpired  ReservationStatus = "expired"
	ReservationRejected ReservationStatus = "rejected"
)

// Reference-type tags used in ledger_entries.reference_type.
const (
	RefTypePurchase    = "purchase"
	RefTypeConsumption = "consumption"
	RefTypeReservation = "reservation"
)

// Idempotency scopes used in idempotency_keys.scope.
const (
	IdempotencyScopePurchase = "purchase"
)

// Webhook event types from the (mock) gateway.
const (
	EventPaymentSucceeded = "payment_succeeded"
	EventPaymentFailed    = "payment_failed"
)

// Header names.
const (
	HeaderUserID            = "X-User-Id"
	HeaderIdempotencyKey    = "Idempotency-Key"
	HeaderIdempotentReplay  = "Idempotent-Replayed"
	HeaderRequestID         = "X-Request-Id"
	HeaderWebhookSignature  = "X-Signature"
	HeaderWebhookTimestamp  = "X-Timestamp"
)

// User is a minimal identity stub. external_id comes from X-User-Id.
type User struct {
	ID         string    `json:"user_id"`
	ExternalID string    `json:"external_id"`
	CreatedAt  time.Time `json:"created_at"`
}

// Account is the cached balance row.
type Account struct {
	ID        string
	UserID    string
	Balance   int64
	UpdatedAt time.Time
}

// CreditPackage — the catalog.
type CreditPackage struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Credits     int64  `json:"credits"`
	PriceCents  int64  `json:"price_cents"`
	Currency    string `json:"currency"`
	Active      bool   `json:"active"`
}

// LedgerEntry — append-only ledger row.
type LedgerEntry struct {
	ID            string          `json:"id"`
	UserID        string          `json:"user_id"`
	AccountID     string          `json:"account_id"`
	Amount        int64           `json:"amount"`
	EntryType     LedgerEntryType `json:"entry_type"`
	ReferenceType string          `json:"reference_type"`
	ReferenceID   string          `json:"reference_id"`
	BalanceAfter  int64           `json:"balance_after"`
	Metadata      []byte          `json:"-"` // raw JSON; expose via dedicated DTO if/when needed
	CreatedAt     time.Time       `json:"created_at"`
}

// CreditPurchase — the buy intent.
type CreditPurchase struct {
	ID               string         `json:"purchase_id"`
	UserID           string         `json:"user_id"`
	PackageID        string         `json:"package_id"`
	Credits          int64          `json:"credits"`
	AmountCents      int64          `json:"amount_cents"`
	Currency         string         `json:"currency"`
	Status           PurchaseStatus `json:"status"`
	GatewayPaymentID *string        `json:"gateway_payment_id,omitempty"`
	IdempotencyKey   string         `json:"-"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
}

// PaymentEvent — record of a received webhook.
type PaymentEvent struct {
	ID          string
	EventID     string
	EventType   string
	PurchaseID  *string
	Payload     []byte
	Signature   string
	ProcessedAt *time.Time
	CreatedAt   time.Time
}

// IdempotencyKey — HTTP-level dedup record.
type IdempotencyKey struct {
	ID             string
	UserID         string
	Scope          string
	Key            string
	RequestHash    []byte
	ResponseStatus int16
	ResponseBody   []byte
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Reservation — LLM pay-as-you-go reserve/settle/release state.
type Reservation struct {
	ID             string
	UserID         string
	RequestID      string
	Service        string
	MaxCredits     int64
	ActualCredits  *int64 // nil until settled
	RequestHash    []byte
	ResponseStatus *int16
	ResponseBody   []byte
	Status         ReservationStatus
	HoldEntryID    *string
	SettleEntryID  *string // also used for release ledger entry id
	ExpiresAt      time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ConsumptionRequest — business-level dedup + cached result.
type ConsumptionRequest struct {
	ID             string
	UserID         string
	RequestID      string
	Service        string
	Credits        int64
	RequestHash    []byte
	ResponseStatus *int16
	ResponseBody   []byte
	Status         ConsumptionStatus
	LedgerEntryID  *string
	Reason         *string
	Metadata       []byte
	CreatedAt      time.Time
}
