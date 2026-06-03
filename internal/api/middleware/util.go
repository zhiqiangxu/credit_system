package middleware

import (
	"encoding/json"
	"net/http"

	"github.com/credit-system/mvp/internal/repo"
)

// poolExecer is the subset of *pgxpool.Pool we need here. Declared locally to
// keep middleware decoupled from pgx specifics.
type poolExecer = repo.DBTX

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{"code": code, "message": msg},
	})
	_, _ = w.Write(body)
}
