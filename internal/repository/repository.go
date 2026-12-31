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
	FindByVerifiedCustomDomain(ctx context.Context, customDomain string) (domain.Workspace, error)
	GetMemberRole(ctx context.Context, workspaceID, userID uuid.UUID) (domain.MemberRole, error)
	CountOwnedAndHighestPlan(ctx context.Context, userID uuid.UUID) (int, domain.WorkspacePlan, error)
	Update(ctx context.Context, ws domain.Workspace) (domain.Workspace, error)
	UpdateCustomDomain(ctx context.Context, workspaceID uuid.UUID, customDomain *string, verified bool) (domain.Workspace, error)
}

// BoardRepository manages tenant-scoped feedback boards.
type BoardRepository interface {
	ListByWorkspaceID(ctx context.Context, workspaceID uuid.UUID) ([]domain.Board, error)
	ListPublicByWorkspaceSlug(ctx context.Context, workspaceSlug string) ([]domain.Board, error)
	CreateWithPlanCheck(ctx context.Context, board domain.Board) (domain.Board, error)
	Update(ctx context.Context, board domain.Board) (domain.Board, error)
	Delete(ctx context.Context, workspaceID, boardID uuid.UUID) error
}

// PostCursor holds opaque keyset pagination coordinates for deterministic post listing.
type PostCursor struct {
	Sort          domain.PostSort `json:"s"`
	VoteCount     int             `json:"v,omitempty"`
	TrendingScore int64           `json:"t,omitempty"`
	CreatedAt     time.Time       `json:"c"`
	ID            uuid.UUID       `json:"id"`
}

// PostListFilter specifies tenant-scoped filtering, sorting, and cursor pagination parameters.
type PostListFilter struct {
	WorkspaceID   uuid.UUID
	BoardID       *uuid.UUID
	BoardSlug     string
	Statuses      []domain.PostStatus
	Query         string
	Sort          domain.PostSort
	Limit         int
	Cursor        *PostCursor
	ViewerID      *uuid.UUID
	PublicOnly    bool
	IncludeHidden bool
	IncludeMerged bool
}

// PostListPage returns one cursor-paginated slice of posts.
type PostListPage struct {
	Items      []domain.PostItem
	NextCursor *PostCursor
	HasNext    bool
}

// PostUpdateParams holds partial admin updates to a post.
type PostUpdateParams struct {
	WorkspaceID uuid.UUID
	PostID      uuid.UUID
	BoardID     *uuid.UUID
	Title       *string
	Description *string
	Status      *domain.PostStatus
	GitHubURL   *string
	IsHidden    *bool
}

// PostRepository manages tenant-scoped feedback posts, atomic voting, pg_trgm search, roadmap, and admin merge.
type PostRepository interface {
	List(ctx context.Context, filter PostListFilter) (PostListPage, error)
	ListRoadmap(ctx context.Context, workspaceID uuid.UUID, boardID *uuid.UUID, boardSlug string, viewerID *uuid.UUID, limitPerColumn int) (domain.PublicRoadmap, error)
	FindSimilar(ctx context.Context, workspaceID uuid.UUID, query string, limit int) ([]domain.SimilarPost, error)
	FindPublicDetailBySlug(ctx context.Context, workspaceID uuid.UUID, postSlug string, viewerID *uuid.UUID) (domain.PostDetail, error)
	FindAdminDetailByID(ctx context.Context, workspaceID, postID uuid.UUID, viewerID *uuid.UUID) (domain.PostDetail, error)
	CreateWithAutoVote(ctx context.Context, post domain.Post, isAdmin bool) (domain.PostItem, error)
	Upvote(ctx context.Context, workspaceID, postID, userID uuid.UUID, isAdmin bool) (domain.VoteResult, error)
	Unvote(ctx context.Context, workspaceID, postID, userID uuid.UUID, isAdmin bool) error
	UpdateAdmin(ctx context.Context, params PostUpdateParams, viewerID *uuid.UUID) (domain.PostItem, error)
	Merge(ctx context.Context, workspaceID, sourcePostID, targetPostID uuid.UUID, viewerID *uuid.UUID) (domain.MergePostResult, error)
	Delete(ctx context.Context, workspaceID, postID uuid.UUID) error
}

// CommentRepository manages tenant-scoped post comments and internal admin notes.
type CommentRepository interface {
	Create(ctx context.Context, comment domain.Comment, isAdmin bool) (domain.CommentItem, error)
}

