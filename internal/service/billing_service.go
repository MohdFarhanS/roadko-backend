package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/billing"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
)

// CreateCheckoutInput captures admin inputs for POST /api/v1/workspaces/{wid}/billing/checkout.
type CreateCheckoutInput struct {
	Plan         string
	BillingCycle string
	ReturnURL    string
}

// BillingServiceDeps groups dependencies for constructing BillingService.
type BillingServiceDeps struct {
	Workspaces    repository.WorkspaceRepository
	Billing       repository.BillingRepository
	Client        billing.CheckoutClient
	Prices        billing.PriceCatalog
	PaddleEnv     string
	WebhookSecret string
	AppBaseURL    string
	MaxSkew       time.Duration
}

// BillingService coordinates Paddle checkout creation, constant-time HMAC webhook verification,
// and idempotent workspace plan synchronization.
type BillingService struct {
	workspaces    repository.WorkspaceRepository
	billing       repository.BillingRepository
	client        billing.CheckoutClient
	prices        billing.PriceCatalog
	paddleEnv     string
	webhookSecret string
	appBaseURL    string
	maxSkew       time.Duration
	now           func() time.Time
}

// NewBillingService constructs a BillingService with safe defaults.
func NewBillingService(deps BillingServiceDeps) *BillingService {
	env := strings.ToLower(strings.TrimSpace(deps.PaddleEnv))
	if env == "" {
		env = "sandbox"
	}
	client := deps.Client
	if client == nil {
		client = billing.UnconfiguredPaddleClient{}
	}
	maxSkew := deps.MaxSkew
	if maxSkew <= 0 {
		maxSkew = billing.DefaultWebhookMaxSkew
	}
	return &BillingService{
		workspaces:    deps.Workspaces,
		billing:       deps.Billing,
		client:        client,
		prices:        deps.Prices,
		paddleEnv:     env,
		webhookSecret: deps.WebhookSecret,
		appBaseURL:    strings.TrimRight(strings.TrimSpace(deps.AppBaseURL), "/"),
		maxSkew:       maxSkew,
		now:           func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the clock used for webhook replay window validation (for deterministic tests).
func (s *BillingService) WithClock(now func() time.Time) *BillingService {
	if now != nil {
		s.now = now
	}
	return s
}

// GetWorkspaceBilling returns the active plan and subscription metadata for an authenticated workspace admin.
func (s *BillingService) GetWorkspaceBilling(ctx context.Context, userID, workspaceID uuid.UUID) (domain.WorkspaceBillingInfo, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.WorkspaceBillingInfo{}, err
	}
	ws, err := s.workspaces.FindByID(ctx, workspaceID)
	if err != nil {
		return domain.WorkspaceBillingInfo{}, err
	}

	var subPtr *domain.Subscription
	sub, err := s.billing.FindSubscriptionByWorkspaceID(ctx, workspaceID)
	switch {
	case err == nil:
		subCopy := sub
		subPtr = &subCopy
	case errors.Is(err, domain.ErrNotFound):
		// Workspace is on Free plan with no subscription record yet.
	default:
		return domain.WorkspaceBillingInfo{}, err
	}

	return domain.WorkspaceBillingInfo{
		WorkspaceID:      ws.ID,
		Plan:             ws.Plan,
		Provider:         string(domain.ProviderPaddle),
		Environment:      s.paddleEnv,
		PaddleConfigured: s.client.IsConfigured(),
		Subscription:     subPtr,
	}, nil
}

// CreateCheckoutSession validates admin permissions and plan inputs, then creates a Paddle checkout transaction.
func (s *BillingService) CreateCheckoutSession(
	ctx context.Context,
	userID, workspaceID uuid.UUID,
	in CreateCheckoutInput,
) (domain.CheckoutSession, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.CheckoutSession{}, err
	}
	ws, err := s.workspaces.FindByID(ctx, workspaceID)
	if err != nil {
		return domain.CheckoutSession{}, err
	}

	var violations []FieldViolation

	plan := domain.WorkspacePlan(strings.ToLower(strings.TrimSpace(in.Plan)))
	if plan != domain.PlanPro && plan != domain.PlanGrowth {
		violations = append(violations, FieldViolation{
			Field:   "plan",
			Message: "Plan must be 'pro' or 'growth'",
			Code:    "invalid_enum",
		})
	}

	cycleRaw := strings.ToLower(strings.TrimSpace(in.BillingCycle))
	if cycleRaw == "" {
		cycleRaw = string(domain.BillingCycleMonthly)
	}
	cycle := domain.BillingCycle(cycleRaw)
	if !cycle.IsValid() {
		violations = append(violations, FieldViolation{
			Field:   "billing_cycle",
			Message: "Billing cycle must be 'monthly' or 'yearly'",
			Code:    "invalid_enum",
		})
	}

	returnURL, ok := validateOptionalHTTPURL(in.ReturnURL)
	if !ok {
		violations = append(violations, FieldViolation{
			Field:   "return_url",
			Message: "Return URL must be a valid http or https URL",
			Code:    "invalid_url",
		})
	}

	if len(violations) > 0 {
		return domain.CheckoutSession{}, &ValidationError{Violations: violations}
	}

	if returnURL == "" && s.appBaseURL != "" {
		returnURL = fmt.Sprintf("%s/app/%s/billing?checkout=success", s.appBaseURL, ws.Slug)
	}

	priceID, ok := s.prices.PriceIDFor(plan, cycle)
	if !ok {
		return domain.CheckoutSession{}, domain.ErrProviderNotConfigured
	}
	amountCents, _ := domain.PlanPriceCentsUSD(plan, cycle)

	customData := map[string]string{
		"workspace_id":         ws.ID.String(),
		"workspace_slug":       ws.Slug,
		"plan":                 string(plan),
		"billing_cycle":        string(cycle),
		"initiated_by_user_id": userID.String(),
	}

	txn, err := s.client.CreateTransaction(ctx, billing.CreateTransactionRequest{
		PriceID:    priceID,
		ReturnURL:  returnURL,
		CustomData: customData,
	})
	if err != nil {
		return domain.CheckoutSession{}, err
	}

	return domain.CheckoutSession{
		Provider:      domain.ProviderPaddle,
		Environment:   s.paddleEnv,
		Mode:          s.client.Mode(),
		WorkspaceID:   ws.ID,
		Plan:          plan,
		BillingCycle:  cycle,
		Currency:      "USD",
		AmountCents:   amountCents,
		PriceID:       priceID,
		TransactionID: txn.TransactionID,
		CheckoutURL:   txn.CheckoutURL,
		CustomData:    customData,
	}, nil
}

