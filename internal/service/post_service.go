package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
)

const (
	defaultPostListLimit    = 20
	maxPostListLimit        = 100
	defaultRoadmapColLimit  = 50
	maxRoadmapColLimit      = 100
	maxSimilarPosts         = 3
	minSimilarQueryRunes    = 4
)

// RoadmapInput contains optional filtering parameters for the public 3-column roadmap.
type RoadmapInput struct {
	Board string
	Limit int
}

// ListPostsInput contains query parameters for listing public or admin posts.
type ListPostsInput struct {
	Board         string
	Statuses      []string
	Query         string
	Sort          string
	Limit         int
	Cursor        string
	IncludeHidden bool
	IncludeMerged bool
}

// PostListResult returns a page of posts along with opaque cursor pagination metadata.
type PostListResult struct {
	Items      []domain.PostItem
	NextCursor string
	HasNext    bool
}

// CreatePostInput holds input fields for creating a new feedback post.
type CreatePostInput struct {
	BoardID     uuid.UUID
	Title       string
	Description string
}

// UpdatePostInput holds partial admin updates to an existing post.
type UpdatePostInput struct {
	BoardID     *uuid.UUID
	Title       *string
	Description *string
	Status      *string
	GitHubURL   *string
	IsHidden    *bool
}

// CreateCommentInput holds input fields for posting a public comment or internal admin note.
type CreateCommentInput struct {
	Body       string
	IsInternal bool
}

// PostService enforces multi-tenant authorization, input validation, cursor pagination,
// idempotent voting, pg_trgm duplicate search, comments, and admin merge rules.
type PostService struct {
	workspaces repository.WorkspaceRepository
	posts      repository.PostRepository
	comments   repository.CommentRepository
}

// NewPostService constructs a PostService.
func NewPostService(
	workspaces repository.WorkspaceRepository,
	posts repository.PostRepository,
	comments repository.CommentRepository,
) *PostService {
	return &PostService{
		workspaces: workspaces,
		posts:      posts,
		comments:   comments,
	}
}

// ListPublicPosts lists visible public posts for a workspace identified by slug.
func (s *PostService) ListPublicPosts(ctx context.Context, workspaceSlug string, viewerID *uuid.UUID, in ListPostsInput) (PostListResult, error) {
	slug := strings.ToLower(strings.TrimSpace(workspaceSlug))
	if slug == "" {
		return PostListResult{}, domain.ErrNotFound
	}
	ws, err := s.workspaces.FindBySlug(ctx, slug)
	if err != nil {
		return PostListResult{}, err
	}

	filter, err := buildPostListFilter(ws.ID, viewerID, in, true)
	if err != nil {
		return PostListResult{}, err
	}

	return s.listPosts(ctx, filter)
}

// ListAdminPosts lists posts inside workspaceID for an authenticated workspace admin/owner.
func (s *PostService) ListAdminPosts(ctx context.Context, userID, workspaceID uuid.UUID, in ListPostsInput) (PostListResult, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return PostListResult{}, err
	}

	filter, err := buildPostListFilter(workspaceID, &userID, in, false)
	if err != nil {
		return PostListResult{}, err
	}

	return s.listPosts(ctx, filter)
}

// GetPublicRoadmap returns visible public posts grouped into Planned, In Progress, and Shipped columns.
func (s *PostService) GetPublicRoadmap(ctx context.Context, workspaceSlug string, viewerID *uuid.UUID, in RoadmapInput) (domain.PublicRoadmap, error) {
	slug := strings.ToLower(strings.TrimSpace(workspaceSlug))
	if slug == "" {
		return domain.PublicRoadmap{}, domain.ErrNotFound
	}
	ws, err := s.workspaces.FindBySlug(ctx, slug)
	if err != nil {
		return domain.PublicRoadmap{}, err
	}

	limit := in.Limit
	if limit == 0 {
		limit = defaultRoadmapColLimit
	} else if limit < 1 || limit > maxRoadmapColLimit {
		return domain.PublicRoadmap{}, &ValidationError{Violations: []FieldViolation{{
			Field:   "limit",
			Message: fmt.Sprintf("Limit must be between 1 and %d", maxRoadmapColLimit),
			Code:    "out_of_range",
		}}}
	}

	var boardID *uuid.UUID
	var boardSlug string
	if b := strings.TrimSpace(in.Board); b != "" {
		if parsed, parseErr := uuid.Parse(b); parseErr == nil && parsed != uuid.Nil {
			boardID = &parsed
		} else {
			boardSlug = strings.ToLower(b)
		}
	}

	return s.posts.ListRoadmap(ctx, ws.ID, boardID, boardSlug, viewerID, limit)
}

