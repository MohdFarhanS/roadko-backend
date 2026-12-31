package domain

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	MaxAttachmentSizeBytes    = 5 * 1024 * 1024 // 5 MiB
	MaxFreeBoards             = 2
	MaxFreeWorkspaces         = 1
	MaxProWorkspaces          = 1
	MaxGrowthWorkspaces       = 3
	MaxFreeAttachmentsPerPost = 2
	MaxPaidAttachmentsPerPost = 5
	DefaultBrandColor         = "#C2410C"
)

type WorkspacePlan string

const (
	PlanFree   WorkspacePlan = "free"
	PlanPro    WorkspacePlan = "pro"
	PlanGrowth WorkspacePlan = "growth"
)

func (p WorkspacePlan) IsValid() bool {
	return p == PlanFree || p == PlanPro || p == PlanGrowth
}

func (p WorkspacePlan) AllowsCustomDomain() bool {
	return p == PlanPro || p == PlanGrowth
}

func (p WorkspacePlan) AllowsCustomWidgetBranding() bool {
	return p == PlanPro || p == PlanGrowth
}

func (p WorkspacePlan) MaxBoards() int {
	if p == PlanFree {
		return MaxFreeBoards
	}
	return 0 // unlimited
}

func (p WorkspacePlan) MaxWorkspaces() int {
	switch p {
	case PlanGrowth:
		return MaxGrowthWorkspaces
	case PlanPro:
		return MaxProWorkspaces
	default:
		return MaxFreeWorkspaces
	}
}

func (p WorkspacePlan) MaxAttachmentsPerPost() int {
	if p == PlanFree {
		return MaxFreeAttachmentsPerPost
	}
	return MaxPaidAttachmentsPerPost
}

type Locale string

const (
	LocaleEN Locale = "en"
	LocaleID Locale = "id"
)

func (l Locale) IsValid() bool {
	return l == LocaleEN || l == LocaleID
}

type MemberRole string

const (
	RoleOwner MemberRole = "owner"
	RoleAdmin MemberRole = "admin"
)

func (r MemberRole) IsValid() bool {
	return r == RoleOwner || r == RoleAdmin
}

type PostStatus string

const (
	PostStatusOpen        PostStatus = "open"
	PostStatusUnderReview PostStatus = "under_review"
	PostStatusPlanned     PostStatus = "planned"
	PostStatusInProgress  PostStatus = "in_progress"
	PostStatusShipped     PostStatus = "shipped"
	PostStatusClosed      PostStatus = "closed"
)

func (s PostStatus) IsValid() bool {
	switch s {
	case PostStatusOpen, PostStatusUnderReview, PostStatusPlanned, PostStatusInProgress, PostStatusShipped, PostStatusClosed:
		return true
	default:
		return false
	}
}

func (s PostStatus) TriggersVoterEmail() bool {
	return s == PostStatusPlanned || s == PostStatusShipped
}

type PostSort string

const (
	PostSortVotes    PostSort = "-votes"
	PostSortNewest   PostSort = "-created_at"
	PostSortTrending PostSort = "trending"
)

func (s PostSort) IsValid() bool {
	return s == PostSortVotes || s == PostSortNewest || s == PostSortTrending
}

type ChangelogLabel string

const (
	ChangelogLabelNew      ChangelogLabel = "new"
	ChangelogLabelImproved ChangelogLabel = "improved"
	ChangelogLabelFixed    ChangelogLabel = "fixed"
)

func (l ChangelogLabel) IsValid() bool {
	return l == ChangelogLabelNew || l == ChangelogLabelImproved || l == ChangelogLabelFixed
}

const JobTypePostStatusNotification = "post_status_notification"

type BillingProvider string

const (
	ProviderPaddle   BillingProvider = "paddle"
	ProviderMidtrans BillingProvider = "midtrans"
)

type SubscriptionStatus string

const (
	SubStatusActive   SubscriptionStatus = "active"
	SubStatusPastDue  SubscriptionStatus = "past_due"
	SubStatusCanceled SubscriptionStatus = "canceled"
	SubStatusExpired  SubscriptionStatus = "expired"
)

func (s SubscriptionStatus) IsValid() bool {
	switch s {
	case SubStatusActive, SubStatusPastDue, SubStatusCanceled, SubStatusExpired:
		return true
	default:
		return false
	}
}

type BillingCycle string

