package handler

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/service"
)

// ChangelogHandler serves public and admin changelog endpoints.
type ChangelogHandler struct {
	changelogs *service.ChangelogService
	logger     *slog.Logger
}

// NewChangelogHandler creates a new ChangelogHandler.
func NewChangelogHandler(changelogs *service.ChangelogService, logger *slog.Logger) *ChangelogHandler {
	return &ChangelogHandler{
		changelogs: changelogs,
		logger:     logger,
	}
}

// GetPublicWidget handles GET /api/v1/public/workspaces/{slug}/widget.
func (h *ChangelogHandler) GetPublicWidget(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	payload, err := h.changelogs.GetPublicWidget(r.Context(), slug)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	WriteJSON(w, http.StatusOK, payload, nil)
}

// ListPublic handles GET /api/v1/public/workspaces/{slug}/changelogs.
func (h *ChangelogHandler) ListPublic(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	in, ok := parseListChangelogsQuery(w, r, false)
	if !ok {
		return
	}

	res, err := h.changelogs.ListPublicChangelogs(r.Context(), slug, in)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, res.Items, &Meta{
		NextCursor: res.NextCursor,
		HasNext:    res.HasNext,
	})
}

// GetPublicDetail handles GET /api/v1/public/workspaces/{slug}/changelogs/{changelogSlug}.
func (h *ChangelogHandler) GetPublicDetail(w http.ResponseWriter, r *http.Request) {
	wsSlug := chi.URLParam(r, "slug")
	changelogSlug := chi.URLParam(r, "changelogSlug")

	item, err := h.changelogs.GetPublicChangelogBySlug(r.Context(), wsSlug, changelogSlug)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, item, nil)
}

// ListAdmin handles GET /api/v1/workspaces/{wid}/changelogs.
func (h *ChangelogHandler) ListAdmin(w http.ResponseWriter, r *http.Request) {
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

	in, valid := parseListChangelogsQuery(w, r, true)
	if !valid {
		return
	}

	res, err := h.changelogs.ListAdminChangelogs(r.Context(), claims.UserID, wid, in)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, res.Items, &Meta{
		NextCursor: res.NextCursor,
		HasNext:    res.HasNext,
	})
}

// GetAdminDetail handles GET /api/v1/workspaces/{wid}/changelogs/{cid}.
func (h *ChangelogHandler) GetAdminDetail(w http.ResponseWriter, r *http.Request) {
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
	cid, err := ParseUUIDParam(chi.URLParam(r, "cid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Changelog ID must be a valid UUID")
		return
	}

	item, err := h.changelogs.GetAdminChangelogByID(r.Context(), claims.UserID, wid, cid)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, item, nil)
}

type createChangelogRequest struct {
	Title         string     `json:"title"`
	ContentMD     string     `json:"content_md"`
	CoverImageURL string     `json:"cover_image_url"`
	Labels        []string   `json:"labels"`
	PostIDs       []string   `json:"post_ids"`
	Publish       bool       `json:"publish"`
	PublishedAt   *time.Time `json:"published_at"`
}

// Create handles POST /api/v1/workspaces/{wid}/changelogs.
func (h *ChangelogHandler) Create(w http.ResponseWriter, r *http.Request) {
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

	var req createChangelogRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	postIDs, valid := parseUUIDSlice(w, "post_ids", req.PostIDs)
	if !valid {
		return
	}

	created, err := h.changelogs.CreateChangelog(r.Context(), claims.UserID, wid, service.CreateChangelogInput{
		Title:         req.Title,
		ContentMD:     req.ContentMD,
		CoverImageURL: req.CoverImageURL,
		Labels:        req.Labels,
		PostIDs:       postIDs,
		Publish:       req.Publish,
		PublishedAt:   req.PublishedAt,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	w.Header().Set("Location", fmt.Sprintf("/api/v1/workspaces/%s/changelogs/%s", wid, created.ID))
	WriteJSON(w, http.StatusCreated, created, nil)
}

type updateChangelogRequest struct {
	Title         *string    `json:"title"`
	ContentMD     *string    `json:"content_md"`
	CoverImageURL *string    `json:"cover_image_url"`
	Labels        *[]string  `json:"labels"`
	PostIDs       *[]string  `json:"post_ids"`
	Publish       *bool      `json:"publish"`
	PublishedAt   *time.Time `json:"published_at"`
}

// Update handles PATCH /api/v1/workspaces/{wid}/changelogs/{cid}.
func (h *ChangelogHandler) Update(w http.ResponseWriter, r *http.Request) {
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
	cid, err := ParseUUIDParam(chi.URLParam(r, "cid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Changelog ID must be a valid UUID")
		return
	}

	var req updateChangelogRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	in := service.UpdateChangelogInput{
		Title:         req.Title,
		ContentMD:     req.ContentMD,
		CoverImageURL: req.CoverImageURL,
		Labels:        req.Labels,
		Publish:       req.Publish,
		PublishedAt:   req.PublishedAt,
	}

	if req.PostIDs != nil {
		parsedIDs, valid := parseUUIDSlice(w, "post_ids", *req.PostIDs)
		if !valid {
			return
		}
		in.ReplacePostLinks = true
		in.PostIDs = parsedIDs
	}

	updated, err := h.changelogs.UpdateChangelog(r.Context(), claims.UserID, wid, cid, in)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, updated, nil)
}

// Delete handles DELETE /api/v1/workspaces/{wid}/changelogs/{cid}.
func (h *ChangelogHandler) Delete(w http.ResponseWriter, r *http.Request) {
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
	cid, err := ParseUUIDParam(chi.URLParam(r, "cid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Changelog ID must be a valid UUID")
		return
	}

	if err := h.changelogs.DeleteChangelog(r.Context(), claims.UserID, wid, cid); err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func parseListChangelogsQuery(w http.ResponseWriter, r *http.Request, adminMode bool) (service.ListChangelogsInput, bool) {
	q := r.URL.Query()
	in := service.ListChangelogsInput{
		Label:  q.Get("label"),
		Cursor: q.Get("cursor"),
	}
	if adminMode {
		in.Status = q.Get("status")
	}

	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil {
			WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", FieldError{
				Field:   "limit",
				Message: "Limit must be an integer",
				Code:    "invalid_type",
			})
			return service.ListChangelogsInput{}, false
		}
		in.Limit = parsed
	}

	return in, true
}

func parseUUIDSlice(w http.ResponseWriter, field string, raw []string) ([]uuid.UUID, bool) {
	if len(raw) == 0 {
		return []uuid.UUID{}, true
	}
	out := make([]uuid.UUID, 0, len(raw))
	for _, s := range raw {
		parsed, err := ParseUUIDParam(strings.TrimSpace(s))
		if err != nil {
			WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", FieldError{
				Field:   field,
				Message: "Every item in post_ids must be a valid UUID",
				Code:    "invalid_format",
			})
			return nil, false
		}
		out = append(out, parsed)
	}
	return out, true
}
