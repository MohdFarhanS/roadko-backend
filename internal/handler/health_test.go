package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/roadko/roadko-backend/internal/handler"
)

type stubHealthChecker struct {
	err error
}

func (s stubHealthChecker) Ping(_ context.Context) error {
	return s.err
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestHealthEndpoint_OK(t *testing.T) {
	router := handler.NewRouter(handler.RouterDeps{
		Logger:             discardLogger(),
		DB:                 stubHealthChecker{},
		CORSAllowedOrigins: []string{"http://localhost:3000"},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:3000" {
		t.Fatalf("expected CORS origin header, got %q", got)
	}

	var resp struct {
		Data handler.HealthResponse `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Data.Status != "ok" || resp.Data.Database != "up" || resp.Data.Timestamp == "" {
		t.Fatalf("unexpected health payload: %+v", resp.Data)
	}
}

func TestHealthEndpoint_DatabaseDown(t *testing.T) {
	router := handler.NewRouter(handler.RouterDeps{
		Logger: discardLogger(),
		DB:     stubHealthChecker{err: errors.New("connection refused")},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 Service Unavailable, got %d", rec.Code)
	}

	var resp handler.ErrorEnvelope
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if resp.Error.Code != "service_unavailable" {
		t.Fatalf("expected code service_unavailable, got %q", resp.Error.Code)
	}
}

func TestRouter_NotFoundAndPreflight(t *testing.T) {
	router := handler.NewRouter(handler.RouterDeps{
		Logger:             discardLogger(),
		DB:                 stubHealthChecker{},
		CORSAllowedOrigins: []string{"https://roadko.com"},
	})

	// 404 returns standard JSON error envelope
	notFoundReq := httptest.NewRequest(http.MethodGet, "/api/v1/does-not-exist", nil)
	notFoundRec := httptest.NewRecorder()
	router.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", notFoundRec.Code)
	}

	var errResp handler.ErrorEnvelope
	if err := json.NewDecoder(notFoundRec.Body).Decode(&errResp); err != nil {
		t.Fatalf("decode 404 envelope: %v", err)
	}
	if errResp.Error.Code != "not_found" {
		t.Fatalf("expected code not_found, got %q", errResp.Error.Code)
	}

	// OPTIONS preflight returns 204
	optReq := httptest.NewRequest(http.MethodOptions, "/api/v1/health", nil)
	optReq.Header.Set("Origin", "https://roadko.com")
	optRec := httptest.NewRecorder()
	router.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for preflight, got %d", optRec.Code)
	}
	if got := optRec.Header().Get("Access-Control-Allow-Origin"); got != "https://roadko.com" {
		t.Fatalf("expected CORS allow origin https://roadko.com, got %q", got)
	}
}
