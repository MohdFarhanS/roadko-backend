package billing_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/roadko/roadko-backend/internal/billing"
	"github.com/roadko/roadko-backend/internal/domain"
)

func TestVerifyPaddleSignature(t *testing.T) {
	const secret = "pdl_ntfset_test_secret_1234567890"
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	body := []byte(`{"event_id":"evt_123","event_type":"subscription.activated","data":{"id":"sub_1"}}`)

	validHeader := billing.SignPaddleWebhook(body, secret, now)

	t.Run("valid signature within window", func(t *testing.T) {
		if err := billing.VerifyPaddleSignature(validHeader, body, secret, now.Add(2*time.Minute), billing.DefaultWebhookMaxSkew); err != nil {
			t.Fatalf("expected valid signature, got %v", err)
		}
	})

	t.Run("valid rotated multi-h1 signature", func(t *testing.T) {
		tsStr := fmt.Sprintf("%d", now.Unix())
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(tsStr + ":"))
		_, _ = mac.Write(body)
		goodHex := hex.EncodeToString(mac.Sum(nil))
		header := fmt.Sprintf("ts=%s;h1=%s;h1=%s", tsStr, strings.Repeat("aa", 32), goodHex)

		if err := billing.VerifyPaddleSignature(header, body, secret, now, billing.DefaultWebhookMaxSkew); err != nil {
			t.Fatalf("expected multi-h1 signature to pass, got %v", err)
		}
	})

	t.Run("rejects tampered body", func(t *testing.T) {
		tampered := []byte(`{"event_id":"evt_123","event_type":"subscription.activated","data":{"id":"sub_2"}}`)
		err := billing.VerifyPaddleSignature(validHeader, tampered, secret, now, billing.DefaultWebhookMaxSkew)
		if !errors.Is(err, domain.ErrInvalidWebhookSignature) {
			t.Fatalf("expected ErrInvalidWebhookSignature, got %v", err)
		}
	})

	t.Run("rejects wrong secret", func(t *testing.T) {
		err := billing.VerifyPaddleSignature(validHeader, body, "wrong-secret", now, billing.DefaultWebhookMaxSkew)
		if !errors.Is(err, domain.ErrInvalidWebhookSignature) {
			t.Fatalf("expected ErrInvalidWebhookSignature, got %v", err)
		}
	})

	t.Run("rejects empty secret (fail closed)", func(t *testing.T) {
		err := billing.VerifyPaddleSignature(validHeader, body, "", now, billing.DefaultWebhookMaxSkew)
		if !errors.Is(err, domain.ErrInvalidWebhookSignature) {
			t.Fatalf("expected ErrInvalidWebhookSignature, got %v", err)
		}
	})

	t.Run("rejects expired timestamp > 5 minutes old", func(t *testing.T) {
		staleHeader := billing.SignPaddleWebhook(body, secret, now.Add(-5*time.Minute-time.Second))
		err := billing.VerifyPaddleSignature(staleHeader, body, secret, now, billing.DefaultWebhookMaxSkew)
		if !errors.Is(err, domain.ErrInvalidWebhookSignature) {
			t.Fatalf("expected ErrInvalidWebhookSignature for stale timestamp, got %v", err)
		}
	})

	t.Run("rejects future timestamp > 5 minutes ahead", func(t *testing.T) {
		futureHeader := billing.SignPaddleWebhook(body, secret, now.Add(5*time.Minute+time.Second))
		err := billing.VerifyPaddleSignature(futureHeader, body, secret, now, billing.DefaultWebhookMaxSkew)
		if !errors.Is(err, domain.ErrInvalidWebhookSignature) {
			t.Fatalf("expected ErrInvalidWebhookSignature for future timestamp, got %v", err)
		}
	})

	t.Run("rejects malformed headers", func(t *testing.T) {
		badHeaders := []string{
			"",
			"invalid",
			"ts=abc;h1=deadbeef",
			"ts=1700000000",
			"h1=deadbeef",
			"ts=1700000000;ts=1700000001;h1=deadbeef",
			fmt.Sprintf("ts=%d;h1=not-hex-zzzz", now.Unix()),
		}
		for _, hdr := range badHeaders {
			err := billing.VerifyPaddleSignature(hdr, body, secret, now, billing.DefaultWebhookMaxSkew)
			if !errors.Is(err, domain.ErrInvalidWebhookSignature) {
				t.Fatalf("header %q: expected ErrInvalidWebhookSignature, got %v", hdr, err)
			}
		}
	})
}

