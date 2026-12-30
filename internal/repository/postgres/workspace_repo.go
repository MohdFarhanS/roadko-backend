package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roadko/roadko-backend/internal/domain"
)

// WorkspaceRepo implements repository.WorkspaceRepository using pgxpool.
type WorkspaceRepo struct {
	pool *pgxpool.Pool
}

// NewWorkspaceRepo creates a PostgreSQL-backed WorkspaceRepository.
func NewWorkspaceRepo(pool *pgxpool.Pool) *WorkspaceRepo {
	return &WorkspaceRepo{pool: pool}
}

// CreateWithDefaultBoards atomically inserts a workspace, its owner membership, and default boards.
func (r *WorkspaceRepo) CreateWithDefaultBoards(
	ctx context.Context,
	ws domain.Workspace,
	ownerID uuid.UUID,
	defaultBoards []domain.Board,
) (domain.Workspace, []domain.Board, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.Workspace{}, nil, fmt.Errorf("postgres: begin create workspace tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if ws.ID == uuid.Nil {
		ws.ID = uuid.New()
	}
	if ws.Plan == "" {
		ws.Plan = domain.PlanFree
	}
	if ws.BrandColor == "" {
		ws.BrandColor = domain.DefaultBrandColor
	}
	if ws.LocaleDefault == "" {
		ws.LocaleDefault = domain.LocaleEN
	}

	var created domain.Workspace
	err = tx.QueryRow(ctx, `
		INSERT INTO workspaces (id, name, slug, brand_color, logo_url, plan, locale_default)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, name, slug, custom_domain, custom_domain_verified, brand_color, logo_url, plan, locale_default, created_at, updated_at
	`, ws.ID, ws.Name, ws.Slug, ws.BrandColor, ws.LogoURL, ws.Plan, ws.LocaleDefault).Scan(
		&created.ID,
		&created.Name,
		&created.Slug,
		&created.CustomDomain,
		&created.CustomDomainVerified,
		&created.BrandColor,
		&created.LogoURL,
		&created.Plan,
		&created.LocaleDefault,
		&created.CreatedAt,
		&created.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.Workspace{}, nil, domain.ErrSlugTaken
		}
		return domain.Workspace{}, nil, fmt.Errorf("postgres: insert workspace: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO workspace_members (workspace_id, user_id, role)
		VALUES ($1, $2, $3)
	`, created.ID, ownerID, domain.RoleOwner); err != nil {
		return domain.Workspace{}, nil, fmt.Errorf("postgres: insert workspace owner: %w", err)
	}

	boards := make([]domain.Board, 0, len(defaultBoards))
	for i, b := range defaultBoards {
		if b.ID == uuid.Nil {
			b.ID = uuid.New()
		}
		var inserted domain.Board
		err := tx.QueryRow(ctx, `
			INSERT INTO boards (id, workspace_id, name, slug, description, is_public, position)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING id, workspace_id, name, slug, description, is_public, position, created_at
		`, b.ID, created.ID, b.Name, b.Slug, b.Description, b.IsPublic, i).Scan(
			&inserted.ID,
			&inserted.WorkspaceID,
			&inserted.Name,
			&inserted.Slug,
			&inserted.Description,
			&inserted.IsPublic,
			&inserted.Position,
			&inserted.CreatedAt,
		)
		if err != nil {
			return domain.Workspace{}, nil, fmt.Errorf("postgres: insert default board %q: %w", b.Slug, err)
		}
		boards = append(boards, inserted)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Workspace{}, nil, fmt.Errorf("postgres: commit create workspace tx: %w", err)
	}
	return created, boards, nil
}

// ListByUserID returns all workspaces that userID belongs to, along with their role.
func (r *WorkspaceRepo) ListByUserID(ctx context.Context, userID uuid.UUID) ([]domain.WorkspaceMembership, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT w.id, w.name, w.slug, w.custom_domain, w.custom_domain_verified,
		       w.brand_color, w.logo_url, w.plan, w.locale_default, w.created_at, w.updated_at,
		       m.role
		FROM workspace_members m
		JOIN workspaces w ON w.id = m.workspace_id
		WHERE m.user_id = $1
		ORDER BY w.created_at ASC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list workspaces by user: %w", err)
	}
	defer rows.Close()

	memberships := make([]domain.WorkspaceMembership, 0)
	for rows.Next() {
		var m domain.WorkspaceMembership
		if err := rows.Scan(
			&m.Workspace.ID,
			&m.Workspace.Name,
			&m.Workspace.Slug,
			&m.Workspace.CustomDomain,
			&m.Workspace.CustomDomainVerified,
			&m.Workspace.BrandColor,
			&m.Workspace.LogoURL,
			&m.Workspace.Plan,
			&m.Workspace.LocaleDefault,
			&m.Workspace.CreatedAt,
			&m.Workspace.UpdatedAt,
			&m.Role,
		); err != nil {
			return nil, fmt.Errorf("postgres: scan workspace membership: %w", err)
		}
		memberships = append(memberships, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: iterate workspace memberships: %w", err)
	}
	return memberships, nil
}

// FindByID fetches a single workspace by UUID.
func (r *WorkspaceRepo) FindByID(ctx context.Context, id uuid.UUID) (domain.Workspace, error) {
	var w domain.Workspace
	err := r.pool.QueryRow(ctx, `
		SELECT id, name, slug, custom_domain, custom_domain_verified,
		       brand_color, logo_url, plan, locale_default, created_at, updated_at
		FROM workspaces
		WHERE id = $1
	`, id).Scan(
		&w.ID, &w.Name, &w.Slug, &w.CustomDomain, &w.CustomDomainVerified,
		&w.BrandColor, &w.LogoURL, &w.Plan, &w.LocaleDefault, &w.CreatedAt, &w.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Workspace{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Workspace{}, fmt.Errorf("postgres: find workspace by id: %w", err)
	}
	return w, nil
}

// FindBySlug fetches a single workspace by its case-insensitive slug.
func (r *WorkspaceRepo) FindBySlug(ctx context.Context, slug string) (domain.Workspace, error) {
	var w domain.Workspace
	err := r.pool.QueryRow(ctx, `
		SELECT id, name, slug, custom_domain, custom_domain_verified,
		       brand_color, logo_url, plan, locale_default, created_at, updated_at
		FROM workspaces
		WHERE slug = $1
	`, slug).Scan(
		&w.ID, &w.Name, &w.Slug, &w.CustomDomain, &w.CustomDomainVerified,
		&w.BrandColor, &w.LogoURL, &w.Plan, &w.LocaleDefault, &w.CreatedAt, &w.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Workspace{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Workspace{}, fmt.Errorf("postgres: find workspace by slug: %w", err)
	}
	return w, nil
}

// FindByVerifiedCustomDomain fetches a workspace whose verified custom_domain matches customDomain (case-insensitive via CITEXT).
func (r *WorkspaceRepo) FindByVerifiedCustomDomain(ctx context.Context, customDomain string) (domain.Workspace, error) {
	var w domain.Workspace
	err := r.pool.QueryRow(ctx, `
		SELECT id, name, slug, custom_domain, custom_domain_verified,
		       brand_color, logo_url, plan, locale_default, created_at, updated_at
		FROM workspaces
		WHERE custom_domain = $1
		  AND custom_domain_verified = TRUE
	`, customDomain).Scan(
		&w.ID, &w.Name, &w.Slug, &w.CustomDomain, &w.CustomDomainVerified,
		&w.BrandColor, &w.LogoURL, &w.Plan, &w.LocaleDefault, &w.CreatedAt, &w.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Workspace{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Workspace{}, fmt.Errorf("postgres: find workspace by custom domain: %w", err)
	}
	return w, nil
}

// GetMemberRole returns the user's admin/owner role in workspaceID or ErrForbidden if not a member.
func (r *WorkspaceRepo) GetMemberRole(ctx context.Context, workspaceID, userID uuid.UUID) (domain.MemberRole, error) {
	var role domain.MemberRole
	err := r.pool.QueryRow(ctx, `
		SELECT role
		FROM workspace_members
		WHERE workspace_id = $1 AND user_id = $2
	`, workspaceID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrForbidden
	}
	if err != nil {
		return "", fmt.Errorf("postgres: get workspace member role: %w", err)
	}
	return role, nil
}

// CountOwnedAndHighestPlan counts workspaces owned by userID and determines their highest active plan tier.
func (r *WorkspaceRepo) CountOwnedAndHighestPlan(ctx context.Context, userID uuid.UUID) (int, domain.WorkspacePlan, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT w.plan
		FROM workspace_members m
		JOIN workspaces w ON w.id = m.workspace_id
		WHERE m.user_id = $1 AND m.role = 'owner'
	`, userID)
	if err != nil {
		return 0, domain.PlanFree, fmt.Errorf("postgres: count owned workspaces: %w", err)
	}
	defer rows.Close()

	count := 0
	highest := domain.PlanFree
	for rows.Next() {
		var p domain.WorkspacePlan
		if err := rows.Scan(&p); err != nil {
			return 0, domain.PlanFree, fmt.Errorf("postgres: scan owned workspace plan: %w", err)
		}
		count++
		if planRank(p) > planRank(highest) {
			highest = p
		}
	}
	if err := rows.Err(); err != nil {
		return 0, domain.PlanFree, fmt.Errorf("postgres: iterate owned workspace plans: %w", err)
	}
	return count, highest, nil
}

