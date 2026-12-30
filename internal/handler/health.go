package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/roadko/roadko-backend/internal/repository"
)

// HealthResponse is the data payload returned by GET /api/v1/health.
type HealthResponse struct {
	Status    string `json:"status"`
	Database  string `json:"database"`
	Timestamp string `json:"timestamp"`
}

// HealthHandler serves health and readiness checks for the API and PostgreSQL.
type HealthHandler struct {
	db  repository.HealthChecker
	now func() time.Time
}

// NewHealthHandler creates a HealthHandler backed by the given HealthChecker.
func NewHealthHandler(db repository.HealthChecker) *HealthHandler {
	return &HealthHandler{
		db:  db,
		now: time.Now,
	}
}

// Health verifies database connectivity and returns the standard API health envelope.
func (h *HealthHandler) Health(w http.ResponseWriter, r *http.Request) {
	if h.db == nil {
		WriteError(w, http.StatusServiceUnavailable, "service_unavailable", "Database connection unavailable")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	if err := h.db.Ping(ctx); err != nil {
		WriteError(w, http.StatusServiceUnavailable, "service_unavailable", "Database connection unavailable")
		return
	}

	WriteJSON(w, http.StatusOK, HealthResponse{
		Status:    "ok",
		Database:  "up",
		Timestamp: h.now().UTC().Format(time.RFC3339),
	}, nil)
}
