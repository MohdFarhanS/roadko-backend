package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/billing"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
	"github.com/roadko/roadko-backend/internal/service"
)

type fakeBillingRepo struct {
	subByWS   map[uuid.UUID]domain.Subscription
	seenEvts  map[string]bool
	lastEvent domain.WebhookEvent
	lastSync  *repository.SubscriptionSyncParams
}

func newFakeBillingRepo() *fakeBillingRepo {
	return &fakeBillingRepo{
		subByWS:  make(map[uuid.UUID]domain.Subscription),
		seenEvts: make(map[string]bool),
	}
}

func (r *fakeBillingRepo) FindSubscriptionByWorkspaceID(_ context.Context, workspaceID uuid.UUID) (domain.Subscription, error) {
	sub, ok := r.subByWS[workspaceID]
	if !ok {
		return domain.Subscription{}, domain.ErrNotFound
	}
	return sub, nil
}

func (r *fakeBillingRepo) ProcessWebhookIdempotently(
	_ context.Context,
	event domain.WebhookEvent,
	sync *repository.SubscriptionSyncParams,
) (repository.WebhookApplyResult, error) {
	r.lastEvent = event
	r.lastSync = sync

	key := string(event.Provider) + ":" + event.EventID
	if r.seenEvts[key] {
		return repository.WebhookApplyResult{Duplicate: true, Action: "duplicate_ignored"}, nil
	}
	r.seenEvts[key] = true

	if sync == nil {
		return repository.WebhookApplyResult{Duplicate: false, Action: "ignored_event_type"}, nil
	}
	wsID := sync.WorkspaceID
	plan := sync.Plan
	if sync.Status == domain.SubStatusCanceled || sync.Status == domain.SubStatusExpired {
		plan = domain.PlanFree
	}
	status := sync.Status
	return repository.WebhookApplyResult{
		Duplicate:   false,
		Action:      "subscription_synced",
		WorkspaceID: &wsID,
		Plan:        &plan,
		Status:      &status,
	}, nil
}

