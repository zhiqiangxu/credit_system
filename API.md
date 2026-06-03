# API Reference

**Listeners** (production runs two — physical separation of attack surface):

- **Public** (default `:8080`, behind HTTPS-terminating LB with Stripe-IP
  allowlist): `/webhooks/payment-gateway`, `/healthz`
- **Internal** (default `:9090`, VPC-only, mTLS / service mesh): everything
  else — `/signup`, `/me`, `/credit-packages`, `/credit-purchases`,
  `/credits/balance`, `/credits/consume`, `/credits/ledger`, `/healthz`,
  `/test/gateway/fire-webhook` (dev only)

The credit system is a backend service consumed by a BFF / API gateway. The
public surface is intentionally tiny — only Stripe webhooks need to reach us
from outside our trust boundary.

Content-Type: `application/json`. Timestamps: RFC 3339 UTC. IDs: UUIDv7.
Money: integer cents. Credits: integer units.

**Auth:** `X-User-Id` header (must reference a user created via `/signup` —
the middleware looks up only, never creates). Webhook uses HMAC instead.

**Error envelope:**
```json
{ "error": { "code": "...", "message": "...", "details": {...|null} } }
```

**Replay header:** idempotent replays carry `Idempotent-Replayed: true` with
byte-identical body.

---

## POST /signup

Register a user. **Only endpoint that creates users.**

| | |
|---|---|
| Auth | none |
| Body | `{"external_id": string(1-256)}` |
| 201 | `{"user_id": uuid, "external_id": string}` |
| Errors | 400 `invalid_request`, 409 `user_already_exists`, 413 `body_too_large` |

Side effect: creates a `users` row + a `credit_accounts` row (balance=0) in one TX.

---

## GET /me

| | |
|---|---|
| Auth | `X-User-Id` |
| 200 | `{"user_id": uuid, "external_id": string}` |
| Errors | 400 `missing_user_id`, 401 `user_not_found` |

---

## GET /credit-packages

List active catalog packages.

| | |
|---|---|
| Auth | none |
| 200 | `[{"id": uuid, "name": string, "credits": int64, "price_cents": int64, "currency": "USD", "active": true}]` |

Sorted by `price_cents` asc.

---

## POST /credit-purchases

Create pending purchase + gateway payment intent. **Idempotent on `Idempotency-Key`.**

| | |
|---|---|
| Auth | `X-User-Id`, `Idempotency-Key` |
| Body | `{"credit_package_id": uuid}` |
| 201 | `{"purchase_id": uuid, "status": "pending", "gateway_payment_id": string, "client_secret": string, "package": {"id": uuid, "name": string, "credits": int64, "price_cents": int64, "currency": string}}` |
| 200 | same body as 201, with `Idempotent-Replayed: true` |
| Errors | 400 `missing_user_id`/`missing_idempotency_key`/`invalid_request`, 401 `user_not_found`, 404 `package_not_found`, 413 `body_too_large`, 422 `idempotency_body_mismatch`, 429 `rate_limited` |

Idempotency: same key + same body → replay. Same key + different body → 422.

---

## POST /webhooks/payment-gateway

Receive payment events. **Exact-once on `event_id`.**

| | |
|---|---|
| Auth | `X-Timestamp` (unix seconds), `X-Signature` (hex HMAC-SHA256) |
| Body | `{"event_id": string, "event_type": "payment_succeeded"\|"payment_failed", "data": {"gateway_payment_id": string}}` |
| 200 | `{}` (signature OK, event handled or idempotent no-op) |
| Errors | 401 `bad_signature`/`stale_timestamp`, 500 `internal_error` (gateway should retry), 503 `orphan_webhook` (purchase not yet visible; gateway should retry) |

Signature: `hex(HMAC-SHA256(secret, "<unix_ts>." + raw_body))`. Tolerance ±300s.

State machine: `pending → succeeded | failed`. Illegal transitions are idempotent no-ops. Unknown event types are recorded with `processed_at = NULL` so future code can replay.

---

## GET /credits/balance

| | |
|---|---|
| Auth | `X-User-Id` |
| 200 | `{"balance": int64}` |
| Errors | 400 `missing_user_id`, 401 `user_not_found` |

---

## POST /credits/consume

Atomic check-and-deduct. **Idempotent on `request_id`** + body-hash protected.

| | |
|---|---|
| Auth | `X-User-Id` |
| Body | `{"request_id": string, "service": string, "credits": int64 (>0), "metadata": object?}` |
| 200 approved | `{"request_id": string, "status": "approved", "balance_after": int64, "ledger_entry_id": uuid}` |
| 200 replay | same body, with `Idempotent-Replayed: true` |
| 402 rejected | `{"request_id": string, "status": "rejected", "error": {"code": "insufficient_credits", "message": string, "available": int64, "requested": int64}}` (also byte-identical on replay) |
| Errors | 400 `missing_user_id`/`invalid_request`, 401 `user_not_found`, 413 `body_too_large`, 422 `idempotency_body_mismatch`, 429 `rate_limited` |

