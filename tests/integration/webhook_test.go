package integration

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/gateway/mock"
)

// R2: duplicate webhook for the same payment grants credits exactly once.
func TestWebhook_DuplicateEvent_GrantsOnce(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-r2"
	e.mustSignUp(user)

	pr := e.createPurchase(user, "idem-r2", pkgStarterID)
	if pr.Status != http.StatusCreated {
		t.Fatalf("create purchase: %d %s", pr.Status, pr.Body)
	}
	_, gwID := parsePurchaseResp(t, pr.Body)

	r1 := e.fireWebhook(gwID, domain.EventPaymentSucceeded, "evt-dup-1")
	if r1.Status != http.StatusOK {
		t.Fatalf("first webhook: %d %s", r1.Status, r1.Body)
	}
	r2 := e.fireWebhook(gwID, domain.EventPaymentSucceeded, "evt-dup-1") // same event_id
	if r2.Status != http.StatusOK {
		t.Fatalf("dup webhook: %d %s", r2.Status, r2.Body)
	}

	if got := e.countRows("payment_events", "event_id = $1", "evt-dup-1"); got != 1 {
		t.Fatalf("expected 1 payment_event row, got %d", got)
	}
	if got := e.countRows("ledger_entries", "entry_type = 'grant' AND user_id = (SELECT id FROM users WHERE external_id=$1)", user); got != 1 {
		t.Fatalf("expected 1 grant ledger entry, got %d", got)
	}
	if b := e.balance(user); b != 100 {
		t.Fatalf("expected balance 100, got %d", b)
	}
}

// E2: bad signature → 401, no event row, no ledger row.
func TestWebhook_BadSignature_Rejected(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-e2"
	e.mustSignUp(user)
	pr := e.createPurchase(user, "idem-e2", pkgStarterID)
	_, gwID := parsePurchaseResp(t, pr.Body)

	// Build a valid event body but sign it with the WRONG secret.
	payload := fmt.Sprintf(`{"event_id":"evt-bad","event_type":%q,"data":{"gateway_payment_id":%q}}`,
		domain.EventPaymentSucceeded, gwID)
	ts := time.Now()
	badSig := mock.Sign([]byte("WRONG"), ts, []byte(payload))

	r := e.httpDo("POST", "/webhooks/payment-gateway", map[string]string{
		domain.HeaderWebhookTimestamp: strconv.FormatInt(ts.Unix(), 10),
		domain.HeaderWebhookSignature: badSig,
	}, []byte(payload))
	if r.Status != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", r.Status, r.Body)
	}
	if got := e.countRows("payment_events", "event_id = $1", "evt-bad"); got != 0 {
		t.Fatalf("expected 0 payment_event rows, got %d", got)
	}
	if got := e.countRows("ledger_entries", "user_id = (SELECT id FROM users WHERE external_id=$1)", user); got != 0 {
		t.Fatalf("expected 0 ledger rows, got %d", got)
	}
}

// E3: stale timestamp → 401.
func TestWebhook_StaleTimestamp_Rejected(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-e3"
	e.mustSignUp(user)
	pr := e.createPurchase(user, "idem-e3", pkgStarterID)
	_, gwID := parsePurchaseResp(t, pr.Body)

	payload := fmt.Sprintf(`{"event_id":"evt-stale","event_type":%q,"data":{"gateway_payment_id":%q}}`,
		domain.EventPaymentSucceeded, gwID)
	stale := time.Now().Add(-10 * time.Minute) // > 5 min tolerance
	sig := mock.Sign([]byte(testWebhookSecret), stale, []byte(payload))

	r := e.httpDo("POST", "/webhooks/payment-gateway", map[string]string{
		domain.HeaderWebhookTimestamp: strconv.FormatInt(stale.Unix(), 10),
		domain.HeaderWebhookSignature: sig,
	}, []byte(payload))
	if r.Status != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", r.Status, r.Body)
	}
	if !strings.Contains(string(r.Body), "stale_timestamp") {
		t.Fatalf("expected stale_timestamp code, got: %s", r.Body)
	}
}

// T3: orphan webhook (gateway_payment_id we've never seen) → 503 + no event
// row recorded, so a future retry can land successfully. Locks in CRITICAL C3.
func TestWebhook_OrphanEvent_Returns503AndDoesNotRecord(t *testing.T) {
	e := newTestEnv(t)

	r := e.fireWebhook("mock_pi_does_not_exist", domain.EventPaymentSucceeded, "evt-orphan")
	// fire-webhook itself returns 200 wrapping the upstream status; assert
	// upstream_status is 503.
	if r.Status != http.StatusOK {
		t.Fatalf("fire-webhook: %d %s", r.Status, r.Body)
	}
	if !strings.Contains(string(r.Body), `"upstream_status":503`) {
		t.Fatalf("expected upstream_status=503, body=%s", r.Body)
	}

	// CRITICAL: the orphan event MUST NOT have been recorded as processed,
	// because the gateway will retry and we need to be able to handle the
	// later (eventually-consistent) arrival of the purchase.
	if got := e.countRows("payment_events", "event_id = $1", "evt-orphan"); got != 0 {
		t.Fatalf("orphan event must not be recorded; got %d rows", got)
	}
}

// T4: payment_events.purchase_id is populated when the purchase is found.
// Locks in MEDIUM M25.
func TestWebhook_PaymentEvent_BindsToPurchaseID(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-t4"
	e.mustSignUp(user)
	pr := e.createPurchase(user, "idem-t4", pkgStarterID)
	_, gwID := parsePurchaseResp(t, pr.Body)
	purchaseID := mustParsePurchaseID(t, pr.Body)

	if r := e.fireWebhook(gwID, domain.EventPaymentSucceeded, "evt-t4"); r.Status != http.StatusOK {
		t.Fatalf("webhook: %d", r.Status)
	}

	const q = `SELECT purchase_id FROM payment_events WHERE event_id = $1`
	var pid *string
	if err := e.pool.QueryRow(t.Context(), q, "evt-t4").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if pid == nil || *pid != purchaseID {
		t.Fatalf("expected payment_events.purchase_id=%s, got %v", purchaseID, pid)
	}
}

// E4: payment_succeeded then payment_failed for the same purchase → the second
// is a no-op (state machine refuses the transition). Balance preserved.
func TestWebhook_OutOfOrderFailedAfterSucceeded_NoOp(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-e4"
	e.mustSignUp(user)
	pr := e.createPurchase(user, "idem-e4", pkgStarterID)
	_, gwID := parsePurchaseResp(t, pr.Body)

	if r := e.fireWebhook(gwID, domain.EventPaymentSucceeded, "evt-e4-ok"); r.Status != http.StatusOK {
		t.Fatalf("succeeded webhook: %d", r.Status)
	}
	if b := e.balance(user); b != 100 {
		t.Fatalf("expected balance 100 after success, got %d", b)
	}

	if r := e.fireWebhook(gwID, domain.EventPaymentFailed, "evt-e4-late-fail"); r.Status != http.StatusOK {
		t.Fatalf("late failed webhook: %d", r.Status)
	}
	if b := e.balance(user); b != 100 {
		t.Fatalf("balance should still be 100 after late failed; got %d", b)
	}
	// Check purchase status is still succeeded.
	var status string
	if err := e.pool.QueryRow(t.Context(), `SELECT status FROM credit_purchases WHERE gateway_payment_id=$1`, gwID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != string(domain.PurchaseSucceeded) {
		t.Fatalf("expected status=succeeded, got %s", status)
	}
}