func TestParsePaddleEventAndSubscriptionData(t *testing.T) {
	raw := []byte(`{
		"event_id": "evt_01h9abc",
		"event_type": "subscription.activated",
		"occurred_at": "2026-12-31T09:00:00Z",
		"data": {
			"id": "sub_01h9sub",
			"status": "active",
			"customer_id": "ctm_01h9ctm",
			"custom_data": {
				"workspace_id": "11111111-1111-1111-1111-111111111111",
				"plan": "pro"
			},
			"current_billing_period": {
				"starts_at": "2026-12-31T09:00:00Z",
				"ends_at": "2027-01-31T09:00:00Z"
			},
			"items": [{"price": {"id": "pri_pro_mo"}, "quantity": 1}]
		}
	}`)

	evt, err := billing.ParsePaddleEvent(raw)
	if err != nil {
		t.Fatalf("ParsePaddleEvent failed: %v", err)
	}
	if evt.EventID != "evt_01h9abc" || evt.EventType != "subscription.activated" {
		t.Fatalf("unexpected event envelope: %+v", evt)
	}

	sub, err := evt.ParseSubscriptionData()
	if err != nil {
		t.Fatalf("ParseSubscriptionData failed: %v", err)
	}
	if sub.ID != "sub_01h9sub" || sub.CustomerID != "ctm_01h9ctm" || sub.Status != "active" {
		t.Fatalf("unexpected subscription data: %+v", sub)
	}
	if sub.CustomDataString("workspace_id") != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("unexpected workspace_id custom_data: %q", sub.CustomDataString("workspace_id"))
	}
	end := sub.PeriodEnd(evt.OccurredAt, time.Now())
	if end.Format(time.RFC3339) != "2027-01-31T09:00:00Z" {
		t.Fatalf("unexpected period end: %s", end.Format(time.RFC3339))
	}
}

func TestPriceCatalogAndClients(t *testing.T) {
	cat := (billing.PriceCatalog{
		ProMonthly:    "pri_pro_m",
		ProYearly:     "pri_pro_y",
		GrowthMonthly: "pri_growth_m",
		GrowthYearly:  "pri_growth_y",
	})

	id, ok := cat.PriceIDFor(domain.PlanPro, domain.BillingCycleMonthly)
	if !ok || id != "pri_pro_m" {
		t.Fatalf("unexpected price id: %q %v", id, ok)
	}
	plan, ok := cat.PlanForPriceID("pri_growth_y")
	if !ok || plan != domain.PlanGrowth {
		t.Fatalf("unexpected reverse lookup: %q %v", plan, ok)
	}
	if _, ok := cat.PriceIDFor(domain.PlanFree, domain.BillingCycleMonthly); ok {
		t.Fatal("free plan must not have a Paddle price ID")
	}

	// Test HTTP Paddle Client against mock Paddle API server
	var gotAuth string
	var gotPriceID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/transactions" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		var req struct {
			Items []struct {
				PriceID string `json:"price_id"`
			} `json:"items"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Items) > 0 {
			gotPriceID = req.Items[0].PriceID
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"txn_01paddle","checkout":{"url":"https://sandbox-buy.paddle.com/checkout/txn_01paddle"}}}`))
	}))
	defer srv.Close()

	httpClient := billing.NewHTTPPaddleClient(srv.URL, "pdl_sdbx_secret_key", srv.Client())
	res, err := httpClient.CreateTransaction(context.Background(), billing.CreateTransactionRequest{
		PriceID:   "pri_pro_m",
		ReturnURL: "https://app.roadko.com/acme/billing",
		CustomData: map[string]string{
			"workspace_id": "11111111-1111-1111-1111-111111111111",
		},
	})
	if err != nil {
		t.Fatalf("HTTPPaddleClient.CreateTransaction failed: %v", err)
	}
	if gotAuth != "Bearer pdl_sdbx_secret_key" || gotPriceID != "pri_pro_m" {
		t.Fatalf("unexpected outbound paddle request: auth=%q price=%q", gotAuth, gotPriceID)
	}
	if res.TransactionID != "txn_01paddle" || !strings.Contains(res.CheckoutURL, "txn_01paddle") {
		t.Fatalf("unexpected transaction response: %+v", res)
	}

	// Test DevMockPaddleClient
	devClient := billing.NewDevMockPaddleClient("http://localhost:3000")
	devRes, err := devClient.CreateTransaction(context.Background(), billing.CreateTransactionRequest{
		PriceID:    "pri_dev_pro_monthly",
		ReturnURL:  "http://localhost:3000/app/acme/billing",
		CustomData: map[string]string{"plan": "pro"},
	})
	if err != nil {
		t.Fatalf("DevMockPaddleClient failed: %v", err)
	}
	if !strings.HasPrefix(devRes.TransactionID, "txn_dev_") || !strings.Contains(devRes.CheckoutURL, "mock_checkout=1") {
		t.Fatalf("unexpected dev mock result: %+v", devRes)
	}

	// Test UnconfiguredPaddleClient
	if _, err := (billing.UnconfiguredPaddleClient{}).CreateTransaction(context.Background(), billing.CreateTransactionRequest{}); !errors.Is(err, domain.ErrProviderNotConfigured) {
		t.Fatalf("expected ErrProviderNotConfigured, got %v", err)
	}
}
