package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
)

// CreateWorkspaceInput contains validated parameters for creating a new workspace.
type CreateWorkspaceInput struct {
	Name          string
	Slug          string
	BrandColor    string
	LocaleDefault string
}

// UpdateWorkspaceInput contains partial fields for updating workspace settings.
type UpdateWorkspaceInput struct {
	Name          *string
	BrandColor    *string
	LogoURL       *string
	LocaleDefault *string
}

// WorkspaceDetailResult returns a workspace along with the caller's role and its boards.
type WorkspaceDetailResult struct {
	Workspace domain.Workspace  `json:"workspace"`
	Role      domain.MemberRole `json:"role"`
	Boards    []domain.Board    `json:"boards"`
}

// CreateBoardInput contains parameters for creating a new feedback board inside a workspace.
type CreateBoardInput struct {
	Name        string
	Slug        string
	Description string
	IsPublic    *bool
	Position    *int
}

// UpdateBoardInput contains partial parameters for modifying an existing board.
type UpdateBoardInput struct {
	Name        *string
	Description *string
	IsPublic    *bool
	Position    *int
}

// WorkspaceService enforces multi-tenant authorization, slug rules, and plan limits for workspaces and boards.
type WorkspaceService struct {
	workspaces repository.WorkspaceRepository
	boards     repository.BoardRepository
}

// NewWorkspaceService constructs a WorkspaceService.
func NewWorkspaceService(workspaces repository.WorkspaceRepository, boards repository.BoardRepository) *WorkspaceService {
	return &WorkspaceService{
		workspaces: workspaces,
		boards:     boards,
	}
}

// CreateWorkspace creates a new workspace with 2 default boards (Feature Requests, Bug Reports).
func (s *WorkspaceService) CreateWorkspace(ctx context.Context, userID uuid.UUID, in CreateWorkspaceInput) (WorkspaceDetailResult, error) {
	var violations []FieldViolation

	name := strings.TrimSpace(in.Name)
	if len(name) < 2 || len(name) > 80 {
		violations = append(violations, FieldViolation{
			Field:   "name",
			Message: "Workspace name must be between 2 and 80 characters",
			Code:    "invalid_length",
		})
	}

	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	if !workspaceSlugRegex.MatchString(slug) {
		violations = append(violations, FieldViolation{
			Field:   "slug",
			Message: "Slug must be 3-50 lowercase alphanumeric characters or hyphens, starting and ending with a letter or digit",
			Code:    "invalid_format",
		})
	}

	brandColor := domain.DefaultBrandColor
	if strings.TrimSpace(in.BrandColor) != "" {
		parsedColor, ok := validateHexColor(in.BrandColor)
		if !ok {
			violations = append(violations, FieldViolation{
				Field:   "brand_color",
				Message: "Brand color must be a 6-digit hex color such as #C2410C",
				Code:    "invalid_format",
			})
		} else {
			brandColor = parsedColor
		}
	}

	locale := domain.LocaleEN
	if strings.TrimSpace(in.LocaleDefault) != "" {
		candidate := domain.Locale(strings.ToLower(strings.TrimSpace(in.LocaleDefault)))
		if !candidate.IsValid() {
			violations = append(violations, FieldViolation{
				Field:   "locale_default",
				Message: "Locale must be 'en' or 'id'",
				Code:    "invalid_enum",
			})
		} else {
			locale = candidate
		}
	}

	if len(violations) > 0 {
		return WorkspaceDetailResult{}, &ValidationError{Violations: violations}
	}

	if domain.IsReservedWorkspaceSlug(slug) {
		return WorkspaceDetailResult{}, domain.ErrReservedSlug
	}

	ownedCount, highestPlan, err := s.workspaces.CountOwnedAndHighestPlan(ctx, userID)
	if err != nil {
		return WorkspaceDetailResult{}, fmt.Errorf("service: check workspace plan limit: %w", err)
	}
	if ownedCount > 0 && ownedCount >= highestPlan.MaxWorkspaces() {
		return WorkspaceDetailResult{}, domain.ErrPlanLimitExceeded
	}

	defaultBoards := []domain.Board{
		{
			Name:        "Feature Requests",
			Slug:        "feature-requests",
			Description: "Suggest new ideas and vote on features you want most.",
			IsPublic:    true,
			Position:    0,
		},
		{
			Name:        "Bug Reports",
			Slug:        "bug-reports",
			Description: "Report issues so the team can reproduce and fix them quickly.",
			IsPublic:    true,
			Position:    1,
		},
	}

	ws, boards, err := s.workspaces.CreateWithDefaultBoards(ctx, domain.Workspace{
		Name:          name,
		Slug:          slug,
		BrandColor:    brandColor,
		Plan:          domain.PlanFree,
		LocaleDefault: locale,
	}, userID, defaultBoards)
	if err != nil {
		return WorkspaceDetailResult{}, err
	}

	return WorkspaceDetailResult{
		Workspace: ws,
		Role:      domain.RoleOwner,
		Boards:    boards,
	}, nil
}

