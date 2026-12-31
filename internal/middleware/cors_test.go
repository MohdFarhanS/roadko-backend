package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/roadko/roadko-backend/internal/middleware"
)

func TestCORS_PublicWidgetAllowsAnyOriginWithoutCredentials(t *testing.T) {
	handler := middleware.CORS([]string{"https://roadko.com"})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Third-party GET to widget endpoint receives wildcard ACAO without credentials.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/public/workspaces/acme/widget", nil)
	req.Header.Set("Origin", "https://app.customer.io")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("expected Access-Control-Allow-Origin=*, got %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("expected no Access-Control-Allow-Credentials on wildcard widget CORS, got %q", got)
	}

	// 2. OPTIONS preflight to widget endpoint returns 204 with wildcard ACAO.
	preflight := httptest.NewRequest(http.MethodOptions, "/api/v1/public/workspaces/acme/widget", nil)
	preflight.Header.Set("Origin", "https://app.customer.io")
	preflightRec := httptest.NewRecorder()
	handler.ServeHTTP(preflightRec, preflight)

	if preflightRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 No Content for widget preflight, got %d", preflightRec.Code)
	}
	if got := preflightRec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("expected Access-Control-Allow-Origin=* on preflight, got %q", got)
	}

	// 3. Non-widget endpoint remains restricted to allowed origins.
	otherReq := httptest.NewRequest(http.MethodGet, "/api/v1/public/workspaces/acme/posts", nil)
	otherReq.Header.Set("Origin", "https://evil.example")
	otherRec := httptest.NewRecorder()
	handler.ServeHTTP(otherRec, otherReq)

	if got := otherRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO for disallowed origin on non-widget route, got %q", got)
	}

	// 4. Nested path under /widget is not treated as the widget feed endpoint.
	nestedReq := httptest.NewRequest(http.MethodGet, "/api/v1/public/workspaces/acme/extra/widget", nil)
	nestedReq.Header.Set("Origin", "https://evil.example")
	nestedRec := httptest.NewRecorder()
	handler.ServeHTTP(nestedRec, nestedReq)

	if got := nestedRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO for nested path, got %q", got)
	}
}
