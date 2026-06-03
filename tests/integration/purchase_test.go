package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/credit-system/mvp/internal/domain"
)

// R1: two purchase requests with the same Idempotency-Key + body result in
// exactly one purchase row and one gateway attempt; both responses are
// byte-identical; the second carries Idempotent-Replayed: true.
func TestPurchase_DuplicateIdempotencyKey_CreatesOne(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-r1"
	const idem = "idem-r1"
	e.mustSignUp(user)

	a := e.createPurchase(user, idem, pkgStarterID)
	if a.Status != http.StatusCreated {
		t.Fatalf("first request: status=%d body=%s", a.Status, a.Body)
	}
	if a.Headers.Get(domain.HeaderIdempotentReplay) == "true" {
		t.Fatal("first response should NOT be marked replayed")
	}

	b := e.createPurchase(user, idem, pkgStarterID)
	if b.Status != http.StatusCreated {
		t.Fatalf("second request: status=%d body=%s", b.Status, b.Body)
	}
	if b.Headers.Get(domain.HeaderIdempotentReplay) != "true" {
		t.Fatal("second response must be marked replayed")
	}
	if !bytes.Equal(a.Body, b.Body) {
		t.Fatalf("bodies differ:\n  a=%s\n  b=%s", a.Body, b.Body)
	}

	if got := e.countRows("credit_purchases", "user_id = (SELECT id FROM users WHERE external_id=$1)", user); got != 1 {
		t.Fatalf("expected 1 purchase row, got %d", got)
	}
	if got := e.countRows("payment_gateway_attempts", "purchase_id IN (SELECT id FROM credit_purchases WHERE user_id=(SELECT id FROM users WHERE external_id=$1))", user); got != 1 {
		t.Fatalf("expected 1 gateway attempt, got %d", got)
	}
}

// E1: same Idempotency-Key + DIFFERENT body → 422.
func TestPurchase_SameKey_DifferentBody_Returns422(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-e1"
	const idem = "idem-e1"
	e.mustSignUp(user)

	first := e.createPurchase(user, idem, pkgStarterID)
	if first.Status != http.StatusCreated {
		t.Fatalf("first: %d %s", first.Status, first.Body)
	}

	second := e.createPurchase(user, idem, pkgProID) // different package id = different body
	if second.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", second.Status, second.Body)
	}
	if !strings.Contains(string(second.Body), "idempotency_body_mismatch") {
		t.Fatalf("expected idempotency_body_mismatch in error body, got: %s", second.Body)
	}
}

// Sanity: purchase missing Idempotency-Key header → 400.
func TestPurchase_MissingIdempotencyKey_400(t *testing.T) {
	e := newTestEnv(t)
	e.mustSignUp("u-mk")
	r := e.httpDo("POST", "/credit-purchases",
		map[string]string{domain.HeaderUserID: "u-mk"},
		[]byte(`{"credit_package_id":"`+pkgStarterID+`"}`),
	)
	if r.Status != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", r.Status, r.Body)
	}
}

// Sanity: unknown package id → 404.
func TestPurchase_UnknownPackage_404(t *testing.T) {
	e := newTestEnv(t)
	e.mustSignUp("u-up")
	r := e.createPurchase("u-up", "idem-up", "00000000-0000-0000-0000-00000000beef")
	if r.Status != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", r.Status, r.Body)
	}
}

// Auth: unregistered X-User-Id → 401 (NO auto-provisioning).
func TestRequest_UnknownUser_Returns401(t *testing.T) {
	e := newTestEnv(t)
	r := e.httpDo("POST", "/credit-purchases",
		map[string]string{
			domain.HeaderUserID:         "never-signed-up",
			domain.HeaderIdempotencyKey: "idem-unauth",
		},
		[]byte(`{"credit_package_id":"`+pkgStarterID+`"}`),
	)
	if r.Status != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", r.Status, r.Body)
	}
	if !strings.Contains(string(r.Body), "user_not_found") {
		t.Fatalf("expected user_not_found code, got: %s", r.Body)
	}
}

// Signup: duplicate external_id → 409.
func TestSignup_Duplicate_Returns409(t *testing.T) {
	e := newTestEnv(t)
	if r := e.signUp("u-dup"); r.Status != http.StatusCreated {
		t.Fatalf("first signup: %d %s", r.Status, r.Body)
	}
	r := e.signUp("u-dup")
	if r.Status != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate, got %d: %s", r.Status, r.Body)
	}
	if !strings.Contains(string(r.Body), "user_already_exists") {
		t.Fatalf("expected user_already_exists code, got: %s", r.Body)
	}
}

// Signup: empty external_id → 400.
func TestSignup_EmptyExternalID_Returns400(t *testing.T) {
	e := newTestEnv(t)
	r := e.httpDo("POST", "/signup", nil, []byte(`{"external_id":""}`))
	if r.Status != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", r.Status, r.Body)
	}
}

// Sanity: missing X-User-Id → 400.
func TestPurchase_MissingUser_400(t *testing.T) {
	e := newTestEnv(t)
	r := e.httpDo("POST", "/credit-purchases",
		map[string]string{domain.HeaderIdempotencyKey: "x"},
		[]byte(`{"credit_package_id":"`+pkgStarterID+`"}`),
	)
	if r.Status != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", r.Status, r.Body)
	}
}

// Helper to parse a successful purchase response and pull out the gateway payment id.
func parsePurchaseResp(t *testing.T, body []byte) (purchaseID, gatewayPaymentID string) {
	t.Helper()
	var p struct {
		PurchaseID       string `json:"purchase_id"`
		GatewayPaymentID string `json:"gateway_payment_id"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("parse purchase response: %v body=%s", err, body)
	}
	return p.PurchaseID, p.GatewayPaymentID
}

func mustParsePurchaseID(t *testing.T, body []byte) string {
	t.Helper()
	id, _ := parsePurchaseResp(t, body)
	return id
}

// Reusable: ensure we can build a context once for the package.
var _ = context.Background