// AttachmentRepository manages tenant-scoped post attachments with plan limit enforcement.
type AttachmentRepository interface {
	VerifyCanAttach(ctx context.Context, workspaceID, postID, userID uuid.UUID, isAdmin bool) error
	CreateWithPlanCheck(ctx context.Context, attachment domain.PostAttachment, userID uuid.UUID, isAdmin bool) (domain.PostAttachment, error)
}

// EmailUnsubscribeRepository manages per-workspace voter email opt-outs.
type EmailUnsubscribeRepository interface {
	Unsubscribe(ctx context.Context, workspaceID, userID uuid.UUID) (domain.UnsubscribeResult, error)
	IsUnsubscribed(ctx context.Context, workspaceID, userID uuid.UUID) (bool, error)
}

// ChangelogCursor holds opaque keyset pagination coordinates for deterministic changelog listing.
type ChangelogCursor struct {
	SortTime time.Time `json:"t"`
	ID       uuid.UUID `json:"id"`
}

// ChangelogListFilter specifies tenant-scoped filtering and cursor pagination for changelogs.
type ChangelogListFilter struct {
	WorkspaceID uuid.UUID
	Label       string
	Status      string // "all", "draft", "published" (admin only; public always enforces published)
	Limit       int
	Cursor      *ChangelogCursor
	PublicOnly  bool
}

// ChangelogListPage returns one cursor-paginated slice of changelogs.
type ChangelogListPage struct {
	Items      []domain.ChangelogItem
	NextCursor *ChangelogCursor
	HasNext    bool
}

// ChangelogUpdateParams holds partial admin updates to a changelog entry.
type ChangelogUpdateParams struct {
	WorkspaceID      uuid.UUID
	ChangelogID      uuid.UUID
	Title            *string
	ContentMD        *string
	CoverImageURL    *string
	Labels           *[]string
	SetPublishedAt   bool
	PublishedAt      *time.Time
	ReplacePostLinks bool
	LinkedPostIDs    []uuid.UUID
}

// ChangelogRepository manages tenant-scoped changelog entries and changelog_posts links.
type ChangelogRepository interface {
	List(ctx context.Context, filter ChangelogListFilter) (ChangelogListPage, error)
	FindPublicBySlug(ctx context.Context, workspaceID uuid.UUID, slug string) (domain.ChangelogItem, error)
	FindAdminByID(ctx context.Context, workspaceID, changelogID uuid.UUID) (domain.ChangelogItem, error)
	Create(ctx context.Context, entry domain.Changelog, linkedPostIDs []uuid.UUID) (domain.ChangelogItem, error)
	Update(ctx context.Context, params ChangelogUpdateParams) (domain.ChangelogItem, error)
	Delete(ctx context.Context, workspaceID, changelogID uuid.UUID) error
}

// JobRepository manages PostgreSQL SKIP LOCKED background jobs and notification recipient lookups.
type JobRepository interface {
	ClaimNext(ctx context.Context, maxAttempts int, visibilityTimeout time.Duration) (domain.BackgroundJob, error)
	MarkDone(ctx context.Context, jobID int64) error
	Reschedule(ctx context.Context, jobID int64, payload []byte, retryDelay time.Duration, lastError string) error
	MarkFailed(ctx context.Context, jobID int64, payload []byte, lastError string) error
	GetPostNotificationContext(ctx context.Context, workspaceID, postID uuid.UUID) (domain.PostNotificationContext, error)
	ListEligibleVoters(ctx context.Context, workspaceID, postID uuid.UUID) ([]domain.NotificationRecipient, error)
}

// SubscriptionSyncParams describes the subscription state extracted from a verified billing webhook.
type SubscriptionSyncParams struct {
	WorkspaceID        uuid.UUID
	Provider           domain.BillingProvider
	ProviderCustomerID string
	ProviderSubID      string
	Plan               domain.WorkspacePlan // pro or growth when known; empty allows fallback to existing subscription plan
	Status             domain.SubscriptionStatus
	CurrentPeriodEnd   time.Time
}

// WebhookApplyResult reports the outcome of idempotent webhook persistence and subscription sync.
type WebhookApplyResult struct {
	Duplicate   bool
	Action      string
	WorkspaceID *uuid.UUID
	Plan        *domain.WorkspacePlan
	Status      *domain.SubscriptionStatus
}

// BillingRepository manages subscriptions, idempotent webhook_events, and atomic workspace plan sync.
type BillingRepository interface {
	FindSubscriptionByWorkspaceID(ctx context.Context, workspaceID uuid.UUID) (domain.Subscription, error)
	ProcessWebhookIdempotently(ctx context.Context, event domain.WebhookEvent, sync *SubscriptionSyncParams) (WebhookApplyResult, error)
}
