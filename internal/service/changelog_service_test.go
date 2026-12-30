package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
	"github.com/roadko/roadko-backend/internal/service"
)

type stubChangelogRepo struct {
	lastFilter  repository.ChangelogListFilter
	lastCreated domain.Changelog
	lastLinkIDs []uuid.UUID
	lastUpdate  repository.ChangelogUpdateParams
	existing    map[uuid.UUID]domain.ChangelogItem
	deletedID   uuid.UUID
}

func newStubChangelogRepo() *stubChangelogRepo {
	return &stubChangelogRepo{existing: make(map[uuid.UUID]domain.ChangelogItem)}
}

func (r *stubChangelogRepo) List(_ context.Context, filter repository.ChangelogListFilter) (repository.ChangelogListPage, error) {
	r.lastFilter = filter
	return repository.ChangelogListPage{Items: []domain.ChangelogItem{}}, nil
}

func (r *stubChangelogRepo) FindPublicBySlug(_ context.Context, _ uuid.UUID, _ string) (domain.ChangelogItem, error) {
	return domain.ChangelogItem{}, domain.ErrNotFound
}

func (r *stubChangelogRepo) FindAdminByID(_ context.Context, _, id uuid.UUID) (domain.ChangelogItem, error) {
	item, ok := r.existing[id]
	if !ok {
		return domain.ChangelogItem{}, domain.ErrNotFound
	}
	return item, nil
}

func (r *stubChangelogRepo) Create(_ context.Context, entry domain.Changelog, linkedPostIDs []uuid.UUID) (domain.ChangelogItem, error) {
	r.lastCreated = entry
	r.lastLinkIDs = linkedPostIDs
	id := uuid.New()
	item := domain.ChangelogItem{
		ID:            id,
		WorkspaceID:   entry.WorkspaceID,
		Title:         entry.Title,
		Slug:          entry.Slug,
		ContentMD:     entry.ContentMD,
		CoverImageURL: entry.CoverImageURL,
		Labels:        entry.Labels,
		PublishedAt:   entry.PublishedAt,
		IsPublished:   entry.PublishedAt != nil,
		LinkedPosts:   []domain.LinkedPostSummary{},
		CreatedAt:     time.Now().UTC(),
	}
	r.existing[id] = item
	return item, nil
}

func (r *stubChangelogRepo) Update(_ context.Context, params repository.ChangelogUpdateParams) (domain.ChangelogItem, error) {
	r.lastUpdate = params
	item, ok := r.existing[params.ChangelogID]
	if !ok {
		return domain.ChangelogItem{}, domain.ErrNotFound
	}
	if params.SetPublishedAt {
		item.PublishedAt = params.PublishedAt
		item.IsPublished = params.PublishedAt != nil
	}
	r.existing[params.ChangelogID] = item
	return item, nil
}

func (r *stubChangelogRepo) Delete(_ context.Context, _, id uuid.UUID) error {
	r.deletedID = id
	delete(r.existing, id)
	return nil
}

