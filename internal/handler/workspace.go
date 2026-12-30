package handler

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/service"
)

// WorkspaceHandler serves multi-tenant workspace CRUD endpoints.
type WorkspaceHandler struct {
	workspaces *service.WorkspaceService
	logger     *slog.Logger
}

// NewWorkspaceHandler creates a new WorkspaceHandler.
func NewWorkspaceHandler(ws *service.WorkspaceService, logger *slog.Logger) *WorkspaceHandler {
	return &WorkspaceHandler{
		workspaces: ws,
		logger:     logger,
	}
}

type createWorkspaceRequest struct {
	Name          string `json:"name"`
	Slug          string `json:"slug"`
	BrandColor    string `json:"brand_color"`
	LocaleDefault string `json:"locale_default"`
}

// Create handles POST /api/v1/workspaces.
func (h *WorkspaceHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims, ok := appmw.ClaimsFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	var req createWorkspaceRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	result, err := h.workspaces.CreateWorkspace(r.Context(), claims.UserID, service.CreateWorkspaceInput{
		Name:          req.Name,
		Slug:          req.Slug,
		BrandColor:    req.BrandColor,
		LocaleDefault: req.LocaleDefault,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	w.Header().Set("Location", fmt.Sprintf("/api/v1/workspaces/%s", result.Workspace.ID))
	WriteJSON(w, http.StatusCreated, result, nil)
}

// Get handles GET /api/v1/workspaces/{wid}.
func (h *WorkspaceHandler) Get(w http.ResponseWriter, r *http.Request) {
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

	result, err := h.workspaces.GetWorkspace(r.Context(), claims.UserID, wid)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, result, nil)
}

type updateWorkspaceRequest struct {
	Name          *string `json:"name"`
	BrandColor    *string `json:"brand_color"`
	LogoURL       *string `json:"logo_url"`
	LocaleDefault *string `json:"locale_default"`
}

// Update handles PATCH /api/v1/workspaces/{wid}.
func (h *WorkspaceHandler) Update(w http.ResponseWriter, r *http.Request) {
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

	var req updateWorkspaceRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	updated, err := h.workspaces.UpdateWorkspace(r.Context(), claims.UserID, wid, service.UpdateWorkspaceInput{
		Name:          req.Name,
		BrandColor:    req.BrandColor,
		LogoURL:       req.LogoURL,
		LocaleDefault: req.LocaleDefault,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, updated, nil)
}
