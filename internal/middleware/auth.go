package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/roadko/roadko-backend/internal/auth"
)

type authContextKey struct{}

// RequireAuth verifies the Bearer JWT in the Authorization header and attaches claims to the request context.
func RequireAuth(tokens *auth.TokenManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tokens == nil {
				writeUnauthorized(w, "Authentication is unavailable")
				return
			}

			header := strings.TrimSpace(r.Header.Get("Authorization"))
			if len(header) < 8 || !strings.EqualFold(header[:7], "Bearer ") {
				writeUnauthorized(w, "Missing or malformed Authorization header")
				return
			}

			rawToken := strings.TrimSpace(header[7:])
			claims, err := tokens.Verify(rawToken)
			if err != nil {
				writeUnauthorized(w, "Invalid or expired access token")
				return
			}

			ctx := context.WithValue(r.Context(), authContextKey{}, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// OptionalAuth parses a Bearer JWT if present and attaches claims to context without rejecting anonymous requests.
func OptionalAuth(tokens *auth.TokenManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tokens != nil {
				header := strings.TrimSpace(r.Header.Get("Authorization"))
				if len(header) >= 8 && strings.EqualFold(header[:7], "Bearer ") {
					rawToken := strings.TrimSpace(header[7:])
					if claims, err := tokens.Verify(rawToken); err == nil {
						r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, claims))
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ClaimsFromContext retrieves verified JWT claims set by RequireAuth or OptionalAuth.
func ClaimsFromContext(ctx context.Context) (auth.Claims, bool) {
	claims, ok := ctx.Value(authContextKey{}).(auth.Claims)
	return claims, ok
}

func writeUnauthorized(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":    "unauthorized",
			"message": msg,
		},
	})
}
