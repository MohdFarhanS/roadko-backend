package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/service"
)

const maxJSONBodyBytes = 1 << 20 // 1 MiB

// DecodeJSON reads and strictly decodes a JSON request body into dst.
func DecodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("empty request body")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxJSONBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

// ParseUUIDParam parses a required path UUID parameter.
func ParseUUIDParam(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errors.New("invalid uuid")
	}
	return id, nil
}

// WriteServiceError translates domain and service errors into the standard RoadKo JSON error envelope.
func WriteServiceError(w http.ResponseWriter, logger *slog.Logger, err error) {
	var valErr *service.ValidationError
	if errors.As(err, &valErr) {
		details := make([]FieldError, 0, len(valErr.Violations))
		for _, v := range valErr.Violations {
			details = append(details, FieldError{
				Field:   v.Field,
				Message: v.Message,
				Code:    v.Code,
			})
		}
		WriteError(w, http.StatusUnprocessableEntity, "validation_error", "Request validation failed", details...)
		return
	}

	switch {
	case errors.Is(err, domain.ErrReservedSlug):
		WriteError(w, http.StatusUnprocessableEntity, "reserved_slug", "This workspace slug is reserved by RoadKo", FieldError{
			Field:   "slug",
			Message: "Slug is reserved and cannot be used",
			Code:    "reserved_slug",
		})
	case errors.Is(err, domain.ErrSlugTaken):
		WriteError(w, http.StatusConflict, "slug_taken", "Workspace slug is already in use")
	case errors.Is(err, domain.ErrBoardSlugTaken):
		WriteError(w, http.StatusConflict, "board_slug_taken", "A board with this slug already exists in the workspace")
	case errors.Is(err, domain.ErrDomainTaken):
		WriteError(w, http.StatusConflict, "domain_taken", "This custom domain is already in use by another workspace")
	case errors.Is(err, domain.ErrInvalidLinkedPost):
		WriteError(w, http.StatusUnprocessableEntity, "invalid_post_ids", "One or more linked post IDs do not belong to this workspace", FieldError{
			Field:   "post_ids",
			Message: "Every linked post ID must exist in this workspace",
			Code:    "invalid_reference",
		})
	case errors.Is(err, domain.ErrPostMerged):
		WriteError(w, http.StatusConflict, "post_merged", "This post has already been merged into another post")
	case errors.Is(err, domain.ErrConflict):
		WriteError(w, http.StatusConflict, "conflict", "Resource conflict")
	case errors.Is(err, domain.ErrPlanLimitExceeded):
		WriteError(w, http.StatusForbidden, "plan_limit_exceeded", "Your current plan limit has been reached. Upgrade to unlock more capacity.")
	case errors.Is(err, domain.ErrForbidden):
		WriteError(w, http.StatusForbidden, "forbidden", "You do not have permission to access this resource")
	case errors.Is(err, domain.ErrInvalidWebhookSignature):
		WriteError(w, http.StatusUnauthorized, "invalid_signature", "Webhook signature is missing, invalid, or expired")
	case errors.Is(err, domain.ErrInvalidToken):
		WriteError(w, http.StatusUnauthorized, "invalid_token", "Token is invalid, expired, or has already been used")
	case errors.Is(err, domain.ErrUnauthorized):
		WriteError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
	case errors.Is(err, domain.ErrNotFound):
		WriteError(w, http.StatusNotFound, "not_found", "Requested resource was not found")
	case errors.Is(err, domain.ErrBillingProviderError):
		WriteError(w, http.StatusBadGateway, "billing_provider_error", "Unable to communicate with the billing provider. Please try again.")
	case errors.Is(err, domain.ErrProviderNotConfigured):
		WriteError(w, http.StatusServiceUnavailable, "provider_not_configured", "External provider is not configured on this server")
	default:
		if logger != nil {
			logger.Error("unhandled_api_error", slog.String("error", err.Error()))
		}
		WriteError(w, http.StatusInternalServerError, "internal_error", "An internal error occurred")
	}
}
