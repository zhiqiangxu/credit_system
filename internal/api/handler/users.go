package handler

import (
	"encoding/json"
	"net/http"

	"github.com/credit-system/mvp/internal/api/middleware"
)

type Users struct{}

func NewUsers() *Users { return &Users{} }

func (h *Users) Me(w http.ResponseWriter, r *http.Request) {
	u := middleware.UserFromCtx(r.Context())
	body, _ := json.Marshal(map[string]any{
		"user_id":     u.ID,
		"external_id": u.ExternalID,
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
