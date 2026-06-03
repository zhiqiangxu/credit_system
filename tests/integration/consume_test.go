package integration

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// R3: 50 concurrent spends of 10 against a balance of 100 — exactly 10 succeed,
// 40 reject; final balance is 0; no row in the ledger had balance_after < 0.
func TestConsume_ConcurrentSpends_NeverNegative(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-r3"
	e.seedBalance(user, 100) // seedBalance now signs up internally

	const N = 50
	var approved, rejected int64
	var wg sync.WaitGroup
	wg.Add(N)
	for i := 0; i < N; i++ {
		i := i
		go func() {
			defer wg.Done()
			r := e.consume(user, fmt.Sprintf("req-r3-%d", i), "chat", 10)
			switch r.Status {
			case http.StatusOK:
				atomic.AddInt64(&approved, 1)
			case http.StatusPaymentRequired:
				atomic.AddInt64(&rejected, 1)
			default:
				t.Errorf("unexpected status %d: %s", r.Status, r.Body)
			}
		}()
	}
	wg.Wait()

	if approved != 10 || rejected != 40 {
		t.Fatalf("expected (approved=10, rejected=40), got (%d, %d)", approved, rejected)
	}
	if b := e.balance(user); b != 0 {
		t.Fatalf("expected balance=0, got %d", b)
	}
	if e.minBalanceAfter(user) < 0 {
		t.Fatalf("at least one ledger row had balance_after < 0")
	}
	// Invariant: SUM(amount) == account.balance.
	sum := e.ledgerSum(user)
	acct := e.accountBalance(user)
	if sum != acct {
		t.Fatalf("invariant violated: SUM(amount)=%d != account.balance=%d", sum, acct)
	}
}

// R4: insufficient credits → 402 with structured error.
func TestConsume_InsufficientCredits_Rejected(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-r4"
	e.seedBalance(user, 5)

	r := e.consume(user, "req-r4", "chat", 10)
	if r.Status != http.StatusPaymentRequired {
		t.Fatalf("expected 402, got %d: %s", r.Status, r.Body)
	}
	if !strings.Contains(string(r.Body), `"code":"insufficient_credits"`) {
		t.Fatalf("expected insufficient_credits code, got: %s", r.Body)
	}
	if !strings.Contains(string(r.Body), `"available":5`) ||
		!strings.Contains(string(r.Body), `"requested":10`) {
		t.Fatalf("expected available+requested in body, got: %s", r.Body)
	}
}

// R5: duplicate request_id deducts once; second call returns identical body and replay header.
func TestConsume_DuplicateRequestId_DeductsOnce(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-r5"
	e.seedBalance(user, 100)

	a := e.consume(user, "req-r5", "chat", 30)
	if a.Status != http.StatusOK {
		t.Fatalf("first consume: %d %s", a.Status, a.Body)
	}
	if a.Headers.Get("Idempotent-Replayed") != "" {
		t.Fatalf("first consume must NOT carry Idempotent-Replayed; got %q", a.Headers.Get("Idempotent-Replayed"))
	}
	b := e.consume(user, "req-r5", "chat", 30)
	if b.Status != http.StatusOK {
		t.Fatalf("second consume: %d %s", b.Status, b.Body)
	}
	if !bytes.Equal(a.Body, b.Body) {
		t.Fatalf("bodies differ:\n  a=%s\n  b=%s", a.Body, b.Body)
	}
	if b.Headers.Get("Idempotent-Replayed") != "true" {
		t.Fatal("second consume must carry Idempotent-Replayed: true")
	}
	if bal := e.balance(user); bal != 70 {
		t.Fatalf("expected balance 70, got %d", bal)
	}
	if rows := e.countRows("ledger_entries", "entry_type = 'consume' AND user_id = (SELECT id FROM users WHERE external_id=$1)", user); rows != 1 {
		t.Fatalf("expected 1 consume ledger entry, got %d", rows)
	}
}

