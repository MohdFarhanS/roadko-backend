package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/service"
)

type memWorkspaceRepo struct {
	workspaces map[uuid.UUID]domain.Workspace
	members    map[uuid.UUID]map[uuid.UUID]domain.MemberRole
	boards     map[uuid.UUID][]domain.Board
}

type memBoardRepo struct {
	store *memWorkspaceRepo
}

func newMemWorkspaceRepo() *memWorkspaceRepo {
	return &memWorkspaceRepo{
		workspaces: make(map[uuid.UUID]domain.Workspace),
		members:    make(map[uuid.UUID]map[uuid.UUID]domain.MemberRole),
		boards:     make(map[uuid.UUID][]domain.Board),
	}
}

func (r *memWorkspaceRepo) CreateWithDefaultBoards(_ context.Context, ws domain.Workspace, ownerID uuid.UUID, defaultBoards []domain.Board) (domain.Workspace, []domain.Board, error) {
	for _, existing := range r.workspaces {
		if strings.EqualFold(existing.Slug, ws.Slug) {
			return domain.Workspace{}, nil, domain.ErrSlugTaken
		}
	}
	ws.ID = uuid.New()
	ws.CreatedAt = time.Now().UTC()
	ws.UpdatedAt = ws.CreatedAt
	r.workspaces[ws.ID] = ws
	r.members[ws.ID] = map[uuid.UUID]domain.MemberRole{ownerID: domain.RoleOwner}

	createdBoards := make([]domain.Board, 0, len(defaultBoards))
	for i, b := range defaultBoards {
		b.ID = uuid.New()
		b.WorkspaceID = ws.ID
		b.Position = i
		b.CreatedAt = ws.CreatedAt
		createdBoards = append(createdBoards, b)
	}
	r.boards[ws.ID] = createdBoards
	return ws, createdBoards, nil
}

func (r *memWorkspaceRepo) ListByUserID(_ context.Context, userID uuid.UUID) ([]domain.WorkspaceMembership, error) {
	out := make([]domain.WorkspaceMembership, 0)
	for wid, m := range r.members {
		if role, ok := m[userID]; ok {
			out = append(out, domain.WorkspaceMembership{
				Workspace: r.workspaces[wid],
				Role:      role,
			})
		}
	}
	return out, nil
}

func (r *memWorkspaceRepo) FindByID(_ context.Context, id uuid.UUID) (domain.Workspace, error) {
	ws, ok := r.workspaces[id]
	if !ok {
		return domain.Workspace{}, domain.ErrNotFound
	}
	return ws, nil
}

func (r *memWorkspaceRepo) FindBySlug(_ context.Context, slug string) (domain.Workspace, error) {
	for _, ws := range r.workspaces {
		if strings.EqualFold(ws.Slug, slug) {
			return ws, nil
		}
	}
	return domain.Workspace{}, domain.ErrNotFound
}

func (r *memWorkspaceRepo) FindByVerifiedCustomDomain(_ context.Context, customDomain string) (domain.Workspace, error) {
	for _, ws := range r.workspaces {
		if ws.CustomDomain != nil && ws.CustomDomainVerified && strings.EqualFold(*ws.CustomDomain, customDomain) {
			return ws, nil
		}
	}
	return domain.Workspace{}, domain.ErrNotFound
}

func (r *memWorkspaceRepo) UpdateCustomDomain(_ context.Context, workspaceID uuid.UUID, customDomain *string, verified bool) (domain.Workspace, error) {
	ws, ok := r.workspaces[workspaceID]
	if !ok {
		return domain.Workspace{}, domain.ErrNotFound
	}
	if !ws.Plan.AllowsCustomDomain() {
		return domain.Workspace{}, domain.ErrPlanLimitExceeded
	}
	if customDomain != nil {
		for id, other := range r.workspaces {
			if id != workspaceID && other.CustomDomain != nil && strings.EqualFold(*other.CustomDomain, *customDomain) {
				return domain.Workspace{}, domain.ErrDomainTaken
			}
		}
	}
	ws.CustomDomain = customDomain
	ws.CustomDomainVerified = verified
	r.workspaces[workspaceID] = ws
	return ws, nil
}

func (r *memWorkspaceRepo) GetMemberRole(_ context.Context, workspaceID, userID uuid.UUID) (domain.MemberRole, error) {
	m, ok := r.members[workspaceID]
	if !ok {
		return "", domain.ErrForbidden
	}
	role, ok := m[userID]
	if !ok {
		return "", domain.ErrForbidden
	}
	return role, nil
}

func (r *memWorkspaceRepo) CountOwnedAndHighestPlan(_ context.Context, userID uuid.UUID) (int, domain.WorkspacePlan, error) {
	count := 0
	highest := domain.PlanFree
	for wid, m := range r.members {
		if m[userID] == domain.RoleOwner {
			count++
			p := r.workspaces[wid].Plan
			if p == domain.PlanGrowth || (p == domain.PlanPro && highest == domain.PlanFree) {
				highest = p
			}
		}
	}
	return count, highest, nil
}

func (r *memWorkspaceRepo) Update(_ context.Context, ws domain.Workspace) (domain.Workspace, error) {
	if _, ok := r.workspaces[ws.ID]; !ok {
		return domain.Workspace{}, domain.ErrNotFound
	}
	r.workspaces[ws.ID] = ws
	return ws, nil
}