const (
	BillingCycleMonthly BillingCycle = "monthly"
	BillingCycleYearly  BillingCycle = "yearly"
)

func (c BillingCycle) IsValid() bool {
	return c == BillingCycleMonthly || c == BillingCycleYearly
}

// PlanPriceCentsUSD returns the USD price in cents for paid RoadKo plans.
func PlanPriceCentsUSD(plan WorkspacePlan, cycle BillingCycle) (int, bool) {
	switch plan {
	case PlanPro:
		if cycle == BillingCycleYearly {
			return 18000, true // $15/mo billed yearly ($180/yr)
		}
		return 1900, true // $19/mo
	case PlanGrowth:
		if cycle == BillingCycleYearly {
			return 37200, true // $31/mo billed yearly ($372/yr)
		}
		return 3900, true // $39/mo
	default:
		return 0, false
	}
}

type JobStatus string

const (
	JobStatusPending    JobStatus = "pending"
	JobStatusProcessing JobStatus = "processing"
	JobStatusDone       JobStatus = "done"
	JobStatusFailed     JobStatus = "failed"
)

var reservedWorkspaceSlugs = map[string]struct{}{
	"app": {}, "api": {}, "www": {}, "admin": {}, "status": {},
	"docs": {}, "help": {}, "support": {}, "billing": {}, "auth": {},
	"static": {}, "cdn": {}, "widget": {}, "mail": {}, "blog": {},
}

// IsReservedWorkspaceSlug returns true when slug collides with RoadKo platform subdomains.
func IsReservedWorkspaceSlug(slug string) bool {
	_, reserved := reservedWorkspaceSlugs[strings.ToLower(strings.TrimSpace(slug))]
	return reserved
}

