package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/auth"
	appmw "github.com/roadko/roadko-backend/internal/middleware"
)

func TestRequireAuth_ValidAndInvalidHeaders(t *testing.T) {
	tokens, err := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}

	uid := uuid.New()
	validJWT, _, err := tokens.Issue(uid, "admin@roadko.com")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	var gotUID uuid.UUID
	protected := appmw.RequireAuth(tokens)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := appmw.ClaimsFromContext(r.Context())
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		gotUID = claims.UserID
		w.WriteHeader(http.StatusOK)
	}))

	// Missing Authorization header -> 401
	recMissing := httptest.NewRecorder()
	protected.ServeHTTP(recMissing, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if recMissing.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing header, got %d", recMissing.Code)
	}

	// Bad token -> 401
	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	badReq.Header.Set("Authorization", "Bearer not-a-jwt")
	recBad := httptest.NewRecorder()
	protected.ServeHTTP(recBad, badReq)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad token, got %d", recBad.Code)
	}

	// Valid Bearer JWT -> 200 with claims in context
	goodReq := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	goodReq.Header.Set("Authorization", "Bearer "+validJWT)
	recGood := httptest.NewRecorder()
	protected.ServeHTTP(recGood, goodReq)
	if recGood.Code != http.StatusOK || gotUID != uid {
		t.Fatalf("expected 200 with uid %s, got code=%d uid=%s", uid, recGood.Code, gotUID)
	}
}

func TestOptionalAuth_AllowsAnonymousAndParsesValidToken(t *testing.T) {
	tokens, err := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}

	uid := uuid.New()
	validJWT, _, err := tokens.Issue(uid, "voter@roadko.com")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	var seenAuth bool
	var seenUID uuid.UUID
	optional := appmw.OptionalAuth(tokens)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := appmw.ClaimsFromContext(r.Context())
		seenAuth = ok
		seenUID = claims.UserID
		w.WriteHeader(http.StatusOK)
	}))

	// Anonymous request passes without claims
	recAnon := httptest.NewRecorder()
	optional.ServeHTTP(recAnon, httptest.NewRequest(http.MethodGet, "/api/v1/public/workspaces/acme/posts", nil))
	if recAnon.Code != http.StatusOK || seenAuth {
		t.Fatalf("expected anonymous 200 without auth, got code=%d auth=%v", recAnon.Code, seenAuth)
	}

	// Invalid token is ignored gracefully on public endpoint
	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/public/workspaces/acme/posts", nil)
	badReq.Header.Set("Authorization", "Bearer bad-token")
	recBad := httptest.NewRecorder()
	optional.ServeHTTP(recBad, badReq)
	if recBad.Code != http.StatusOK || seenAuth {
		t.Fatalf("expected invalid bearer to fall back to anonymous, got code=%d auth=%v", recBad.Code, seenAuth)
	}

	// Valid token populates claims
	goodReq := httptest.NewRequest(http.MethodGet, "/api/v1/public/workspaces/acme/posts", nil)
	goodReq.Header.Set("Authorization", "Bearer "+validJWT)
	recGood := httptest.NewRecorder()
	optional.ServeHTTP(recGood, goodReq)
	if recGood.Code != http.StatusOK || !seenAuth || seenUID != uid {
		t.Fatalf("expected valid token to attach uid %s, got code=%d auth=%v uid=%s", uid, recGood.Code, seenAuth, seenUID)
	}
}