func (b *memBoardRepo) ListByWorkspaceID(_ context.Context, workspaceID uuid.UUID) ([]domain.Board, error) {
	return append([]domain.Board(nil), b.store.boards[workspaceID]...), nil
}

func (b *memBoardRepo) ListPublicByWorkspaceSlug(_ context.Context, workspaceSlug string) ([]domain.Board, error) {
	ws, err := b.store.FindBySlug(context.Background(), workspaceSlug)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Board, 0)
	for _, board := range b.store.boards[ws.ID] {
		if board.IsPublic {
			out = append(out, board)
		}
	}
	return out, nil
}

func (b *memBoardRepo) CreateWithPlanCheck(_ context.Context, board domain.Board) (domain.Board, error) {
	ws, ok := b.store.workspaces[board.WorkspaceID]
	if !ok {
		return domain.Board{}, domain.ErrNotFound
	}
	if maxBoards := ws.Plan.MaxBoards(); maxBoards > 0 && len(b.store.boards[ws.ID]) >= maxBoards {
		return domain.Board{}, domain.ErrPlanLimitExceeded
	}
	for _, existing := range b.store.boards[ws.ID] {
		if existing.Slug == board.Slug {
			return domain.Board{}, domain.ErrBoardSlugTaken
		}
	}
	board.ID = uuid.New()
	if board.Position < 0 {
		board.Position = len(b.store.boards[ws.ID])
	}
	b.store.boards[ws.ID] = append(b.store.boards[ws.ID], board)
	return board, nil
}

func (b *memBoardRepo) Update(_ context.Context, board domain.Board) (domain.Board, error) {
	list := b.store.boards[board.WorkspaceID]
	for i := range list {
		if list[i].ID == board.ID {
			list[i] = board
			b.store.boards[board.WorkspaceID] = list
			return board, nil
		}
	}
	return domain.Board{}, domain.ErrNotFound
}

func (b *memBoardRepo) Delete(_ context.Context, workspaceID, boardID uuid.UUID) error {
	list := b.store.boards[workspaceID]
	for i := range list {
		if list[i].ID == boardID {
			b.store.boards[workspaceID] = append(list[:i], list[i+1:]...)
			return nil
		}
	}
	return domain.ErrNotFound
}

func TestWorkspaceService_CreateReservedSlugsAndLimits(t *testing.T) {
	repo := newMemWorkspaceRepo()
	svc := service.NewWorkspaceService(repo, &memBoardRepo{store: repo})
	ownerID := uuid.New()
	outsiderID := uuid.New()

	// Reserved slug rejected
	if _, err := svc.CreateWorkspace(context.Background(), ownerID, service.CreateWorkspaceInput{
		Name: "Admin Portal",
		Slug: "admin",
	}); !errors.Is(err, domain.ErrReservedSlug) {
		t.Fatalf("expected ErrReservedSlug, got %v", err)
	}

	// Invalid color and locale rejected
	if _, err := svc.CreateWorkspace(context.Background(), ownerID, service.CreateWorkspaceInput{
		Name:          "Acme",
		Slug:          "acme",
		BrandColor:    "orange",
		LocaleDefault: "jp",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid color/locale, got %v", err)
	}

	// Valid workspace creates 2 default boards
	created, err := svc.CreateWorkspace(context.Background(), ownerID, service.CreateWorkspaceInput{
		Name:          "Acme Inc",
		Slug:          "acme",
		LocaleDefault: "id",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if len(created.Boards) != 2 || created.Workspace.LocaleDefault != domain.LocaleID {
		t.Fatalf("unexpected workspace creation result: %+v", created)
	}

	// Free owner cannot create a second workspace
	if _, err := svc.CreateWorkspace(context.Background(), ownerID, service.CreateWorkspaceInput{
		Name: "Second Free",
		Slug: "second-free",
	}); !errors.Is(err, domain.ErrPlanLimitExceeded) {
		t.Fatalf("expected ErrPlanLimitExceeded for 2nd free workspace, got %v", err)
	}

	// Outsider cannot read or create boards in Acme
	if _, err := svc.GetWorkspace(context.Background(), outsiderID, created.Workspace.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for outsider GetWorkspace, got %v", err)
	}
	if _, err := svc.CreateBoard(context.Background(), outsiderID, created.Workspace.ID, service.CreateBoardInput{
		Name: "Unauthorized",
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for outsider CreateBoard, got %v", err)
	}

	// Free workspace cannot exceed 2 boards
	if _, err := svc.CreateBoard(context.Background(), ownerID, created.Workspace.ID, service.CreateBoardInput{
		Name: "Integrations",
	}); !errors.Is(err, domain.ErrPlanLimitExceeded) {
		t.Fatalf("expected ErrPlanLimitExceeded for 3rd board on free plan, got %v", err)
	}

	// Deleting 1 board frees a slot so creating a new board auto-slugifies and succeeds
	if err := svc.DeleteBoard(context.Background(), ownerID, created.Workspace.ID, created.Boards[1].ID); err != nil {
		t.Fatalf("DeleteBoard: %v", err)
	}
	newBoard, err := svc.CreateBoard(context.Background(), ownerID, created.Workspace.ID, service.CreateBoardInput{
		Name: "API & Webhooks!",
	})
	if err != nil {
		t.Fatalf("CreateBoard after delete: %v", err)
	}
	if newBoard.Slug != "api-webhooks" {
		t.Fatalf("expected auto-slug 'api-webhooks', got %q", newBoard.Slug)
	}
}
