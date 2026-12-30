package handler

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/service"
)

// maxUploadRequestBytes allows a 5 MiB image plus multipart form overhead before aborting the request body.
const maxUploadRequestBytes = domain.MaxAttachmentSizeBytes + (2 << 20)

// UploadHandler serves authenticated image uploads to Cloudflare R2 (or local dev storage).
type UploadHandler struct {
	uploads *service.UploadService
	logger  *slog.Logger
}

// NewUploadHandler creates an UploadHandler.
func NewUploadHandler(uploads *service.UploadService, logger *slog.Logger) *UploadHandler {
	return &UploadHandler{
		uploads: uploads,
		logger:  logger,
	}
}

// Upload handles POST /api/v1/workspaces/{wid}/uploads (multipart/form-data with field "file" and optional "post_id").
func (h *UploadHandler) Upload(w http.ResponseWriter, r *http.Request) {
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

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadRequestBytes)

	if err := r.ParseMultipartForm(domain.MaxAttachmentSizeBytes + (1 << 20)); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			WriteError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "Upload payload exceeds the 5 MB file limit")
			return
		}
		WriteError(w, http.StatusBadRequest, "invalid_multipart", "Request must be valid multipart/form-data")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	var postID *uuid.UUID
	if rawPostID := strings.TrimSpace(r.FormValue("post_id")); rawPostID != "" {
		parsed, parseErr := ParseUUIDParam(rawPostID)
		if parseErr != nil {
			WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", FieldError{
				Field:   "post_id",
				Message: "Post ID must be a valid UUID",
				Code:    "invalid_format",
			})
			return
		}
		postID = &parsed
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		if errors.Is(err, http.ErrMissingFile) {
			WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", FieldError{
				Field:   "file",
				Message: "Image file is required",
				Code:    "required",
			})
			return
		}
		WriteError(w, http.StatusBadRequest, "invalid_multipart", "Failed to read uploaded file part")
		return
	}
	defer func() { _ = file.Close() }()

	rawBytes, err := io.ReadAll(io.LimitReader(file, domain.MaxAttachmentSizeBytes+1))
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			WriteError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "Upload payload exceeds the 5 MB file limit")
			return
		}
		WriteError(w, http.StatusBadRequest, "invalid_upload", "Failed to read uploaded file bytes")
		return
	}

	result, err := h.uploads.UploadImage(r.Context(), claims.UserID, wid, postID, rawBytes)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusCreated, result, nil)
}