// FindSimilarPosts returns up to 3 duplicate post suggestions via pg_trgm when query has >= 4 characters.
func (s *PostService) FindSimilarPosts(ctx context.Context, workspaceSlug, rawQuery string) ([]domain.SimilarPost, error) {
	slug := strings.ToLower(strings.TrimSpace(workspaceSlug))
	if slug == "" {
		return nil, domain.ErrNotFound
	}
	ws, err := s.workspaces.FindBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}

	query := strings.TrimSpace(rawQuery)
	runeLen := utf8.RuneCountInString(query)
	if runeLen > 200 {
		return nil, &ValidationError{Violations: []FieldViolation{{
			Field:   "q",
			Message: "Search query must not exceed 200 characters",
			Code:    "max_length",
		}}}
	}
	if runeLen < minSimilarQueryRunes {
		return []domain.SimilarPost{}, nil
	}

	return s.posts.FindSimilar(ctx, ws.ID, query, maxSimilarPosts)
}

// GetPublicPostDetail returns a public post with its attachments and public comments.
func (s *PostService) GetPublicPostDetail(ctx context.Context, workspaceSlug, postSlug string, viewerID *uuid.UUID) (domain.PostDetail, error) {
	wsSlug := strings.ToLower(strings.TrimSpace(workspaceSlug))
	pSlug := strings.ToLower(strings.TrimSpace(postSlug))
	if wsSlug == "" || pSlug == "" {
		return domain.PostDetail{}, domain.ErrNotFound
	}

	ws, err := s.workspaces.FindBySlug(ctx, wsSlug)
	if err != nil {
		return domain.PostDetail{}, err
	}
	return s.posts.FindPublicDetailBySlug(ctx, ws.ID, pSlug, viewerID)
}

// GetAdminPostDetail returns any post in workspaceID (including hidden posts and internal comments) for an admin.
func (s *PostService) GetAdminPostDetail(ctx context.Context, userID, workspaceID, postID uuid.UUID) (domain.PostDetail, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.PostDetail{}, err
	}
	return s.posts.FindAdminDetailByID(ctx, workspaceID, postID, &userID)
}

// CreatePost creates a new post in workspaceID and auto-upvotes it by the author.
func (s *PostService) CreatePost(ctx context.Context, userID, workspaceID uuid.UUID, in CreatePostInput) (domain.PostItem, error) {
	var violations []FieldViolation

	if in.BoardID == uuid.Nil {
		violations = append(violations, FieldViolation{
			Field:   "board_id",
			Message: "Board ID is required",
			Code:    "required",
		})
	}

	title := strings.TrimSpace(in.Title)
	titleLen := utf8.RuneCountInString(title)
	if titleLen < 3 || titleLen > 180 {
		violations = append(violations, FieldViolation{
			Field:   "title",
			Message: "Title must be between 3 and 180 characters",
			Code:    "invalid_length",
		})
	}

	description := strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(description) > 10000 {
		violations = append(violations, FieldViolation{
			Field:   "description",
			Message: "Description must not exceed 10000 characters",
			Code:    "max_length",
		})
	}

	if len(violations) > 0 {
		return domain.PostItem{}, &ValidationError{Violations: violations}
	}

	isAdmin, err := s.isWorkspaceAdmin(ctx, workspaceID, userID)
	if err != nil {
		return domain.PostItem{}, err
	}

	baseSlug := slugify(title)
	switch baseSlug {
	case "":
		baseSlug = "post"
	case "similar":
		baseSlug = "similar-post"
	}

	return s.posts.CreateWithAutoVote(ctx, domain.Post{
		WorkspaceID: workspaceID,
		BoardID:     in.BoardID,
		AuthorID:    userID,
		Title:       title,
		Slug:        baseSlug,
		Description: description,
		Status:      domain.PostStatusOpen,
	}, isAdmin)
}

// UpvotePost idempotently casts userID's vote on postID inside workspaceID.
func (s *PostService) UpvotePost(ctx context.Context, userID, workspaceID, postID uuid.UUID) (domain.VoteResult, error) {
	isAdmin, err := s.isWorkspaceAdmin(ctx, workspaceID, userID)
	if err != nil {
		return domain.VoteResult{}, err
	}
	return s.posts.Upvote(ctx, workspaceID, postID, userID, isAdmin)
}

// UnvotePost idempotently removes userID's vote from postID inside workspaceID.
func (s *PostService) UnvotePost(ctx context.Context, userID, workspaceID, postID uuid.UUID) error {
	isAdmin, err := s.isWorkspaceAdmin(ctx, workspaceID, userID)
	if err != nil {
		return err
	}
	return s.posts.Unvote(ctx, workspaceID, postID, userID, isAdmin)
}

