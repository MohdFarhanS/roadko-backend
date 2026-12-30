package handler

import (
	"encoding/json"
	"net/http"
)

// Meta carries optional cursor pagination metadata for list responses.
type Meta struct {
	NextCursor string `json:"next_cursor,omitempty"`
	HasNext    bool   `json:"has_next"`
}

// SuccessEnvelope follows the RoadKo API contract: {"data": ..., "meta": ...}.
type SuccessEnvelope struct {
	Data any   `json:"data"`
	Meta *Meta `json:"meta,omitempty"`
}

// FieldError describes a field-level validation issue.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
	Code    string `json:"code"`
}

// ErrorDetail carries a machine-readable error code, message, and optional field details.
type ErrorDetail struct {
	Code    string       `json:"code"`
	Message string       `json:"message"`
	Details []FieldError `json:"details,omitempty"`
}

// ErrorEnvelope follows the RoadKo API contract: {"error": {...}}.
type ErrorEnvelope struct {
	Error ErrorDetail `json:"error"`
}

// WriteJSON writes a JSON success envelope with the given HTTP status code.
func WriteJSON(w http.ResponseWriter, status int, data any, meta *Meta) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(SuccessEnvelope{
		Data: data,
		Meta: meta,
	})
}

// WriteError writes a JSON error envelope with the given HTTP status code.
func WriteError(w http.ResponseWriter, status int, code, message string, details ...FieldError) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ErrorEnvelope{
		Error: ErrorDetail{
			Code:    code,
			Message: message,
			Details: details,
		},
	})
}
