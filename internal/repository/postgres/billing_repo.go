package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
)

// BillingRepo implements repository.BillingRepository using pgxpool.
type BillingRepo struct {
	pool *pgxpool.Pool
}

// NewBillingRepo creates a PostgreSQL-backed BillingRepository.
func NewBillingRepo(pool *pgxpool.Pool) *BillingRepo {
	return &BillingRepo{pool: pool}
}

// FindSubscriptionByWorkspaceID fetches the current subscription row for a workspace, or domain.ErrNotFound.
func (r *BillingRepo) FindSubscriptionByWorkspaceID(ctx context.Context, workspaceID uuid.UUID) (domain.Subscription, error) {
	var sub domain.Subscription
	err := r.pool.QueryRow(ctx, `
		SELECT id, workspace_id, provider, provider_customer_id, provider_sub_id,
		       plan, status, current_period_end, updated_at
		FROM subscriptions
		WHERE workspace_id = $1
	`, workspaceID).Scan(
		&sub.ID,
		&sub.WorkspaceID,
		&sub.Provider,
		&sub.ProviderCustomerID,
		&sub.ProviderSubID,
		&sub.Plan,
		&sub.Status,
		&sub.CurrentPeriodEnd,
		&sub.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Subscription{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Subscription{}, fmt.Errorf("postgres: find subscription by workspace id: %w", err)
	}
	return sub, nil
}

// ProcessWebhookIdempotently records the webhook event once (enforced by UNIQUE(provider, event_id))
// and, within the same transaction, upserts subscriptions and updates workspaces.plan when sync is provided.
func (r *BillingRepo) ProcessWebhookIdempotently(
	ctx context.Context,
	event domain.WebhookEvent,
	sync *repository.SubscriptionSyncParams,
) (repository.WebhookApplyResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return repository.WebhookApplyResult{}, fmt.Errorf("postgres: begin webhook tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if event.ID == uuid.Nil {
		event.ID = uuid.New()
	}

	var insertedID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO webhook_events (id, provider, event_id, event_type, payload)
		VALUES ($1, $2, $3, $4, $5::jsonb)
		ON CONFLICT (provider, event_id) DO NOTHING
		RETURNING id
	`, event.ID, event.Provider, event.EventID, event.EventType, []byte(event.Payload)).Scan(&insertedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return repository.WebhookApplyResult{
			Duplicate: true,
			Action:    "duplicate_ignored",
		}, nil
	}
	if err != nil {
		return repository.WebhookApplyResult{}, fmt.Errorf("postgres: insert webhook event: %w", err)
	}

	if sync == nil {
		if err := tx.Commit(ctx); err != nil {
			return repository.WebhookApplyResult{}, fmt.Errorf("postgres: commit ignored webhook tx: %w", err)
		}
		return repository.WebhookApplyResult{
			Duplicate: false,
			Action:    "ignored_event_type",
		}, nil
	}

	targetWorkspaceID := sync.WorkspaceID
	customerID := sync.ProviderCustomerID
	subPlan := sync.Plan

	// Resolve existing binding by provider_sub_id before acquiring the canonical workspace lock.
	var boundWSID uuid.UUID
	var boundCustomerID string
	var boundPlan domain.WorkspacePlan
	err = tx.QueryRow(ctx, `
		SELECT workspace_id, provider_customer_id, plan
		FROM subscriptions
		WHERE provider = $1 AND provider_sub_id = $2
	`, sync.Provider, sync.ProviderSubID).Scan(&boundWSID, &boundCustomerID, &boundPlan)
	switch {
	case err == nil:
		// Guard against cross-tenant hijack if a known subscription ID carries a mismatched custom_data workspace_id.
		if targetWorkspaceID != uuid.Nil && targetWorkspaceID != boundWSID {
			if err := tx.Commit(ctx); err != nil {
				return repository.WebhookApplyResult{}, fmt.Errorf("postgres: commit mismatched webhook tx: %w", err)
			}
			return repository.WebhookApplyResult{
				Duplicate: false,
				Action:    "ignored_workspace_mismatch",
			}, nil
		}
		targetWorkspaceID = boundWSID
		if customerID == "" {
			customerID = boundCustomerID
		}
		if subPlan == "" {
			subPlan = boundPlan
		}
	case errors.Is(err, pgx.ErrNoRows):
		// Brand-new (or previously superseded) provider subscription ID; targetWorkspaceID must come from custom_data.
	default:
		return repository.WebhookApplyResult{}, fmt.Errorf("postgres: lookup subscription by provider_sub_id: %w", err)
	}

	if targetWorkspaceID == uuid.Nil {
		if err := tx.Commit(ctx); err != nil {
			return repository.WebhookApplyResult{}, fmt.Errorf("postgres: commit missing workspace webhook tx: %w", err)
		}
		return repository.WebhookApplyResult{
			Duplicate: false,
			Action:    "ignored_missing_workspace_id",
		}, nil
	}

	// Acquire canonical row lock on the target workspace to serialize all plan/subscription updates.
	var currentWSPlan domain.WorkspacePlan
	err = tx.QueryRow(ctx, `
		SELECT plan
		FROM workspaces
		WHERE id = $1
		FOR UPDATE
	`, targetWorkspaceID).Scan(&currentWSPlan)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.Commit(ctx); err != nil {
			return repository.WebhookApplyResult{}, fmt.Errorf("postgres: commit missing workspace row webhook tx: %w", err)
		}
		return repository.WebhookApplyResult{
			Duplicate: false,
			Action:    "ignored_workspace_not_found",
		}, nil
	}
	if err != nil {
		return repository.WebhookApplyResult{}, fmt.Errorf("postgres: lock workspace for billing sync: %w", err)
	}

	// Guard against delayed/out-of-order cancellation/expiration/past_due events from an older superseded
	// subscription overwriting a newer active or past_due subscription on the same workspace.
	var currentSubID string
	var currentSubCustomerID string
	var currentSubPlan domain.WorkspacePlan
	var currentSubStatus domain.SubscriptionStatus
	err = tx.QueryRow(ctx, `
		SELECT provider_sub_id, provider_customer_id, plan, status
		FROM subscriptions
		WHERE workspace_id = $1
	`, targetWorkspaceID).Scan(&currentSubID, &currentSubCustomerID, &currentSubPlan, &currentSubStatus)
	switch {
	case err == nil:
		if currentSubID != sync.ProviderSubID {
			isLiveCurrent := currentSubStatus == domain.SubStatusActive || currentSubStatus == domain.SubStatusPastDue
			if isLiveCurrent && sync.Status != domain.SubStatusActive {
				if err := tx.Commit(ctx); err != nil {
					return repository.WebhookApplyResult{}, fmt.Errorf("postgres: commit stale subscription webhook tx: %w", err)
				}
				return repository.WebhookApplyResult{
					Duplicate: false,
					Action:    "ignored_stale_subscription",
				}, nil
			}
		} else {
			if customerID == "" {
				customerID = currentSubCustomerID
			}
			if subPlan == "" {
				subPlan = currentSubPlan
			}
		}
	case errors.Is(err, pgx.ErrNoRows):
		// Workspace has no subscription record yet.
	default:
		return repository.WebhookApplyResult{}, fmt.Errorf("postgres: lookup current workspace subscription: %w", err)
	}

	if subPlan != domain.PlanPro && subPlan != domain.PlanGrowth {
		if currentWSPlan == domain.PlanPro || currentWSPlan == domain.PlanGrowth {
			subPlan = currentWSPlan
		} else {
			if err := tx.Commit(ctx); err != nil {
				return repository.WebhookApplyResult{}, fmt.Errorf("postgres: commit unknown plan webhook tx: %w", err)
			}
			return repository.WebhookApplyResult{
				Duplicate: false,
				Action:    "ignored_unknown_plan",
			}, nil
		}
	}

	effectivePlan := subPlan
	if sync.Status == domain.SubStatusCanceled || sync.Status == domain.SubStatusExpired {
		effectivePlan = domain.PlanFree
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO subscriptions (
			id, workspace_id, provider, provider_customer_id, provider_sub_id,
			plan, status, current_period_end, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
		ON CONFLICT (workspace_id) DO UPDATE SET
			provider = EXCLUDED.provider,
			provider_customer_id = CASE
				WHEN EXCLUDED.provider_customer_id <> '' THEN EXCLUDED.provider_customer_id
				ELSE subscriptions.provider_customer_id
			END,
			provider_sub_id = EXCLUDED.provider_sub_id,
			plan = EXCLUDED.plan,
			status = EXCLUDED.status,
			current_period_end = EXCLUDED.current_period_end,
			updated_at = NOW()
	`, uuid.New(), targetWorkspaceID, sync.Provider, customerID, sync.ProviderSubID, subPlan, sync.Status, sync.CurrentPeriodEnd.UTC())
	if err != nil {
		return repository.WebhookApplyResult{}, fmt.Errorf("postgres: upsert subscription: %w", err)
	}

	_, err = tx.Exec(ctx, `
		UPDATE workspaces
		SET plan = $2,
		    updated_at = NOW()
		WHERE id = $1
	`, targetWorkspaceID, effectivePlan)
	if err != nil {
		return repository.WebhookApplyResult{}, fmt.Errorf("postgres: update workspace plan: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return repository.WebhookApplyResult{}, fmt.Errorf("postgres: commit billing webhook tx: %w", err)
	}

	wsIDCopy := targetWorkspaceID
	planCopy := effectivePlan
	statusCopy := sync.Status
	return repository.WebhookApplyResult{
		Duplicate:   false,
		Action:      "subscription_synced",
		WorkspaceID: &wsIDCopy,
		Plan:        &planCopy,
		Status:      &statusCopy,
	}, nil
}
