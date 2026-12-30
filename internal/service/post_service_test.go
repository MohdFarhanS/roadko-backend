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

type stubPostRepo struct {
	lastFilter     repository.PostListFilter
	lastRoadmapLim int
	lastRoadmapBrd string
	lastSimilarQ   string
	lastSimilarLim int
	lastCreated    domain.Post
	lastCreateAdm  bool
	lastUpdate     repository.PostUpdateParams
	listPage       repository.PostListPage
	roadmapResult  domain.PublicRoadmap
	similarResults []domain.SimilarPost
	deleteCalled   bool
}

func (s *stubPostRepo) List(_ context.Context, filter repository.PostListFilter) (repository.PostListPage, error) {
	s.lastFilter = filter
	return s.listPage, nil
}

func (s *stubPostRepo) ListRoadmap(_ context.Context, _ uuid.UUID, _ *uuid.UUID, boardSlug string, _ *uuid.UUID, limitPerColumn int) (domain.PublicRoadmap, error) {
	s.lastRoadmapBrd = boardSlug
	s.lastRoadmapLim = limitPerColumn
	return s.roadmapResult, nil
}

func (s *stubPostRepo) FindSimilar(_ context.Context, _ uuid.UUID, query string, limit int) ([]domain.SimilarPost, error) {
	s.lastSimilarQ = query
	s.lastSimilarLim = limit
	return s.similarResults, nil
}

func (s *stubPostRepo) FindPublicDetailBySlug(_ context.Context, _ uuid.UUID, _ string, _ *uuid.UUID) (domain.PostDetail, error) {
	return domain.PostDetail{}, nil
}

func (s *stubPostRepo) FindAdminDetailByID(_ context.Context, _, _ uuid.UUID, _ *uuid.UUID) (domain.PostDetail, error) {
	return domain.PostDetail{}, nil
}

func (s *stubPostRepo) CreateWithAutoVote(_ context.Context, post domain.Post, isAdmin bool) (domain.PostItem, error) {
	s.lastCreated = post
	s.lastCreateAdm = isAdmin
	return domain.PostItem{
		ID:          uuid.New(),
		WorkspaceID: post.WorkspaceID,
		BoardID:     post.BoardID,
		Title:       post.Title,
		Slug:        post.Slug,
		VoteCount:   1,
		ViewerVoted: true,
	}, nil
}

func (s *stubPostRepo) Upvote(_ context.Context, _, postID, _ uuid.UUID, _ bool) (domain.VoteResult, error) {
	return domain.VoteResult{PostID: postID, VoteCount: 2, ViewerVoted: true}, nil
}

func (s *stubPostRepo) Unvote(_ context.Context, _, _, _ uuid.UUID, _ bool) error {
	return nil
}

func (s *stubPostRepo) UpdateAdmin(_ context.Context, params repository.PostUpdateParams, _ *uuid.UUID) (domain.PostItem, error) {
	s.lastUpdate = params
	return domain.PostItem{ID: params.PostID, WorkspaceID: params.WorkspaceID}, nil
}

func (s *stubPostRepo) Merge(_ context.Context, _, sourcePostID, targetPostID uuid.UUID, _ *uuid.UUID) (domain.MergePostResult, error) {
	return domain.MergePostResult{
		TargetPost:   domain.PostItem{ID: targetPostID},
		MergedPostID: sourcePostID,
	}, nil
}

func (s *stubPostRepo) Delete(_ context.Context, _, _ uuid.UUID) error {
	s.deleteCalled = true
	return nil
}

type stubCommentRepo struct {
	lastComment domain.Comment
	lastIsAdmin bool
}

func (s *stubCommentRepo) Create(_ context.Context, comment domain.Comment, isAdmin bool) (domain.CommentItem, error) {
	s.lastComment = comment
	s.lastIsAdmin = isAdmin
	return domain.CommentItem{
		ID:          uuid.New(),
		WorkspaceID: comment.WorkspaceID,
		PostID:      comment.PostID,
		Body:        comment.Body,
		IsInternal:  comment.IsInternal,
	}, nil
}

