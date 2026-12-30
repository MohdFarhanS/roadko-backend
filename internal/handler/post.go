package handler

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/service"
)

// PostHandler serves public and authenticated feedback post, voting, comment, and merge endpoints.
type PostHandler struct {
	posts  *service.PostService
	logger *slog.Logger
}

// NewPostHandler creates a new PostHandler.
func NewPostHandler(posts *service.PostService, logger *slog.Logger) *PostHandler {
	return &PostHandler{
		posts:  posts,
		logger: logger,
	}
}

// ListPublic handles GET /api/v1/public/workspaces/{slug}/posts.
func (h *PostHandler) ListPublic(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	in, ok := parseListPostsQuery(w, r, false)
	if !ok {
		return
	}

	var viewerID *uuid.UUID
	if claims, hasAuth := appmw.ClaimsFromContext(r.Context()); hasAuth {
		id := claims.UserID
		viewerID = &id
	}

	res, err := h.posts.ListPublicPosts(r.Context(), slug, viewerID, in)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, res.Items, &Meta{
		NextCursor: res.NextCursor,
		HasNext:    res.HasNext,
	})
}

// GetPublicRoadmap handles GET /api/v1/public/workspaces/{slug}/roadmap.
func (h *PostHandler) GetPublicRoadmap(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	q := r.URL.Query()

	in := service.RoadmapInput{
		Board: q.Get("board"),
	}
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil {
			WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", FieldError{
				Field:   "limit",
				Message: "Limit must be an integer",
				Code:    "invalid_type",
			})
			return
		}
		in.Limit = parsed
	}

	var viewerID *uuid.UUID
	if claims, hasAuth := appmw.ClaimsFromContext(r.Context()); hasAuth {
		id := claims.UserID
		viewerID = &id
	}

	roadmap, err := h.posts.GetPublicRoadmap(r.Context(), slug, viewerID, in)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, roadmap, nil)
}

// FindSimilar handles GET /api/v1/public/workspaces/{slug}/posts/similar?q=.
func (h *PostHandler) FindSimilar(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	q := r.URL.Query().Get("q")

	items, err := h.posts.FindSimilarPosts(r.Context(), slug, q)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, items, nil)
}

// GetPublicDetail handles GET /api/v1/public/workspaces/{slug}/posts/{postSlug}.
func (h *PostHandler) GetPublicDetail(w http.ResponseWriter, r *http.Request) {
	wsSlug := chi.URLParam(r, "slug")
	postSlug := chi.URLParam(r, "postSlug")

	var viewerID *uuid.UUID
	if claims, hasAuth := appmw.ClaimsFromContext(r.Context()); hasAuth {
		id := claims.UserID
		viewerID = &id
	}

	detail, err := h.posts.GetPublicPostDetail(r.Context(), wsSlug, postSlug, viewerID)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, detail, nil)
}

// ListAdmin handles GET /api/v1/workspaces/{wid}/posts.
func (h *PostHandler) ListAdmin(w http.ResponseWriter, r *http.Request) {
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

	in, valid := parseListPostsQuery(w, r, true)
	if !valid {
		return
	}

	res, err := h.posts.ListAdminPosts(r.Context(), claims.UserID, wid, in)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, res.Items, &Meta{
		NextCursor: res.NextCursor,
		HasNext:    res.HasNext,
	})
}

// GetAdminDetail handles GET /api/v1/workspaces/{wid}/posts/{pid}.
func (h *PostHandler) GetAdminDetail(w http.ResponseWriter, r *http.Request) {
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
	pid, err := ParseUUIDParam(chi.URLParam(r, "pid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Post ID must be a valid UUID")
		return
	}

	detail, err := h.posts.GetAdminPostDetail(r.Context(), claims.UserID, wid, pid)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, detail, nil)
}

