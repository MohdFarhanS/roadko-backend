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

	"github.com/roadko/roadko-backend/internal/domain"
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

func TestMailer_SendPostStatusUpdate_LocalesEscapingAndHeaders(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"email_status_1"}`))
	}))
	defer srv.Close()

	m := mailer.NewResendMailer("re_test_key", "RoadKo <auth@roadko.com>", srv.Client()).WithEndpoint(srv.URL)
	err := m.SendPostStatusUpdate(context.Background(), mailer.PostStatusEmail{
		To:             "voter@example.com",
		RecipientName:  "Voter",
		WorkspaceName:  `Acme <script>alert(1)</script>`,
		PostTitle:      "Dark mode & <b>themes</b>",
		NewStatus:      domain.PostStatusShipped,
		PostURL:        "https://acme.roadko.com/posts/dark-mode",
		UnsubscribeURL: "https://api.roadko.com/api/v1/public/unsubscribe?token=signed-tok",
		Locale:         domain.LocaleEN,
	})
	if err != nil {
		t.Fatalf("SendPostStatusUpdate EN: %v", err)
	}

	htmlBody, _ := capturedBody["html"].(string)
	if strings.Contains(htmlBody, "<script>") || strings.Contains(htmlBody, "<b>themes</b>") {
		t.Fatalf("expected HTML escaping in email body, got: %s", htmlBody)
	}
	if !strings.Contains(htmlBody, "Shipped") {
		t.Fatalf("expected Shipped label in HTML body, got: %s", htmlBody)
	}
	headers, _ := capturedBody["headers"].(map[string]any)
	if headers["List-Unsubscribe"] != "<https://api.roadko.com/api/v1/public/unsubscribe?token=signed-tok>" {
		t.Fatalf("unexpected List-Unsubscribe header: %#v", headers)
	}

	// Indonesian locale
	err = m.SendPostStatusUpdate(context.Background(), mailer.PostStatusEmail{
		To:             "voter@example.com",
		WorkspaceName:  "Acme",
		PostTitle:      "Mode Gelap",
		NewStatus:      domain.PostStatusPlanned,
		PostURL:        "https://acme.roadko.com/posts/mode-gelap",
		UnsubscribeURL: "https://api.roadko.com/api/v1/public/unsubscribe?token=signed-tok",
		Locale:         domain.LocaleID,
	})
	if err != nil {
		t.Fatalf("SendPostStatusUpdate ID: %v", err)
	}
	subject, _ := capturedBody["subject"].(string)
	if !strings.Contains(subject, "Direncanakan") {
		t.Fatalf("expected Indonesian status label in subject, got %q", subject)
	}

	// LogMailer dev vs prod redaction
	var prodBuf bytes.Buffer
	prodLogger := slog.New(slog.NewTextHandler(&prodBuf, nil))
	prodMailer := mailer.New("", "RoadKo <noreply@roadko.com>", "production", prodLogger)
	if err := prodMailer.SendPostStatusUpdate(context.Background(), mailer.PostStatusEmail{
		To:             "voter@example.com",
		WorkspaceName:  "Acme",
		PostTitle:      "Dark mode",
		NewStatus:      domain.PostStatusPlanned,
		PostURL:        "https://acme.roadko.com/posts/dark-mode",
		UnsubscribeURL: "https://api.roadko.com/api/v1/public/unsubscribe?token=secret-unsub-token",
		Locale:         domain.LocaleEN,
	}); err != nil {
		t.Fatalf("prod LogMailer SendPostStatusUpdate: %v", err)
	}
	if strings.Contains(prodBuf.String(), "secret-unsub-token") {
		t.Fatalf("production log mailer must not leak unsubscribe token: %s", prodBuf.String())
	}
}