func TestChangelogService_ValidationAuthAndLifecycle(t *testing.T) {
	wsRepo := newMemWorkspaceRepo()
	ownerID := uuid.New()
	voterID := uuid.New()

	ws, _, _ := wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name: "Acme",
		Slug: "acme",
	}, ownerID, nil)

	clRepo := newStubChangelogRepo()
	svc := service.NewChangelogService(wsRepo, clRepo)

	// 1. Non-admin cannot create changelog
	if _, err := svc.CreateChangelog(context.Background(), voterID, ws.ID, service.CreateChangelogInput{
		Title:     "v1.0 Launch",
		ContentMD: "Shipped!",
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-admin create, got %v", err)
	}

	// 2. Validation rejects short title, bad cover URL, bad label
	if _, err := svc.CreateChangelog(context.Background(), ownerID, ws.ID, service.CreateChangelogInput{
		Title:         "v1",
		ContentMD:     "",
		CoverImageURL: "javascript:alert(1)",
		Labels:        []string{"new", "unknown-label"},
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid changelog input, got %v", err)
	}

	// 3. Create draft normalizes labels, dedupes post IDs, keeps PublishedAt nil
	pid := uuid.New()
	draft, err := svc.CreateChangelog(context.Background(), ownerID, ws.ID, service.CreateChangelogInput{
		Title:         "April 2026 Release",
		ContentMD:     "## Highlights\n- Faster board search",
		CoverImageURL: "https://cdn.roadko.com/workspaces/1/cover.png",
		Labels:        []string{"New", "IMPROVED", "new"},
		PostIDs:       []uuid.UUID{pid, pid},
		Publish:       false,
	})
	if err != nil {
		t.Fatalf("CreateChangelog draft: %v", err)
	}
	if draft.PublishedAt != nil || draft.IsPublished {
		t.Fatalf("expected draft to have nil PublishedAt, got %+v", draft)
	}
	if len(clRepo.lastCreated.Labels) != 2 || clRepo.lastCreated.Labels[0] != "new" || clRepo.lastCreated.Labels[1] != "improved" {
		t.Fatalf("expected deduplicated lowercase labels, got %#v", clRepo.lastCreated.Labels)
	}
	if len(clRepo.lastLinkIDs) != 1 || clRepo.lastLinkIDs[0] != pid {
		t.Fatalf("expected deduplicated post IDs, got %#v", clRepo.lastLinkIDs)
	}

	// 4. Publish draft via UpdateChangelog(Publish: true) sets PublishedAt
	pubTrue := true
	published, err := svc.UpdateChangelog(context.Background(), ownerID, ws.ID, draft.ID, service.UpdateChangelogInput{
		Publish: &pubTrue,
	})
	if err != nil {
		t.Fatalf("UpdateChangelog publish: %v", err)
	}
	if !published.IsPublished || published.PublishedAt == nil {
		t.Fatalf("expected published entry with timestamp, got %+v", published)
	}

	// 5. Re-updating with Publish: true preserves original PublishedAt
	origPubAt := *published.PublishedAt
	newTitle := "April 2026 Release (Updated)"
	if _, err := svc.UpdateChangelog(context.Background(), ownerID, ws.ID, draft.ID, service.UpdateChangelogInput{
		Title:   &newTitle,
		Publish: &pubTrue,
	}); err != nil {
		t.Fatalf("UpdateChangelog keep published_at: %v", err)
	}
	if clRepo.lastUpdate.SetPublishedAt {
		t.Fatalf("expected existing published_at (%s) to be preserved without overwrite", origPubAt)
	}

	// 6. Unpublish (Publish: false) clears PublishedAt
	pubFalse := false
	unpublished, err := svc.UpdateChangelog(context.Background(), ownerID, ws.ID, draft.ID, service.UpdateChangelogInput{
		Publish: &pubFalse,
	})
	if err != nil {
		t.Fatalf("UpdateChangelog unpublish: %v", err)
	}
	if unpublished.IsPublished || unpublished.PublishedAt != nil {
		t.Fatalf("expected unpublished entry, got %+v", unpublished)
	}

	// 7. Public list enforces PublicOnly=true and validates label/limit/cursor
	if _, err := svc.ListPublicChangelogs(context.Background(), "acme", service.ListChangelogsInput{
		Limit: 5,
		Label: "FIXED",
	}); err != nil {
		t.Fatalf("ListPublicChangelogs: %v", err)
	}
	if !clRepo.lastFilter.PublicOnly || clRepo.lastFilter.Limit != 5 || clRepo.lastFilter.Label != "fixed" {
		t.Fatalf("unexpected public filter: %+v", clRepo.lastFilter)
	}

	if _, err := svc.ListPublicChangelogs(context.Background(), "acme", service.ListChangelogsInput{
		Limit:  999,
		Label:  "bad",
		Cursor: "not-valid-base64!!!",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid list params, got %v", err)
	}

	// 8. Cursor round-trip
	now := time.Now().UTC().Truncate(time.Microsecond)
	tok, err := service.EncodeChangelogCursor(repository.ChangelogCursor{SortTime: now, ID: draft.ID})
	if err != nil {
		t.Fatalf("EncodeChangelogCursor: %v", err)
	}
	dec, err := service.DecodeChangelogCursor(tok)
	if err != nil || dec.ID != draft.ID || !dec.SortTime.Equal(now) {
		t.Fatalf("DecodeChangelogCursor mismatch: err=%v dec=%+v", err, dec)
	}

	// 9. Delete requires admin
	if err := svc.DeleteChangelog(context.Background(), voterID, ws.ID, draft.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-admin delete, got %v", err)
	}
	if err := svc.DeleteChangelog(context.Background(), ownerID, ws.ID, draft.ID); err != nil || clRepo.deletedID != draft.ID {
		t.Fatalf("expected admin delete to succeed, err=%v deleted=%v", err, clRepo.deletedID)
	}
}
