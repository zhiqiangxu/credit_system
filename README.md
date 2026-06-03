# Credit System MVP

A backend MVP for a prepaid credit system. Users buy credits with real money,
website services consume them.

The grading rubric is **ledger integrity, idempotency, webhook exact-once,
safe concurrent spend** — every design decision in this repo is justified by
which of those four it directly defends. Full rationale in [DESIGN.md](DESIGN.md).

**Stack:** Go 1.25 · chi · PostgreSQL 18 (UUIDv7 keys) · pgx v5 · mock payment
gateway with HMAC-signed webhooks · Docker Compose · testcontainers-go.

---

## Quickstart

Prerequisites: Go 1.25+, Docker (running).

> **Behind a proxy?** Unset proxy env vars before any `make` target — testcontainers
> needs to pull `postgres:18-alpine` directly:
> ```bash
> unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY
> ```

```bash
# 1. Start Postgres
make up

# 2. Apply schema
make migrate            # installs golang-migrate on first run

# 3. Run the server (binds :8080 public + :9090 internal)
make run
```

In another shell:

```bash
make test               # full suite: unit + integration (~30s)
make test-integration   # just the integration suite (R1-R5 + edge cases + invariant)
make test-unit          # canonicalize + hmac unit tests
```

To tear down:
```bash
make down
```

## Configuration

All config is via env vars. See [`.env.example`](.env.example).

