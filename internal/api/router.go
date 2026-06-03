package api

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/credit-system/mvp/internal/api/handler"
	"github.com/credit-system/mvp/internal/api/middleware"
	"github.com/credit-system/mvp/internal/repo"
	"github.com/go-chi/chi/v5"
)

// Deps bundles everything the routers need. Both NewPublicRouter and
// NewInternalRouter consume the same Deps; they differ only in which routes
// they mount.
type Deps struct {
	Repos          *repo.Repos
	UsersH         *handler.Users
	SignupH        *handler.Signup
	PurchasesH     *handler.Purchases
	CreditsH       *handler.Credits
	ReservationsH  *handler.Reservations
	WebhooksH      *handler.Webhooks
	TestGatewayH   *handler.TestGateway // nil in production
	RateLimiter    *middleware.RateLimit
	Log            *slog.Logger
}

// NewPublicRouter is the externally-reachable surface. Bound to the public
// listener, fronted by an HTTPS-terminating LB with strict IP allowlist for
// the webhook path (Stripe IPs). Intentionally tiny: only the endpoints that
// MUST be reachable from outside our trust boundary live here.
//
// Everything user-facing (signup, /me, /credit-purchases, balances, etc.) is
// the BFF/API-gateway's job to translate — those endpoints are on the
// internal listener.
func NewPublicRouter(d Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recover(d.Log))
	r.Use(middleware.RequestLogging(d.Log.With("listener", "public")))

	r.Get("/healthz", healthHandler)

	// Webhook: HMAC-authenticated. The only inbound traffic from outside our
	// trust boundary that's authenticated cryptographically instead of via
	// network position.
	r.Post("/webhooks/payment-gateway", d.WebhooksH.Receive)

	return r
}

// NewInternalRouter is the VPC-only surface. All business endpoints live here
// — the credit system is a service that BFFs and other services consume; it
// doesn't directly face end users. Production: VPC-only, mTLS / service mesh
// / network policy enforced.
func NewInternalRouter(d Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recover(d.Log))
	r.Use(middleware.RequestLogging(d.Log.With("listener", "internal")))

	r.Get("/healthz", healthHandler)

	// Public catalog read; no auth required to list available packages.
	r.Get("/credit-packages", listPackagesHandler(d))

	// Signup: BFF calls this after running its own captcha/email-verification
	// / SSO flow. Unauthenticated at this layer.
	r.Post("/signup", d.SignupH.Register)

	// All other endpoints: rate-limit per X-User-Id, then require user lookup.
	r.Group(func(r chi.Router) {
		if d.RateLimiter != nil {
			r.Use(d.RateLimiter.Middleware())
		}
		r.Use(middleware.RequireUser(d.Repos.Users, d.Repos.Pool))
		r.Get("/me", d.UsersH.Me)
		r.Post("/credit-purchases", d.PurchasesH.Create)
		r.Get("/credits/balance", d.CreditsH.Balance)
		r.Post("/credits/consume", d.CreditsH.Consume)
		r.Get("/credits/ledger", d.CreditsH.Ledger)
		if d.ReservationsH != nil {
			r.Post("/credits/reserve", d.ReservationsH.Reserve)
			r.Post("/credits/settle", d.ReservationsH.Settle)
			r.Post("/credits/release", d.ReservationsH.Release)
		}
	})

	// Test fixture: only mounted when ENV != production. Drives signed
	// webhook events back at the public listener.
	if d.TestGatewayH != nil {
		r.Post("/test/gateway/fire-webhook", d.TestGatewayH.Fire)
	}

	return r
}

func healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func listPackagesHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		pkgs, err := d.Repos.Packages.ListActive(req.Context(), d.Repos.Pool)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(pkgs)
	}
}
