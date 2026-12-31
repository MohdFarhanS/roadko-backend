package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
)

const (
	defaultChangelogLimit = 10
	maxChangelogLimit     = 50
	maxLinkedPosts        = 50
	widgetChangelogLimit  = 5
)

// ListChangelogsInput holds query parameters for listing public or admin changelogs.
type ListChangelogsInput struct {
	Label  string
	Status string // admin only: "all", "draft", "published"
	Limit  int
	Cursor string
}

// ChangelogListResult returns a cursor-paginated slice of changelog entries.
type ChangelogListResult struct {
	Items      []domain.ChangelogItem
	NextCursor string
	HasNext    bool
}

// CreateChangelogInput holds fields for creating a draft or published changelog entry.
type CreateChangelogInput struct {
	Title         string
	ContentMD     string
	CoverImageURL string
	Labels        []string
	PostIDs       []uuid.UUID
	Publish       bool
	PublishedAt   *time.Time
}

// UpdateChangelogInput holds partial admin updates to an existing changelog entry.
type UpdateChangelogInput struct {
	Title            *string
	ContentMD        *string
	CoverImageURL    *string
	Labels           *[]string
	ReplacePostLinks bool
	PostIDs          []uuid.UUID
	Publish          *bool
	PublishedAt      *time.Time
}

// ChangelogService enforces tenant authorization, draft visibility filtering, label/URL validation,
// and changelog_posts linking for public and admin changelog endpoints.
type ChangelogService struct {
	workspaces    repository.WorkspaceRepository
	changelogs    repository.ChangelogRepository
	primaryDomain string
}

// NewChangelogService constructs a ChangelogService.
func NewChangelogService(
	workspaces repository.WorkspaceRepository,
	changelogs repository.ChangelogRepository,
) *ChangelogService {
	return &ChangelogService{
		workspaces:    workspaces,
		changelogs:    changelogs,
		primaryDomain: "roadko.com",
	}
}

// WithPrimaryDomain sets the primary domain used to build public portal URLs for subdomains.
func (s *ChangelogService) WithPrimaryDomain(primaryDomain string) *ChangelogService {
	cleaned := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(primaryDomain)), ".")
	if cleaned != "" {
		s.primaryDomain = cleaned
	}
	return s
}

// GetPublicWidget returns plan-enforced workspace widget settings and up to 5 latest published changelogs.
func (s *ChangelogService) GetPublicWidget(ctx context.Context, workspaceSlug string) (domain.WidgetPayload, error) {
	slug := strings.ToLower(strings.TrimSpace(workspaceSlug))
	if slug == "" {
		return domain.WidgetPayload{}, domain.ErrNotFound
	}
	ws, err := s.workspaces.FindBySlug(ctx, slug)
	if err != nil {
		return domain.WidgetPayload{}, err
	}

	page, err := s.changelogs.List(ctx, repository.ChangelogListFilter{
		WorkspaceID: ws.ID,
		Status:      "published",
		Limit:       widgetChangelogLimit,
		PublicOnly:  true,
	})
	if err != nil {
		return domain.WidgetPayload{}, err
	}

	items := page.Items
	if items == nil {
		items = []domain.ChangelogItem{}
	}

	customAllowed := ws.Plan.AllowsCustomWidgetBranding()
	accent := domain.DefaultBrandColor
	if customAllowed && strings.TrimSpace(ws.BrandColor) != "" {
		accent = strings.TrimSpace(ws.BrandColor)
	}

	locale := ws.LocaleDefault
	if !locale.IsValid() {
		locale = domain.LocaleEN
	}

	portalURL := fmt.Sprintf("https://%s.%s", ws.Slug, s.primaryDomain)
	if ws.Plan.AllowsCustomDomain() && ws.CustomDomain != nil && ws.CustomDomainVerified {
		if cd := strings.TrimSpace(*ws.CustomDomain); cd != "" {
			portalURL = "https://" + cd
		}
	}

	return domain.WidgetPayload{
		Workspace: domain.WidgetWorkspaceConfig{
			Name:                ws.Name,
			Slug:                ws.Slug,
			AccentColor:         accent,
			CustomAccentAllowed: customAllowed,
			ShowPoweredBy:       !customAllowed,
			LocaleDefault:       locale,
			PortalURL:           portalURL,
		},
		Changelogs: items,
	}, nil
}

