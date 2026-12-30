package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
	pgrepo "github.com/roadko/roadko-backend/internal/repository/postgres"
)

func TestPostgresRepositories_PostsVotesSearchCommentsAndMerge(t *testing.T) {
	db := setupMigratedPostgres(t)
	ctx := context.Background()

	userRepo := pgrepo.NewUserRepo(db.Pool())
	wsRepo := pgrepo.NewWorkspaceRepo(db.Pool())
	boardRepo := pgrepo.NewBoardRepo(db.Pool())
	postRepo := pgrepo.NewPostRepo(db.Pool())
	commentRepo := pgrepo.NewCommentRepo(db.Pool())

	now := time.Now().UTC()
	owner, err := userRepo.UpsertByEmail(ctx, "owner@acme.com", "Owner", now)
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	voterA, err := userRepo.UpsertByEmail(ctx, "voter-a@acme.com", "Voter A", now)
	if err != nil {
		t.Fatalf("create voterA: %v", err)
	}
	voterB, err := userRepo.UpsertByEmail(ctx, "voter-b@acme.com", "Voter B", now)
	if err != nil {
		t.Fatalf("create voterB: %v", err)
	}
	voterC, err := userRepo.UpsertByEmail(ctx, "voter-c@acme.com", "Voter C", now)
	if err != nil {
		t.Fatalf("create voterC: %v", err)
	}

	wsA, boardsA, err := wsRepo.CreateWithDefaultBoards(ctx, domain.Workspace{
		Name: "Acme",
		Slug: "acme",
	}, owner.ID, []domain.Board{
		{Name: "Feature Requests", Slug: "feature-requests", IsPublic: true},
		{Name: "Private Triage", Slug: "private-triage", IsPublic: false},
	})
	if err != nil {
		t.Fatalf("create wsA: %v", err)
	}
	pubBoard := boardsA[0]
	privBoard := boardsA[1]

	wsB, boardsB, err := wsRepo.CreateWithDefaultBoards(ctx, domain.Workspace{
		Name: "Beta",
		Slug: "beta",
	}, voterA.ID, []domain.Board{
		{Name: "Beta Ideas", Slug: "beta-ideas", IsPublic: true},
	})
	if err != nil {
		t.Fatalf("create wsB: %v", err)
	}
	_ = boardRepo

	// 1. CreatePost auto-upvotes author and resolves duplicate slug collision seamlessly
	p1, err := postRepo.CreateWithAutoVote(ctx, domain.Post{
		WorkspaceID: wsA.ID,
		BoardID:     pubBoard.ID,
		AuthorID:    voterA.ID,
		Title:       "Dark Mode Support",
		Slug:        "dark-mode-support",
		Description: "Please add dark theme.",
	}, false)
	if err != nil {
		t.Fatalf("create p1: %v", err)
	}
	if p1.VoteCount != 1 || !p1.ViewerVoted || p1.Slug != "dark-mode-support" {
		t.Fatalf("unexpected p1: %+v", p1)
	}

	p1Dup, err := postRepo.CreateWithAutoVote(ctx, domain.Post{
		WorkspaceID: wsA.ID,
		BoardID:     pubBoard.ID,
		AuthorID:    voterB.ID,
		Title:       "Dark Mode Support",
		Slug:        "dark-mode-support",
		Description: "Same title duplicate submission.",
	}, false)
	if err != nil {
		t.Fatalf("create duplicate-title post: %v", err)
	}
	if p1Dup.Slug == p1.Slug || p1Dup.VoteCount != 1 {
		t.Fatalf("expected unique suffixed slug and vote_count=1, got %+v", p1Dup)
	}

	// Non-admin cannot post into private board; admin can
	if _, err := postRepo.CreateWithAutoVote(ctx, domain.Post{
		WorkspaceID: wsA.ID,
		BoardID:     privBoard.ID,
		AuthorID:    voterA.ID,
		Title:       "Private Attempt",
		Slug:        "private-attempt",
	}, false); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-admin posting to private board, got %v", err)
	}
	privPost, err := postRepo.CreateWithAutoVote(ctx, domain.Post{
		WorkspaceID: wsA.ID,
		BoardID:     privBoard.ID,
		AuthorID:    owner.ID,
		Title:       "Dark Mode Private Notes",
		Slug:        "dark-mode-private-notes",
	}, true)
	if err != nil {
		t.Fatalf("admin create post on private board: %v", err)
	}

	// 2. Concurrent idempotent Upvote race: same user 16x -> vote_count increases by exact 1
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := postRepo.Upvote(ctx, wsA.ID, p1.ID, voterB.ID, false); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent same-user upvote failed: %v", err)
	}

	// Concurrent distinct users (8 new users) -> vote_count increases by exact 8 (1 + 1 + 8 = 10)
	distinctVoters := make([]domain.User, 0, 8)
	for i := range 8 {
		u, uErr := userRepo.UpsertByEmail(ctx, fmt.Sprintf("bulk-voter-%d@acme.com", i), "Voter", now)
		if uErr != nil {
			t.Fatalf("create bulk voter %d: %v", i, uErr)
		}
		distinctVoters = append(distinctVoters, u)
	}
	errCh2 := make(chan error, len(distinctVoters))
	for _, u := range distinctVoters {
		wg.Add(1)
		go func(uid uuid.UUID) {
			defer wg.Done()
			if _, err := postRepo.Upvote(ctx, wsA.ID, p1.ID, uid, false); err != nil {
				errCh2 <- err
			}
		}(u.ID)
	}
	wg.Wait()
	close(errCh2)
	for err := range errCh2 {
		t.Fatalf("concurrent distinct-user upvote failed: %v", err)
	}

	detailP1, err := postRepo.FindPublicDetailBySlug(ctx, wsA.ID, p1.Slug, &voterB.ID)
	if err != nil {
		t.Fatalf("FindPublicDetailBySlug p1: %v", err)
	}
	if detailP1.Post.VoteCount != 10 || !detailP1.Post.ViewerVoted {
		t.Fatalf("expected p1 vote_count=10 viewer_voted=true, got count=%d voted=%v", detailP1.Post.VoteCount, detailP1.Post.ViewerVoted)
	}

	// Concurrent Unvote by voterB 8x -> decrements by exact 1 (10 -> 9)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = postRepo.Unvote(ctx, wsA.ID, p1.ID, voterB.ID, false)
		}()
	}
	wg.Wait()
	detailP1AfterUnvote, err := postRepo.FindPublicDetailBySlug(ctx, wsA.ID, p1.Slug, &voterB.ID)
	if err != nil {
		t.Fatalf("FindPublicDetailBySlug after unvote: %v", err)
	}
	if detailP1AfterUnvote.Post.VoteCount != 9 || detailP1AfterUnvote.Post.ViewerVoted {
		t.Fatalf("expected p1 vote_count=9 viewer_voted=false after unvote, got count=%d voted=%v", detailP1AfterUnvote.Post.VoteCount, detailP1AfterUnvote.Post.ViewerVoted)
	}

	// 3. pg_trgm duplicate search: typo-tolerant, max 3, excludes private/hidden/other-workspace posts
	for i := range 3 {
		_, err := postRepo.CreateWithAutoVote(ctx, domain.Post{
			WorkspaceID: wsA.ID,
			BoardID:     pubBoard.ID,
			AuthorID:    owner.ID,
			Title:       fmt.Sprintf("Dark theme palette option %d", i+1),
			Slug:        fmt.Sprintf("dark-theme-palette-%d", i+1),
		}, true)
		if err != nil {
			t.Fatalf("seed dark post %d: %v", i, err)
		}
	}
	// Seed same title in Workspace B to confirm tenant isolation
	_, err = postRepo.CreateWithAutoVote(ctx, domain.Post{
		WorkspaceID: wsB.ID,
		BoardID:     boardsB[0].ID,
		AuthorID:    voterA.ID,
		Title:       "Dark Mode Support Beta",
		Slug:        "dark-mode-support-beta",
	}, true)
	if err != nil {
		t.Fatalf("seed wsB post: %v", err)
	}

	similar, err := postRepo.FindSimilar(ctx, wsA.ID, "dark mdoe theme", 3)
	if err != nil {
		t.Fatalf("FindSimilar: %v", err)
	}
	if len(similar) == 0 || len(similar) > 3 {
		t.Fatalf("expected 1..3 similar posts, got %d", len(similar))
	}
	for _, sp := range similar {
		if sp.ID == privPost.ID {
			t.Fatal("private board post leaked into FindSimilar")
		}
	}

	// 4. Cursor pagination stability across all 3 sorts (-votes, -created_at, trending)
	for _, sortOrder := range []domain.PostSort{domain.PostSortVotes, domain.PostSortNewest, domain.PostSortTrending} {
		seen := make(map[uuid.UUID]bool)
		var cursor *repository.PostCursor
		for {
			page, err := postRepo.List(ctx, repository.PostListFilter{
				WorkspaceID: wsA.ID,
				Sort:        sortOrder,
				Limit:       2,
				Cursor:      cursor,
				PublicOnly:  true,
			})
			if err != nil {
				t.Fatalf("List sort=%s: %v", sortOrder, err)
			}
			for _, item := range page.Items {
				if seen[item.ID] {
					t.Fatalf("sort=%s returned duplicate post %s across pages", sortOrder, item.ID)
				}
				seen[item.ID] = true
			}
			if !page.HasNext {
				break
			}
			cursor = page.NextCursor
		}
		if len(seen) != 5 { // p1, p1Dup, and 3 dark theme palette posts (privPost excluded)
			t.Fatalf("sort=%s expected 5 public posts total, got %d", sortOrder, len(seen))
		}
	}

	// 5. Comments: public comment increments comment_count; internal admin note does NOT
	if _, err := commentRepo.Create(ctx, domain.Comment{
		WorkspaceID: wsA.ID,
		PostID:      p1.ID,
		AuthorID:    voterA.ID,
		Body:        "Would love auto system preference detection!",
		IsInternal:  false,
	}, false); err != nil {
		t.Fatalf("create public comment: %v", err)
	}
	if _, err := commentRepo.Create(ctx, domain.Comment{
		WorkspaceID: wsA.ID,
		PostID:      p1.ID,
		AuthorID:    owner.ID,
		Body:        "Internal: scheduled for Q2 sprint.",
		IsInternal:  true,
	}, true); err != nil {
		t.Fatalf("create internal comment: %v", err)
	}

	pubDetail, err := postRepo.FindPublicDetailBySlug(ctx, wsA.ID, p1.Slug, nil)
	if err != nil {
		t.Fatalf("FindPublicDetailBySlug comments: %v", err)
	}
	if pubDetail.Post.CommentCount != 1 || len(pubDetail.Comments) != 1 || pubDetail.Comments[0].IsInternal {
		t.Fatalf("expected 1 public comment and comment_count=1, got count=%d comments=%+v", pubDetail.Post.CommentCount, pubDetail.Comments)
	}

	adminDetail, err := postRepo.FindAdminDetailByID(ctx, wsA.ID, p1.ID, &owner.ID)
	if err != nil {
		t.Fatalf("FindAdminDetailByID comments: %v", err)
	}
	if len(adminDetail.Comments) != 2 {
		t.Fatalf("expected 2 total comments (1 public + 1 internal) for admin, got %d", len(adminDetail.Comments))
	}

	// 6. Admin Update: status -> planned enqueues exactly 1 background_jobs row; unchanged status does not duplicate
	planned := domain.PostStatusPlanned
	ghURL := "https://github.com/roadko/roadko-backend/issues/10"
	updated, err := postRepo.UpdateAdmin(ctx, repository.PostUpdateParams{
		WorkspaceID: wsA.ID,
		PostID:      p1.ID,
		Status:      &planned,
		GitHubURL:   &ghURL,
	}, &owner.ID)
	if err != nil {
		t.Fatalf("UpdateAdmin planned: %v", err)
	}
	if updated.Status != domain.PostStatusPlanned || updated.GitHubURL != ghURL {
		t.Fatalf("unexpected updated post: %+v", updated)
	}

	// Re-updating github_url without changing status must NOT create a second job
	ghURL2 := "https://github.com/roadko/roadko-backend/pull/11"
	if _, err := postRepo.UpdateAdmin(ctx, repository.PostUpdateParams{
		WorkspaceID: wsA.ID,
		PostID:      p1.ID,
		Status:      &planned,
		GitHubURL:   &ghURL2,
	}, &owner.ID); err != nil {
		t.Fatalf("UpdateAdmin same status: %v", err)
	}

	var jobCount int
	var jobType string
	var rawPayload []byte
	if err := db.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM background_jobs`).Scan(&jobCount); err != nil {
		t.Fatalf("count background_jobs: %v", err)
	}
	if jobCount != 1 {
		t.Fatalf("expected exactly 1 queued status notification job, got %d", jobCount)
	}
	if err := db.Pool().QueryRow(ctx, `SELECT job_type, payload FROM background_jobs LIMIT 1`).Scan(&jobType, &rawPayload); err != nil {
		t.Fatalf("read background_job: %v", err)
	}
	var jobPayload domain.PostStatusNotificationPayload
	if err := json.Unmarshal(rawPayload, &jobPayload); err != nil {
		t.Fatalf("unmarshal job payload: %v", err)
	}
	if jobType != domain.JobTypePostStatusNotification || jobPayload.PostID != p1.ID || jobPayload.NewStatus != domain.PostStatusPlanned {
		t.Fatalf("unexpected background_job: type=%q payload=%+v", jobType, jobPayload)
	}

	// Cross-tenant board move rejected
	if _, err := postRepo.UpdateAdmin(ctx, repository.PostUpdateParams{
		WorkspaceID: wsA.ID,
		PostID:      p1.ID,
		BoardID:     &boardsB[0].ID,
	}, &owner.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-tenant board move, got %v", err)
	}

	// 7. Atomic Merge: p1Dup has voters {voterB (author), voterA (overlapping), voterC (unique)}
	// p1 currently has 9 votes: {voterA, 8 bulk voters} (voterB unvoted earlier)
	// Merging p1Dup into p1 should transfer voterB and voterC (2 unique new votes), deduplicate voterA -> p1 vote_count = 11
	if _, err := postRepo.Upvote(ctx, wsA.ID, p1Dup.ID, voterA.ID, false); err != nil {
		t.Fatalf("voterA upvote p1Dup: %v", err)
	}
	if _, err := postRepo.Upvote(ctx, wsA.ID, p1Dup.ID, voterC.ID, false); err != nil {
		t.Fatalf("voterC upvote p1Dup: %v", err)
	}

	mergeRes, err := postRepo.Merge(ctx, wsA.ID, p1Dup.ID, p1.ID, &owner.ID)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if mergeRes.TransferredVotes != 2 || mergeRes.TargetPost.VoteCount != 11 {
		t.Fatalf("expected TransferredVotes=2 and target VoteCount=11, got %+v", mergeRes)
	}

	// Public detail of merged source post points to target slug & title
	mergedSrcDetail, err := postRepo.FindPublicDetailBySlug(ctx, wsA.ID, p1Dup.Slug, nil)
	if err != nil {
		t.Fatalf("FindPublicDetailBySlug merged source: %v", err)
	}
	if mergedSrcDetail.Post.MergedIntoID == nil || *mergedSrcDetail.Post.MergedIntoID != p1.ID || mergedSrcDetail.Post.MergedIntoSlug != p1.Slug {
		t.Fatalf("expected merged source to point to target p1, got %+v", mergedSrcDetail.Post)
	}

	// Voting or commenting on merged source post returns ErrPostMerged
	if _, err := postRepo.Upvote(ctx, wsA.ID, p1Dup.ID, owner.ID, true); !errors.Is(err, domain.ErrPostMerged) {
		t.Fatalf("expected ErrPostMerged when upvoting merged post, got %v", err)
	}
	if _, err := commentRepo.Create(ctx, domain.Comment{
		WorkspaceID: wsA.ID,
		PostID:      p1Dup.ID,
		AuthorID:    owner.ID,
		Body:        "Should fail on merged post",
	}, true); !errors.Is(err, domain.ErrPostMerged) {
		t.Fatalf("expected ErrPostMerged when commenting on merged post, got %v", err)
	}

	// 8. Multi-tenant Delete isolation: Workspace B cannot delete Workspace A's post
	if err := postRepo.Delete(ctx, wsB.ID, p1.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound when deleting wsA post from wsB scope, got %v", err)
	}
	if err := postRepo.Delete(ctx, wsA.ID, privPost.ID); err != nil {
		t.Fatalf("delete privPost in wsA: %v", err)
	}
}