type createPostRequest struct {
	BoardID     string `json:"board_id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// Create handles POST /api/v1/workspaces/{wid}/posts.
func (h *PostHandler) Create(w http.ResponseWriter, r *http.Request) {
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

	var req createPostRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	var boardID uuid.UUID
	if trimmed := strings.TrimSpace(req.BoardID); trimmed != "" {
		parsed, parseErr := ParseUUIDParam(trimmed)
		if parseErr != nil {
			WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", FieldError{
				Field:   "board_id",
				Message: "Board ID must be a valid UUID",
				Code:    "invalid_format",
			})
			return
		}
		boardID = parsed
	}

	created, err := h.posts.CreatePost(r.Context(), claims.UserID, wid, service.CreatePostInput{
		BoardID:     boardID,
		Title:       req.Title,
		Description: req.Description,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	w.Header().Set("Location", fmt.Sprintf("/api/v1/workspaces/%s/posts/%s", wid, created.ID))
	WriteJSON(w, http.StatusCreated, created, nil)
}

// Upvote handles PUT /api/v1/workspaces/{wid}/posts/{pid}/vote.
func (h *PostHandler) Upvote(w http.ResponseWriter, r *http.Request) {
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
	pid, err := ParseUUIDParam(chi.URLParam(r, "pid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Post ID must be a valid UUID")
		return
	}

	result, err := h.posts.UpvotePost(r.Context(), claims.UserID, wid, pid)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, result, nil)
}

// Unvote handles DELETE /api/v1/workspaces/{wid}/posts/{pid}/vote.
func (h *PostHandler) Unvote(w http.ResponseWriter, r *http.Request) {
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
	pid, err := ParseUUIDParam(chi.URLParam(r, "pid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Post ID must be a valid UUID")
		return
	}

	if err := h.posts.UnvotePost(r.Context(), claims.UserID, wid, pid); err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

type createCommentRequest struct {
	Body       string `json:"body"`
	IsInternal bool   `json:"is_internal"`
}

// CreateComment handles POST /api/v1/workspaces/{wid}/posts/{pid}/comments.
func (h *PostHandler) CreateComment(w http.ResponseWriter, r *http.Request) {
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
	pid, err := ParseUUIDParam(chi.URLParam(r, "pid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Post ID must be a valid UUID")
		return
	}

	var req createCommentRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	created, err := h.posts.CreateComment(r.Context(), claims.UserID, wid, pid, service.CreateCommentInput{
		Body:       req.Body,
		IsInternal: req.IsInternal,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	w.Header().Set("Location", fmt.Sprintf("/api/v1/workspaces/%s/posts/%s/comments/%s", wid, pid, created.ID))
	WriteJSON(w, http.StatusCreated, created, nil)
}

type updatePostRequest struct {
	BoardID     *string `json:"board_id"`
	Title       *string `json:"title"`
	Description *string `json:"description"`
	Status      *string `json:"status"`
	GitHubURL   *string `json:"github_url"`
	IsHidden    *bool   `json:"is_hidden"`
}

// UpdateAdmin handles PATCH /api/v1/workspaces/{wid}/posts/{pid}.
func (h *PostHandler) UpdateAdmin(w http.ResponseWriter, r *http.Request) {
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
	pid, err := ParseUUIDParam(chi.URLParam(r, "pid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Post ID must be a valid UUID")
		return
	}

	var req updatePostRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	var boardID *uuid.UUID
	if req.BoardID != nil {
		parsed, parseErr := ParseUUIDParam(strings.TrimSpace(*req.BoardID))
		if parseErr != nil {
			WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", FieldError{
				Field:   "board_id",
				Message: "Board ID must be a valid UUID",
				Code:    "invalid_format",
			})
			return
		}
		boardID = &parsed
	}

	updated, err := h.posts.UpdatePostAdmin(r.Context(), claims.UserID, wid, pid, service.UpdatePostInput{
		BoardID:     boardID,
		Title:       req.Title,
		Description: req.Description,
		Status:      req.Status,
		GitHubURL:   req.GitHubURL,
		IsHidden:    req.IsHidden,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, updated, nil)
}

type mergePostRequest struct {
	TargetPostID string `json:"target_post_id"`
}

// Merge handles POST /api/v1/workspaces/{wid}/posts/{pid}/merge.
func (h *PostHandler) Merge(w http.ResponseWriter, r *http.Request) {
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
	pid, err := ParseUUIDParam(chi.URLParam(r, "pid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Post ID must be a valid UUID")
		return
	}

	var req mergePostRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	var targetID uuid.UUID
	if trimmed := strings.TrimSpace(req.TargetPostID); trimmed != "" {
		parsed, parseErr := ParseUUIDParam(trimmed)
		if parseErr != nil {
			WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", FieldError{
				Field:   "target_post_id",
				Message: "Target post ID must be a valid UUID",
				Code:    "invalid_format",
			})
			return
		}
		targetID = parsed
	}

	result, err := h.posts.MergePost(r.Context(), claims.UserID, wid, pid, targetID)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, result, nil)
}

// Delete handles DELETE /api/v1/workspaces/{wid}/posts/{pid}.
func (h *PostHandler) Delete(w http.ResponseWriter, r *http.Request) {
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
	pid, err := ParseUUIDParam(chi.URLParam(r, "pid"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_id", "Post ID must be a valid UUID")
		return
	}

	if err := h.posts.DeletePost(r.Context(), claims.UserID, wid, pid); err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func parseListPostsQuery(w http.ResponseWriter, r *http.Request, adminMode bool) (service.ListPostsInput, bool) {
	q := r.URL.Query()
	in := service.ListPostsInput{
		Board:         q.Get("board"),
		Statuses:      q["status"],
		Query:         q.Get("q"),
		Sort:          q.Get("sort"),
		Cursor:        q.Get("cursor"),
		IncludeHidden: adminMode,
		IncludeMerged: false,
	}

	var details []FieldError
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil {
			details = append(details, FieldError{
				Field:   "limit",
				Message: "Limit must be an integer",
				Code:    "invalid_type",
			})
		} else {
			in.Limit = parsed
		}
	}

	if adminMode {
		if rawHidden := strings.TrimSpace(q.Get("include_hidden")); rawHidden != "" {
			parsed, err := strconv.ParseBool(rawHidden)
			if err != nil {
				details = append(details, FieldError{
					Field:   "include_hidden",
					Message: "include_hidden must be true or false",
					Code:    "invalid_type",
				})
			} else {
				in.IncludeHidden = parsed
			}
		}
		if rawMerged := strings.TrimSpace(q.Get("include_merged")); rawMerged != "" {
			parsed, err := strconv.ParseBool(rawMerged)
			if err != nil {
				details = append(details, FieldError{
					Field:   "include_merged",
					Message: "include_merged must be true or false",
					Code:    "invalid_type",
				})
			} else {
				in.IncludeMerged = parsed
			}
		}
	}

	if len(details) > 0 {
		WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", details...)
		return service.ListPostsInput{}, false
	}

	return in, true
}
