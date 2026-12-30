package mailer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/roadko/roadko-backend/internal/mailer"
)

func TestLogMailer_DevVsProdRedaction(t *testing.T) {
	var devBuf bytes.Buffer
	devLogger := slog.New(slog.NewTextHandler(&devBuf, nil))
	devMailer := mailer.New("", "RoadKo <noreply@roadko.com>", "development", devLogger)

	if err := devMailer.SendMagicLink(context.Background(), mailer.MagicLinkEmail{
		To:        "founder@acme.com",
		LoginURL:  "http://localhost:3000/auth/verify?token=secret-token-xyz",
		ExpiresIn: 15 * time.Minute,
	}); err != nil {
		t.Fatalf("dev SendMagicLink: %v", err)
	}
	if !strings.Contains(devBuf.String(), "secret-token-xyz") {
		t.Fatalf("expected dev mailer to log login_url for local debugging, got: %s", devBuf.String())
	}

	var prodBuf bytes.Buffer
	prodLogger := slog.New(slog.NewTextHandler(&prodBuf, nil))
	prodMailer := mailer.New("", "RoadKo <noreply@roadko.com>", "production", prodLogger)
	if err := prodMailer.SendMagicLink(context.Background(), mailer.MagicLinkEmail{
		To:        "founder@acme.com",
		LoginURL:  "https://roadko.com/auth/verify?token=secret-token-xyz",
		ExpiresIn: 15 * time.Minute,
	}); err != nil {
		t.Fatalf("prod SendMagicLink: %v", err)
	}
	if strings.Contains(prodBuf.String(), "secret-token-xyz") {
		t.Fatalf("production log mailer must never leak magic link token: %s", prodBuf.String())
	}
}

func TestResendMailer_SendsAuthorizedRequest(t *testing.T) {
	var capturedAuth string
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"email_123"}`))
	}))
	defer srv.Close()

	m := mailer.NewResendMailer("re_test_key", "RoadKo <auth@roadko.com>", srv.Client()).WithEndpoint(srv.URL)
	if err := m.SendMagicLink(context.Background(), mailer.MagicLinkEmail{
		To:        "voter@example.com",
		LoginURL:  "https://roadko.com/auth/verify?token=abc",
		ExpiresIn: 15 * time.Minute,
	}); err != nil {
		t.Fatalf("SendMagicLink: %v", err)
	}

	if capturedAuth != "Bearer re_test_key" {
		t.Fatalf("expected Bearer auth header, got %q", capturedAuth)
	}
	if capturedBody["from"] != "RoadKo <auth@roadko.com>" {
		t.Fatalf("unexpected from address: %v", capturedBody["from"])
	}
}
