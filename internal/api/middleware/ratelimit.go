package middleware

import (
	"net/http"

	"github.com/credit-system/mvp/internal/domain"
	lru "github.com/hashicorp/golang-lru/v2"
	"golang.org/x/time/rate"
)

// RateLimit is a per-user token bucket backed by an LRU cache. Capacity is
// the hard upper bound on tracked buckets; once full, the least-recently-used
// bucket is evicted on the next insert — no periodic scan, no unbounded growth.
//
// Each user gets `burst` tokens that refill at `rps` per second. Different
// users are independent.
//
// Production note: this is in-process memory and per-instance. For
// multi-instance deployments move to Redis (or accept that limits are
// per-instance, which is often the right trade-off for simplicity).
type RateLimit struct {
	rps     rate.Limit
	burst   int
	buckets *lru.Cache[string, *rate.Limiter]
}

// NewRateLimit returns a limiter with capacity for `capacity` distinct users.
// Picking capacity: 10× expected concurrent active users is a safe default.
// Hitting the cap evicts the least-recently-used bucket (which is exactly
// what you want — inactive users lose state first).
func NewRateLimit(perSecond float64, burst, capacity int) (*RateLimit, error) {
	c, err := lru.New[string, *rate.Limiter](capacity)
	if err != nil {
		return nil, err
	}
	return &RateLimit{
		rps:     rate.Limit(perSecond),
		burst:   burst,
		buckets: c,
	}, nil
}

func (rl *RateLimit) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := r.Header.Get(domain.HeaderUserID)
			if key == "" {
				// Unauthenticated path or pre-auth — let it through; the
				// auth middleware will 400/401 as appropriate.
				next.ServeHTTP(w, r)
				return
			}
			if !rl.allow(key) {
				w.Header().Set("Retry-After", "1")
				writeErr(w, http.StatusTooManyRequests, "rate_limited",
					"too many requests")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (rl *RateLimit) allow(key string) bool {
	// Get touches the entry's LRU position; Add evicts the LRU tail if full.
	// Both are O(1) — no scan anywhere.
	if lim, ok := rl.buckets.Get(key); ok {
		return lim.Allow()
	}
	lim := rate.NewLimiter(rl.rps, rl.burst)
	rl.buckets.Add(key, lim)
	return lim.Allow()
}
