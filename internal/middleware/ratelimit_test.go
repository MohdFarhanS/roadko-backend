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

func TestRateLimiter_EnforcesLimitAndResetsWindow(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	limiter := appmw.NewRateLimiter(5, time.Minute).WithClock(func() time.Time { return now })

	h := limiter.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))

	// First 5 requests pass with decrementing remaining count
	for i := range 5 {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/magic-link", nil)
		req.RemoteAddr = "203.0.113.10:54321"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusAccepted {
			t.Fatalf("request %d: expected 202, got %d", i+1, rec.Code)
		}
		if rec.Header().Get("X-RateLimit-Limit") != "5" {
			t.Fatalf("expected X-RateLimit-Limit=5, got %q", rec.Header().Get("X-RateLimit-Limit"))
		}
	}

	// 6th request from same IP must return 429 with Retry-After
	req6 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/magic-link", nil)
	req6.RemoteAddr = "203.0.113.10:54322"
	rec6 := httptest.NewRecorder()
	h.ServeHTTP(rec6, req6)
	if rec6.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 6th request, got %d", rec6.Code)
	}
	if rec6.Header().Get("X-RateLimit-Remaining") != "0" || rec6.Header().Get("Retry-After") == "" {
		t.Fatalf("expected rate-limit headers on 429, got remaining=%q retry=%q", rec6.Header().Get("X-RateLimit-Remaining"), rec6.Header().Get("Retry-After"))
	}

	// Different IP is unaffected
	otherReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/magic-link", nil)
	otherReq.RemoteAddr = "203.0.113.99:12345"
	otherRec := httptest.NewRecorder()
	h.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusAccepted {
		t.Fatalf("expected different IP to pass with 202, got %d", otherRec.Code)
	}

	// Advance clock past 1 minute window -> original IP allowed again
	now = now.Add(61 * time.Second)
	afterReset := httptest.NewRequest(http.MethodPost, "/api/v1/auth/magic-link", nil)
	afterReset.RemoteAddr = "203.0.113.10:54323"
	afterRec := httptest.NewRecorder()
	h.ServeHTTP(afterRec, afterReset)
	if afterRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 after window reset, got %d", afterRec.Code)
	}
}

func TestRateLimiter_UserOrIPMiddleware_IsolatesByUserID(t *testing.T) {
	tokens, err := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}

	u1JWT, _, _ := tokens.Issue(uuid.New(), "u1@acme.com")
	u2JWT, _, _ := tokens.Issue(uuid.New(), "u2@acme.com")

	limiter := appmw.NewRateLimiter(2, time.Minute)
	h := appmw.RequireAuth(tokens)(limiter.UserOrIPMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	// User 1 uses 2 requests from the same corporate NAT IP -> 3rd gets 429
	for i := range 2 {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/w/posts/p/vote", nil)
		req.RemoteAddr = "198.51.100.1:40000"
		req.Header.Set("Authorization", "Bearer "+u1JWT)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("u1 req %d: expected 200, got %d", i+1, rec.Code)
		}
	}
	req3 := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/w/posts/p/vote", nil)
	req3.RemoteAddr = "198.51.100.1:40001"
	req3.Header.Set("Authorization", "Bearer "+u1JWT)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("u1 req 3: expected 429, got %d", rec3.Code)
	}

	// User 2 behind the exact same IP still has their full quota
	reqU2 := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/w/posts/p/vote", nil)
	reqU2.RemoteAddr = "198.51.100.1:40002"
	reqU2.Header.Set("Authorization", "Bearer "+u2JWT)
	recU2 := httptest.NewRecorder()
	h.ServeHTTP(recU2, reqU2)
	if recU2.Code != http.StatusOK {
		t.Fatalf("u2 req 1 on same IP: expected 200, got %d", recU2.Code)
	}
}