// GetWorkspace returns workspace details and boards for an authenticated workspace member.
func (s *WorkspaceService) GetWorkspace(ctx context.Context, userID, workspaceID uuid.UUID) (WorkspaceDetailResult, error) {
	role, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID)
	if err != nil {
		return WorkspaceDetailResult{}, err
	}
	ws, err := s.workspaces.FindByID(ctx, workspaceID)
	if err != nil {
		return WorkspaceDetailResult{}, err
	}
	boards, err := s.boards.ListByWorkspaceID(ctx, workspaceID)
	if err != nil {
		return WorkspaceDetailResult{}, fmt.Errorf("service: list workspace boards: %w", err)
	}
	return WorkspaceDetailResult{
		Workspace: ws,
		Role:      role,
		Boards:    boards,
	}, nil
}

// UpdateWorkspace updates mutable workspace settings for an authenticated workspace admin/owner.
func (s *WorkspaceService) UpdateWorkspace(ctx context.Context, userID, workspaceID uuid.UUID, in UpdateWorkspaceInput) (domain.Workspace, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.Workspace{}, err
	}
	ws, err := s.workspaces.FindByID(ctx, workspaceID)
	if err != nil {
		return domain.Workspace{}, err
	}

	var violations []FieldViolation
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if len(name) < 2 || len(name) > 80 {
			violations = append(violations, FieldViolation{
				Field:   "name",
				Message: "Workspace name must be between 2 and 80 characters",
				Code:    "invalid_length",
			})
		} else {
			ws.Name = name
		}
	}
	if in.BrandColor != nil {
		parsedColor, ok := validateHexColor(*in.BrandColor)
		if !ok {
			violations = append(violations, FieldViolation{
				Field:   "brand_color",
				Message: "Brand color must be a 6-digit hex color such as #C2410C",
				Code:    "invalid_format",
			})
		} else {
			ws.BrandColor = parsedColor
		}
	}
	if in.LogoURL != nil {
		parsedURL, ok := validateOptionalHTTPURL(*in.LogoURL)
		if !ok {
			violations = append(violations, FieldViolation{
				Field:   "logo_url",
				Message: "Logo URL must be a valid http or https URL",
				Code:    "invalid_url",
			})
		} else {
			ws.LogoURL = parsedURL
		}
	}
	if in.LocaleDefault != nil {
		candidate := domain.Locale(strings.ToLower(strings.TrimSpace(*in.LocaleDefault)))
		if !candidate.IsValid() {
			violations = append(violations, FieldViolation{
				Field:   "locale_default",
				Message: "Locale must be 'en' or 'id'",
				Code:    "invalid_enum",
			})
		} else {
			ws.LocaleDefault = candidate
		}
	}

	if len(violations) > 0 {
		return domain.Workspace{}, &ValidationError{Violations: violations}
	}
	return s.workspaces.Update(ctx, ws)
}

// ListBoards returns all boards in a workspace for an authenticated admin/owner.
func (s *WorkspaceService) ListBoards(ctx context.Context, userID, workspaceID uuid.UUID) ([]domain.Board, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return nil, err
	}
	return s.boards.ListByWorkspaceID(ctx, workspaceID)
}

// ListPublicBoards returns publicly visible boards for a workspace slug.
func (s *WorkspaceService) ListPublicBoards(ctx context.Context, workspaceSlug string) ([]domain.Board, error) {
	slug := strings.ToLower(strings.TrimSpace(workspaceSlug))
	if slug == "" {
		return nil, domain.ErrNotFound
	}
	return s.boards.ListPublicByWorkspaceSlug(ctx, slug)
}

