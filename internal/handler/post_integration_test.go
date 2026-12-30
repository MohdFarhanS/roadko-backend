package handler_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/handler"
	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/migrate"
	pgrepo "github.com/roadko/roadko-backend/internal/repository/postgres"
	"github.com/roadko/roadko-backend/internal/service"
	"github.com/roadko/roadko-backend/migrations"
)

func TestPostsVotingSearchCommentsMerge_IntegrationPostgres16(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pgContainer, err := postgres.Run(
		ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("roadko_test"),
		postgres.WithUsername("roadko"),
		postgres.WithPassword("roadko_test_pass"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() {
		termCtx, termCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer termCancel()
		if err := pgContainer.Terminate(termCtx); err != nil {
			t.Logf("terminate postgres container: %v", err)
		}
	})

	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("get connection string: %v", err)
	}
	db, err := pgrepo.New(ctx, connStr, 10, 2)
	if err != nil {
		t.Fatalf("connect postgres pool: %v", err)
	}
	t.Cleanup(db.Close)

	runner, err := migrate.NewRunner(db.Pool(), migrations.Files)
	if err != nil {
		t.Fatalf("init migrator: %v", err)
	}
	if _, err := runner.Up(ctx); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	tokenManager, err := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", 7*24*time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}

	userRepo := pgrepo.NewUserRepo(db.Pool())
	wsRepo := pgrepo.NewWorkspaceRepo(db.Pool())
	boardRepo := pgrepo.NewBoardRepo(db.Pool())
	postRepo := pgrepo.NewPostRepo(db.Pool())
	commentRepo := pgrepo.NewCommentRepo(db.Pool())

	wsSvc := service.NewWorkspaceService(wsRepo, boardRepo)
	postSvc := service.NewPostService(wsRepo, postRepo, commentRepo)

	router := handler.NewRouter(handler.RouterDeps{
		Logger:             discardLogger(),
		DB:                 db,
		CORSAllowedOrigins: []string{"http://localhost:3000"},
		Tokens:             tokenManager,
		WorkspaceService:   wsSvc,
		PostService:        postSvc,
		PublicLimiter:      appmw.NewRateLimiter(60, time.Minute),
		AuthLimiter:        appmw.NewRateLimiter(120, time.Minute),
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	// Seed 3 users (owner + 2 end-user voters) and 1 workspace via repos/JWT
	now := time.Now().UTC()
	owner, err := userRepo.UpsertByEmail(ctx, "founder@acme.com", "Founder", now)
	if err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	voter1, err := userRepo.UpsertByEmail(ctx, "voter1@user.io", "Voter One", now)
	if err != nil {
		t.Fatalf("seed voter1: %v", err)
	}
	voter2, err := userRepo.UpsertByEmail(ctx, "voter2@user.io", "Voter Two", now)
	if err != nil {
		t.Fatalf("seed voter2: %v", err)
	}

	ownerJWT, _, _ := tokenManager.Issue(owner.ID, owner.Email)
	voter1JWT, _, _ := tokenManager.Issue(voter1.ID, voter1.Email)
	voter2JWT, _, _ := tokenManager.Issue(voter2.ID, voter2.Email)

	wsCreated, err := wsSvc.CreateWorkspace(ctx, owner.ID, service.CreateWorkspaceInput{
		Name: "Acme SaaS",
		Slug: "acme",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	wsID := wsCreated.Workspace.ID.String()
	featureBoardID := wsCreated.Boards[0].ID.String()
	bugBoardID := wsCreated.Boards[1].ID.String()

	// 1. Create posts as voter1 & voter2 (auto-upvoted)
	createPost := func(jwt, boardID, title, desc string) domain.PostItem {
		t.Helper()
		resp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+wsID+"/posts", jwt, map[string]any{
			"board_id":    boardID,
			"title":       title,
			"description": desc,
		})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create post %q: expected 201, got %d", title, resp.StatusCode)
		}
		if resp.Header.Get("Location") == "" || resp.Header.Get("X-RateLimit-Limit") == "" {
			t.Fatalf("expected Location and X-RateLimit-Limit headers on post create")
		}
		var env struct {
			Data domain.PostItem `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
			t.Fatalf("decode created post: %v", err)
		}
		return env.Data
	}

	postDark := createPost(voter1JWT, featureBoardID, "Dark Mode Support", "Support system dark mode toggle")
	postDarkDup := createPost(voter2JWT, featureBoardID, "Dark Mode Theme Option", "Need dark theme at night")
	postCSV := createPost(voter1JWT, featureBoardID, "Export Feedback to CSV", "Allow exporting posts")
	postCrash := createPost(voter2JWT, bugBoardID, "Mobile Safari Crash on Scroll", "App freezes on iOS 17")

	if postDark.VoteCount != 1 || !postDark.ViewerVoted {
		t.Fatalf("expected auto-vote on create, got %+v", postDark)
	}

	// 2. Concurrent parallel PUT /vote from voter2 on postDark -> vote_count must be exactly 2
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := doJSONRequest(t, http.MethodPut, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s/vote", srv.URL, wsID, postDark.ID), voter2JWT, nil)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("concurrent vote: expected 200, got %d", resp.StatusCode)
			}
			resp.Body.Close()
		}()
	}
	wg.Wait()

	// Verify public detail with voter2JWT reports viewer_voted=true and vote_count=2
	detailResp := doJSONRequest(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/posts/"+postDark.Slug, voter2JWT, nil)
	if detailResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on public post detail, got %d", detailResp.StatusCode)
	}
	if detailResp.Header.Get("X-RateLimit-Limit") != "60" {
		t.Fatalf("expected X-RateLimit-Limit=60 on public route, got %q", detailResp.Header.Get("X-RateLimit-Limit"))
	}
	var detailEnv struct {
		Data domain.PostDetail `json:"data"`
	}
	_ = json.NewDecoder(detailResp.Body).Decode(&detailEnv)
	detailResp.Body.Close()
	if detailEnv.Data.Post.VoteCount != 2 || !detailEnv.Data.Post.ViewerVoted {
		t.Fatalf("expected vote_count=2 viewer_voted=true, got %+v", detailEnv.Data.Post)
	}

	// 3. Idempotent DELETE /vote (call twice -> both 204, vote_count drops back to 1)
	for range 2 {
		unvoteResp := doJSONRequest(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s/vote", srv.URL, wsID, postDark.ID), voter2JWT, nil)
		unvoteResp.Body.Close()
		if unvoteResp.StatusCode != http.StatusNoContent {
			t.Fatalf("expected 204 on unvote, got %d", unvoteResp.StatusCode)
		}
	}

	// 4. pg_trgm duplicate search endpoint (typo-tolerant + no false positives)
	simResp := doJSONRequest(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/posts/similar?q=dark+mdoe", "", nil)
	if simResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on similar search, got %d", simResp.StatusCode)
	}
	var simEnv struct {
		Data []domain.SimilarPost `json:"data"`
	}
	_ = json.NewDecoder(simResp.Body).Decode(&simEnv)
	simResp.Body.Close()
	if len(simEnv.Data) == 0 || len(simEnv.Data) > 3 {
		t.Fatalf("expected 1..3 similar suggestions, got %+v", simEnv.Data)
	}

	unrelatedResp := doJSONRequest(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/posts/similar?q=billing+invoice", "", nil)
	var unrelatedEnv struct {
		Data []domain.SimilarPost `json:"data"`
	}
	_ = json.NewDecoder(unrelatedResp.Body).Decode(&unrelatedEnv)
	unrelatedResp.Body.Close()
	if unrelatedResp.StatusCode != http.StatusOK || len(unrelatedEnv.Data) != 0 {
		t.Fatalf("expected 0 similar suggestions for unrelated query, got status=%d items=%+v", unrelatedResp.StatusCode, unrelatedEnv.Data)
	}

	// 5. Cursor pagination on public posts list
	var collected []uuid.UUID
	cursor := ""
	for {
		u := srv.URL + "/api/v1/public/workspaces/acme/posts?sort=-votes&limit=2"
		if cursor != "" {
			u += "&cursor=" + cursor
		}
		listResp := doJSONRequest(t, http.MethodGet, u, voter1JWT, nil)
		if listResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on list public posts, got %d", listResp.StatusCode)
		}
		var listEnv struct {
			Data []domain.PostItem `json:"data"`
			Meta *handler.Meta     `json:"meta"`
		}
		_ = json.NewDecoder(listResp.Body).Decode(&listEnv)
		listResp.Body.Close()
		for _, item := range listEnv.Data {
			collected = append(collected, item.ID)
		}
		if listEnv.Meta == nil || !listEnv.Meta.HasNext {
			break
		}
		cursor = listEnv.Meta.NextCursor
	}
	if len(collected) != 4 {
		t.Fatalf("expected 4 posts across cursor pages, got %d", len(collected))
	}

	// 6. Comments: voter cannot post internal note (403); admin can (201) and it stays hidden on public detail
	forbidComment := doJSONRequest(t, http.MethodPost, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s/comments", srv.URL, wsID, postDark.ID), voter1JWT, map[string]any{
		"body":        "Trying internal",
		"is_internal": true,
	})
	forbidComment.Body.Close()
	if forbidComment.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for voter internal comment, got %d", forbidComment.StatusCode)
	}

	pubComment := doJSONRequest(t, http.MethodPost, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s/comments", srv.URL, wsID, postDark.ID), voter1JWT, map[string]any{
		"body": "Public comment from voter",
	})
	pubComment.Body.Close()
	if pubComment.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for public comment, got %d", pubComment.StatusCode)
	}

	intComment := doJSONRequest(t, http.MethodPost, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s/comments", srv.URL, wsID, postDark.ID), ownerJWT, map[string]any{
		"body":        "Admin-only internal note",
		"is_internal": true,
	})
	intComment.Body.Close()
	if intComment.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for admin internal comment, got %d", intComment.StatusCode)
	}

	// Public detail only sees 1 public comment; admin detail sees both
	pubCheck := doJSONRequest(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/posts/"+postDark.Slug, "", nil)
	var pubCheckEnv struct {
		Data domain.PostDetail `json:"data"`
	}
	_ = json.NewDecoder(pubCheck.Body).Decode(&pubCheckEnv)
	pubCheck.Body.Close()
	if len(pubCheckEnv.Data.Comments) != 1 || pubCheckEnv.Data.Post.CommentCount != 1 {
		t.Fatalf("expected 1 public comment on public detail, got %+v", pubCheckEnv.Data)
	}

	admCheck := doJSONRequest(t, http.MethodGet, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s", srv.URL, wsID, postDark.ID), ownerJWT, nil)
	var admCheckEnv struct {
		Data domain.PostDetail `json:"data"`
	}
	_ = json.NewDecoder(admCheck.Body).Decode(&admCheckEnv)
	admCheck.Body.Close()
	if admCheck.StatusCode != http.StatusOK || len(admCheckEnv.Data.Comments) != 2 {
		t.Fatalf("expected 2 comments on admin detail, got status=%d count=%d", admCheck.StatusCode, len(admCheckEnv.Data.Comments))
	}

	// 7. Admin PATCH post: non-admin 403, invalid github_url 422, valid status=planned + github_url 200
	nonAdminPatch := doJSONRequest(t, http.MethodPatch, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s", srv.URL, wsID, postDark.ID), voter1JWT, map[string]any{
		"status": "planned",
	})
	nonAdminPatch.Body.Close()
	if nonAdminPatch.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin PATCH, got %d", nonAdminPatch.StatusCode)
	}

	badGHPatch := doJSONRequest(t, http.MethodPatch, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s", srv.URL, wsID, postDark.ID), ownerJWT, map[string]any{
		"github_url": "https://evil.com/phishing",
	})
	badGHPatch.Body.Close()
	if badGHPatch.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid github_url, got %d", badGHPatch.StatusCode)
	}

	okPatch := doJSONRequest(t, http.MethodPatch, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s", srv.URL, wsID, postDark.ID), ownerJWT, map[string]any{
		"status":     "planned",
		"github_url": "https://github.com/roadko/roadko-backend/issues/12",
	})
	okPatch.Body.Close()
	if okPatch.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on admin PATCH, got %d", okPatch.StatusCode)
	}

	// Verify hide removes post from public view
	hideResp := doJSONRequest(t, http.MethodPatch, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s", srv.URL, wsID, postCrash.ID), ownerJWT, map[string]any{
		"is_hidden": true,
	})
	hideResp.Body.Close()
	if hideResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on hide post, got %d", hideResp.StatusCode)
	}
	hiddenPub := doJSONRequest(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/posts/"+postCrash.Slug, "", nil)
	hiddenPub.Body.Close()
	if hiddenPub.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for hidden post on public endpoint, got %d", hiddenPub.StatusCode)
	}

	// Admin ListPosts: non-admin 403, admin sees hidden post with include_hidden=true (default) and excludes it when false
	nonAdminList := doJSONRequest(t, http.MethodGet, fmt.Sprintf("%s/api/v1/workspaces/%s/posts", srv.URL, wsID), voter1JWT, nil)
	nonAdminList.Body.Close()
	if nonAdminList.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin ListAdmin, got %d", nonAdminList.StatusCode)
	}

	admListWithHidden := doJSONRequest(t, http.MethodGet, fmt.Sprintf("%s/api/v1/workspaces/%s/posts?include_hidden=true", srv.URL, wsID), ownerJWT, nil)
	if admListWithHidden.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on ListAdmin include_hidden=true, got %d", admListWithHidden.StatusCode)
	}
	if admListWithHidden.Header.Get("X-RateLimit-Limit") == "" {
		t.Fatal("expected X-RateLimit-Limit header on ListAdmin")
	}
	var admHiddenEnv struct {
		Data []domain.PostItem `json:"data"`
	}
	_ = json.NewDecoder(admListWithHidden.Body).Decode(&admHiddenEnv)
	admListWithHidden.Body.Close()
	foundHidden := false
	for _, p := range admHiddenEnv.Data {
		if p.ID == postCrash.ID && p.IsHidden {
			foundHidden = true
		}
	}
	if !foundHidden || len(admHiddenEnv.Data) != 4 {
		t.Fatalf("expected 4 posts including hidden postCrash, got len=%d foundHidden=%v", len(admHiddenEnv.Data), foundHidden)
	}

	admListNoHidden := doJSONRequest(t, http.MethodGet, fmt.Sprintf("%s/api/v1/workspaces/%s/posts?include_hidden=false", srv.URL, wsID), ownerJWT, nil)
	var admNoHiddenEnv struct {
		Data []domain.PostItem `json:"data"`
	}
	_ = json.NewDecoder(admListNoHidden.Body).Decode(&admNoHiddenEnv)
	admListNoHidden.Body.Close()
	if admListNoHidden.StatusCode != http.StatusOK || len(admNoHiddenEnv.Data) != 3 {
		t.Fatalf("expected 3 posts when include_hidden=false, got status=%d len=%d", admListNoHidden.StatusCode, len(admNoHiddenEnv.Data))
	}

	// 8. Admin Merge: merge postDarkDup (voter2) into postDark (voter1) -> combined 2 unique votes
	mergeResp := doJSONRequest(t, http.MethodPost, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s/merge", srv.URL, wsID, postDarkDup.ID), ownerJWT, map[string]any{
		"target_post_id": postDark.ID.String(),
	})
	if mergeResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on merge, got %d", mergeResp.StatusCode)
	}
	var mergeEnv struct {
		Data domain.MergePostResult `json:"data"`
	}
	_ = json.NewDecoder(mergeResp.Body).Decode(&mergeEnv)
	mergeResp.Body.Close()
	if mergeEnv.Data.TargetPost.VoteCount != 2 || mergeEnv.Data.TransferredVotes != 1 {
		t.Fatalf("unexpected merge result: %+v", mergeEnv.Data)
	}

	// Voting on merged post returns 409 Conflict
	voteMerged := doJSONRequest(t, http.MethodPut, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s/vote", srv.URL, wsID, postDarkDup.ID), ownerJWT, nil)
	voteMerged.Body.Close()
	if voteMerged.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 when voting on merged post, got %d", voteMerged.StatusCode)
	}

	// Admin ListPosts with include_merged=true surfaces the merged post with merged_into_id populated
	admListMerged := doJSONRequest(t, http.MethodGet, fmt.Sprintf("%s/api/v1/workspaces/%s/posts?include_hidden=true&include_merged=true", srv.URL, wsID), ownerJWT, nil)
	var admMergedEnv struct {
		Data []domain.PostItem `json:"data"`
	}
	_ = json.NewDecoder(admListMerged.Body).Decode(&admMergedEnv)
	admListMerged.Body.Close()
	foundMerged := false
	for _, p := range admMergedEnv.Data {
		if p.ID == postDarkDup.ID && p.MergedIntoID != nil && *p.MergedIntoID == postDark.ID {
			foundMerged = true
		}
	}
	if admListMerged.StatusCode != http.StatusOK || !foundMerged {
		t.Fatalf("expected merged postDarkDup in include_merged=true response, got status=%d found=%v", admListMerged.StatusCode, foundMerged)
	}

	// 9. Admin Delete spam post
	delNonAdmin := doJSONRequest(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s", srv.URL, wsID, postCSV.ID), voter1JWT, nil)
	delNonAdmin.Body.Close()
	if delNonAdmin.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin delete, got %d", delNonAdmin.StatusCode)
	}

	delAdmin := doJSONRequest(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s", srv.URL, wsID, postCSV.ID), ownerJWT, nil)
	delAdmin.Body.Close()
	if delAdmin.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for admin delete, got %d", delAdmin.StatusCode)
	}
}