type User struct {
	ID              uuid.UUID  `json:"id"`
	Email           string     `json:"email"`
	Name            string     `json:"name"`
	AvatarURL       string     `json:"avatar_url"`
	GoogleSub       *string    `json:"-"`
	EmailVerifiedAt *time.Time `json:"email_verified_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

type Workspace struct {
	ID                   uuid.UUID     `json:"id"`
	Name                 string        `json:"name"`
	Slug                 string        `json:"slug"`
	CustomDomain         *string       `json:"custom_domain,omitempty"`
	CustomDomainVerified bool          `json:"custom_domain_verified"`
	BrandColor           string        `json:"brand_color"`
	LogoURL              string        `json:"logo_url"`
	Plan                 WorkspacePlan `json:"plan"`
	LocaleDefault        Locale        `json:"locale_default"`
	CreatedAt            time.Time     `json:"created_at"`
	UpdatedAt            time.Time     `json:"updated_at"`
}

type WorkspaceMember struct {
	WorkspaceID uuid.UUID  `json:"workspace_id"`
	UserID      uuid.UUID  `json:"user_id"`
	Role        MemberRole `json:"role"`
	CreatedAt   time.Time  `json:"created_at"`
}

type WorkspaceMembership struct {
	Workspace Workspace  `json:"workspace"`
	Role      MemberRole `json:"role"`
}

type MagicLinkToken struct {
	ID         uuid.UUID  `json:"id"`
	Email      string     `json:"email"`
	TokenHash  string     `json:"-"`
	RedirectTo string     `json:"redirect_to"`
	ExpiresAt  time.Time  `json:"expires_at"`
	UsedAt     *time.Time `json:"used_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

type Board struct {
	ID          uuid.UUID `json:"id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	Name        string    `json:"name"`
	Slug        string    `json:"slug"`
	Description string    `json:"description"`
	IsPublic    bool      `json:"is_public"`
	Position    int       `json:"position"`
	CreatedAt   time.Time `json:"created_at"`
}

type Post struct {
	ID           uuid.UUID  `json:"id"`
	WorkspaceID  uuid.UUID  `json:"workspace_id"`
	BoardID      uuid.UUID  `json:"board_id"`
	AuthorID     uuid.UUID  `json:"author_id"`
	Title        string     `json:"title"`
	Slug         string     `json:"slug"`
	Description  string     `json:"description"`
	Status       PostStatus `json:"status"`
	GitHubURL    string     `json:"github_url"`
	IsHidden     bool       `json:"is_hidden"`
	VoteCount    int        `json:"vote_count"`
	CommentCount int        `json:"comment_count"`
	MergedIntoID *uuid.UUID `json:"merged_into_id,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type PostAttachment struct {
	ID          uuid.UUID `json:"id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	PostID      uuid.UUID `json:"post_id"`
	R2Key       string    `json:"-"`
	PublicURL   string    `json:"public_url"`
	ContentType string    `json:"content_type"`
	SizeBytes   int       `json:"size_bytes"`
	CreatedAt   time.Time `json:"created_at"`
}

type Vote struct {
	PostID      uuid.UUID `json:"post_id"`
	UserID      uuid.UUID `json:"user_id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	CreatedAt   time.Time `json:"created_at"`
}

type Comment struct {
	ID          uuid.UUID `json:"id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	PostID      uuid.UUID `json:"post_id"`
	AuthorID    uuid.UUID `json:"author_id"`
	Body        string    `json:"body"`
	IsInternal  bool      `json:"is_internal"`
	CreatedAt   time.Time `json:"created_at"`
}

type Changelog struct {
	ID            uuid.UUID  `json:"id"`
	WorkspaceID   uuid.UUID  `json:"workspace_id"`
	Title         string     `json:"title"`
	Slug          string     `json:"slug"`
	ContentMD     string     `json:"content_md"`
	CoverImageURL string     `json:"cover_image_url"`
	Labels        []string   `json:"labels"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

type Subscription struct {
	ID                 uuid.UUID          `json:"id"`
	WorkspaceID        uuid.UUID          `json:"workspace_id"`
	Provider           BillingProvider    `json:"provider"`
	ProviderCustomerID string             `json:"provider_customer_id"`
	ProviderSubID      string             `json:"provider_sub_id"`
	Plan               WorkspacePlan      `json:"plan"`
	Status             SubscriptionStatus `json:"status"`
	CurrentPeriodEnd   time.Time          `json:"current_period_end"`
	UpdatedAt          time.Time          `json:"updated_at"`
}

type WebhookEvent struct {
	ID          uuid.UUID       `json:"id"`
	Provider    BillingProvider `json:"provider"`
	EventID     string          `json:"event_id"`
	EventType   string          `json:"event_type"`
	Payload     json.RawMessage `json:"payload"`
	ProcessedAt time.Time       `json:"processed_at"`
}

type BackgroundJob struct {
	ID        int64           `json:"id"`
	JobType   string          `json:"job_type"`
	Payload   json.RawMessage `json:"payload"`
	Status    JobStatus       `json:"status"`
	Attempts  int             `json:"attempts"`
	RunAfter  time.Time       `json:"run_after"`
	LastError string          `json:"last_error"`
	CreatedAt time.Time       `json:"created_at"`
}

// AuthorSummary exposes non-sensitive public author info (never leaks email).
type AuthorSummary struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	AvatarURL string    `json:"avatar_url"`
	IsAdmin   bool      `json:"is_admin"`
}

// PostItem is the enriched post representation returned by public and admin endpoints.
type PostItem struct {
	ID              uuid.UUID     `json:"id"`
	WorkspaceID     uuid.UUID     `json:"workspace_id"`
	BoardID         uuid.UUID     `json:"board_id"`
	BoardName       string        `json:"board_name"`
	BoardSlug       string        `json:"board_slug"`
	Author          AuthorSummary `json:"author"`
	Title           string        `json:"title"`
	Slug            string        `json:"slug"`
	Description     string        `json:"description"`
	Status          PostStatus    `json:"status"`
	GitHubURL       string        `json:"github_url"`
	IsHidden        bool          `json:"is_hidden"`
	VoteCount       int           `json:"vote_count"`
	CommentCount    int           `json:"comment_count"`
	ViewerVoted     bool          `json:"viewer_voted"`
	MergedIntoID    *uuid.UUID    `json:"merged_into_id,omitempty"`
	MergedIntoSlug  string        `json:"merged_into_slug,omitempty"`
	MergedIntoTitle string        `json:"merged_into_title,omitempty"`
	CreatedAt       time.Time     `json:"created_at"`
	UpdatedAt       time.Time     `json:"updated_at"`
}

// SimilarPost represents a pg_trgm duplicate suggestion while drafting a new post.
type SimilarPost struct {
	ID         uuid.UUID  `json:"id"`
	BoardID    uuid.UUID  `json:"board_id"`
	BoardSlug  string     `json:"board_slug"`
	Title      string     `json:"title"`
	Slug       string     `json:"slug"`
	Status     PostStatus `json:"status"`
	VoteCount  int        `json:"vote_count"`
	Similarity float64    `json:"similarity"`
}

// CommentItem is a post comment enriched with its author summary.
type CommentItem struct {
	ID          uuid.UUID     `json:"id"`
	WorkspaceID uuid.UUID     `json:"workspace_id"`
	PostID      uuid.UUID     `json:"post_id"`
	Author      AuthorSummary `json:"author"`
	Body        string        `json:"body"`
	IsInternal  bool          `json:"is_internal"`
	CreatedAt   time.Time     `json:"created_at"`
}

// PostDetail combines a post with its attachments and visible comments.
type PostDetail struct {
	Post        PostItem         `json:"post"`
	Attachments []PostAttachment `json:"attachments"`
	Comments    []CommentItem    `json:"comments"`
}

// VoteResult reports the updated vote state after an idempotent upvote.
type VoteResult struct {
	PostID      uuid.UUID `json:"post_id"`
	VoteCount   int       `json:"vote_count"`
	ViewerVoted bool      `json:"viewer_voted"`
}

// MergePostResult reports the target post and vote transfer summary after an admin merge.
type MergePostResult struct {
	TargetPost       PostItem  `json:"target_post"`
	MergedPostID     uuid.UUID `json:"merged_post_id"`
	TransferredVotes int       `json:"transferred_votes"`
}

// PostStatusNotificationPayload is persisted in background_jobs when a post transitions to planned/shipped.
type PostStatusNotificationPayload struct {
	WorkspaceID uuid.UUID   `json:"workspace_id"`
	PostID      uuid.UUID   `json:"post_id"`
	OldStatus   PostStatus  `json:"old_status"`
	NewStatus   PostStatus  `json:"new_status"`
	SentUserIDs []uuid.UUID `json:"sent_user_ids,omitempty"`
}

// UploadResult describes an uploaded image stored in Cloudflare R2 (or local dev storage),
// optionally linked to a post_attachments record.
type UploadResult struct {
	ID          *uuid.UUID `json:"id,omitempty"`
	WorkspaceID uuid.UUID  `json:"workspace_id"`
	PostID      *uuid.UUID `json:"post_id,omitempty"`
	PublicURL   string     `json:"public_url"`
	ContentType string     `json:"content_type"`
	SizeBytes   int        `json:"size_bytes"`
	CreatedAt   time.Time  `json:"created_at"`
}

// UnsubscribeResult confirms a voter opt-out for a workspace's status emails.
type UnsubscribeResult struct {
	Unsubscribed  bool      `json:"unsubscribed"`
	WorkspaceID   uuid.UUID `json:"workspace_id"`
	WorkspaceName string    `json:"workspace_name"`
}

// NotificationRecipient identifies a voter eligible to receive a post status update email.
type NotificationRecipient struct {
	UserID uuid.UUID
	Email  string
	Name   string
}

// PostNotificationContext holds the workspace and post metadata required to compose status update emails.
type PostNotificationContext struct {
	WorkspaceID          uuid.UUID
	WorkspaceName        string
	WorkspaceSlug        string
	CustomDomain         *string
	CustomDomainVerified bool
	LocaleDefault        Locale
	PostID               uuid.UUID
	PostTitle            string
	PostSlug             string
	PostStatus           PostStatus
	PostIsHidden         bool
}

// PublicWorkspaceInfo exposes safe, non-sensitive tenant branding and routing metadata
// returned by GET /api/v1/public/resolve-host.
type PublicWorkspaceInfo struct {
	ID                   uuid.UUID `json:"id"`
	Name                 string    `json:"name"`
	Slug                 string    `json:"slug"`
	CustomDomain         *string   `json:"custom_domain,omitempty"`
	CustomDomainVerified bool      `json:"custom_domain_verified"`
	BrandColor           string    `json:"brand_color"`
	LogoURL              string    `json:"logo_url"`
	LocaleDefault        Locale    `json:"locale_default"`
	ShowPoweredBy        bool      `json:"show_powered_by"`
	ResolvedBy           string    `json:"resolved_by"`
}

// CustomDomainResult reports the saved custom domain configuration and DNS CNAME verification state.
type CustomDomainResult struct {
	Workspace           Workspace `json:"workspace"`
	CustomDomain        string    `json:"custom_domain"`
	Verified            bool      `json:"verified"`
	CNAMETarget         string    `json:"cname_target"`
	ObservedCNAME       string    `json:"observed_cname,omitempty"`
	VerificationStatus  string    `json:"verification_status"`
	VerificationMessage string    `json:"verification_message"`
}

// PublicRoadmap groups public roadmap posts into the 3 canonical columns (Planned, In Progress, Shipped).
type PublicRoadmap struct {
	Planned    []PostItem `json:"planned"`
	InProgress []PostItem `json:"in_progress"`
	Shipped    []PostItem `json:"shipped"`
}

// LinkedPostSummary is a compact reference to a post linked from a changelog entry.
type LinkedPostSummary struct {
	ID        uuid.UUID  `json:"id"`
	BoardID   uuid.UUID  `json:"board_id"`
	BoardSlug string     `json:"board_slug"`
	Title     string     `json:"title"`
	Slug      string     `json:"slug"`
	Status    PostStatus `json:"status"`
	VoteCount int        `json:"vote_count"`
}

// ChangelogItem enriches a Changelog entry with its linked posts and published state.
type ChangelogItem struct {
	ID            uuid.UUID           `json:"id"`
	WorkspaceID   uuid.UUID           `json:"workspace_id"`
	Title         string              `json:"title"`
	Slug          string              `json:"slug"`
	ContentMD     string              `json:"content_md"`
	CoverImageURL string              `json:"cover_image_url"`
	Labels        []string            `json:"labels"`
	PublishedAt   *time.Time          `json:"published_at,omitempty"`
	IsPublished   bool                `json:"is_published"`
	LinkedPosts   []LinkedPostSummary `json:"linked_posts"`
	CreatedAt     time.Time           `json:"created_at"`
}

// WidgetWorkspaceConfig exposes safe, plan-enforced branding and portal metadata for widget.js.
type WidgetWorkspaceConfig struct {
	Name                string `json:"name"`
	Slug                string `json:"slug"`
	AccentColor         string `json:"accent_color"`
	CustomAccentAllowed bool   `json:"custom_accent_allowed"`
	ShowPoweredBy       bool   `json:"show_powered_by"`
	LocaleDefault       Locale `json:"locale_default"`
	PortalURL           string `json:"portal_url"`
}

// WidgetPayload is the single-request payload consumed by the lightweight embed changelog widget.
type WidgetPayload struct {
	Workspace  WidgetWorkspaceConfig `json:"workspace"`
	Changelogs []ChangelogItem       `json:"changelogs"`
}

// CheckoutSession describes a created Paddle checkout session for upgrading a workspace.
type CheckoutSession struct {
	Provider      BillingProvider   `json:"provider"`
	Environment   string            `json:"environment"`
	Mode          string            `json:"mode"`
	WorkspaceID   uuid.UUID         `json:"workspace_id"`
	Plan          WorkspacePlan     `json:"plan"`
	BillingCycle  BillingCycle      `json:"billing_cycle"`
	Currency      string            `json:"currency"`
	AmountCents   int               `json:"amount_cents"`
	PriceID       string            `json:"price_id"`
	TransactionID string            `json:"transaction_id"`
	CheckoutURL   string            `json:"checkout_url"`
	CustomData    map[string]string `json:"custom_data"`
}

// WorkspaceBillingInfo reports the workspace's active plan and subscription state for the admin billing view.
type WorkspaceBillingInfo struct {
	WorkspaceID      uuid.UUID     `json:"workspace_id"`
	Plan             WorkspacePlan `json:"plan"`
	Provider         string        `json:"provider"`
	Environment      string        `json:"environment"`
	PaddleConfigured bool          `json:"paddle_configured"`
	Subscription     *Subscription `json:"subscription,omitempty"`
}

// WebhookProcessResult summarizes the outcome of processing an authenticated billing webhook.
type WebhookProcessResult struct {
	Received    bool                `json:"received"`
	Duplicate   bool                `json:"duplicate"`
	EventID     string              `json:"event_id"`
	EventType   string              `json:"event_type"`
	Action      string              `json:"action"`
	WorkspaceID *uuid.UUID          `json:"workspace_id,omitempty"`
	Plan        *WorkspacePlan      `json:"plan,omitempty"`
	Status      *SubscriptionStatus `json:"status,omitempty"`
}