Concurrent consumes by same user serialize on `FOR UPDATE` on the account row; different users fully parallel.

---

## POST /credits/reserve

Reserve `max_credits` for an LLM-style pay-as-you-go call. Writes a `hold`
ledger entry; balance drops immediately. Idempotent on `request_id`.

| | |
|---|---|
| Auth | `X-User-Id` |
| Body | `{"request_id": string, "service": string, "max_credits": int64 (>0), "ttl_seconds": int?}` |
| 201 | `{"reservation_id": uuid, "status": "held", "max_credits": int64, "expires_at": string, "balance_after": int64}` |
| 200 | replay (same request_id) — body mirrors current reservation state |
| 402 | `{"request_id": string, "status": "rejected", "error": {"code": "insufficient_credits", "available": int64, "requested": int64}}` |
| Errors | 400 `missing_user_id`/`invalid_request`, 401 `user_not_found`, 413 `body_too_large` |

`ttl_seconds` defaults to 1800 (30 min). Expired holds are released by the reaper.

---

## POST /credits/settle

Finalize a reservation with the actual cost. Refunds the unused portion via a
`settle` ledger entry. Idempotent on `reservation_id` (state machine).

| | |
|---|---|
| Auth | `X-User-Id` |
| Body | `{"reservation_id": uuid, "actual_credits": int64 (≥0)}` |
| 200 | `{"reservation_id": uuid, "status": "settled", "max_credits": int64, "actual_credits": int64, "refunded": int64, "balance_after": int64}` |
| 200 (replay) | current reservation state if already settled/released/expired |
| Errors | 400 `invalid_request`, 401 `user_not_found`, 403 `reservation_foreign_user`, 404 `reservation_not_found`, 413 `body_too_large` |

`actual_credits > max_credits` is capped at `max_credits` (defensive; LLM proxy is expected to enforce upstream).

---

## POST /credits/release

Cancel a reservation. Refunds the full hold via a `release` ledger entry.
Idempotent (same state machine as settle).

| | |
|---|---|
| Auth | `X-User-Id` |
| Body | `{"reservation_id": uuid, "reason": string?}` |
| 200 | `{"reservation_id": uuid, "status": "released", "refunded": int64, "balance_after": int64}` |
| 200 (replay) | if already terminal |
| Errors | 400 `invalid_request`, 401 `user_not_found`, 403 `reservation_foreign_user`, 404 `reservation_not_found` |

---

## GET /credits/ledger

| | |
|---|---|
| Auth | `X-User-Id` |
| Query | `limit` int (default 50, max 200), `cursor` string (opaque, from prior `next_cursor`) |
| 200 | `{"entries": [{"id": uuid, "amount": int64 (signed), "entry_type": "grant"\|"consume"\|"refund"\|"adjustment"\|"hold"\|"settle"\|"release", "reference_type": string, "reference_id": uuid, "balance_after": int64, "created_at": string}], "next_cursor": string\|null}` |
| Errors | 400 `missing_user_id`/`invalid_request` (bad cursor), 401 `user_not_found` |

Newest-first. Cursor encodes `(created_at, id)`.

---

## GET /healthz

| | |
|---|---|
| Auth | none |
| 200 | `ok` (text/plain) |

---

## POST /test/gateway/fire-webhook  (dev/test only)

Drive a signed webhook event back at our own server. **Only mounted when `ENV != production`.**

| | |
|---|---|
| Auth | none |
| Body | `{"payment_id": string, "event_type": "payment_succeeded"\|"payment_failed", "event_id": string?}` |
| 200 | `{"event_id": string, "upstream_status": int, "upstream_replay": bool}` |
| Errors | 400 `invalid_request`, 500 `internal_error` |

`upstream_status` carries the actual status the webhook handler returned (e.g. 503 on orphan event).

---

## End-to-end smoke flow

```bash
BASE=http://localhost:8080 USER=alice PKG=00000000-0000-0000-0000-000000000101

curl -s -X POST -d "{\"external_id\":\"$USER\"}" $BASE/signup
curl -s -H "X-User-Id: $USER" $BASE/me

PUR=$(curl -s -H "X-User-Id: $USER" -H "Idempotency-Key: $(uuidgen)" \
       -d "{\"credit_package_id\":\"$PKG\"}" $BASE/credit-purchases)
GPI=$(echo "$PUR" | jq -r .gateway_payment_id)

curl -s -d "{\"payment_id\":\"$GPI\",\"event_type\":\"payment_succeeded\"}" \
     $BASE/test/gateway/fire-webhook

curl -s -H "X-User-Id: $USER" $BASE/credits/balance
curl -s -H "X-User-Id: $USER" \
     -d '{"request_id":"r1","service":"chat","credits":30}' $BASE/credits/consume
curl -s -H "X-User-Id: $USER" $BASE/credits/ledger
```