// ListPublicChangelogs lists published changelogs (published_at IS NOT NULL AND <= NOW()) for a workspace slug.
func (s *ChangelogService) ListPublicChangelogs(ctx context.Context, workspaceSlug string, in ListChangelogsInput) (ChangelogListResult, error) {
	slug := strings.ToLower(strings.TrimSpace(workspaceSlug))
	if slug == "" {
		return ChangelogListResult{}, domain.ErrNotFound
	}
	ws, err := s.workspaces.FindBySlug(ctx, slug)
	if err != nil {
		return ChangelogListResult{}, err
	}

	filter, err := buildChangelogListFilter(ws.ID, in, true)
	if err != nil {
		return ChangelogListResult{}, err
	}
	return s.listChangelogs(ctx, filter)
}

// GetPublicChangelogBySlug returns a single published changelog by slug (drafts return ErrNotFound).
func (s *ChangelogService) GetPublicChangelogBySlug(ctx context.Context, workspaceSlug, changelogSlug string) (domain.ChangelogItem, error) {
	wsSlug := strings.ToLower(strings.TrimSpace(workspaceSlug))
	cSlug := strings.ToLower(strings.TrimSpace(changelogSlug))
	if wsSlug == "" || cSlug == "" {
		return domain.ChangelogItem{}, domain.ErrNotFound
	}
	ws, err := s.workspaces.FindBySlug(ctx, wsSlug)
	if err != nil {
		return domain.ChangelogItem{}, err
	}
	return s.changelogs.FindPublicBySlug(ctx, ws.ID, cSlug)
}

// ListAdminChangelogs lists all changelogs (including drafts) for an authenticated workspace admin/owner.
func (s *ChangelogService) ListAdminChangelogs(ctx context.Context, userID, workspaceID uuid.UUID, in ListChangelogsInput) (ChangelogListResult, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return ChangelogListResult{}, err
	}
	filter, err := buildChangelogListFilter(workspaceID, in, false)
	if err != nil {
		return ChangelogListResult{}, err
	}
	return s.listChangelogs(ctx, filter)
}

// GetAdminChangelogByID returns any changelog (draft or published) for an authenticated workspace admin/owner.
func (s *ChangelogService) GetAdminChangelogByID(ctx context.Context, userID, workspaceID, changelogID uuid.UUID) (domain.ChangelogItem, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.ChangelogItem{}, err
	}
	return s.changelogs.FindAdminByID(ctx, workspaceID, changelogID)
}

// CreateChangelog creates a draft or published changelog entry with optional cover_image_url and linked posts.
func (s *ChangelogService) CreateChangelog(ctx context.Context, userID, workspaceID uuid.UUID, in CreateChangelogInput) (domain.ChangelogItem, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.ChangelogItem{}, err
	}

	var violations []FieldViolation

	title := strings.TrimSpace(in.Title)
	titleLen := utf8.RuneCountInString(title)
	if titleLen < 3 || titleLen > 180 {
		violations = append(violations, FieldViolation{
			Field:   "title",
			Message: "Title must be between 3 and 180 characters",
			Code:    "invalid_length",
		})
	}

	content := strings.TrimSpace(in.ContentMD)
	contentLen := utf8.RuneCountInString(content)
	if contentLen < 1 || contentLen > 50000 {
		violations = append(violations, FieldViolation{
			Field:   "content_md",
			Message: "Content must be between 1 and 50000 characters",
			Code:    "invalid_length",
		})
	}

	coverURL, ok := validateOptionalHTTPURL(in.CoverImageURL)
	if !ok {
		violations = append(violations, FieldViolation{
			Field:   "cover_image_url",
			Message: "Cover image URL must be a valid http or https URL",
			Code:    "invalid_url",
		})
	}

	labels, ok := validateChangelogLabels(in.Labels)
	if !ok {
		violations = append(violations, FieldViolation{
			Field:   "labels",
			Message: "Labels must contain only 'new', 'improved', or 'fixed'",
			Code:    "invalid_enum",
		})
	}

	dedupedPosts := dedupeUUIDs(in.PostIDs)
	if len(dedupedPosts) > maxLinkedPosts {
		violations = append(violations, FieldViolation{
			Field:   "post_ids",
			Message: fmt.Sprintf("Cannot link more than %d posts to a single changelog entry", maxLinkedPosts),
			Code:    "max_items",
		})
	}

	if len(violations) > 0 {
		return domain.ChangelogItem{}, &ValidationError{Violations: violations}
	}

	var publishedAt *time.Time
	if in.PublishedAt != nil {
		t := in.PublishedAt.UTC()
		publishedAt = &t
	} else if in.Publish {
		now := time.Now().UTC()
		publishedAt = &now
	}

	baseSlug := slugify(title)
	if baseSlug == "" {
		baseSlug = "release"
	}

	return s.changelogs.Create(ctx, domain.Changelog{
		WorkspaceID:   workspaceID,
		Title:         title,
		Slug:          baseSlug,
		ContentMD:     content,
		CoverImageURL: coverURL,
		Labels:        labels,
		PublishedAt:   publishedAt,
	}, dedupedPosts)
}

