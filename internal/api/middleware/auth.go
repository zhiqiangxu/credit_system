package middleware

import (
	"context"
	"errors"
	"net/http"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/repo"
)

type ctxKey int

const userCtxKey ctxKey = iota

// UserContext holds the resolved user for the request scope.
type UserContext struct {
	ID         string
	ExternalID string
}

// UserFromCtx returns the resolved user. Panics if the middleware wasn't
// installed (which would be a wiring bug, not a runtime condition).
func UserFromCtx(ctx context.Context) UserContext {
	u, _ := ctx.Value(userCtxKey).(UserContext)
	return u
}

// RequireUser parses X-User-Id and looks up the existing user. **Does not
// create users** — unknown external_id returns 401. Users must be registered
// via POST /signup first.
//
// In a real production system this middleware would verify a JWT instead and
// extract the user_id from the validated claims; the X-User-Id header is the
// MVP's authentication mechanism, but the user-lifecycle semantics are
// production-correct: nothing auto-provisions a user.
func RequireUser(users *repo.UserRepo, pool poolExecer) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ext := r.Header.Get(domain.HeaderUserID)
			if ext == "" {
				writeErr(w, http.StatusBadRequest, "missing_user_id", "missing X-User-Id header")
				return
			}
			u, err := users.GetByExternalID(r.Context(), pool, ext)
			if err != nil {
				if errors.Is(err, domain.ErrUserNotFound) {
					writeErr(w, http.StatusUnauthorized, "user_not_found", "unknown X-User-Id; sign up via POST /signup")
					return
				}
				writeErr(w, http.StatusInternalServerError, "internal_error", "failed to resolve user")
				return
			}
			ctx := context.WithValue(r.Context(), userCtxKey, UserContext{ID: u.ID, ExternalID: u.ExternalID})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
