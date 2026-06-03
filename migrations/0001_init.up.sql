-- ============================================================================
-- Payment System MVP — initial schema.
--
-- Design notes (full rationale in DESIGN.md):
--   · Ledger is source of truth. Account balance is a cached projection.
--   · Append-only ledger (no UPDATE/DELETE code paths).
--   · All money in cents (BIGINT). All credits in integer credit-units (BIGINT).
--   · Three independent defense layers per invariant: app, UNIQUE, CHECK.
-- ============================================================================

-- PG 18+ has uuidv7() built-in. UUIDv7 is time-ordered (first 48 bits = unix
-- ms timestamp + 80 random bits), so primary keys cluster by creation time
-- → B-tree pages stay compact, range scans by id become equivalent to range
-- scans by created_at, and ledger pagination can ORDER BY id directly.

-- ----------------------------------------------------------------------------
-- Enums
-- ----------------------------------------------------------------------------
CREATE TYPE ledger_entry_type AS ENUM (
    'grant',     -- credit_purchases  -> +amount
    'consume',   -- service_consumption_requests -> -amount
    'refund',    -- credit_purchases (later) -> -amount against original grant
    'adjustment',-- admin manual entry
    'hold',      -- credit_reservations (LLM) -> -max_credits
    'settle',    -- credit_reservations -> +(max - actual)
    'release'    -- credit_reservations -> +max_credits
);

CREATE TYPE purchase_status AS ENUM (
    'pending', 'succeeded', 'failed', 'expired'
);

CREATE TYPE consumption_status AS ENUM (
    'pending', 'approved', 'rejected'
);

CREATE TYPE reservation_status AS ENUM (
    'held', 'settled', 'released', 'expired', 'rejected'
);

