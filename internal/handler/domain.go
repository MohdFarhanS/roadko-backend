package handler

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/service"
)

// DomainHandler serves public host resolution and Pro+ custom domain configuration endpoints.
type DomainHandler struct {
	domains *service.DomainService
	logger  *slog.Logger
}

// NewDomainHandler creates a new DomainHandler.
func NewDomainHandler(domains *service.DomainService, logger *slog.Logger) *DomainHandler {
	return &DomainHandler{
		domains: domains,
		logger:  logger,
	}
}

// ResolveHost handles GET /api/v1/public/resolve-host?host=.
func (h *DomainHandler) ResolveHost(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Query().Get("host")
	info, err := h.domains.ResolveHost(r.Context(), host)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}
	WriteJSON(w, http.StatusOK, info, nil)
}

type configureCustomDomainRequest struct {
	CustomDomain *string `json:"custom_domain"`
	Verify       *bool   `json:"verify"`
}

// ConfigureCustomDomain handles PATCH /api/v1/workspaces/{wid}/domain.
func (h *DomainHandler) ConfigureCustomDomain(w http.ResponseWriter, r *http.Request) {
	claims, ok := appmw.ClaimsFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	wid, err := ParseUUIDParam(chi.URLParam(r, "wid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Workspace ID must be a valid UUID")
		return
	}

	var req configureCustomDomainRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	result, err := h.domains.ConfigureCustomDomain(r.Context(), claims.UserID, wid, service.ConfigureCustomDomainInput{
		CustomDomain: req.CustomDomain,
		Verify:       req.Verify,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, result, nil)
}