// UpdateChangelog applies partial updates to a changelog entry, including publish/unpublish and post link replacement.
func (s *ChangelogService) UpdateChangelog(
	ctx context.Context,
	userID, workspaceID, changelogID uuid.UUID,
	in UpdateChangelogInput,
) (domain.ChangelogItem, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.ChangelogItem{}, err
	}

	var violations []FieldViolation
	params := repository.ChangelogUpdateParams{
		WorkspaceID:      workspaceID,
		ChangelogID:      changelogID,
		ReplacePostLinks: in.ReplacePostLinks,
	}

	if in.Title != nil {
		title := strings.TrimSpace(*in.Title)
		titleLen := utf8.RuneCountInString(title)
		if titleLen < 3 || titleLen > 180 {
			violations = append(violations, FieldViolation{
				Field:   "title",
				Message: "Title must be between 3 and 180 characters",
				Code:    "invalid_length",
			})
		} else {
			params.Title = &title
		}
	}

	if in.ContentMD != nil {
		content := strings.TrimSpace(*in.ContentMD)
		contentLen := utf8.RuneCountInString(content)
		if contentLen < 1 || contentLen > 50000 {
			violations = append(violations, FieldViolation{
				Field:   "content_md",
				Message: "Content must be between 1 and 50000 characters",
				Code:    "invalid_length",
			})
		} else {
			params.ContentMD = &content
		}
	}

	if in.CoverImageURL != nil {
		coverURL, ok := validateOptionalHTTPURL(*in.CoverImageURL)
		if !ok {
			violations = append(violations, FieldViolation{
				Field:   "cover_image_url",
				Message: "Cover image URL must be a valid http or https URL",
				Code:    "invalid_url",
			})
		} else {
			params.CoverImageURL = &coverURL
		}
	}

	if in.Labels != nil {
		labels, ok := validateChangelogLabels(*in.Labels)
		if !ok {
			violations = append(violations, FieldViolation{
				Field:   "labels",
				Message: "Labels must contain only 'new', 'improved', or 'fixed'",
				Code:    "invalid_enum",
			})
		} else {
			params.Labels = &labels
		}
	}

	if in.ReplacePostLinks {
		dedupedPosts := dedupeUUIDs(in.PostIDs)
		if len(dedupedPosts) > maxLinkedPosts {
			violations = append(violations, FieldViolation{
				Field:   "post_ids",
				Message: fmt.Sprintf("Cannot link more than %d posts to a single changelog entry", maxLinkedPosts),
				Code:    "max_items",
			})
		} else {
			params.LinkedPostIDs = dedupedPosts
		}
	}

	if len(violations) > 0 {
		return domain.ChangelogItem{}, &ValidationError{Violations: violations}
	}

	if in.Publish != nil {
		if *in.Publish {
			if in.PublishedAt != nil {
				t := in.PublishedAt.UTC()
				params.SetPublishedAt = true
				params.PublishedAt = &t
			} else {
				// Preserve existing published_at if already published; otherwise publish now.
				existing, err := s.changelogs.FindAdminByID(ctx, workspaceID, changelogID)
				if err != nil {
					return domain.ChangelogItem{}, err
				}
				if existing.PublishedAt == nil {
					now := time.Now().UTC()
					params.SetPublishedAt = true
					params.PublishedAt = &now
				}
			}
		} else {
			params.SetPublishedAt = true
			params.PublishedAt = nil
		}
	} else if in.PublishedAt != nil {
		t := in.PublishedAt.UTC()
		params.SetPublishedAt = true
		params.PublishedAt = &t
	}

	return s.changelogs.Update(ctx, params)
}

