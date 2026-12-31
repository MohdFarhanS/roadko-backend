package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/billing"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/handler"
	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/migrate"
	pgrepo "github.com/roadko/roadko-backend/internal/repository/postgres"
	"github.com/roadko/roadko-backend/internal/service"
	"github.com/roadko/roadko-backend/migrations"
)

func postRawWebhook(t *testing.T, endpoint, signature string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new webhook request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if signature != "" {
		req.Header.Set("Paddle-Signature", signature)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do webhook request: %v", err)
	}
	return resp
}

func TestPaddleBillingAndWebhooks_IntegrationPostgres16(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pgContainer, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("roadko_test"),
		postgres.WithUsername("roadko"),
		postgres.WithPassword("roadko_test_pw"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("failed to start postgres 16 container: %v", err)
	}
	defer func() {
		_ = testcontainers.TerminateContainer(pgContainer)
	}()

	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}

	db, err := pgrepo.New(ctx, connStr, 10, 2)
	if err != nil {
		t.Fatalf("connect pgxpool: %v", err)
	}
	defer db.Close()

	runner, err := migrate.NewRunner(db.Pool(), migrations.Files)
	if err != nil {
		t.Fatalf("new migration runner: %v", err)
	}
	if _, err := runner.Up(ctx); err != nil {
		t.Fatalf("migrate up: %v", err)
	}

	tm, err := auth.NewTokenManager("step22-billing-integration-secret-at-least-32b", 24*time.Hour)
	if err != nil {
		t.Fatalf("new token manager: %v", err)
	}

	// Mock Paddle Billing HTTP API server to test real HTTPPaddleClient serialization & auth header
	var paddleMu sync.Mutex
	var lastPaddleAuth string
	var lastPaddlePriceID string
	var lastPaddleCustomData map[string]string
	paddleAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/transactions" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var reqBody struct {
			Items []struct {
				PriceID  string `json:"price_id"`
				Quantity int    `json:"quantity"`
			} `json:"items"`
			CustomData map[string]string `json:"custom_data"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		paddleMu.Lock()
		lastPaddleAuth = r.Header.Get("Authorization")
		if len(reqBody.Items) > 0 {
			lastPaddlePriceID = reqBody.Items[0].PriceID
		}
		lastPaddleCustomData = reqBody.CustomData
		paddleMu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"txn_01paddle_live_mock","checkout":{"url":"https://sandbox-buy.paddle.com/checkout/txn_01paddle_live_mock"}}}`))
	}))
	defer paddleAPI.Close()

	const webhookSecret = "pdl_ntfset_integration_test_secret_987654321"
	now := time.Now().UTC().Truncate(time.Second)

	userRepo := pgrepo.NewUserRepo(db.Pool())
	magicRepo := pgrepo.NewMagicLinkRepo(db.Pool())
	wsRepo := pgrepo.NewWorkspaceRepo(db.Pool())
	boardRepo := pgrepo.NewBoardRepo(db.Pool())
	billingRepo := pgrepo.NewBillingRepo(db.Pool())

	dnsMock := newIntegrationDNSResolver()
	mailDriver := &captureMailer{}

	authSvc := service.NewAuthService(service.AuthServiceDeps{
		Users:        userRepo,
		MagicLinks:   magicRepo,
		Workspaces:   wsRepo,
		Tokens:       tm,
		Mailer:       mailDriver,
		AppBaseURL:   "http://localhost:3000",
		MagicLinkTTL: 15 * time.Minute,
	})
	wsSvc := service.NewWorkspaceService(wsRepo, boardRepo)
	domainSvc := service.NewDomainService(wsRepo, dnsMock, "roadko.com", "cname.roadko.com")

	prices := billing.PriceCatalog{
		ProMonthly:    "pri_pro_monthly_01",
		ProYearly:     "pri_pro_yearly_01",
		GrowthMonthly: "pri_growth_monthly_01",
		GrowthYearly:  "pri_growth_yearly_01",
	}
	billingSvc := service.NewBillingService(service.BillingServiceDeps{
		Workspaces:    wsRepo,
		Billing:       billingRepo,
		Client:        billing.NewHTTPPaddleClient(paddleAPI.URL, "pdl_sdbx_test_api_key", paddleAPI.Client()),
		Prices:        prices,
		PaddleEnv:     "sandbox",
		WebhookSecret: webhookSecret,
		AppBaseURL:    "http://localhost:3000",
	}).WithClock(func() time.Time { return now })

	router := handler.NewRouter(handler.RouterDeps{
		DB:                 db,
		CORSAllowedOrigins: []string{"http://localhost:3000"},
		Tokens:             tm,
		AuthService:        authSvc,
		WorkspaceService:   wsSvc,
		DomainService:      domainSvc,
		BillingService:     billingSvc,
		MagicLinkLimiter:   appmw.NewRateLimiter(100, time.Minute),
		PublicLimiter:      appmw.NewRateLimiter(300, time.Minute),
		AuthLimiter:        appmw.NewRateLimiter(300, time.Minute),
		WebhookLimiter:     appmw.NewRateLimiter(300, time.Minute),
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	signIn := func(email string) string {
		t.Helper()
		expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/auth/magic-link", "", map[string]any{"email": email}, http.StatusAccepted, nil)
		var env struct {
			Data struct {
				AccessToken string `json:"access_token"`
			} `json:"data"`
		}
		expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/auth/verify", "", map[string]any{"token": mailDriver.lastToken(t)}, http.StatusOK, &env)
		return env.Data.AccessToken
	}

	adminToken := signIn("founder@acme.com")
	outsiderToken := signIn("founder@rival.com")

	// Create Acme (Free) and Rival (Free) workspaces
	var acmeWS struct {
		Data struct {
			Workspace domain.Workspace `json:"workspace"`
		} `json:"data"`
	}
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces", adminToken, map[string]any{
		"name": "Acme Product",
		"slug": "acme",
	}, http.StatusCreated, &acmeWS)
	acmeID := acmeWS.Data.Workspace.ID.String()

	var rivalWS struct {
		Data struct {
			Workspace domain.Workspace `json:"workspace"`
		} `json:"data"`
	}
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces", outsiderToken, map[string]any{
		"name": "Rival App",
		"slug": "rival",
	}, http.StatusCreated, &rivalWS)
	rivalID := rivalWS.Data.Workspace.ID.String()

	// =========================================================================
	// 1. CHECKOUT & BILLING READ AUTHORIZATION + VALIDATION
	// =========================================================================
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/workspaces/"+acmeID+"/billing", outsiderToken, nil, http.StatusForbidden, nil)
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+acmeID+"/billing/checkout", outsiderToken, map[string]any{
		"plan": "pro",
	}, http.StatusForbidden, nil)

	var freeBilling struct {
		Data domain.WorkspaceBillingInfo `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/workspaces/"+acmeID+"/billing", adminToken, nil, http.StatusOK, &freeBilling)
	if freeBilling.Data.Plan != domain.PlanFree || freeBilling.Data.Subscription != nil || !freeBilling.Data.PaddleConfigured {
		t.Fatalf("unexpected initial billing state: %+v", freeBilling.Data)
	}

	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+acmeID+"/billing/checkout", adminToken, map[string]any{
		"plan":          "free",
		"billing_cycle": "monthly",
	}, http.StatusUnprocessableEntity, nil)

	var checkoutEnv struct {
		Data domain.CheckoutSession `json:"data"`
	}
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+acmeID+"/billing/checkout", adminToken, map[string]any{
		"plan":          "pro",
		"billing_cycle": "monthly",
	}, http.StatusOK, &checkoutEnv)
	if checkoutEnv.Data.TransactionID != "txn_01paddle_live_mock" || checkoutEnv.Data.AmountCents != 1900 || checkoutEnv.Data.PriceID != "pri_pro_monthly_01" {
		t.Fatalf("unexpected checkout response: %+v", checkoutEnv.Data)
	}
	paddleMu.Lock()
	if lastPaddleAuth != "Bearer pdl_sdbx_test_api_key" || lastPaddlePriceID != "pri_pro_monthly_01" || lastPaddleCustomData["workspace_id"] != acmeID {
		t.Fatalf("unexpected outbound paddle api call: auth=%q price=%q custom_data=%+v", lastPaddleAuth, lastPaddlePriceID, lastPaddleCustomData)
	}
	paddleMu.Unlock()

	// =========================================================================
	// 2. PADDLE WEBHOOK SIGNATURE SECURITY & ANTI-REPLAY (401)
	// =========================================================================
	activatePayload, _ := json.Marshal(map[string]any{
		"event_id":    "evt_01_acme_pro_activate",
		"event_type":  "subscription.activated",
		"occurred_at": now.Format(time.RFC3339),
		"data": map[string]any{
			"id":          "sub_01_acme",
			"status":      "active",
			"customer_id": "ctm_01_acme",
			"custom_data": map[string]any{
				"workspace_id": acmeID,
				"plan":         "pro",
			},
			"current_billing_period": map[string]any{
				"starts_at": now.Format(time.RFC3339),
				"ends_at":   now.Add(30 * 24 * time.Hour).Format(time.RFC3339),
			},
			"items": []map[string]any{
				{"price": map[string]any{"id": "pri_pro_monthly_01"}, "quantity": 1},
			},
		},
	})

	// Missing signature -> 401
	resp := postRawWebhook(t, srv.URL+"/api/v1/webhooks/paddle", "", activatePayload)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing signature, got %d", resp.StatusCode)
	}

	// Wrong signature -> 401
	resp = postRawWebhook(t, srv.URL+"/api/v1/webhooks/paddle", billing.SignPaddleWebhook(activatePayload, "wrong-secret", now), activatePayload)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong signature, got %d", resp.StatusCode)
	}

	// Expired timestamp (> 5m old) -> 401
	resp = postRawWebhook(t, srv.URL+"/api/v1/webhooks/paddle", billing.SignPaddleWebhook(activatePayload, webhookSecret, now.Add(-6*time.Minute)), activatePayload)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired timestamp, got %d", resp.StatusCode)
	}

	// Far-future timestamp (> 5m ahead) -> 401
	resp = postRawWebhook(t, srv.URL+"/api/v1/webhooks/paddle", billing.SignPaddleWebhook(activatePayload, webhookSecret, now.Add(6*time.Minute)), activatePayload)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for future timestamp, got %d", resp.StatusCode)
	}

	// Tampered body -> 401
	validSig := billing.SignPaddleWebhook(activatePayload, webhookSecret, now)
	resp = postRawWebhook(t, srv.URL+"/api/v1/webhooks/paddle", validSig, append(activatePayload, ' '))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for tampered body, got %d", resp.StatusCode)
	}

	// Confirm 0 webhook_events rows were persisted for rejected signatures
	var evtCount int
	if err := db.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM webhook_events`).Scan(&evtCount); err != nil {
		t.Fatalf("count webhook_events: %v", err)
	}
	if evtCount != 0 {
		t.Fatalf("expected 0 webhook_events after failed signatures, got %d", evtCount)
	}

	// =========================================================================
	// 3. SUBSCRIPTION ACTIVATION + IDEMPOTENT RETRY + PRO FEATURE UNLOCK
	// =========================================================================
	sendSignedWebhook := func(payload map[string]any) domain.WebhookProcessResult {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal webhook: %v", err)
		}
		sig := billing.SignPaddleWebhook(raw, webhookSecret, now)
		r := postRawWebhook(t, srv.URL+"/api/v1/webhooks/paddle", sig, raw)
		defer func() { _ = r.Body.Close() }()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 OK for valid webhook, got %d", r.StatusCode)
		}
		var env struct {
			Data domain.WebhookProcessResult `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			t.Fatalf("decode webhook result: %v", err)
		}
		return env.Data
	}

	// First delivery: activates Pro
	r1 := postRawWebhook(t, srv.URL+"/api/v1/webhooks/paddle", validSig, activatePayload)
	var res1 struct {
		Data domain.WebhookProcessResult `json:"data"`
	}
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on first activation webhook, got %d", r1.StatusCode)
	}
	if err := json.NewDecoder(r1.Body).Decode(&res1); err != nil {
		t.Fatalf("decode res1: %v", err)
	}
	_ = r1.Body.Close()
	if res1.Data.Duplicate || res1.Data.Plan == nil || *res1.Data.Plan != domain.PlanPro || res1.Data.Status == nil || *res1.Data.Status != domain.SubStatusActive {
		t.Fatalf("unexpected first activation result: %+v", res1.Data)
	}

	// Duplicate retry: exact same event_id -> 200 OK, duplicate=true, no side effects
	r2 := postRawWebhook(t, srv.URL+"/api/v1/webhooks/paddle", validSig, activatePayload)
	var res2 struct {
		Data domain.WebhookProcessResult `json:"data"`
	}
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on duplicate webhook retry, got %d", r2.StatusCode)
	}
	if err := json.NewDecoder(r2.Body).Decode(&res2); err != nil {
		t.Fatalf("decode res2: %v", err)
	}
	_ = r2.Body.Close()
	if !res2.Data.Duplicate || res2.Data.Action != "duplicate_ignored" {
		t.Fatalf("expected duplicate_ignored on retry, got %+v", res2.Data)
	}

	// Verify GET /billing reflects active Pro subscription
	var proBilling struct {
		Data domain.WorkspaceBillingInfo `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/workspaces/"+acmeID+"/billing", adminToken, nil, http.StatusOK, &proBilling)
	if proBilling.Data.Plan != domain.PlanPro || proBilling.Data.Subscription == nil || proBilling.Data.Subscription.ProviderSubID != "sub_01_acme" || proBilling.Data.Subscription.Status != domain.SubStatusActive {
		t.Fatalf("unexpected pro billing info: %+v", proBilling.Data)
	}

	// Verify Pro unlocked creating a 3rd board AND configuring a verified custom domain
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+acmeID+"/boards", adminToken, map[string]any{
		"name": "Integrations",
		"slug": "integrations",
	}, http.StatusCreated, nil)

	dnsMock.Set("feedback.acme.io", "cname.roadko.com.")
	expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+acmeID+"/domain", adminToken, map[string]any{
		"custom_domain": "feedback.acme.io",
		"verify":        true,
	}, http.StatusOK, nil)

	var resolvePro struct {
		Data domain.PublicWorkspaceInfo `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/resolve-host?host="+url.QueryEscape("feedback.acme.io"), "", nil, http.StatusOK, &resolvePro)
	if resolvePro.Data.ShowPoweredBy {
		t.Fatal("expected show_powered_by=false for active Pro workspace")
	}

	// =========================================================================
	// 4. UPGRADE PRO -> GROWTH, PAST_DUE, CROSS-TENANT GUARD, CANCELED -> FREE
	// =========================================================================
	upgradeRes := sendSignedWebhook(map[string]any{
		"event_id":    "evt_02_acme_growth_upgrade",
		"event_type":  "subscription.updated",
		"occurred_at": now.Format(time.RFC3339),
		"data": map[string]any{
			"id":          "sub_01_acme",
			"status":      "active",
			"customer_id": "ctm_01_acme",
			"items": []map[string]any{
				{"price": map[string]any{"id": "pri_growth_yearly_01"}, "quantity": 1},
			},
			"current_billing_period": map[string]any{
				"starts_at": now.Format(time.RFC3339),
				"ends_at":   now.Add(365 * 24 * time.Hour).Format(time.RFC3339),
			},
		},
	})
	if upgradeRes.Plan == nil || *upgradeRes.Plan != domain.PlanGrowth {
		t.Fatalf("expected upgrade to growth, got %+v", upgradeRes)
	}

	// Past due event without custom_data or items -> resolved via provider_sub_id, keeps growth plan during dunning
	pastDueRes := sendSignedWebhook(map[string]any{
		"event_id":    "evt_03_acme_past_due",
		"event_type":  "subscription.past_due",
		"occurred_at": now.Format(time.RFC3339),
		"data": map[string]any{
			"id":     "sub_01_acme",
			"status": "past_due",
		},
	})
	if pastDueRes.Status == nil || *pastDueRes.Status != domain.SubStatusPastDue || pastDueRes.Plan == nil || *pastDueRes.Plan != domain.PlanGrowth {
		t.Fatalf("expected past_due keeping growth plan, got %+v", pastDueRes)
	}

	// Cross-tenant hijack attempt: same provider_sub_id bound to Acme, claiming Rival workspace_id
	hijackRes := sendSignedWebhook(map[string]any{
		"event_id":    "evt_04_hijack_attempt",
		"event_type":  "subscription.updated",
		"occurred_at": now.Format(time.RFC3339),
		"data": map[string]any{
			"id":     "sub_01_acme",
			"status": "active",
			"custom_data": map[string]any{
				"workspace_id": rivalID,
				"plan":         "growth",
			},
		},
	})
	if hijackRes.Action != "ignored_workspace_mismatch" {
		t.Fatalf("expected ignored_workspace_mismatch, got %+v", hijackRes)
	}

	// Confirm Rival workspace remained Free
	var rivalBilling struct {
		Data domain.WorkspaceBillingInfo `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/workspaces/"+rivalID+"/billing", outsiderToken, nil, http.StatusOK, &rivalBilling)
	if rivalBilling.Data.Plan != domain.PlanFree || rivalBilling.Data.Subscription != nil {
		t.Fatalf("rival workspace should remain free, got %+v", rivalBilling.Data)
	}

	// Non-subscription Paddle event -> ignored gracefully and recorded idempotently
	otherRes := sendSignedWebhook(map[string]any{
		"event_id":   "evt_05_customer_created",
		"event_type": "customer.created",
		"data":       map[string]any{"id": "ctm_01_acme"},
	})
	if otherRes.Action != "ignored_event_type" || otherRes.Duplicate {
		t.Fatalf("expected ignored_event_type, got %+v", otherRes)
	}

	// Subscription canceled -> downgrades Acme back to Free and immediately locks Pro+ custom domain
	cancelRes := sendSignedWebhook(map[string]any{
		"event_id":    "evt_06_acme_canceled",
		"event_type":  "subscription.canceled",
		"occurred_at": now.Format(time.RFC3339),
		"data": map[string]any{
			"id":          "sub_01_acme",
			"status":      "canceled",
			"canceled_at": now.Format(time.RFC3339),
		},
	})
	if cancelRes.Plan == nil || *cancelRes.Plan != domain.PlanFree || cancelRes.Status == nil || *cancelRes.Status != domain.SubStatusCanceled {
		t.Fatalf("expected downgrade to free on cancel, got %+v", cancelRes)
	}

	// Verify custom domain host resolution and PATCH /domain are immediately gated again
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/resolve-host?host="+url.QueryEscape("feedback.acme.io"), "", nil, http.StatusNotFound, nil)
	expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+acmeID+"/domain", adminToken, map[string]any{
		"custom_domain": "feedback.acme.io",
	}, http.StatusForbidden, nil)

	// =========================================================================
	// 5. RE-SUBSCRIBE WITH NEW SUB ID + STALE CANCELED GUARD
	// =========================================================================
	resubRes := sendSignedWebhook(map[string]any{
		"event_id":    "evt_07_acme_resub_pro",
		"event_type":  "subscription.activated",
		"occurred_at": now.Format(time.RFC3339),
		"data": map[string]any{
			"id":          "sub_02_acme_new",
			"status":      "active",
			"customer_id": "ctm_01_acme",
			"custom_data": map[string]any{
				"workspace_id": acmeID,
				"plan":         "pro",
			},
			"current_billing_period": map[string]any{
				"starts_at": now.Format(time.RFC3339),
				"ends_at":   now.Add(30 * 24 * time.Hour).Format(time.RFC3339),
			},
			"items": []map[string]any{
				{"price": map[string]any{"id": "pri_pro_monthly_01"}, "quantity": 1},
			},
		},
	})
	if resubRes.Plan == nil || *resubRes.Plan != domain.PlanPro || resubRes.Status == nil || *resubRes.Status != domain.SubStatusActive {
		t.Fatalf("expected re-subscribe to activate pro, got %+v", resubRes)
	}

	// Delayed cancellation for the OLD sub_01_acme carrying workspace_id must be ignored without downgrading sub_02_acme_new
	staleCancelRes := sendSignedWebhook(map[string]any{
		"event_id":    "evt_08_stale_sub01_cancel",
		"event_type":  "subscription.canceled",
		"occurred_at": now.Format(time.RFC3339),
		"data": map[string]any{
			"id":          "sub_01_acme",
			"status":      "canceled",
			"canceled_at": now.Format(time.RFC3339),
			"custom_data": map[string]any{
				"workspace_id": acmeID,
				"plan":         "pro",
			},
		},
	})
	if staleCancelRes.Action != "ignored_stale_subscription" {
		t.Fatalf("expected ignored_stale_subscription for delayed old sub cancel, got %+v", staleCancelRes)
	}

	// Verify Acme remains active Pro on sub_02_acme_new
	var afterStaleBilling struct {
		Data domain.WorkspaceBillingInfo `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/workspaces/"+acmeID+"/billing", adminToken, nil, http.StatusOK, &afterStaleBilling)
	if afterStaleBilling.Data.Plan != domain.PlanPro ||
		afterStaleBilling.Data.Subscription == nil ||
		afterStaleBilling.Data.Subscription.ProviderSubID != "sub_02_acme_new" ||
		afterStaleBilling.Data.Subscription.Status != domain.SubStatusActive {
		t.Fatalf("stale cancel should not affect newer active subscription, got %+v", afterStaleBilling.Data)
	}
}