// CreateComment adds a comment to postID. Internal notes (is_internal=true) require workspace admin role.
func (s *PostService) CreateComment(ctx context.Context, userID, workspaceID, postID uuid.UUID, in CreateCommentInput) (domain.CommentItem, error) {
	body := strings.TrimSpace(in.Body)
	bodyLen := utf8.RuneCountInString(body)
	if bodyLen < 1 || bodyLen > 5000 {
		return domain.CommentItem{}, &ValidationError{Violations: []FieldViolation{{
			Field:   "body",
			Message: "Comment body must be between 1 and 5000 characters",
			Code:    "invalid_length",
		}}}
	}

	isAdmin, err := s.isWorkspaceAdmin(ctx, workspaceID, userID)
	if err != nil {
		return domain.CommentItem{}, err
	}
	if in.IsInternal && !isAdmin {
		return domain.CommentItem{}, domain.ErrForbidden
	}

	return s.comments.Create(ctx, domain.Comment{
		WorkspaceID: workspaceID,
		PostID:      postID,
		AuthorID:    userID,
		Body:        body,
		IsInternal:  in.IsInternal,
	}, isAdmin)
}

// UpdatePostAdmin applies partial admin updates (status, github_url, is_hidden, title, description, board_id).
func (s *PostService) UpdatePostAdmin(ctx context.Context, userID, workspaceID, postID uuid.UUID, in UpdatePostInput) (domain.PostItem, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.PostItem{}, err
	}

	var violations []FieldViolation
	params := repository.PostUpdateParams{
		WorkspaceID: workspaceID,
		PostID:      postID,
		IsHidden:    in.IsHidden,
	}

	if in.BoardID != nil {
		if *in.BoardID == uuid.Nil {
			violations = append(violations, FieldViolation{
				Field:   "board_id",
				Message: "Board ID must be a valid UUID",
				Code:    "invalid_format",
			})
		} else {
			params.BoardID = in.BoardID
		}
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

	if in.Description != nil {
		desc := strings.TrimSpace(*in.Description)
		if utf8.RuneCountInString(desc) > 10000 {
			violations = append(violations, FieldViolation{
				Field:   "description",
				Message: "Description must not exceed 10000 characters",
				Code:    "max_length",
			})
		} else {
			params.Description = &desc
		}
	}

	if in.Status != nil {
		st := domain.PostStatus(strings.ToLower(strings.TrimSpace(*in.Status)))
		if !st.IsValid() {
			violations = append(violations, FieldViolation{
				Field:   "status",
				Message: "Status must be one of open, under_review, planned, in_progress, shipped, closed",
				Code:    "invalid_enum",
			})
		} else {
			params.Status = &st
		}
	}

	if in.GitHubURL != nil {
		parsed, ok := validateOptionalGitHubURL(*in.GitHubURL)
		if !ok {
			violations = append(violations, FieldViolation{
				Field:   "github_url",
				Message: "GitHub URL must match https://github.com/<org>/<repo>/(issues|pull)/<num>",
				Code:    "invalid_url",
			})
		} else {
			params.GitHubURL = &parsed
		}
	}

	if len(violations) > 0 {
		return domain.PostItem{}, &ValidationError{Violations: violations}
	}

	return s.posts.UpdateAdmin(ctx, params, &userID)
}

// MergePost atomically merges sourcePostID into targetPostID for a workspace admin/owner.
func (s *PostService) MergePost(ctx context.Context, userID, workspaceID, sourcePostID, targetPostID uuid.UUID) (domain.MergePostResult, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.MergePostResult{}, err
	}

	if targetPostID == uuid.Nil {
		return domain.MergePostResult{}, &ValidationError{Violations: []FieldViolation{{
			Field:   "target_post_id",
			Message: "Target post ID is required",
			Code:    "required",
		}}}
	}
	if sourcePostID == targetPostID {
		return domain.MergePostResult{}, &ValidationError{Violations: []FieldViolation{{
			Field:   "target_post_id",
			Message: "A post cannot be merged into itself",
			Code:    "invalid_target",
		}}}
	}

	return s.posts.Merge(ctx, workspaceID, sourcePostID, targetPostID, &userID)
}

// DeletePost hard-deletes a post inside workspaceID for a workspace admin/owner.
func (s *PostService) DeletePost(ctx context.Context, userID, workspaceID, postID uuid.UUID) error {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return err
	}
	return s.posts.Delete(ctx, workspaceID, postID)
}

func (s *PostService) isWorkspaceAdmin(ctx context.Context, workspaceID, userID uuid.UUID) (bool, error) {
	_, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, domain.ErrForbidden) {
		return false, nil
	}
	return false, fmt.Errorf("service: check workspace admin membership: %w", err)
}

