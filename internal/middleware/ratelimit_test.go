package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