// DeleteChangelog removes a changelog entry scoped to workspaceID for an authenticated workspace admin/owner.
func (s *ChangelogService) DeleteChangelog(ctx context.Context, userID, workspaceID, changelogID uuid.UUID) error {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return err
	}
	return s.changelogs.Delete(ctx, workspaceID, changelogID)
}

func (s *ChangelogService) listChangelogs(ctx context.Context, filter repository.ChangelogListFilter) (ChangelogListResult, error) {
	page, err := s.changelogs.List(ctx, filter)
	if err != nil {
		return ChangelogListResult{}, err
	}
	var nextCursor string
	if page.HasNext && page.NextCursor != nil {
		encoded, err := EncodeChangelogCursor(*page.NextCursor)
		if err != nil {
			return ChangelogListResult{}, fmt.Errorf("service: encode changelog cursor: %w", err)
		}
		nextCursor = encoded
	}
	return ChangelogListResult{
		Items:      page.Items,
		NextCursor: nextCursor,
		HasNext:    page.HasNext,
	}, nil
}

func buildChangelogListFilter(workspaceID uuid.UUID, in ListChangelogsInput, publicOnly bool) (repository.ChangelogListFilter, error) {
	var violations []FieldViolation

	limit := in.Limit
	if limit == 0 {
		limit = defaultChangelogLimit
	} else if limit < 1 || limit > maxChangelogLimit {
		violations = append(violations, FieldViolation{
			Field:   "limit",
			Message: fmt.Sprintf("Limit must be between 1 and %d", maxChangelogLimit),
			Code:    "out_of_range",
		})
	}

	label := strings.ToLower(strings.TrimSpace(in.Label))
	if label != "" && !domain.ChangelogLabel(label).IsValid() {
		violations = append(violations, FieldViolation{
			Field:   "label",
			Message: "Label must be one of 'new', 'improved', or 'fixed'",
			Code:    "invalid_enum",
		})
	}

	status := "all"
	if !publicOnly {
		rawStatus := strings.ToLower(strings.TrimSpace(in.Status))
		switch rawStatus {
		case "", "all":
			status = "all"
		case "draft", "published":
			status = rawStatus
		default:
			violations = append(violations, FieldViolation{
				Field:   "status",
				Message: "Status must be one of 'all', 'draft', or 'published'",
				Code:    "invalid_enum",
			})
		}
	}

	var decodedCursor *repository.ChangelogCursor
	if strings.TrimSpace(in.Cursor) != "" {
		cur, err := DecodeChangelogCursor(in.Cursor)
		if err != nil {
			violations = append(violations, FieldViolation{
				Field:   "cursor",
				Message: "Cursor is malformed",
				Code:    "invalid_cursor",
			})
		} else {
			decodedCursor = &cur
		}
	}

	if len(violations) > 0 {
		return repository.ChangelogListFilter{}, &ValidationError{Violations: violations}
	}

	return repository.ChangelogListFilter{
		WorkspaceID: workspaceID,
		Label:       label,
		Status:      status,
		Limit:       limit,
		Cursor:      decodedCursor,
		PublicOnly:  publicOnly,
	}, nil
}

// EncodeChangelogCursor serializes a ChangelogCursor into an opaque URL-safe base64 token.
func EncodeChangelogCursor(cursor repository.ChangelogCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodeChangelogCursor decodes an opaque changelog cursor token.
func DecodeChangelogCursor(token string) (repository.ChangelogCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return repository.ChangelogCursor{}, errors.New("invalid base64 cursor")
	}
	var cur repository.ChangelogCursor
	if err := json.Unmarshal(raw, &cur); err != nil {
		return repository.ChangelogCursor{}, errors.New("invalid json cursor")
	}
	if cur.ID == uuid.Nil || cur.SortTime.IsZero() {
		return repository.ChangelogCursor{}, errors.New("incomplete changelog cursor")
	}
	return cur, nil
}
