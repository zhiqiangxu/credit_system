package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func parseReserveID(t *testing.T, body []byte) string {
	t.Helper()
	var r struct {
		ReservationID string `json:"reservation_id"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatalf("parse reserve: %v body=%s", err, body)
	}
	return r.ReservationID
}

// Reserve happy path: balance drops by max_credits, returns reservation_id.
func TestReserve_HoldsCredits(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-rsv1"
	e.seedBalance(user, 100)

	r := e.reserve(user, "req-rsv1", "llm", 60, 0)
	if r.Status != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", r.Status, r.Body)
	}
	if b := e.balance(user); b != 40 {
		t.Fatalf("expected balance 40 (100-60 hold), got %d", b)
	}
}

// Reserve insufficient: rejected with 402.
func TestReserve_InsufficientCredits_Rejected(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-rsv2"
	e.seedBalance(user, 10)

	r := e.reserve(user, "req-rsv2", "llm", 100, 0)
	if r.Status != http.StatusPaymentRequired {
		t.Fatalf("expected 402, got %d: %s", r.Status, r.Body)
	}
	if !strings.Contains(string(r.Body), "insufficient_credits") {
		t.Fatalf("expected insufficient_credits, got: %s", r.Body)
	}
	if b := e.balance(user); b != 10 {
		t.Fatalf("balance should be unchanged 10, got %d", b)
	}
}

// Reserve idempotent: same request_id returns the same reservation.
func TestReserve_DuplicateRequestID_Replays(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-rsv3"
	e.seedBalance(user, 100)

	first := e.reserve(user, "req-dup", "llm", 50, 0)
	if first.Status != http.StatusCreated {
		t.Fatalf("first: %d %s", first.Status, first.Body)
	}
	rid1 := parseReserveID(t, first.Body)

	second := e.reserve(user, "req-dup", "llm", 50, 0)
	// Replay returns the original cached status (201) byte-identically — Stripe pattern.
	if second.Status != http.StatusCreated {
		t.Fatalf("second should replay original 201, got %d: %s", second.Status, second.Body)
	}
	if second.Headers.Get("Idempotent-Replayed") != "true" {
		t.Fatal("second must carry Idempotent-Replayed: true")
	}
	if !bytes.Equal(first.Body, second.Body) {
		t.Fatalf("replay body must be byte-identical:\n  first:  %s\n  second: %s", first.Body, second.Body)
	}
	rid2 := parseReserveID(t, second.Body)
	if rid1 != rid2 {
		t.Fatalf("reservation_id mismatch: %s vs %s", rid1, rid2)
	}
	// Balance should reflect only one hold.
	if b := e.balance(user); b != 50 {
		t.Fatalf("expected balance 50 (only one hold), got %d", b)
	}
}

// Same request_id + different body → 422 (Stripe-equivalent body-hash defense).
func TestReserve_SameRequestID_DifferentBody_Returns422(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-rsv-mis"
	e.seedBalance(user, 100)

	first := e.reserve(user, "req-mis", "llm", 50, 0)
	if first.Status != http.StatusCreated {
		t.Fatalf("first: %d %s", first.Status, first.Body)
	}
	// Same request_id, different max_credits → body hash differs.
	second := e.reserve(user, "req-mis", "llm", 70, 0)
	if second.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", second.Status, second.Body)
	}
	if !strings.Contains(string(second.Body), "idempotency_body_mismatch") {
		t.Fatalf("expected idempotency_body_mismatch code, got: %s", second.Body)
	}
	// Balance unchanged from first reserve only.
	if b := e.balance(user); b != 50 {
		t.Fatalf("balance should still be 50 (only first hold), got %d", b)
	}
}

// Rejected reserve replays byte-identically even after balance changes
// between attempts — `available` is frozen at the original rejection time.
func TestReserve_RejectedReplay_StableAvailable(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-rsv-rej"
	e.seedBalance(user, 5) // not enough for 50

	first := e.reserve(user, "req-rej", "llm", 50, 0)
	if first.Status != http.StatusPaymentRequired {
		t.Fatalf("first should reject: %d %s", first.Status, first.Body)
	}
	if !strings.Contains(string(first.Body), `"available":5`) {
		t.Fatalf("first body should report available=5; got: %s", first.Body)
	}

	// Top up balance to 100 via grant.
	e.seedBalance(user, 95)
	if b := e.balance(user); b != 100 {
		t.Fatalf("balance should now be 100, got %d", b)
	}

	// Retry same request_id: must replay frozen 402 with available=5, NOT
	// re-evaluate against the new balance.
	second := e.reserve(user, "req-rej", "llm", 50, 0)
	if second.Status != http.StatusPaymentRequired {
		t.Fatalf("replay should still reject: %d %s", second.Status, second.Body)
	}
	if !bytes.Equal(first.Body, second.Body) {
		t.Fatalf("replay must be byte-identical:\n  first:  %s\n  second: %s", first.Body, second.Body)
	}
	if second.Headers.Get("Idempotent-Replayed") != "true" {
		t.Fatal("replay must set Idempotent-Replayed: true")
	}
	// Balance untouched by the replay.
	if b := e.balance(user); b != 100 {
		t.Fatalf("replay must not touch balance; got %d", b)
	}
}

// Settle: actual < max → refund the difference.
func TestSettle_Refunds_Unused(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-stl1"
	e.seedBalance(user, 100)

	rr := e.reserve(user, "req-stl1", "llm", 60, 0)
	rid := parseReserveID(t, rr.Body)
	if b := e.balance(user); b != 40 {
		t.Fatalf("after reserve, balance should be 40, got %d", b)
	}

	st := e.settle(user, rid, 25)
	if st.Status != http.StatusOK {
		t.Fatalf("settle: %d %s", st.Status, st.Body)
	}
	// Refund = 60 - 25 = 35; new balance = 40 + 35 = 75
	if b := e.balance(user); b != 75 {
		t.Fatalf("after settle, balance should be 75, got %d", b)
	}
}

// Settle: actual > max → capped at max (defensive).
func TestSettle_CapsAtMax(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-stl2"
	e.seedBalance(user, 100)

	rr := e.reserve(user, "req-stl2", "llm", 30, 0)
	rid := parseReserveID(t, rr.Body)

	st := e.settle(user, rid, 999) // try to overspend
	if st.Status != http.StatusOK {
		t.Fatalf("settle: %d %s", st.Status, st.Body)
	}
	// Should be capped at 30; refund = 0; balance unchanged at 70 (100-30 hold)
	if b := e.balance(user); b != 70 {
		t.Fatalf("after settle-capped, balance should be 70, got %d", b)
	}
}

// Settle idempotent: second call replays.
func TestSettle_Idempotent(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-stl3"
	e.seedBalance(user, 100)
	rr := e.reserve(user, "req-stl3", "llm", 50, 0)
	rid := parseReserveID(t, rr.Body)

	a := e.settle(user, rid, 20)
	if a.Status != http.StatusOK {
		t.Fatalf("first settle: %d %s", a.Status, a.Body)
	}
	if a.Headers.Get("Idempotent-Replayed") != "" {
		t.Fatal("first settle must NOT carry Idempotent-Replayed")
	}
	b := e.settle(user, rid, 999) // different actual; should replay first
	if b.Status != http.StatusOK {
		t.Fatalf("second settle: %d %s", b.Status, b.Body)
	}
	if b.Headers.Get("Idempotent-Replayed") != "true" {
		t.Fatal("second settle must replay")
	}
	// Locks in C1: replay must be byte-identical (cached response_body), so
	// balance_after etc. must match the original — not get rebuilt as 0.
	if !bytes.Equal(a.Body, b.Body) {
		t.Fatalf("settle replay must be byte-identical:\n  first:  %s\n  replay: %s", a.Body, b.Body)
	}
	if !strings.Contains(string(b.Body), `"balance_after":80`) {
		t.Fatalf("replayed body must contain balance_after=80, got: %s", b.Body)
	}
	// Refund=30; final balance = 50 + 30 = 80; should not refund twice
	if bal := e.balance(user); bal != 80 {
		t.Fatalf("balance after settle replay should be 80, got %d", bal)
	}
}

// Release: full refund + first call has no Idempotent-Replayed header.
func TestRelease_FullRefund(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-rel1"
	e.seedBalance(user, 100)

	rr := e.reserve(user, "req-rel1", "llm", 70, 0)
	rid := parseReserveID(t, rr.Body)

	rl := e.releaseReservation(user, rid, "llm_failed")
	if rl.Status != http.StatusOK {
		t.Fatalf("release: %d %s", rl.Status, rl.Body)
	}
	if rl.Headers.Get("Idempotent-Replayed") != "" {
		t.Fatal("first release must NOT carry Idempotent-Replayed")
	}
	if !strings.Contains(string(rl.Body), `"balance_after":100`) {
		t.Fatalf("release body must contain balance_after=100, got: %s", rl.Body)
	}
	if b := e.balance(user); b != 100 {
		t.Fatalf("after release, balance should be 100, got %d", b)
	}
}

// Release replay: second release of the same reservation returns
// byte-identical cached body. Locks in C1.
func TestRelease_ReplayIsByteIdentical(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-rel-replay"
	e.seedBalance(user, 100)
	rr := e.reserve(user, "req-rel-replay", "llm", 40, 0)
	rid := parseReserveID(t, rr.Body)

	a := e.releaseReservation(user, rid, "")
	if a.Status != http.StatusOK {
		t.Fatalf("first release: %d %s", a.Status, a.Body)
	}
	b := e.releaseReservation(user, rid, "")
	if b.Status != http.StatusOK {
		t.Fatalf("second release: %d %s", b.Status, b.Body)
	}
	if b.Headers.Get("Idempotent-Replayed") != "true" {
		t.Fatal("second release must replay")
	}
	if !bytes.Equal(a.Body, b.Body) {
		t.Fatalf("release replay must be byte-identical:\n  first:  %s\n  replay: %s", a.Body, b.Body)
	}
	// Balance must reflect a single refund (100), not double.
	if bal := e.balance(user); bal != 100 {
		t.Fatalf("balance after release replay should be 100, got %d", bal)
	}
}

// H2: Release on someone else's reservation → 403.
func TestRelease_ForeignUser_Forbidden(t *testing.T) {
	e := newTestEnv(t)
	e.seedBalance("u-own2", 100)
	e.seedBalance("u-other2", 100)
	rr := e.reserve("u-own2", "req-frgn-rel", "llm", 50, 0)
	rid := parseReserveID(t, rr.Body)

	r := e.releaseReservation("u-other2", rid, "")
	if r.Status != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", r.Status, r.Body)
	}
}

// M2: Release on non-existent reservation → 404.
func TestRelease_Unknown_NotFound(t *testing.T) {
	e := newTestEnv(t)
	e.mustSignUp("u-404-rel")
	r := e.releaseReservation("u-404-rel", "00000000-0000-0000-0000-000000000aaa", "")
	if r.Status != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", r.Status, r.Body)
	}
}

// Settle on already-released reservation replays (state machine).
func TestSettle_AfterRelease_Replays(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-mix1"
	e.seedBalance(user, 100)
	rr := e.reserve(user, "req-mix1", "llm", 50, 0)
	rid := parseReserveID(t, rr.Body)
	if r := e.releaseReservation(user, rid, ""); r.Status != http.StatusOK {
		t.Fatalf("release: %d", r.Status)
	}

	st := e.settle(user, rid, 30)
	if st.Status != http.StatusOK {
		t.Fatalf("settle-after-release: %d %s", st.Status, st.Body)
	}
	if st.Headers.Get("Idempotent-Replayed") != "true" {
		t.Fatal("settle after release should replay state")
	}
	// Balance must be 100 (release refunded) — settle is a no-op.
	if b := e.balance(user); b != 100 {
		t.Fatalf("balance should be 100, got %d", b)
	}
}

// Foreign user: can't settle another user's reservation.
func TestSettle_ForeignUser_Forbidden(t *testing.T) {
	e := newTestEnv(t)
	e.seedBalance("u-own", 100)
	e.seedBalance("u-other", 100)
	rr := e.reserve("u-own", "req-frgn", "llm", 50, 0)
	rid := parseReserveID(t, rr.Body)

	r := e.settle("u-other", rid, 10)
	if r.Status != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", r.Status, r.Body)
	}
}

// Settle on non-existent reservation: 404.
func TestSettle_Unknown_NotFound(t *testing.T) {
	e := newTestEnv(t)
	e.mustSignUp("u-404")
	r := e.settle("u-404", "00000000-0000-0000-0000-000000000999", 1)
	if r.Status != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", r.Status, r.Body)
	}
}

// Invariant: SUM(ledger.amount) per user always equals account.balance,
// including across a reserve+settle+release mix.
func TestReservation_Invariant_BalanceMatchesLedger(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-inv-rsv"
	e.seedBalance(user, 500)

	// Reserve 100, settle 40 (refund 60)
	rr := e.reserve(user, "i1", "llm", 100, 0)
	rid := parseReserveID(t, rr.Body)
	e.settle(user, rid, 40)

	// Reserve 80, release fully
	rr2 := e.reserve(user, "i2", "llm", 80, 0)
	rid2 := parseReserveID(t, rr2.Body)
	e.releaseReservation(user, rid2, "")

	// Reserve 30, leave held
	e.reserve(user, "i3", "llm", 30, 0)

	bal := e.balance(user)
	sum := e.ledgerSum(user)
	if bal != sum {
		t.Fatalf("invariant: balance=%d, SUM(ledger)=%d", bal, sum)
	}
	if e.minBalanceAfter(user) < 0 {
		t.Fatal("balance_after went negative at some point")
	}
}

// Expired hold should be detectable (reaper-readable). We simulate by
// inserting a row with an already-past expires_at directly.
func TestReservation_ExpiredHold_DetectableByReaper(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-exp"
	e.seedBalance(user, 100)
	rr := e.reserve(user, "req-exp", "llm", 50, 0)
	rid := parseReserveID(t, rr.Body)

	// Force expires_at into the past.
	_, err := e.pool.Exec(context.Background(),
		`UPDATE credit_reservations SET expires_at = now() - interval '1 hour' WHERE id = $1`, rid)
	if err != nil {
		t.Fatal(err)
	}

	// Verify the reaper's query returns it.
	rows, err := e.pool.Query(context.Background(),
		`SELECT id FROM credit_reservations WHERE status='held' AND expires_at < now()`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if len(got) != 1 || got[0] != rid {
		t.Fatalf("expected reaper to see %s, got %v", rid, got)
	}
	_ = fmt.Sprintf // silence unused import in some builds
	_ = time.Now
}
