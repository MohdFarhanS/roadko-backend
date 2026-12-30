package handler

import (
	"log/slog"
	"net/http"

	"github.com/roadko/roadko-backend/internal/service"
)

// UnsubscribeHandler serves GET /api/v1/public/unsubscribe?token=.
type UnsubscribeHandler struct {
	unsubscribes *service.UnsubscribeService
	logger       *slog.Logger
}

// NewUnsubscribeHandler constructs an UnsubscribeHandler.
func NewUnsubscribeHandler(unsubscribes *service.UnsubscribeService, logger *slog.Logger) *UnsubscribeHandler {
	return &UnsubscribeHandler{
		unsubscribes: unsubscribes,
		logger:       logger,
	}
}

// Unsubscribe handles GET /api/v1/public/unsubscribe?token=.
func (h *UnsubscribeHandler) Unsubscribe(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	res, err := h.unsubscribes.UnsubscribeByToken(r.Context(), token)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, res, nil)
}