// CreateBoard creates a new board inside workspaceID after verifying admin membership and plan limits.
func (s *WorkspaceService) CreateBoard(ctx context.Context, userID, workspaceID uuid.UUID, in CreateBoardInput) (domain.Board, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.Board{}, err
	}

	var violations []FieldViolation
	name := strings.TrimSpace(in.Name)
	if len(name) < 2 || len(name) > 80 {
		violations = append(violations, FieldViolation{
			Field:   "name",
			Message: "Board name must be between 2 and 80 characters",
			Code:    "invalid_length",
		})
	}

	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	if slug == "" && name != "" {
		slug = slugify(name)
	}
	if !boardSlugRegex.MatchString(slug) {
		violations = append(violations, FieldViolation{
			Field:   "slug",
			Message: "Board slug must be 1-50 lowercase alphanumeric characters or hyphens",
			Code:    "invalid_format",
		})
	}

	desc := strings.TrimSpace(in.Description)
	if len(desc) > 500 {
		violations = append(violations, FieldViolation{
			Field:   "description",
			Message: "Description must not exceed 500 characters",
			Code:    "max_length",
		})
	}

	pos := -1
	if in.Position != nil {
		if *in.Position < 0 || *in.Position > 1000 {
			violations = append(violations, FieldViolation{
				Field:   "position",
				Message: "Position must be between 0 and 1000",
				Code:    "out_of_range",
			})
		} else {
			pos = *in.Position
		}
	}

	if len(violations) > 0 {
		return domain.Board{}, &ValidationError{Violations: violations}
	}

	isPublic := true
	if in.IsPublic != nil {
		isPublic = *in.IsPublic
	}

	return s.boards.CreateWithPlanCheck(ctx, domain.Board{
		WorkspaceID: workspaceID,
		Name:        name,
		Slug:        slug,
		Description: desc,
		IsPublic:    isPublic,
		Position:    pos,
	})
}

// UpdateBoard modifies an existing board belonging to workspaceID for an authenticated admin/owner.
func (s *WorkspaceService) UpdateBoard(ctx context.Context, userID, workspaceID, boardID uuid.UUID, in UpdateBoardInput) (domain.Board, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.Board{}, err
	}

	boards, err := s.boards.ListByWorkspaceID(ctx, workspaceID)
	if err != nil {
		return domain.Board{}, err
	}
	var current *domain.Board
	for i := range boards {
		if boards[i].ID == boardID {
			current = &boards[i]
			break
		}
	}
	if current == nil {
		return domain.Board{}, domain.ErrNotFound
	}

	var violations []FieldViolation
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if len(name) < 2 || len(name) > 80 {
			violations = append(violations, FieldViolation{
				Field:   "name",
				Message: "Board name must be between 2 and 80 characters",
				Code:    "invalid_length",
			})
		} else {
			current.Name = name
		}
	}
	if in.Description != nil {
		desc := strings.TrimSpace(*in.Description)
		if len(desc) > 500 {
			violations = append(violations, FieldViolation{
				Field:   "description",
				Message: "Description must not exceed 500 characters",
				Code:    "max_length",
			})
		} else {
			current.Description = desc
		}
	}
	if in.IsPublic != nil {
		current.IsPublic = *in.IsPublic
	}
	if in.Position != nil {
		if *in.Position < 0 || *in.Position > 1000 {
			violations = append(violations, FieldViolation{
				Field:   "position",
				Message: "Position must be between 0 and 1000",
				Code:    "out_of_range",
			})
		} else {
			current.Position = *in.Position
		}
	}

	if len(violations) > 0 {
		return domain.Board{}, &ValidationError{Violations: violations}
	}
	return s.boards.Update(ctx, *current)
}

// DeleteBoard deletes a board scoped to workspaceID for an authenticated admin/owner.
func (s *WorkspaceService) DeleteBoard(ctx context.Context, userID, workspaceID, boardID uuid.UUID) error {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return err
	}
	return s.boards.Delete(ctx, workspaceID, boardID)
}