func (s *PostService) listPosts(ctx context.Context, filter repository.PostListFilter) (PostListResult, error) {
	page, err := s.posts.List(ctx, filter)
	if err != nil {
		return PostListResult{}, err
	}
	var nextCursor string
	if page.HasNext && page.NextCursor != nil {
		encoded, err := EncodePostCursor(*page.NextCursor)
		if err != nil {
			return PostListResult{}, fmt.Errorf("service: encode next cursor: %w", err)
		}
		nextCursor = encoded
	}
	return PostListResult{
		Items:      page.Items,
		NextCursor: nextCursor,
		HasNext:    page.HasNext,
	}, nil
}

func buildPostListFilter(workspaceID uuid.UUID, viewerID *uuid.UUID, in ListPostsInput, publicOnly bool) (repository.PostListFilter, error) {
	var violations []FieldViolation

	limit := in.Limit
	if limit == 0 {
		limit = defaultPostListLimit
	} else if limit < 1 || limit > maxPostListLimit {
		violations = append(violations, FieldViolation{
			Field:   "limit",
			Message: fmt.Sprintf("Limit must be between 1 and %d", maxPostListLimit),
			Code:    "out_of_range",
		})
	}

	sortBy, ok := normalizePostSort(in.Sort)
	if !ok {
		violations = append(violations, FieldViolation{
			Field:   "sort",
			Message: "Sort must be one of -votes, -created_at, trending",
			Code:    "invalid_enum",
		})
	}

	statuses := make([]domain.PostStatus, 0, len(in.Statuses))
	for _, raw := range in.Statuses {
		for _, part := range strings.Split(raw, ",") {
			trimmed := strings.ToLower(strings.TrimSpace(part))
			if trimmed == "" {
				continue
			}
			st := domain.PostStatus(trimmed)
			if !st.IsValid() {
				violations = append(violations, FieldViolation{
					Field:   "status",
					Message: fmt.Sprintf("Unsupported post status %q", trimmed),
					Code:    "invalid_enum",
				})
			} else {
				statuses = append(statuses, st)
			}
		}
	}

	query := strings.TrimSpace(in.Query)
	if utf8.RuneCountInString(query) > 200 {
		violations = append(violations, FieldViolation{
			Field:   "q",
			Message: "Search query must not exceed 200 characters",
			Code:    "max_length",
		})
	}

	var decodedCursor *repository.PostCursor
	if strings.TrimSpace(in.Cursor) != "" && ok {
		cur, err := DecodePostCursor(in.Cursor, sortBy)
		if err != nil {
			violations = append(violations, FieldViolation{
				Field:   "cursor",
				Message: "Cursor is malformed or does not match the current sort order",
				Code:    "invalid_cursor",
			})
		} else {
			decodedCursor = &cur
		}
	}

	if len(violations) > 0 {
		return repository.PostListFilter{}, &ValidationError{Violations: violations}
	}

	var boardID *uuid.UUID
	var boardSlug string
	if b := strings.TrimSpace(in.Board); b != "" {
		if parsed, err := uuid.Parse(b); err == nil && parsed != uuid.Nil {
			boardID = &parsed
		} else {
			boardSlug = strings.ToLower(b)
		}
	}

	return repository.PostListFilter{
		WorkspaceID:   workspaceID,
		BoardID:       boardID,
		BoardSlug:     boardSlug,
		Statuses:      statuses,
		Query:         query,
		Sort:          sortBy,
		Limit:         limit,
		Cursor:        decodedCursor,
		ViewerID:      viewerID,
		PublicOnly:    publicOnly,
		IncludeHidden: !publicOnly && in.IncludeHidden,
		IncludeMerged: !publicOnly && in.IncludeMerged,
	}, nil
}

func normalizePostSort(raw string) (domain.PostSort, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "-votes", "top", "votes":
		return domain.PostSortVotes, true
	case "-created_at", "newest", "latest":
		return domain.PostSortNewest, true
	case "trending", "hot":
		return domain.PostSortTrending, true
	default:
		return "", false
	}
}

// EncodePostCursor serializes a PostCursor into an opaque URL-safe base64 token.
func EncodePostCursor(cursor repository.PostCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodePostCursor decodes an opaque cursor token and checks that it matches expectedSort.
func DecodePostCursor(token string, expectedSort domain.PostSort) (repository.PostCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return repository.PostCursor{}, errors.New("invalid base64 cursor")
	}
	var cur repository.PostCursor
	if err := json.Unmarshal(raw, &cur); err != nil {
		return repository.PostCursor{}, errors.New("invalid json cursor")
	}
	if cur.ID == uuid.Nil || cur.CreatedAt.IsZero() || cur.Sort != expectedSort {
		return repository.PostCursor{}, errors.New("cursor sort or payload mismatch")
	}
	return cur, nil
}