| Var | Default | Notes |
|---|---|---|
| `ENV` | `dev` | Set to `production` to drop the `/test/gateway/*` route |
| `PORT` | `8080` | Public listener (user-facing + webhook + healthz) |
| `INTERNAL_PORT` | `9090` | Internal listener (consume + healthz + dev fixtures) |
| `DATABASE_URL` | _required_ | `postgres://...?sslmode=disable` |
| `GATEWAY_WEBHOOK_SECRET` | _required_ | HMAC key for webhook signing/verification |
| `LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |

Pool tuning, HTTP timeouts, rate limits, and background-reaper schedules are
configurable too — see [`.env.example`](.env.example) for the full list with
defaults.

---

## API

> Full endpoint reference with request/response schemas, every error code, and
> copy-paste curl examples lives in **[API.md](API.md)**. Summary below.

All requests are JSON. Errors use the envelope:
```json
{ "error": { "code": "string", "message": "string", "details": {} } }
```
Idempotent replays carry a response header `Idempotent-Replayed: true`.

Routes are split across two listeners — see [API.md](API.md) "Listeners".
The credit system is a backend service; the public surface is intentionally
just `/webhooks/payment-gateway` + `/healthz`. All user-facing endpoints
(`/signup`, `/me`, `/credit-purchases`, `/credits/*`, etc.) live on the
internal listener and are called by the BFF / API gateway.

| Method | Path | Listener | Headers | Status codes |
|---|---|---|---|---|
| POST | `/signup`                      | internal | — | 201, 400, 409, 413 |
| GET  | `/me`                          | internal | `X-User-Id` | 200, 400, 401 |
| GET  | `/credit-packages`             | internal | — | 200 |
| POST | `/credit-purchases`            | internal | `X-User-Id`, `Idempotency-Key` | 201, 200 (replay), 400, 401, 404, 413, 422, 429 |
| POST | `/webhooks/payment-gateway`    | **public** | `X-Timestamp`, `X-Signature` | 200, 401, 503 (orphan event, retry) |
| GET  | `/credits/balance`             | internal | `X-User-Id` | 200, 401 |
| POST | `/credits/consume`             | internal | `X-User-Id` | 200, 200 (replay), 400, 401, 402, 413, 422, 429 |
| POST | `/credits/reserve`             | internal | `X-User-Id` | 201, 200 (replay), 400, 401, 402, 413 |
| POST | `/credits/settle`              | internal | `X-User-Id` | 200, 400, 401, 403, 404, 413 |
| POST | `/credits/release`             | internal | `X-User-Id` | 200, 400, 401, 403, 404 |
| GET  | `/credits/ledger`              | internal | `X-User-Id` | 200, 400 (bad cursor), 401 |
| GET  | `/healthz`                     | both | — | 200 |
| POST | `/test/gateway/fire-webhook`   | internal | — | 200 (dev/test only) |

Auth: `X-User-Id` must reference a user that was created via `POST /signup`
— the middleware looks up only, **does not auto-provision**. Unknown user → 401.

Error codes: `missing_user_id`, `missing_idempotency_key`, `invalid_request`,
`user_not_found`, `user_already_exists`, `bad_signature`, `stale_timestamp`,
`idempotency_body_mismatch`, `package_not_found`, `insufficient_credits`
(with `available`/`requested` numbers), `body_too_large`, `rate_limited`,
`orphan_webhook`, `internal_error`.

### End-to-end smoke flow

```bash
USER=u1
PKG=00000000-0000-0000-0000-000000000101   # seeded "starter_100" (100 credits, $5)

# 0. Register the user (required — no auto-provisioning)
curl -s -X POST -H 'Content-Type: application/json' \
     -d "{\"external_id\":\"$USER\"}" :8080/signup | jq

# Identify
curl -s -H "X-User-Id: $USER" :8080/me | jq

# Create a purchase (Idempotency-Key required)
PUR=$(curl -s -H "X-User-Id: $USER" -H "Idempotency-Key: $(uuidgen)" \
       -d "{\"credit_package_id\":\"$PKG\"}" \
       :8080/credit-purchases)
echo "$PUR" | jq
GPI=$(echo "$PUR" | jq -r .gateway_payment_id)

# Drive the gateway to send a payment_succeeded webhook (test-only endpoint)
curl -s -d "{\"payment_id\":\"$GPI\",\"event_type\":\"payment_succeeded\"}" \
     :8080/test/gateway/fire-webhook | jq

# Balance is now 100
curl -s -H "X-User-Id: $USER" :8080/credits/balance | jq

# Consume 10 credits (request_id must be unique per spend)
curl -s -H "X-User-Id: $USER" \
     -d '{"request_id":"r1","service":"chat","credits":10}' \
     :8080/credits/consume | jq

# Ledger shows the grant + consume
curl -s -H "X-User-Id: $USER" :8080/credits/ledger | jq
```

### Idempotency contract

| Endpoint | Client supplies | Server enforces |
|---|---|---|
| `POST /credit-purchases` | `Idempotency-Key` header | advisory lock + `idempotency_keys` row; same key + same body ⇒ replay; same key + different body ⇒ **422 idempotency_body_mismatch** |
| `POST /webhooks/payment-gateway` | `event_id` field | `UNIQUE(event_id)` on `payment_events`; duplicates ⇒ 200 no-op |
| `POST /credits/consume` | `request_id` field | `UNIQUE(user_id, request_id)`; replays return identical body (including original rejection reason) |

### Webhook signature

The mock gateway signs every event with:
```
signature = hex( HMAC-SHA256( secret,  unix_ts + "." + raw_body ) )
```
Sent as headers:
```
X-Timestamp:  1717304400
X-Signature:  6d2f8b1a...
```
Verification: constant-time HMAC compare + reject if `|now - ts| > 300s` (replay
defense).

---

## Tests

| Test | Asserts |
|---|---|
| **R1** `TestPurchase_DuplicateIdempotencyKey_CreatesOne` | 2 POSTs same key/body → 1 purchase row, 1 gateway attempt, byte-identical replays |
| **R2** `TestWebhook_DuplicateEvent_GrantsOnce` | Same `event_id` twice → 1 grant entry, balance grows once |
| **R3** `TestConsume_ConcurrentSpends_NeverNegative` | 50 concurrent spends of 10 against balance=100 → exactly 10 approved, 40 rejected, no negative ledger row, `SUM(amount)=balance` |
| **R4** `TestConsume_InsufficientCredits_Rejected` | balance=5, spend=10 → 402 with `{available, requested}` |
| **R5** `TestConsume_DuplicateRequestId_DeductsOnce` | same `request_id` ⇒ 1 ledger entry, identical replays |
| E1 | Same key + different body → 422 |
| E2 | Bad webhook signature → 401, no side effects |
| E3 | Stale timestamp → 401 |
| E4 | `failed` after `succeeded` → state-machine no-op, balance preserved |
| E5 | Concurrent grant + 50 spends → invariant holds |
| **T1** `TestConsume_RejectedReplay_StableAvailable` | rejected response is byte-identical on replay even if balance changes between calls |
| **T2** `TestConsume_SameRequestId_DifferentBody_Returns422` | same `request_id` + different `credits` ⇒ 422 (Stripe-equivalent body-hash defense) |
| **T3** `TestWebhook_OrphanEvent_Returns503AndDoesNotRecord` | unknown `gateway_payment_id` ⇒ 503 + event row not recorded (gateway retries) |
| **T4** `TestWebhook_PaymentEvent_BindsToPurchaseID` | `payment_events.purchase_id` is populated for audit traceability |
| INV | `account.balance == SUM(ledger_entries.amount)` for every user, after every test |

Plus 7 canonicalize unit tests (`internal/service/canonicalize_test.go`) covering
key ordering, whitespace, NFC unicode normalization, large-integer precision,
and integer-vs-float-literal strictness.

All integration tests use `testcontainers-go` to spin up a real PostgreSQL 18
in Docker — no `sqlmock`. Each test cleans up via `TRUNCATE ... RESTART IDENTITY`
and resets the in-memory mock-gateway cache.

---

## Project Layout

```
cmd/server                  main.go (boot + signal handling + graceful shutdown)
internal/api                chi router, middleware, handlers, error envelope
internal/service            purchase, webhook, credit, canonicalize
internal/repo               one repo per table + WithTx helper (READ COMMITTED)
internal/gateway            interface + mock implementation (HMAC sign/verify)
internal/config             env-var loader
internal/domain             types, enums (mirror of pg enums), sentinel errors
migrations                  0001_init.{up,down}.sql
tests/integration           R1-R5, E1-E5, T1-T4, INV (testcontainers)
tests/unit                  HMAC sign/verify
```

See [DESIGN.md](DESIGN.md) for transaction strategy, ledger model, LLM gateway
integration design, and production improvements.

---

## Things explicitly out of scope (per the assignment)

PCI / card storage, full auth, subscriptions, taxes, admin dashboard, refunds,
multi-currency accounting, fraud detection. See [DESIGN.md](DESIGN.md) §
"Production improvements" for the positions on each.

## Troubleshooting

- **`registry-1.docker.io: proxyconnect ... timeout`** — tests use
  testcontainers to pull `postgres:18-alpine`. Unset proxy env vars before
  `make test`:
  ```bash
  unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY
  ```
  Or pre-pull the image: `docker pull postgres:18-alpine`.
- **PG version < 18** — the migration uses `uuidv7()` which is built into
  PostgreSQL 18+. On 17 you can substitute the `pg_uuidv7` extension; on
  earlier versions, replace `uuidv7()` with `gen_random_uuid()` (UUIDv4)
  in the migration — the schema and code are agnostic to UUID version.
