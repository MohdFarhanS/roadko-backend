package billing

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/roadko/roadko-backend/internal/domain"
)

// DefaultWebhookMaxSkew enforces a 5-minute replay-protection window for Paddle webhook timestamps.
const DefaultWebhookMaxSkew = 5 * time.Minute

// SignPaddleWebhook builds a Paddle-Signature header ("ts=<unix>;h1=<hex>") using HMAC-SHA256
// over "<ts>:<rawBody>". Primarily intended for tests and local verification helpers.
func SignPaddleWebhook(rawBody []byte, secret string, ts time.Time) string {
	tsStr := strconv.FormatInt(ts.UTC().Unix(), 10)
	sig := computePaddleHMAC(tsStr, rawBody, secret)
	return fmt.Sprintf("ts=%s;h1=%s", tsStr, hex.EncodeToString(sig))
}

// VerifyPaddleSignature validates the Paddle-Signature header using constant-time HMAC-SHA256
// verification and enforces the anti-replay timestamp window (default 5 minutes).
// Supports multiple h1 values (Paddle key rotation) without short-circuiting comparisons.
func VerifyPaddleSignature(header string, rawBody []byte, secret string, now time.Time, maxSkew time.Duration) error {
	if secret == "" || strings.TrimSpace(header) == "" {
		return domain.ErrInvalidWebhookSignature
	}
	if maxSkew <= 0 {
		maxSkew = DefaultWebhookMaxSkew
	}

	var tsRaw string
	seenTS := false
	signatures := make([]string, 0, 2)

	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return domain.ErrInvalidWebhookSignature
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "ts":
			if seenTS || val == "" {
				return domain.ErrInvalidWebhookSignature
			}
			tsRaw = val
			seenTS = true
		case "h1":
			if val == "" {
				return domain.ErrInvalidWebhookSignature
			}
			signatures = append(signatures, val)
		}
	}

	if !seenTS || len(signatures) == 0 {
		return domain.ErrInvalidWebhookSignature
	}

	tsUnix, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil || tsUnix <= 0 {
		return domain.ErrInvalidWebhookSignature
	}

	signedAt := time.Unix(tsUnix, 0).UTC()
	delta := now.UTC().Sub(signedAt)
	if delta < 0 {
		delta = -delta
	}
	if delta > maxSkew {
		return domain.ErrInvalidWebhookSignature
	}

	expectedMAC := computePaddleHMAC(tsRaw, rawBody, secret)
	var matched byte
	for _, sigHex := range signatures {
		providedMAC, err := hex.DecodeString(sigHex)
		if err != nil {
			continue
		}
		if hmac.Equal(providedMAC, expectedMAC) {
			matched |= 1
		}
	}
	if matched == 0 {
		return domain.ErrInvalidWebhookSignature
	}
	return nil
}

func computePaddleHMAC(tsRaw string, rawBody []byte, secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(tsRaw))
	_, _ = mac.Write([]byte(":"))
	_, _ = mac.Write(rawBody)
	return mac.Sum(nil)
}

// PaddleEvent represents the top-level envelope sent by Paddle Billing webhooks.
type PaddleEvent struct {
	EventID        string          `json:"event_id"`
	EventType      string          `json:"event_type"`
	OccurredAt     string          `json:"occurred_at"`
	NotificationID string          `json:"notification_id"`
	Data           json.RawMessage `json:"data"`
}

// PaddleSubscriptionData captures the subscription fields required for RoadKo plan synchronization.
type PaddleSubscriptionData struct {
	ID                   string                   `json:"id"`
	Status               string                   `json:"status"`
	CustomerID           string                   `json:"customer_id"`
	CustomData           map[string]any           `json:"custom_data"`
	CurrentBillingPeriod *PaddleBillingPeriod     `json:"current_billing_period"`
	NextBilledAt         *string                  `json:"next_billed_at"`
	CanceledAt           *string                  `json:"canceled_at"`
	Items                []PaddleSubscriptionItem `json:"items"`
}

// PaddleBillingPeriod models Paddle's current_billing_period object.
type PaddleBillingPeriod struct {
	StartsAt string `json:"starts_at"`
	EndsAt   string `json:"ends_at"`
}

// PaddleSubscriptionItem models one line item inside a Paddle subscription webhook payload.
type PaddleSubscriptionItem struct {
	Price struct {
		ID        string `json:"id"`
		ProductID string `json:"product_id"`
	} `json:"price"`
	Quantity int `json:"quantity"`
}

// CustomDataString extracts a trimmed string value from custom_data if present and string-typed.
func (d PaddleSubscriptionData) CustomDataString(key string) string {
	if d.CustomData == nil {
		return ""
	}
	raw, ok := d.CustomData[key]
	if !ok || raw == nil {
		return ""
	}
	str, ok := raw.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(str)
}

// ParsePaddleEvent decodes and validates the top-level Paddle webhook JSON envelope.
func ParsePaddleEvent(rawBody []byte) (PaddleEvent, error) {
	var evt PaddleEvent
	if err := json.Unmarshal(rawBody, &evt); err != nil {
		return PaddleEvent{}, fmt.Errorf("billing: decode paddle event: %w", err)
	}
	evt.EventID = strings.TrimSpace(evt.EventID)
	evt.EventType = strings.TrimSpace(evt.EventType)
	if evt.EventID == "" || evt.EventType == "" {
		return PaddleEvent{}, errors.New("billing: paddle event missing event_id or event_type")
	}
	return evt, nil
}

// ParseSubscriptionData decodes the nested subscription data object from a subscription.* Paddle event.
func (e PaddleEvent) ParseSubscriptionData() (PaddleSubscriptionData, error) {
	var sub PaddleSubscriptionData
	if len(e.Data) == 0 {
		return PaddleSubscriptionData{}, errors.New("billing: paddle subscription event missing data")
	}
	if err := json.Unmarshal(e.Data, &sub); err != nil {
		return PaddleSubscriptionData{}, fmt.Errorf("billing: decode paddle subscription data: %w", err)
	}
	sub.ID = strings.TrimSpace(sub.ID)
	sub.Status = strings.ToLower(strings.TrimSpace(sub.Status))
	sub.CustomerID = strings.TrimSpace(sub.CustomerID)
	if sub.ID == "" {
		return PaddleSubscriptionData{}, errors.New("billing: paddle subscription data missing id")
	}
	return sub, nil
}

// PeriodEnd extracts the best available period-end timestamp from subscription data or event occurred_at.
func (d PaddleSubscriptionData) PeriodEnd(occurredAt string, fallback time.Time) time.Time {
	candidates := make([]string, 0, 4)
	if d.CurrentBillingPeriod != nil && strings.TrimSpace(d.CurrentBillingPeriod.EndsAt) != "" {
		candidates = append(candidates, d.CurrentBillingPeriod.EndsAt)
	}
	if d.NextBilledAt != nil && strings.TrimSpace(*d.NextBilledAt) != "" {
		candidates = append(candidates, *d.NextBilledAt)
	}
	if d.CanceledAt != nil && strings.TrimSpace(*d.CanceledAt) != "" {
		candidates = append(candidates, *d.CanceledAt)
	}
	if strings.TrimSpace(occurredAt) != "" {
		candidates = append(candidates, occurredAt)
	}
	for _, raw := range candidates {
		if parsed, ok := parsePaddleTime(raw); ok {
			return parsed
		}
	}
	return fallback.UTC()
}

func parsePaddleTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}
