# Design Note

## 1. Ledger

`ledger_entries` is the source of truth. `credit_accounts.balance` is a cached
projection; invariant `SUM(amount) == balance` per user, asserted by tests.

- Append-only, signed `BIGINT` amounts (`+grant`, `-consume`, `+refund`, …).
- `balance_after BIGINT NOT NULL CHECK (>= 0)` denormalized per row.
- `reference_type` is **TEXT** (polymorphic — new business sources need zero
  schema change). `entry_type` is **ENUM** (closed set). Orthogonal: one
  `purchase` produces a `grant` and may later produce a `refund`.
- All writes carry `user_id`. Only global reads are the catalog and user upsert
  by `external_id` — sharding by `user_id` is zero-business-code change.

## 2. Transaction strategy

`READ COMMITTED` + explicit `SELECT ... FOR UPDATE` row locks + unique
constraints. No SSI: each spend touches exactly one hot row (the user's
account); `FOR UPDATE` is the linearization point. Three layers per invariant:

| Invariant | App layer | Schema unique | Schema CHECK |
|---|---|---|---|
| No double-grant from duplicate webhook | `event_id` ON CONFLICT + status check under FOR UPDATE | `UNIQUE(event_id)`; partial `UNIQUE(reference_id) WHERE entry_type='grant'` | — |
| No double-purchase from duplicate `Idempotency-Key` | advisory xact lock + cached response | `UNIQUE(user_id, scope, key)`; `UNIQUE(user_id, idempotency_key)` | — |
| No negative balance | `if balance < credits: reject` under FOR UPDATE | partial `UNIQUE(reference_id) WHERE entry_type='consume'` | `balance >= 0`; `balance_after >= 0` |
| No double-deduct from duplicate `request_id` | ON CONFLICT replay | `UNIQUE(user_id, request_id)`; partial unique on ledger | — |

Per-user serialization; no cross-account locks → no deadlocks.

## 3. Idempotency

Five mechanisms, one per business contract. Live mechanisms persist
`request_hash` + cached `response_status`/`response_body` → replays are
byte-identical, body-mismatched retries return 422.

| # | Endpoint | Key | Mechanism |
|---|---|---|---|
| 1 | `POST /credit-purchases` | `Idempotency-Key` header | advisory xact lock + `idempotency_keys` (hash + cached body) |
| 2 | `POST /webhooks/payment-gateway` | gateway `event_id` | `UNIQUE(event_id)` ON CONFLICT DO NOTHING |
| 3 | `POST /credits/consume` | body `request_id` | `service_consumption_requests` (hash + cached body) |
| 4 | `POST /credits/reserve` | body `request_id` | `credit_reservations` (hash + cached body) |
| 5 | `POST /credits/settle` / `release` | `reservation_id` | reservation state machine + cached `response_status`/`response_body` on the row → non-`held` replays return byte-identical bytes (reaper also caches a synthetic `expired` body so subsequent client-side release replays consistently) |

**Advisory xact lock** for mechanism #1 (purchase) because the row doesn't
exist yet — no row to lock. Released on commit/rollback; no in-flight sentinel
to reap. 64-bit SHA-256 key, collisions cryptographically negligible.

**Outbound gateway idempotency.** Purchase passes a stable
`hash(user_id, idempotency_key)` as the gateway's `Idempotency-Key` so a TX
rollback after gateway success doesn't create a duplicate intent on retry.

`response_body` is `BYTEA`, not JSONB — JSONB would normalize whitespace/key
order on round-trip and break byte-identical replay.

## 4. Webhook

HMAC-SHA256 over `X-Timestamp + "." + body`, constant-time compare on raw bytes.
Reject if `|now - ts| > 300s`. Inside TX: INSERT event ON CONFLICT (event_id);
SELECT purchase FOR UPDATE; apply state machine (illegal transition = idempotent
no-op; unknown event_type leaves `processed_at` NULL for future replay); grant
credits on `payment_succeeded`.

| Status | When |
|---|---|
| 200 | signature OK + handled (or deferred) |
| 401 | signature / timestamp failure |
| 503 | orphan event (purchase not yet visible) — gateway retries |
| 500 | other error — `event_id` dedup makes retry safe |

## 5. LLM gateway pay-as-you-go

LLM cost is unknown until completion. Post-hoc consume leaks money under
concurrent calls. **Reserve → Settle, modeled as ledger entries**:

| Step | Endpoint | Ledger | Balance |
|---|---|---|---|
| 1 | `POST /credits/reserve {request_id, max_credits}` | `hold` −max | ↓ max immediately |
| 2a success | `POST /credits/settle {reservation_id, actual_credits}` | `settle` +(max−actual) | refund unused |
| 2b failure | `POST /credits/release {reservation_id}` | `release` +max | full refund |
| 3 timeout | reaper | `release` +max | full refund |

`SUM(amount) == balance` invariant preserved. `actual > max` is capped at the
hold (defensive; LLM proxy should enforce `max_tokens` upstream). Shipped in
MVP including the expired-hold reaper.

## 6. Production improvements

**Implemented:** explicit signup, no auto-provisioning; per-user LRU rate limit;
idempotency-key TTL reaper; expired-purchase + expired-reservation reapers;
pgxpool tuning; HTTP timeouts + body limit; structured slog with `request_id`
propagation; outbound gateway idempotency key; public/internal listener split.

**Aspirational:**

| Area | Next step |
|---|---|
| Auth | OIDC + JWT replaces `X-User-Id` middleware — one-file swap |
| Outbox | Move gateway call out of TX; right move at >1k purchases/sec |
| Refunds | `entry_type='refund'` + admin endpoint; schema already supports it |
| Multi-currency | Account per `(user_id, currency)`; no implicit FX |
| Double-entry | Add system accounts (`revenue:purchases`, `liability:credits_outstanding`); SUM per account reconciles |
| Reconciliation | Nightly diff `credit_purchases` vs Stripe charges |
| Observability | OpenTelemetry handler + DB spans; balance/ledger consistency metric |
| Partitioning | `ledger_entries` by month at ~100M rows/yr |
| Multi-instance rate limit | Move LRU bucket to Redis when running >1 replica |
| PCI / fraud | Out-of-scope; we hold `gateway_payment_id` only |
