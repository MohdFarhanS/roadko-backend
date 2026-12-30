package mailer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const defaultResendEndpoint = "https://api.resend.com/emails"

// MagicLinkEmail describes a transactional magic-link sign-in email.
type MagicLinkEmail struct {
	To        string
	LoginURL  string
	ExpiresIn time.Duration
}

// Mailer sends transactional emails using a pluggable driver (Resend or Log/Noop).
type Mailer interface {
	SendMagicLink(ctx context.Context, msg MagicLinkEmail) error
}

// New selects ResendMailer when apiKey is configured, or falls back to LogMailer in local/dev environments.
func New(apiKey, from, appEnv string, logger *slog.Logger) Mailer {
	if strings.TrimSpace(apiKey) != "" {
		return NewResendMailer(apiKey, from, nil)
	}
	return NewLogMailer(logger, appEnv != "production")
}

// LogMailer records email delivery attempts in logs for local development without failing when RESEND_API_KEY is empty.
type LogMailer struct {
	logger       *slog.Logger
	logSensitive bool
}

// NewLogMailer creates a Log/Noop mailer driver. logSensitive must be false in production.
func NewLogMailer(logger *slog.Logger, logSensitive bool) *LogMailer {
	if logger == nil {
		logger = slog.Default()
	}
	return &LogMailer{
		logger:       logger,
		logSensitive: logSensitive,
	}
}

// SendMagicLink logs the outgoing magic link in dev mode (or logs a redacted warning in production).
func (m *LogMailer) SendMagicLink(_ context.Context, msg MagicLinkEmail) error {
	if m.logSensitive {
		m.logger.Info("dev_mailer_magic_link",
			slog.String("to", msg.To),
			slog.String("login_url", msg.LoginURL),
			slog.Int("expires_in_minutes", int(msg.ExpiresIn.Minutes())),
		)
		return nil
	}
	m.logger.Warn("mailer_not_configured_magic_link_dropped",
		slog.String("to", msg.To),
	)
	return nil
}

// ResendMailer delivers transactional emails through the Resend HTTPS API.
type ResendMailer struct {
	apiKey     string
	from       string
	endpoint   string
	httpClient *http.Client
}

// NewResendMailer creates a Resend API mailer client.
func NewResendMailer(apiKey, from string, httpClient *http.Client) *ResendMailer {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	if strings.TrimSpace(from) == "" {
		from = "RoadKo <noreply@roadko.com>"
	}
	return &ResendMailer{
		apiKey:     strings.TrimSpace(apiKey),
		from:       strings.TrimSpace(from),
		endpoint:   defaultResendEndpoint,
		httpClient: httpClient,
	}
}

// WithEndpoint overrides the Resend API URL (for testing).
func (m *ResendMailer) WithEndpoint(endpoint string) *ResendMailer {
	if strings.TrimSpace(endpoint) != "" {
		m.endpoint = strings.TrimSpace(endpoint)
	}
	return m
}

type resendEmailPayload struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	HTML    string   `json:"html"`
	Text    string   `json:"text"`
}

// SendMagicLink posts a magic sign-in email to Resend.
func (m *ResendMailer) SendMagicLink(ctx context.Context, msg MagicLinkEmail) error {
	minutes := int(msg.ExpiresIn.Minutes())
	if minutes <= 0 {
		minutes = 15
	}

	payload := resendEmailPayload{
		From:    m.from,
		To:      []string{msg.To},
		Subject: "Your RoadKo sign-in link",
		Text: fmt.Sprintf(
			"Sign in to RoadKo using this one-time link (expires in %d minutes):\n\n%s\n\nIf you did not request this email, you can safely ignore it.",
			minutes, msg.LoginURL,
		),
		HTML: fmt.Sprintf(
			`<p>Sign in to <strong>RoadKo</strong> using this one-time link (expires in %d minutes):</p><p><a href="%s">Sign in to RoadKo</a></p><p>If you did not request this email, you can safely ignore it.</p>`,
			minutes, msg.LoginURL,
		),
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("mailer: marshal resend payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("mailer: build resend request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+m.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("mailer: send resend request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("mailer: resend returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	return nil
}