// T1: rejected response is byte-identical on replay, even if balance changes
// between the first call and the retry. Locks in CRITICAL C2.
func TestConsume_RejectedReplay_StableAvailable(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-t1"
	e.seedBalance(user, 5)

	// First call: insufficient, rejected. Body has available=5, requested=10.
	r1 := e.consume(user, "req-t1", "chat", 10)
	if r1.Status != http.StatusPaymentRequired {
		t.Fatalf("first consume should reject: %d %s", r1.Status, r1.Body)
	}
	if !strings.Contains(string(r1.Body), `"available":5`) {
		t.Fatalf("first body should report available=5; got: %s", r1.Body)
	}

	// Grant 100 credits via the webhook flow.
	pr := e.createPurchase(user, "idem-t1", pkgStarterID) // +100
	_, gwID := parsePurchaseResp(t, pr.Body)
	if r := e.fireWebhook(gwID, "payment_succeeded", "evt-t1"); r.Status != http.StatusOK {
		t.Fatalf("grant webhook: %d", r.Status)
	}
	if bal := e.balance(user); bal != 105 {
		t.Fatalf("balance after grant should be 105, got %d", bal)
	}

	// Retry same request_id: must replay the FIRST response (available=5),
	// not a new computation based on current balance=105.
	r2 := e.consume(user, "req-t1", "chat", 10)
	if r2.Status != http.StatusPaymentRequired {
		t.Fatalf("replay should still reject: %d %s", r2.Status, r2.Body)
	}
	if !bytes.Equal(r1.Body, r2.Body) {
		t.Fatalf("replayed body must be byte-identical:\n  first: %s\n  replay: %s", r1.Body, r2.Body)
	}
	if r2.Headers.Get("Idempotent-Replayed") != "true" {
		t.Fatal("replay must set Idempotent-Replayed: true")
	}
}

// T2: same request_id + different credits → 422. Locks in HIGH H1.
func TestConsume_SameRequestId_DifferentBody_Returns422(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-t2"
	e.seedBalance(user, 100)

	r1 := e.consume(user, "req-t2", "chat", 10)
	if r1.Status != http.StatusOK {
		t.Fatalf("first consume: %d %s", r1.Status, r1.Body)
	}
	r2 := e.consume(user, "req-t2", "chat", 999) // different credits
	if r2.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on body mismatch, got %d: %s", r2.Status, r2.Body)
	}
	if !strings.Contains(string(r2.Body), "idempotency_body_mismatch") {
		t.Fatalf("expected idempotency_body_mismatch code: %s", r2.Body)
	}
	// Balance must reflect only the first spend (10), NOT 10 + 999.
	if b := e.balance(user); b != 90 {
		t.Fatalf("balance should be 90 (only first consume applied), got %d", b)
	}
}

// E5: a grant via webhook racing with 50 concurrent consumes; final invariant holds.
func TestConsume_ConcurrentSpends_AndGrant(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-e5"
	e.seedBalance(user, 500) // signs up + seeds

	// Kick off a purchase + webhook concurrently with spends.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		pr := e.createPurchase(user, "idem-e5", pkgStarterID) // +100 credits when webhook fires
		if pr.Status != http.StatusCreated {
			t.Errorf("purchase: %d %s", pr.Status, pr.Body)
			return
		}
		_, gwID := parsePurchaseResp(t, pr.Body)
		r := e.fireWebhook(gwID, "payment_succeeded", "evt-e5")
		if r.Status != http.StatusOK {
			t.Errorf("webhook: %d %s", r.Status, r.Body)
		}
	}()

	const N = 50
	var approved int64
	for i := 0; i < N; i++ {
		wg.Add(1)
		i := i
		go func() {
			defer wg.Done()
			r := e.consume(user, fmt.Sprintf("req-e5-%d", i), "chat", 10)
			if r.Status == http.StatusOK {
				atomic.AddInt64(&approved, 1)
			}
		}()
	}
	wg.Wait()

	// 500 seed + 100 grant = 600 max credit; 50 spends × 10 = 500 max debit.
	// Final balance should equal 600 - 10*approved (approved between 50 if all hit).
	bal := e.balance(user)
	sum := e.ledgerSum(user)
	acct := e.accountBalance(user)
	if sum != acct {
		t.Fatalf("invariant: SUM(amount)=%d, acct.balance=%d", sum, acct)
	}
	if bal != sum {
		t.Fatalf("balance vs sum mismatch: bal=%d sum=%d", bal, sum)
	}
	if e.minBalanceAfter(user) < 0 {
		t.Fatal("ledger had balance_after < 0")
	}
}