func TestPostService_ValidationAuthAndRules(t *testing.T) {
	wsRepo := newMemWorkspaceRepo()
	postRepo := &stubPostRepo{}
	commentRepo := &stubCommentRepo{}

	ownerID := uuid.New()
	voterID := uuid.New()
	ws, boards, err := wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name: "Acme",
		Slug: "acme",
	}, ownerID, []domain.Board{{Name: "Features", Slug: "features", IsPublic: true}})
	if err != nil {
		t.Fatalf("seed workspace: %v", err)
	}

	svc := service.NewPostService(wsRepo, postRepo, commentRepo)

	// 1. CreatePost validation
	if _, err := svc.CreatePost(context.Background(), voterID, ws.ID, service.CreatePostInput{
		BoardID: uuid.Nil,
		Title:   "Hi",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for missing board & short title, got %v", err)
	}

	// Title "similar" avoids route collision with /posts/similar
	created, err := svc.CreatePost(context.Background(), voterID, ws.ID, service.CreatePostInput{
		BoardID:     boards[0].ID,
		Title:       "similar",
		Description: "avoid route clash",
	})
	if err != nil {
		t.Fatalf("CreatePost: %v", err)
	}
	if created.Slug != "similar-post" || postRepo.lastCreateAdm {
		t.Fatalf("expected slug 'similar-post' and isAdmin=false, got slug=%q isAdmin=%v", created.Slug, postRepo.lastCreateAdm)
	}

	// 2. FindSimilarPosts enforces min 4 chars without hitting DB
	shortSimilar, err := svc.FindSimilarPosts(context.Background(), "acme", "abc")
	if err != nil {
		t.Fatalf("FindSimilarPosts short: %v", err)
	}
	if len(shortSimilar) != 0 || postRepo.lastSimilarQ != "" {
		t.Fatalf("expected empty similar result without repo call for <4 chars, got len=%d q=%q", len(shortSimilar), postRepo.lastSimilarQ)
	}

	if _, err := svc.FindSimilarPosts(context.Background(), "acme", "dark mode"); err != nil {
		t.Fatalf("FindSimilarPosts valid: %v", err)
	}
	if postRepo.lastSimilarQ != "dark mode" || postRepo.lastSimilarLim != 3 {
		t.Fatalf("expected repo call q='dark mode' limit=3, got q=%q limit=%d", postRepo.lastSimilarQ, postRepo.lastSimilarLim)
	}

	// 3. Comments: internal note forbidden for non-admin, allowed for admin
	if _, err := svc.CreateComment(context.Background(), voterID, ws.ID, created.ID, service.CreateCommentInput{
		Body:       "   ",
		IsInternal: false,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for blank comment, got %v", err)
	}

	if _, err := svc.CreateComment(context.Background(), voterID, ws.ID, created.ID, service.CreateCommentInput{
		Body:       "Trying internal note",
		IsInternal: true,
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-admin internal note, got %v", err)
	}

	if _, err := svc.CreateComment(context.Background(), ownerID, ws.ID, created.ID, service.CreateCommentInput{
		Body:       "Internal triage note",
		IsInternal: true,
	}); err != nil {
		t.Fatalf("expected admin internal note to succeed, got %v", err)
	}
	if !commentRepo.lastIsAdmin || !commentRepo.lastComment.IsInternal {
		t.Fatalf("expected internal admin comment recorded, got %+v isAdmin=%v", commentRepo.lastComment, commentRepo.lastIsAdmin)
	}

	// 4. UpdatePostAdmin: non-admin forbidden, invalid GitHub URL rejected, valid GitHub URL accepted
	badStatus := "bogus"
	badGH := "http://github.com/acme/app/issues/1"
	if _, err := svc.UpdatePostAdmin(context.Background(), voterID, ws.ID, created.ID, service.UpdatePostInput{
		Status: &badStatus,
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-admin UpdatePostAdmin, got %v", err)
	}

	if _, err := svc.UpdatePostAdmin(context.Background(), ownerID, ws.ID, created.ID, service.UpdatePostInput{
		Status:    &badStatus,
		GitHubURL: &badGH,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid status and github_url, got %v", err)
	}

	traversalGH := "https://github.com/acme/../evil/issues/1"
	if _, err := svc.UpdatePostAdmin(context.Background(), ownerID, ws.ID, created.ID, service.UpdatePostInput{
		GitHubURL: &traversalGH,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for path traversal github_url, got %v", err)
	}

	validStatus := "planned"
	validGH := "https://github.com/roadko/roadko-backend/pull/42"
	if _, err := svc.UpdatePostAdmin(context.Background(), ownerID, ws.ID, created.ID, service.UpdatePostInput{
		Status:    &validStatus,
		GitHubURL: &validGH,
	}); err != nil {
		t.Fatalf("expected valid UpdatePostAdmin to succeed, got %v", err)
	}
	if postRepo.lastUpdate.GitHubURL == nil || *postRepo.lastUpdate.GitHubURL != validGH {
		t.Fatalf("expected github_url %q, got %v", validGH, postRepo.lastUpdate.GitHubURL)
	}

	// 5. MergePost: non-admin forbidden, self-merge rejected
	targetID := uuid.New()
	if _, err := svc.MergePost(context.Background(), voterID, ws.ID, created.ID, targetID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-admin MergePost, got %v", err)
	}
	if _, err := svc.MergePost(context.Background(), ownerID, ws.ID, created.ID, created.ID); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for self-merge, got %v", err)
	}

	// 6. DeletePost: non-admin forbidden, admin succeeds
	if err := svc.DeletePost(context.Background(), voterID, ws.ID, created.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-admin DeletePost, got %v", err)
	}
	if err := svc.DeletePost(context.Background(), ownerID, ws.ID, created.ID); err != nil || !postRepo.deleteCalled {
		t.Fatalf("expected admin DeletePost to succeed, got err=%v called=%v", err, postRepo.deleteCalled)
	}
}

func TestPostCursor_EncodeDecodeAndListValidation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	id := uuid.New()
	cur := repository.PostCursor{
		Sort:          domain.PostSortTrending,
		VoteCount:     12,
		TrendingScore: 987654321,
		CreatedAt:     now,
		ID:            id,
	}

	token, err := service.EncodePostCursor(cur)
	if err != nil {
		t.Fatalf("EncodePostCursor: %v", err)
	}

	decoded, err := service.DecodePostCursor(token, domain.PostSortTrending)
	if err != nil {
		t.Fatalf("DecodePostCursor: %v", err)
	}
	if decoded.ID != id || decoded.TrendingScore != cur.TrendingScore || !decoded.CreatedAt.Equal(now) {
		t.Fatalf("cursor mismatch after round-trip: got %+v want %+v", decoded, cur)
	}

	// Sort mismatch must fail
	if _, err := service.DecodePostCursor(token, domain.PostSortVotes); err == nil {
		t.Fatal("expected error when decoding cursor with mismatched sort")
	}

	// Invalid list query params must return ErrValidation
	wsRepo := newMemWorkspaceRepo()
	ownerID := uuid.New()
	_, _, _ = wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name: "Acme",
		Slug: "acme",
	}, ownerID, nil)

	svc := service.NewPostService(wsRepo, &stubPostRepo{}, &stubCommentRepo{})
	if _, err := svc.ListPublicPosts(context.Background(), "acme", nil, service.ListPostsInput{
		Sort:     "invalid-sort",
		Statuses: []string{"not-a-status"},
		Limit:    500,
		Cursor:   "!!!bad-base64!!!",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for bad list filters, got %v", err)
	}
}

func TestPostService_GetPublicRoadmapValidationAndDefaults(t *testing.T) {
	wsRepo := newMemWorkspaceRepo()
	ownerID := uuid.New()
	_, _, _ = wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name: "Acme",
		Slug: "acme",
	}, ownerID, nil)

	postRepo := &stubPostRepo{
		roadmapResult: domain.PublicRoadmap{
			Planned:    []domain.PostItem{{Title: "Dark Mode", Status: domain.PostStatusPlanned}},
			InProgress: []domain.PostItem{},
			Shipped:    []domain.PostItem{},
		},
	}
	svc := service.NewPostService(wsRepo, postRepo, &stubCommentRepo{})

	// Unknown workspace -> ErrNotFound
	if _, err := svc.GetPublicRoadmap(context.Background(), "missing", nil, service.RoadmapInput{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing workspace, got %v", err)
	}

	// Invalid limit -> ErrValidation
	if _, err := svc.GetPublicRoadmap(context.Background(), "acme", nil, service.RoadmapInput{Limit: 101}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for limit > 100, got %v", err)
	}

	// Valid request uses default limit 50 and passes board slug
	rm, err := svc.GetPublicRoadmap(context.Background(), "acme", nil, service.RoadmapInput{Board: "Feature-Requests"})
	if err != nil {
		t.Fatalf("GetPublicRoadmap: %v", err)
	}
	if postRepo.lastRoadmapLim != 50 || postRepo.lastRoadmapBrd != "feature-requests" {
		t.Fatalf("unexpected roadmap repo args: limit=%d board=%q", postRepo.lastRoadmapLim, postRepo.lastRoadmapBrd)
	}
	if len(rm.Planned) != 1 || rm.Planned[0].Title != "Dark Mode" {
		t.Fatalf("unexpected roadmap result: %+v", rm)
	}
}
