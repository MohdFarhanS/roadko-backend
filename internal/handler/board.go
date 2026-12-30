package handler

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/service"
)

// BoardHandler serves public and admin board endpoints.
type BoardHandler struct {
	workspaces *service.WorkspaceService
	logger     *slog.Logger
}

// NewBoardHandler creates a new BoardHandler.
func NewBoardHandler(ws *service.WorkspaceService, logger *slog.Logger) *BoardHandler {
	return &BoardHandler{
		workspaces: ws,
		logger:     logger,
	}
}

// ListPublic handles GET /api/v1/public/workspaces/{slug}/boards.
func (h *BoardHandler) ListPublic(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	boards, err := h.workspaces.ListPublicBoards(r.Context(), slug)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}
	WriteJSON(w, http.StatusOK, boards, nil)
}

// List handles GET /api/v1/workspaces/{wid}/boards.
func (h *BoardHandler) List(w http.ResponseWriter, r *http.Request) {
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

	boards, err := h.workspaces.ListBoards(r.Context(), claims.UserID, wid)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}
	WriteJSON(w, http.StatusOK, boards, nil)
}

type createBoardRequest struct {
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Description string `json:"description"`
	IsPublic    *bool  `json:"is_public"`
	Position    *int   `json:"position"`
}

// Create handles POST /api/v1/workspaces/{wid}/boards.
func (h *BoardHandler) Create(w http.ResponseWriter, r *http.Request) {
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

	var req createBoardRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	created, err := h.workspaces.CreateBoard(r.Context(), claims.UserID, wid, service.CreateBoardInput{
		Name:        req.Name,
		Slug:        req.Slug,
		Description: req.Description,
		IsPublic:    req.IsPublic,
		Position:    req.Position,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	w.Header().Set("Location", fmt.Sprintf("/api/v1/workspaces/%s/boards/%s", wid, created.ID))
	WriteJSON(w, http.StatusCreated, created, nil)
}

type updateBoardRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	IsPublic    *bool   `json:"is_public"`
	Position    *int    `json:"position"`
}

// Update handles PATCH /api/v1/workspaces/{wid}/boards/{bid}.
func (h *BoardHandler) Update(w http.ResponseWriter, r *http.Request) {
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
	bid, err := ParseUUIDParam(chi.URLParam(r, "bid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Board ID must be a valid UUID")
		return
	}

	var req updateBoardRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	updated, err := h.workspaces.UpdateBoard(r.Context(), claims.UserID, wid, bid, service.UpdateBoardInput{
		Name:        req.Name,
		Description: req.Description,
		IsPublic:    req.IsPublic,
		Position:    req.Position,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}
	WriteJSON(w, http.StatusOK, updated, nil)
}

// Delete handles DELETE /api/v1/workspaces/{wid}/boards/{bid}.
func (h *BoardHandler) Delete(w http.ResponseWriter, r *http.Request) {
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
	bid, err := ParseUUIDParam(chi.URLParam(r, "bid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Board ID must be a valid UUID")
		return
	}

	if err := h.workspaces.DeleteBoard(r.Context(), claims.UserID, wid, bid); err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