// Update updates mutable settings on an existing workspace.
func (r *WorkspaceRepo) Update(ctx context.Context, ws domain.Workspace) (domain.Workspace, error) {
	var updated domain.Workspace
	err := r.pool.QueryRow(ctx, `
		UPDATE workspaces
		SET name = $2,
		    brand_color = $3,
		    logo_url = $4,
		    locale_default = $5,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING id, name, slug, custom_domain, custom_domain_verified,
		          brand_color, logo_url, plan, locale_default, created_at, updated_at
	`, ws.ID, ws.Name, ws.BrandColor, ws.LogoURL, ws.LocaleDefault).Scan(
		&updated.ID, &updated.Name, &updated.Slug, &updated.CustomDomain, &updated.CustomDomainVerified,
		&updated.BrandColor, &updated.LogoURL, &updated.Plan, &updated.LocaleDefault, &updated.CreatedAt, &updated.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Workspace{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Workspace{}, fmt.Errorf("postgres: update workspace: %w", err)
	}
	return updated, nil
}

// UpdateCustomDomain atomically verifies the workspace plan (FOR UPDATE) and updates custom_domain and verification status.
func (r *WorkspaceRepo) UpdateCustomDomain(ctx context.Context, workspaceID uuid.UUID, customDomain *string, verified bool) (domain.Workspace, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.Workspace{}, fmt.Errorf("postgres: begin update custom domain tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var plan domain.WorkspacePlan
	err = tx.QueryRow(ctx, `
		SELECT plan
		FROM workspaces
		WHERE id = $1
		FOR UPDATE
	`, workspaceID).Scan(&plan)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Workspace{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Workspace{}, fmt.Errorf("postgres: lock workspace for custom domain: %w", err)
	}
	if !plan.AllowsCustomDomain() {
		return domain.Workspace{}, domain.ErrPlanLimitExceeded
	}

	var updated domain.Workspace
	err = tx.QueryRow(ctx, `
		UPDATE workspaces
		SET custom_domain = $2,
		    custom_domain_verified = $3,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING id, name, slug, custom_domain, custom_domain_verified,
		          brand_color, logo_url, plan, locale_default, created_at, updated_at
	`, workspaceID, customDomain, verified).Scan(
		&updated.ID, &updated.Name, &updated.Slug, &updated.CustomDomain, &updated.CustomDomainVerified,
		&updated.BrandColor, &updated.LogoURL, &updated.Plan, &updated.LocaleDefault, &updated.CreatedAt, &updated.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.Workspace{}, domain.ErrDomainTaken
		}
		return domain.Workspace{}, fmt.Errorf("postgres: update workspace custom domain: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Workspace{}, fmt.Errorf("postgres: commit update custom domain tx: %w", err)
	}
	return updated, nil
}

func planRank(p domain.WorkspacePlan) int {
	switch p {
	case domain.PlanGrowth:
		return 2
	case domain.PlanPro:
		return 1
	default:
		return 0
	}
}
