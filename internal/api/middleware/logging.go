package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/credit-system/mvp/internal/domain"
	"github.com/google/uuid"
)

type logCtxKey int

const loggerCtxKey logCtxKey = iota

// LoggerFromCtx returns the request-scoped logger (with request_id pre-bound).
// Returns a no-op fallback if the logging middleware wasn't installed — caller
// code never has to nil-check.
func LoggerFromCtx(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(loggerCtxKey).(*slog.Logger); ok && l != nil {
		return l
	}
	return slog.New(slog.NewTextHandler(discardWriter{}, nil))
}

type discardWriter struct{}

func (discardWriter) Write(b []byte) (int, error) { return len(b), nil }

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusWriter) WriteHeader(s int) { w.status = s; w.ResponseWriter.WriteHeader(s) }
func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

// RequestLogging installs a per-request structured logger on the context
// (pre-bound with request_id) and emits an access-log line at end-of-request.
func RequestLogging(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqID := r.Header.Get(domain.HeaderRequestID)
			if reqID == "" {
				reqID = uuid.NewString()
			}
			w.Header().Set(domain.HeaderRequestID, reqID)
			reqLog := log.With("request_id", reqID)
			ctx := context.WithValue(r.Context(), loggerCtxKey, reqLog)
			sw := &statusWriter{ResponseWriter: w}
			start := time.Now()
			next.ServeHTTP(sw, r.WithContext(ctx))
			reqLog.Info("http",
				"method", r.Method,
				"path", r.URL.Path,
				"status", sw.status,
				"bytes", sw.bytes,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		})
	}
}
