package repository

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
)

// HealthChecker verifies connectivity to the backing data store.
type HealthChecker interface {
	Ping(ctx context.Context) error
}

// UserRepository manages persistence of RoadKo users.
type UserRepository interface {
	FindByID(ctx context.Context, id uuid.UUID) (domain.User, error)
	UpsertByEmail(ctx context.Context, email, defaultName string, verifiedAt time.Time) (domain.User, error)
	UpsertByGoogle(ctx context.Context, sub, email, name, avatarURL string, verifiedAt time.Time) (domain.User, error)
}

// MagicLinkRepository persists single-use hashed magic link tokens.
type MagicLinkRepository interface {
	Create(ctx context.Context, token domain.MagicLinkToken) error
	ConsumeByHash(ctx context.Context, tokenHash string) (domain.MagicLinkToken, error)
}

// WorkspaceRepository manages multi-tenant workspaces and admin memberships.
type WorkspaceRepository interface {
	CreateWithDefaultBoards(ctx context.Context, ws domain.Workspace, ownerID uuid.UUID, defaultBoards []domain.Board) (domain.Workspace, []domain.Board, error)
	ListByUserID(ctx context.Context, userID uuid.UUID) ([]domain.WorkspaceMembership, error)
	FindByID(ctx context.Context, id uuid.UUID) (domain.Workspace, error)
	FindBySlug(ctx context.Context, slug string) (domain.Workspace, error)
	GetMemberRole(ctx context.Context, workspaceID, userID uuid.UUID) (domain.MemberRole, error)
	CountOwnedAndHighestPlan(ctx context.Context, userID uuid.UUID) (int, domain.WorkspacePlan, error)
	Update(ctx context.Context, ws domain.Workspace) (domain.Workspace, error)
}

// BoardRepository manages tenant-scoped feedback boards.
type BoardRepository interface {
	ListByWorkspaceID(ctx context.Context, workspaceID uuid.UUID) ([]domain.Board, error)
	ListPublicByWorkspaceSlug(ctx context.Context, workspaceSlug string) ([]domain.Board, error)
	CreateWithPlanCheck(ctx context.Context, board domain.Board) (domain.Board, error)
	Update(ctx context.Context, board domain.Board) (domain.Board, error)
	Delete(ctx context.Context, workspaceID, boardID uuid.UUID) error
}
