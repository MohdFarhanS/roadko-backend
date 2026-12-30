package handler

import (
	"log/slog"
	"net/http"

	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/service"
)

// AuthHandler serves authentication and current-user endpoints.
type AuthHandler struct {
	auth   *service.AuthService
	logger *slog.Logger
}

// NewAuthHandler creates a new AuthHandler.
func NewAuthHandler(authService *service.AuthService, logger *slog.Logger) *AuthHandler {
	return &AuthHandler{
		auth:   authService,
		logger: logger,
	}
}

type magicLinkRequest struct {
	Email      string `json:"email"`
	RedirectTo string `json:"redirect_to"`
}

type magicLinkResponse struct {
	Message          string `json:"message"`
	ExpiresInSeconds int    `json:"expires_in_seconds"`
}

// RequestMagicLink handles POST /api/v1/auth/magic-link.
func (h *AuthHandler) RequestMagicLink(w http.ResponseWriter, r *http.Request) {
	var req magicLinkRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	expiresIn, err := h.auth.RequestMagicLink(r.Context(), req.Email, req.RedirectTo)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusAccepted, magicLinkResponse{
		Message:          "If the email is valid, a one-time sign-in link has been sent.",
		ExpiresInSeconds: expiresIn,
	}, nil)
}

type verifyMagicLinkRequest struct {
	Token string `json:"token"`
}

// VerifyMagicLink handles POST /api/v1/auth/verify.
func (h *AuthHandler) VerifyMagicLink(w http.ResponseWriter, r *http.Request) {
	var req verifyMagicLinkRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	result, err := h.auth.VerifyMagicLink(r.Context(), req.Token)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, result, nil)
}

type googleAuthRequest struct {
	IDToken string `json:"id_token"`
}

// GoogleAuth handles POST /api/v1/auth/google.
func (h *AuthHandler) GoogleAuth(w http.ResponseWriter, r *http.Request) {
	var req googleAuthRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body")
		return
	}

	result, err := h.auth.AuthenticateGoogle(r.Context(), req.IDToken)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, result, nil)
}

// Me handles GET /api/v1/me for the authenticated user.
func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	claims, ok := appmw.ClaimsFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	result, err := h.auth.GetMe(r.Context(), claims.UserID)
	if err != nil {
		WriteServiceError(w, h.logger, err)
		return
	}

	WriteJSON(w, http.StatusOK, result, nil)
}