func TestBillingService_CreateCheckoutAndGetBilling(t *testing.T) {
	wsRepo := newMemWorkspaceRepo()
	billingRepo := newFakeBillingRepo()

	ownerID := uuid.New()
	outsiderID := uuid.New()
	ws, _, err := wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name: "Acme",
		Slug: "acme",
		Plan: domain.PlanFree,
	}, ownerID, nil)
	if err != nil {
		t.Fatalf("seed workspace: %v", err)
	}

	prices := (billing.PriceCatalog{}).WithDevFallbacks()
	svc := service.NewBillingService(service.BillingServiceDeps{
		Workspaces:    wsRepo,
		Billing:       billingRepo,
		Client:        billing.NewDevMockPaddleClient("http://localhost:3000"),
		Prices:        prices,
		PaddleEnv:     "sandbox",
		WebhookSecret: "pdl_ntfset_test_secret_1234567890",
		AppBaseURL:    "http://localhost:3000",
	})

	// Non-member cannot access billing or create checkout
	if _, err := svc.GetWorkspaceBilling(context.Background(), outsiderID, ws.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on GetWorkspaceBilling for outsider, got %v", err)
	}
	if _, err := svc.CreateCheckoutSession(context.Background(), outsiderID, ws.ID, service.CreateCheckoutInput{Plan: "pro"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on CreateCheckoutSession for outsider, got %v", err)
	}

	// Free workspace billing status
	info, err := svc.GetWorkspaceBilling(context.Background(), ownerID, ws.ID)
	if err != nil {
		t.Fatalf("GetWorkspaceBilling failed: %v", err)
	}
	if info.Plan != domain.PlanFree || info.Subscription != nil {
		t.Fatalf("unexpected free billing info: %+v", info)
	}

	// Invalid plan / cycle / return_url rejected with 422 validation error
	if _, err := svc.CreateCheckoutSession(context.Background(), ownerID, ws.ID, service.CreateCheckoutInput{
		Plan:         "free",
		BillingCycle: "weekly",
		ReturnURL:    "javascript:alert(1)",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation, got %v", err)
	}

	// Valid Pro Monthly checkout
	session, err := svc.CreateCheckoutSession(context.Background(), ownerID, ws.ID, service.CreateCheckoutInput{
		Plan: "pro",
	})
	if err != nil {
		t.Fatalf("CreateCheckoutSession failed: %v", err)
	}
	if session.Plan != domain.PlanPro || session.BillingCycle != domain.BillingCycleMonthly || session.AmountCents != 1900 {
		t.Fatalf("unexpected checkout session: %+v", session)
	}
	if session.CustomData["workspace_id"] != ws.ID.String() {
		t.Fatalf("expected workspace_id in custom_data, got %+v", session.CustomData)
	}

	// Valid Growth Yearly checkout
	growthSession, err := svc.CreateCheckoutSession(context.Background(), ownerID, ws.ID, service.CreateCheckoutInput{
		Plan:         "growth",
		BillingCycle: "yearly",
	})
	if err != nil {
		t.Fatalf("CreateCheckoutSession growth yearly failed: %v", err)
	}
	if growthSession.AmountCents != 37200 || growthSession.PriceID != "pri_dev_growth_yearly" {
		t.Fatalf("unexpected growth yearly checkout: %+v", growthSession)
	}
}

func TestBillingService_HandlePaddleWebhook(t *testing.T) {
	const secret = "pdl_ntfset_test_secret_1234567890"
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

	wsRepo := newMemWorkspaceRepo()
	billingRepo := newFakeBillingRepo()
	wsID := uuid.New()

	prices := billing.PriceCatalog{
		ProMonthly:    "pri_pro_mo",
		ProYearly:     "pri_pro_yr",
		GrowthMonthly: "pri_growth_mo",
		GrowthYearly:  "pri_growth_yr",
	}

	svc := service.NewBillingService(service.BillingServiceDeps{
		Workspaces:    wsRepo,
		Billing:       billingRepo,
		Client:        billing.NewDevMockPaddleClient("http://localhost:3000"),
		Prices:        prices,
		PaddleEnv:     "sandbox",
		WebhookSecret: secret,
		AppBaseURL:    "http://localhost:3000",
	}).WithClock(func() time.Time { return now })

	// 1. Price ID takes precedence over custom_data.plan
	payloadBytes, _ := json.Marshal(map[string]any{
		"event_id":    "evt_01activate",
		"event_type":  "subscription.activated",
		"occurred_at": now.Format(time.RFC3339),
		"data": map[string]any{
			"id":          "sub_01activate",
			"status":      "active",
			"customer_id": "ctm_01",
			"custom_data": map[string]any{
				"workspace_id": wsID.String(),
				"plan":         "pro",
			},
			"items": []map[string]any{
				{"price": map[string]any{"id": "pri_growth_mo"}, "quantity": 1},
			},
			"current_billing_period": map[string]any{
				"starts_at": now.Format(time.RFC3339),
				"ends_at":   now.Add(30 * 24 * time.Hour).Format(time.RFC3339),
			},
		},
	})
	sigHeader := billing.SignPaddleWebhook(payloadBytes, secret, now)

	// Invalid signature fails BEFORE parsing/DB
	if _, err := svc.HandlePaddleWebhook(context.Background(), "ts=1;h1=deadbeef", payloadBytes); !errors.Is(err, domain.ErrInvalidWebhookSignature) {
		t.Fatalf("expected ErrInvalidWebhookSignature, got %v", err)
	}

	// Valid webhook succeeds and resolves Growth from authoritative price ID
	res, err := svc.HandlePaddleWebhook(context.Background(), sigHeader, payloadBytes)
	if err != nil {
		t.Fatalf("HandlePaddleWebhook failed: %v", err)
	}
	if res.Duplicate || res.Plan == nil || *res.Plan != domain.PlanGrowth {
		t.Fatalf("expected non-duplicate growth plan from price ID, got %+v", res)
	}

	// Duplicate retry is safely deduplicated
	dupRes, err := svc.HandlePaddleWebhook(context.Background(), sigHeader, payloadBytes)
	if err != nil {
		t.Fatalf("HandlePaddleWebhook duplicate failed: %v", err)
	}
	if !dupRes.Duplicate || dupRes.Action != "duplicate_ignored" {
		t.Fatalf("expected duplicate_ignored, got %+v", dupRes)
	}

	// Non-subscription event is accepted and recorded as ignored_event_type
	infoPayload := []byte(`{"event_id":"evt_02cust","event_type":"customer.created","data":{"id":"ctm_01"}}`)
	infoSig := billing.SignPaddleWebhook(infoPayload, secret, now)
	infoRes, err := svc.HandlePaddleWebhook(context.Background(), infoSig, infoPayload)
	if err != nil {
		t.Fatalf("HandlePaddleWebhook non-subscription failed: %v", err)
	}
	if infoRes.Action != "ignored_event_type" || billingRepo.lastSync != nil {
		t.Fatalf("expected ignored_event_type with nil sync, got %+v", infoRes)
	}
}