// HandlePaddleWebhook verifies Paddle-Signature (constant-time HMAC-SHA256 + 5m replay window),
// parses the event, records it idempotently in webhook_events, and syncs subscriptions + workspaces.plan.
func (s *BillingService) HandlePaddleWebhook(ctx context.Context, signatureHeader string, rawBody []byte) (domain.WebhookProcessResult, error) {
	if err := billing.VerifyPaddleSignature(signatureHeader, rawBody, s.webhookSecret, s.now(), s.maxSkew); err != nil {
		return domain.WebhookProcessResult{}, err
	}

	evt, err := billing.ParsePaddleEvent(rawBody)
	if err != nil {
		return domain.WebhookProcessResult{}, &ValidationError{Violations: []FieldViolation{{
			Field:   "body",
			Message: "Webhook payload must be a valid Paddle event JSON with event_id and event_type",
			Code:    "invalid_payload",
		}}}
	}

	var syncParams *repository.SubscriptionSyncParams
	if isHandledPaddleSubscriptionEvent(evt.EventType) {
		subData, err := evt.ParseSubscriptionData()
		if err != nil {
			return domain.WebhookProcessResult{}, &ValidationError{Violations: []FieldViolation{{
				Field:   "data",
				Message: "Paddle subscription event payload is missing required subscription fields",
				Code:    "invalid_payload",
			}}}
		}

		var wsID uuid.UUID
		if rawWSID := subData.CustomDataString("workspace_id"); rawWSID != "" {
			if parsed, err := uuid.Parse(rawWSID); err == nil && parsed != uuid.Nil {
				wsID = parsed
			}
		}

		resolvedPlan := s.resolvePlanFromSubscription(subData)
		resolvedStatus := mapPaddleSubscriptionStatus(evt.EventType, subData.Status)
		periodEnd := subData.PeriodEnd(evt.OccurredAt, s.now())

		syncParams = &repository.SubscriptionSyncParams{
			WorkspaceID:        wsID,
			Provider:           domain.ProviderPaddle,
			ProviderCustomerID: subData.CustomerID,
			ProviderSubID:      subData.ID,
			Plan:               resolvedPlan,
			Status:             resolvedStatus,
			CurrentPeriodEnd:   periodEnd,
		}
	}

	applyRes, err := s.billing.ProcessWebhookIdempotently(ctx, domain.WebhookEvent{
		Provider:  domain.ProviderPaddle,
		EventID:   evt.EventID,
		EventType: evt.EventType,
		Payload:   json.RawMessage(rawBody),
	}, syncParams)
	if err != nil {
		return domain.WebhookProcessResult{}, err
	}

	return domain.WebhookProcessResult{
		Received:    true,
		Duplicate:   applyRes.Duplicate,
		EventID:     evt.EventID,
		EventType:   evt.EventType,
		Action:      applyRes.Action,
		WorkspaceID: applyRes.WorkspaceID,
		Plan:        applyRes.Plan,
		Status:      applyRes.Status,
	}, nil
}

func isHandledPaddleSubscriptionEvent(eventType string) bool {
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "subscription.created",
		"subscription.activated",
		"subscription.updated",
		"subscription.resumed",
		"subscription.past_due",
		"subscription.canceled",
		"subscription.paused":
		return true
	default:
		return false
	}
}

func (s *BillingService) resolvePlanFromSubscription(sub billing.PaddleSubscriptionData) domain.WorkspacePlan {
	// Authoritative source: configured Paddle price IDs in subscription line items.
	for _, item := range sub.Items {
		if plan, ok := s.prices.PlanForPriceID(item.Price.ID); ok {
			return plan
		}
	}
	// Fallback: custom_data.plan (primarily used in sandbox/dev or custom checkout payloads).
	candidate := domain.WorkspacePlan(strings.ToLower(sub.CustomDataString("plan")))
	if candidate == domain.PlanPro || candidate == domain.PlanGrowth {
		return candidate
	}
	return ""
}

func mapPaddleSubscriptionStatus(eventType, status string) domain.SubscriptionStatus {
	et := strings.ToLower(strings.TrimSpace(eventType))
	st := strings.ToLower(strings.TrimSpace(status))

	switch {
	case et == "subscription.canceled" || st == "canceled":
		return domain.SubStatusCanceled
	case et == "subscription.paused" || st == "paused" || st == "expired":
		return domain.SubStatusExpired
	case et == "subscription.past_due" || st == "past_due":
		return domain.SubStatusPastDue
	default:
		return domain.SubStatusActive
	}
}
