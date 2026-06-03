package integration

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/credit-system/mvp/internal/domain"
)

// M1: verify the public listener does NOT serve internal endpoints. This
// bypasses the test harness's `pathOnPublic` auto-routing and hits the public
// server URL directly so a routing regression (e.g. accidentally mounting
// /credits/consume on public) would be caught.
func TestPublicListener_RejectsInternalRoutes(t *testing.T) {
	e := newTestEnv(t)

	internalOnly := []struct {
		method, path string
	}{
		{"POST", "/signup"},
		{"GET", "/me"},
		{"GET", "/credit-packages"},
		{"POST", "/credit-purchases"},
		{"GET", "/credits/balance"},
		{"POST", "/credits/consume"},
		{"GET", "/credits/ledger"},
		{"POST", "/credits/reserve"},
		{"POST", "/credits/settle"},
		{"POST", "/credits/release"},
		{"POST", "/test/gateway/fire-webhook"},
	}

	for _, c := range internalOnly {
		req, err := http.NewRequest(c.method, e.public.URL+c.path, strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("%s %s: build request: %v", c.method, c.path, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(domain.HeaderUserID, "irrelevant")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: do: %v", c.method, c.path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s on public listener: expected 404/405, got %d",
				c.method, c.path, resp.StatusCode)
		}
	}

	// Sanity: public listener does serve its two intended endpoints.
	publicOK := []struct {
		method, path string
		expect       int
	}{
		{"GET", "/healthz", http.StatusOK},
		// Webhook with no body / no sig should 401, NOT 404 — proves route is mounted.
		{"POST", "/webhooks/payment-gateway", http.StatusUnauthorized},
	}
	for _, c := range publicOK {
		req, _ := http.NewRequest(c.method, e.public.URL+c.path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: do: %v", c.method, c.path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != c.expect {
			t.Errorf("%s %s on public listener: expected %d, got %d",
				c.method, c.path, c.expect, resp.StatusCode)
		}
	}
}
