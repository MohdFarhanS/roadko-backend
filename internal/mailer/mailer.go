package mailer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/roadko/roadko-backend/internal/domain"
)

const defaultResendEndpoint = "https://api.resend.com/emails"

// MagicLinkEmail describes a transactional magic-link sign-in email.
type MagicLinkEmail struct {
	To        string
	LoginURL  string
	ExpiresIn time.Duration
}

// PostStatusEmail describes a voter notification email sent when a post becomes Planned or Shipped.
type PostStatusEmail struct {
	To             string
	RecipientName  string
	WorkspaceName  string
	PostTitle      string
	NewStatus      domain.PostStatus
	PostURL        string
	UnsubscribeURL string
	Locale         domain.Locale
}

// Mailer sends transactional emails using a pluggable driver (Resend or Log/Noop).
type Mailer interface {
	SendMagicLink(ctx context.Context, msg MagicLinkEmail) error
	SendPostStatusUpdate(ctx context.Context, msg PostStatusEmail) error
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

// SendPostStatusUpdate logs a post status notification in dev mode (or logs a redacted warning in production).
func (m *LogMailer) SendPostStatusUpdate(_ context.Context, msg PostStatusEmail) error {
	if m.logSensitive {
		m.logger.Info("dev_mailer_post_status_update",
			slog.String("to", msg.To),
			slog.String("workspace", msg.WorkspaceName),
			slog.String("post_title", msg.PostTitle),
			slog.String("new_status", string(msg.NewStatus)),
			slog.String("post_url", msg.PostURL),
			slog.String("unsubscribe_url", msg.UnsubscribeURL),
		)
		return nil
	}
	m.logger.Warn("mailer_not_configured_status_email_dropped",
		slog.String("to", msg.To),
		slog.String("workspace", msg.WorkspaceName),
		slog.String("new_status", string(msg.NewStatus)),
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
	From    string            `json:"from"`
	To      []string          `json:"to"`
	Subject string            `json:"subject"`
	HTML    string            `json:"html"`
	Text    string            `json:"text"`
	Headers map[string]string `json:"headers,omitempty"`
}

// SendMagicLink posts a magic sign-in email to Resend.
func (m *ResendMailer) SendMagicLink(ctx context.Context, msg MagicLinkEmail) error {
	minutes := int(msg.ExpiresIn.Minutes())
	if minutes <= 0 {
		minutes = 15
	}

	safeLoginURL := html.EscapeString(msg.LoginURL)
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
			minutes, safeLoginURL,
		),
	}

	return m.postEmail(ctx, payload)
}

// SendPostStatusUpdate posts a localized post status update email to Resend.
func (m *ResendMailer) SendPostStatusUpdate(ctx context.Context, msg PostStatusEmail) error {
	subject, textBody, htmlBody := formatPostStatusContent(msg)
	payload := resendEmailPayload{
		From:    m.from,
		To:      []string{msg.To},
		Subject: subject,
		Text:    textBody,
		HTML:    htmlBody,
	}
	if strings.TrimSpace(msg.UnsubscribeURL) != "" {
		payload.Headers = map[string]string{
			"List-Unsubscribe": "<" + msg.UnsubscribeURL + ">",
		}
	}
	return m.postEmail(ctx, payload)
}

func (m *ResendMailer) postEmail(ctx context.Context, payload resendEmailPayload) error {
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

func formatPostStatusContent(msg PostStatusEmail) (subject, textBody, htmlBody string) {
	wsName := strings.TrimSpace(msg.WorkspaceName)
	if wsName == "" {
		wsName = "RoadKo"
	}
	title := strings.TrimSpace(msg.PostTitle)
	safeWS := html.EscapeString(wsName)
	safeTitle := html.EscapeString(title)
	safePostURL := html.EscapeString(msg.PostURL)
	safeUnsubURL := html.EscapeString(msg.UnsubscribeURL)

	if msg.Locale == domain.LocaleID {
		statusLabel := "Direncanakan (Planned)"
		if msg.NewStatus == domain.PostStatusShipped {
			statusLabel = "Dirilis (Shipped)"
		}
		subject = fmt.Sprintf("[%s] Pembaruan status: %s (%s)", wsName, title, statusLabel)
		textBody = fmt.Sprintf(
			"Halo,\n\nSaran yang Anda dukung di %s kini berstatus %s:\n%s\n\nLihat detail: %s\n\nBerhenti berlangganan notifikasi dari %s: %s",
			wsName, statusLabel, title, msg.PostURL, wsName, msg.UnsubscribeURL,
		)
		htmlBody = fmt.Sprintf(
			`<p>Halo,</p><p>Saran yang Anda dukung di <strong>%s</strong> kini berstatus <strong>%s</strong>:</p><p><strong>%s</strong></p><p><a href="%s">Lihat detail saran</a></p><hr/><p style="font-size:12px;color:#666;">Tidak ingin menerima notifikasi dari %s? <a href="%s">Berhenti berlangganan</a>.</p>`,
			safeWS, html.EscapeString(statusLabel), safeTitle, safePostURL, safeWS, safeUnsubURL,
		)
		return subject, textBody, htmlBody
	}

	statusLabel := "Planned"
	if msg.NewStatus == domain.PostStatusShipped {
		statusLabel = "Shipped"
	}
	subject = fmt.Sprintf("[%s] %s is now %s", wsName, title, statusLabel)
	textBody = fmt.Sprintf(
		"Hi,\n\nA feature request you upvoted on %s is now %s:\n%s\n\nView details: %s\n\nUnsubscribe from %s updates: %s",
		wsName, statusLabel, title, msg.PostURL, wsName, msg.UnsubscribeURL,
	)
	htmlBody = fmt.Sprintf(
		`<p>Hi,</p><p>A feature request you upvoted on <strong>%s</strong> is now <strong>%s</strong>:</p><p><strong>%s</strong></p><p><a href="%s">View post details</a></p><hr/><p style="font-size:12px;color:#666;">Do not want email updates from %s? <a href="%s">Unsubscribe</a>.</p>`,
		safeWS, html.EscapeString(statusLabel), safeTitle, safePostURL, safeWS, safeUnsubURL,
	)
	return subject, textBody, htmlBody
}
