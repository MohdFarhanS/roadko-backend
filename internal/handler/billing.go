package handler

import (
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/service"
)

// BillingHandler serves workspace Paddle billing endpoints and the Paddle webhook receiver.
type BillingHandler struct {
	billing *service.BillingService
	logger  *slog.Logger
}

// NewBillingHandler creates a new BillingHandler.
func NewBillingHandler(billingSvc *service.BillingService, logger *slog.Logger) *BillingHandler {
	return &BillingHandler{
		billing: billingSvc,
		logger:  logger,
	}
}

// GetBilling handles GET /api/v1/workspaces/{wid}/billing.
func (h *BillingHandler) GetBilling(w http.ResponseWriter, r *http.Request) {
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

	info, err := h.billing.GetWorkspaceBilling(r.Context(), claims.UserID, wid)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, info, nil)
}

type createCheckoutRequest struct {
	Plan         string `json:"plan"`
	BillingCycle string `json:"billing_cycle"`
	ReturnURL    string `json:"return_url"`
}

// CreateCheckout handles POST /api/v1/workspaces/{wid}/billing/checkout.
func (h *BillingHandler) CreateCheckout(w http.ResponseWriter, r *http.Request) {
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

	var req createCheckoutRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	session, err := h.billing.CreateCheckoutSession(r.Context(), claims.UserID, wid, service.CreateCheckoutInput{
		Plan:         req.Plan,
		BillingCycle: req.BillingCycle,
		ReturnURL:    req.ReturnURL,
	})
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, session, nil)
}

// HandlePaddleWebhook handles POST /api/v1/webhooks/paddle.
// Reads the exact raw body bytes (bounded to 1 MiB) so HMAC-SHA256 verification runs over untouched wire bytes.
func (h *BillingHandler) HandlePaddleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil {
		WriteError(w, http.StatusBadRequest, "invalid_body", "Empty request body")
		return
	}

	limited := io.LimitReader(r.Body, maxJSONBodyBytes+1)
	rawBody, err := io.ReadAll(limited)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_body", "Failed to read webhook body")
		return
	}
	if len(rawBody) > maxJSONBodyBytes {
		WriteError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "Webhook payload exceeds maximum allowed size")
		return
	}

	sigHeader := r.Header.Get("Paddle-Signature")
	result, err := h.billing.HandlePaddleWebhook(r.Context(), sigHeader, rawBody)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, result, nil)
}
