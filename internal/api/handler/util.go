package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/credit-system/mvp/internal/api/middleware"
	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/service"
)

// readBody reads the request body with an explicit size cap. Uses
// http.MaxBytesReader so requests larger than `max` surface as a typed
// ErrBodyTooLarge (413) instead of being silently truncated.
func readBody(r *http.Request, max int64) ([]byte, error) {
	if max <= 0 {
		max = 1 << 20
	}
	r.Body = http.MaxBytesReader(nil, r.Body, max)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, domain.ErrBodyTooLarge
		}
		return nil, fmt.Errorf("read body: %w", err)
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}

func decodeJSON(body []byte, dst any) error {
	if len(body) == 0 {
		return fmt.Errorf("empty body")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// writeResult writes a service.Result to the HTTP response.
func writeResult(w http.ResponseWriter, res service.Result) {
	w.Header().Set("Content-Type", "application/json")
	if res.Replayed {
		w.Header().Set(domain.HeaderIdempotentReplay, "true")
	}
	w.WriteHeader(res.Status)
	_, _ = w.Write(res.Body)
}

// writeErr maps a service-layer error to HTTP. Structured logging is used for
// any 500 — the request-scoped logger (with request_id) is pulled from ctx.
func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	status, code, msg, details := classify(err)
	if status == http.StatusInternalServerError {
		middleware.LoggerFromCtx(r.Context()).Error("handler 5xx",
			"error", err,
			"method", r.Method,
			"path", r.URL.Path,
		)
	}
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"code": code, "message": msg, "details": details,
		},
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func classify(err error) (int, string, string, map[string]any) {
	switch {
	case errors.Is(err, domain.ErrMissingUserID):
		return http.StatusBadRequest, "missing_user_id", err.Error(), nil
	case errors.Is(err, domain.ErrMissingIdempotencyKey):
		return http.StatusBadRequest, "missing_idempotency_key", err.Error(), nil
	case errors.Is(err, domain.ErrInvalidRequest):
		return http.StatusBadRequest, "invalid_request", err.Error(), nil
	case errors.Is(err, domain.ErrUserNotFound):
		return http.StatusUnauthorized, "user_not_found", err.Error(), nil
	case errors.Is(err, domain.ErrUserAlreadyExists):
		return http.StatusConflict, "user_already_exists", err.Error(), nil
	case errors.Is(err, domain.ErrBadSignature):
		return http.StatusUnauthorized, "bad_signature", err.Error(), nil
	case errors.Is(err, domain.ErrStaleTimestamp):
		return http.StatusUnauthorized, "stale_timestamp", err.Error(), nil
	case errors.Is(err, domain.ErrIdempotencyBodyMismatch):
		return http.StatusUnprocessableEntity, "idempotency_body_mismatch", err.Error(), nil
	case errors.Is(err, domain.ErrIdempotencyInFlight):
		return http.StatusConflict, "idempotency_in_flight", err.Error(), nil
	case errors.Is(err, domain.ErrPackageNotFound):
		return http.StatusNotFound, "package_not_found", err.Error(), nil
	case errors.Is(err, domain.ErrPurchaseNotFound):
		return http.StatusNotFound, "purchase_not_found", err.Error(), nil
	case errors.Is(err, domain.ErrOrphanWebhook):
		return http.StatusServiceUnavailable, "orphan_webhook", err.Error(), nil
	case errors.Is(err, domain.ErrBodyTooLarge):
		return http.StatusRequestEntityTooLarge, "body_too_large", err.Error(), nil
	case errors.Is(err, domain.ErrReservationNotFound):
		return http.StatusNotFound, "reservation_not_found", err.Error(), nil
	case errors.Is(err, domain.ErrReservationNotHeld):
		return http.StatusConflict, "reservation_not_held", err.Error(), nil
	case errors.Is(err, domain.ErrReservationForeignUser):
		return http.StatusForbidden, "reservation_foreign_user", err.Error(), nil
	}
	return http.StatusInternalServerError, "internal_error", "internal error", nil
}