-- ----------------------------------------------------------------------------
-- users
-- Stub identity. external_id is the value from X-User-Id header.
-- Auto-provisioned on first sight via INSERT ... ON CONFLICT.
-- ----------------------------------------------------------------------------
CREATE TABLE users (
    id          UUID PRIMARY KEY DEFAULT uuidv7(),
    external_id TEXT NOT NULL UNIQUE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ----------------------------------------------------------------------------
-- credit_packages
-- Catalog of what users can buy. Server is authoritative on price ↔ credits.
-- Soft-deprecated via `active=false` (never deleted; preserves FK history).
-- ----------------------------------------------------------------------------
CREATE TABLE credit_packages (
    id          UUID PRIMARY KEY DEFAULT uuidv7(),
    name        TEXT NOT NULL,
    credits     BIGINT NOT NULL CHECK (credits > 0),
    price_cents BIGINT NOT NULL CHECK (price_cents > 0),
    currency    CHAR(3) NOT NULL,
    active      BOOL   NOT NULL DEFAULT TRUE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Seed two packages so the smoke flow doesn't need an admin endpoint.
INSERT INTO credit_packages (id, name, credits, price_cents, currency) VALUES
    ('00000000-0000-0000-0000-000000000101', 'starter_100', 100,  500, 'USD'),
    ('00000000-0000-0000-0000-000000000102', 'pro_1000',   1000, 4500, 'USD');

-- ----------------------------------------------------------------------------
-- credit_accounts
-- Cached balance + per-user lock target. One row per user.
-- CHECK (balance >= 0) is layer-3 defense for "no negative balance".
-- ----------------------------------------------------------------------------
CREATE TABLE credit_accounts (
    id         UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id    UUID NOT NULL UNIQUE REFERENCES users(id) ON DELETE RESTRICT,
    balance    BIGINT NOT NULL DEFAULT 0 CHECK (balance >= 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ----------------------------------------------------------------------------
-- ledger_entries  *** source of truth ***
-- Append-only. Signed amount. balance_after denormalized for audit.
-- ----------------------------------------------------------------------------
CREATE TABLE ledger_entries (
    id             UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id        UUID NOT NULL REFERENCES users(id)            ON DELETE RESTRICT,
    account_id     UUID NOT NULL REFERENCES credit_accounts(id)  ON DELETE RESTRICT,
    amount         BIGINT NOT NULL,                  -- signed: +grants, -consumes
    entry_type     ledger_entry_type NOT NULL,
    reference_type TEXT   NOT NULL,                  -- 'purchase' | 'consumption' | 'reservation' | ...
    reference_id   UUID   NOT NULL,                  -- polymorphic; no FK (allows new ref_types without schema change)
    balance_after  BIGINT NOT NULL CHECK (balance_after >= 0),  -- layer-4 defense per-row
    metadata       JSONB  NOT NULL DEFAULT '{}'::jsonb,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX ledger_entries_user_created_idx
    ON ledger_entries (user_id, created_at DESC);

-- Layer-2 defense against double-grant: a purchase can produce at most one grant entry.
CREATE UNIQUE INDEX ledger_one_grant_per_purchase
    ON ledger_entries (reference_id)
    WHERE entry_type = 'grant';

-- Layer-2 defense against double-deduct: a consumption request can produce at most one consume entry.
CREATE UNIQUE INDEX ledger_one_consume_per_request
    ON ledger_entries (reference_id)
    WHERE entry_type = 'consume';

-- ----------------------------------------------------------------------------
-- credit_purchases
-- Commerce layer: the buy intent and its lifecycle.
-- Snapshots credits/amount/currency at purchase time.
-- ----------------------------------------------------------------------------
CREATE TABLE credit_purchases (
    id                 UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id            UUID NOT NULL REFERENCES users(id),
    package_id         UUID NOT NULL REFERENCES credit_packages(id),
    credits            BIGINT NOT NULL CHECK (credits > 0),
    amount_cents       BIGINT NOT NULL CHECK (amount_cents > 0),
    currency           CHAR(3) NOT NULL,
    status             purchase_status NOT NULL DEFAULT 'pending',
    gateway_payment_id TEXT,
    idempotency_key    TEXT NOT NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, idempotency_key)
);

-- Allow gateway_payment_id to be NULL during the brief window between
-- INSERT and the gateway round-trip, but require uniqueness once set.
CREATE UNIQUE INDEX credit_purchases_gateway_payment_id_uidx
    ON credit_purchases (gateway_payment_id)
    WHERE gateway_payment_id IS NOT NULL;

-- ----------------------------------------------------------------------------
-- payment_events
-- One row per webhook event the gateway sent. event_id UNIQUE is layer-1 of
-- exact-once webhook processing.
-- ----------------------------------------------------------------------------
CREATE TABLE payment_events (
    id           UUID PRIMARY KEY DEFAULT uuidv7(),
    event_id     TEXT NOT NULL UNIQUE,           -- gateway-issued
    event_type   TEXT NOT NULL,
    purchase_id  UUID REFERENCES credit_purchases(id),
    payload      JSONB NOT NULL,
    signature    TEXT NOT NULL,                  -- for audit; already verified
    processed_at TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ----------------------------------------------------------------------------
-- payment_gateway_attempts
-- Audit trail of outbound calls. Lets safe retries see "intent was created
-- on attempt 1, response was lost" rather than blindly recreating.
-- ----------------------------------------------------------------------------
CREATE TABLE payment_gateway_attempts (
    id          UUID PRIMARY KEY DEFAULT uuidv7(),
    purchase_id UUID NOT NULL REFERENCES credit_purchases(id),
    attempt_no  INT  NOT NULL,
    request     JSONB NOT NULL,
    response    JSONB,
    http_status INT,
    error       TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (purchase_id, attempt_no)
);

-- ----------------------------------------------------------------------------
-- idempotency_keys
-- HTTP-protocol-level idempotency. key=client intent; request_hash=server check.
-- Same key + same hash → replay. Same key + different hash → 422.
-- ----------------------------------------------------------------------------
CREATE TABLE idempotency_keys (
    id              UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id         UUID NOT NULL REFERENCES users(id),
    scope           TEXT NOT NULL,                  -- 'purchase' for MVP; extensible
    key             TEXT NOT NULL,
    request_hash    BYTEA NOT NULL,                 -- sha256 of canonicalized body
    response_status SMALLINT NOT NULL,              -- HTTP status code stored
    response_body   BYTEA NOT NULL,                 -- raw response bytes (preserves byte-identical replay)
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, scope, key)
);

-- ----------------------------------------------------------------------------
-- service_consumption_requests
-- Business-level idempotency for /credits/consume. request_id is a business
-- identifier (first-class for analytics), not just an HTTP protocol detail.
--
-- `request_hash` is sha256(user_id || canonical(body)) — server-side proof
-- that two requests sharing a request_id really carry the same logical work.
-- Same id + different hash ⇒ 422 (client bug; Stripe-equivalent defense).
--
-- `response_body` stores the raw response bytes so replays are byte-identical
-- across the lifetime of the request_id (does NOT drift with concurrent grants).
-- ----------------------------------------------------------------------------
CREATE TABLE service_consumption_requests (
    id              UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id         UUID NOT NULL REFERENCES users(id),
    request_id      TEXT NOT NULL,
    service         TEXT NOT NULL,
    credits         BIGINT NOT NULL CHECK (credits > 0),
    request_hash    BYTEA NOT NULL,                     -- sha256(user_id || canonical(body))
    response_status SMALLINT,                           -- HTTP status; non-NULL post-commit
    response_body   BYTEA,                              -- raw response bytes; non-NULL post-commit
    status          consumption_status NOT NULL DEFAULT 'pending',
    ledger_entry_id UUID REFERENCES ledger_entries(id),
    reason          TEXT,
    metadata        JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, request_id)
);

-- ----------------------------------------------------------------------------
-- credit_reservations  (LLM pay-as-you-go; schema only — endpoints in DESIGN.md)
-- Reserve → Settle pattern. Lifecycle view; ledger remains source of truth.
-- ----------------------------------------------------------------------------
CREATE TABLE credit_reservations (
    id              UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id         UUID NOT NULL REFERENCES users(id),
    request_id      TEXT NOT NULL,
    service         TEXT NOT NULL,
    max_credits     BIGINT NOT NULL CHECK (max_credits > 0),
    actual_credits  BIGINT CHECK (actual_credits IS NULL OR actual_credits >= 0),
    request_hash    BYTEA NOT NULL,                     -- sha256(user_id || canonical(body))
    response_status SMALLINT,                           -- HTTP status; non-NULL post-commit
    response_body   BYTEA,                              -- raw response bytes; non-NULL post-commit
    status          reservation_status NOT NULL DEFAULT 'held',
    hold_entry_id   UUID REFERENCES ledger_entries(id),
    settle_entry_id UUID REFERENCES ledger_entries(id),
    expires_at      TIMESTAMPTZ NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, request_id)
);
