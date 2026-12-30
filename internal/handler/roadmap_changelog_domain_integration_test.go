package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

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

type integrationDNSResolver struct {
	mu      sync.RWMutex
	records map[string]string
}

func newIntegrationDNSResolver() *integrationDNSResolver {
	return &integrationDNSResolver{records: make(map[string]string)}
}

func (r *integrationDNSResolver) Set(host, target string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if target == "" {
		delete(r.records, host)
		return
	}
	r.records[host] = target
}

func (r *integrationDNSResolver) LookupCNAME(_ context.Context, host string) (string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	target, ok := r.records[host]
	if !ok {
		return "", errors.New("dns: no such host")
	}
	return target, nil
}

func expectJSONStatus(t *testing.T, method, endpoint, bearer string, payload any, wantStatus int, dst any) {
	t.Helper()
	resp := doJSONRequest(t, method, endpoint, bearer, payload)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: expected status %d, got %d", method, endpoint, wantStatus, resp.StatusCode)
	}
	if dst != nil {
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			t.Fatalf("%s %s: decode body: %v", method, endpoint, err)
		}
	}
}

func TestRoadmapChangelogAndCustomDomain_IntegrationPostgres16(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pgContainer, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("roadko_test"),
		postgres.WithUsername("roadko"),
		postgres.WithPassword("roadko_test_pw"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("failed to start postgres 16 container: %v", err)
	}
	defer func() {
		_ = testcontainers.TerminateContainer(pgContainer)
	}()

	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}

	db, err := pgrepo.New(ctx, connStr, 10, 2)
	if err != nil {
		t.Fatalf("connect pgxpool: %v", err)
	}
	defer db.Close()

	runner, err := migrate.NewRunner(db.Pool(), migrations.Files)
	if err != nil {
		t.Fatalf("new migration runner: %v", err)
	}
	if _, err := runner.Up(ctx); err != nil {
		t.Fatalf("migrate up: %v", err)
	}

	tm, err := auth.NewTokenManager("step21-integration-secret-at-least-32-bytes", 24*time.Hour)
	if err != nil {
		t.Fatalf("new token manager: %v", err)
	}

	userRepo := pgrepo.NewUserRepo(db.Pool())
	magicRepo := pgrepo.NewMagicLinkRepo(db.Pool())
	wsRepo := pgrepo.NewWorkspaceRepo(db.Pool())
	boardRepo := pgrepo.NewBoardRepo(db.Pool())
	postRepo := pgrepo.NewPostRepo(db.Pool())
	commentRepo := pgrepo.NewCommentRepo(db.Pool())
	changelogRepo := pgrepo.NewChangelogRepo(db.Pool())

	dnsMock := newIntegrationDNSResolver()
	mailDriver := &captureMailer{}

	authSvc := service.NewAuthService(service.AuthServiceDeps{
		Users:        userRepo,
		MagicLinks:   magicRepo,
		Workspaces:   wsRepo,
		Tokens:       tm,
		Mailer:       mailDriver,
		AppBaseURL:   "http://localhost:3000",
		MagicLinkTTL: 15 * time.Minute,
	})
	wsSvc := service.NewWorkspaceService(wsRepo, boardRepo)
	domainSvc := service.NewDomainService(wsRepo, dnsMock, "roadko.com", "cname.roadko.com")
	postSvc := service.NewPostService(wsRepo, postRepo, commentRepo)
	changelogSvc := service.NewChangelogService(wsRepo, changelogRepo)

	router := handler.NewRouter(handler.RouterDeps{
		DB:                 db,
		CORSAllowedOrigins: []string{"http://localhost:3000"},
		Tokens:             tm,
		AuthService:        authSvc,
		WorkspaceService:   wsSvc,
		DomainService:      domainSvc,
		PostService:        postSvc,
		ChangelogService:   changelogSvc,
		MagicLinkLimiter:   appmw.NewRateLimiter(100, time.Minute),
		PublicLimiter:      appmw.NewRateLimiter(300, time.Minute),
		AuthLimiter:        appmw.NewRateLimiter(300, time.Minute),
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	signIn := func(email string) string {
		t.Helper()
		expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/auth/magic-link", "", map[string]any{"email": email}, http.StatusAccepted, nil)
		var env struct {
			Data struct {
				AccessToken string `json:"access_token"`
			} `json:"data"`
		}
		expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/auth/verify", "", map[string]any{"token": mailDriver.lastToken(t)}, http.StatusOK, &env)
		return env.Data.AccessToken
	}

	adminToken := signIn("founder@acme.com")
	voterToken := signIn("voter@acme.com")
	otherOwnerToken := signIn("founder@rival.com")

	// Create Acme workspace (default Free, locale "en")
	var acmeWS struct {
		Data struct {
			Workspace domain.Workspace `json:"workspace"`
			Boards    []domain.Board   `json:"boards"`
		} `json:"data"`
	}
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces", adminToken, map[string]any{
		"name":           "Acme Product",
		"slug":           "acme",
		"brand_color":    "#C2410C",
		"locale_default": "en",
	}, http.StatusCreated, &acmeWS)
	acmeID := acmeWS.Data.Workspace.ID.String()
	featBoardID := acmeWS.Data.Boards[0].ID.String()
	bugBoardID := acmeWS.Data.Boards[1].ID.String()

	// Create Rival workspace (for cross-tenant isolation & domain conflict checks)
	var rivalWS struct {
		Data struct {
			Workspace domain.Workspace `json:"workspace"`
			Boards    []domain.Board   `json:"boards"`
		} `json:"data"`
	}
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces", otherOwnerToken, map[string]any{
		"name": "Rival App",
		"slug": "rival",
	}, http.StatusCreated, &rivalWS)
	rivalID := rivalWS.Data.Workspace.ID.String()

	// Create a post in Rival workspace for cross-tenant changelog_posts test
	var rivalPost struct {
		Data domain.PostItem `json:"data"`
	}
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+rivalID+"/posts", otherOwnerToken, map[string]any{
		"board_id":    rivalWS.Data.Boards[0].ID.String(),
		"title":       "Rival Secret Feature",
		"description": "Belongs to rival tenant",
	}, http.StatusCreated, &rivalPost)

	// =========================================================================
	// 1. PUBLIC ROADMAP (3 columns: planned, in_progress, shipped)
	// =========================================================================
	createAcmePost := func(bearer, boardID, title string) domain.PostItem {
		t.Helper()
		var env struct {
			Data domain.PostItem `json:"data"`
		}
		expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+acmeID+"/posts", bearer, map[string]any{
			"board_id":    boardID,
			"title":       title,
			"description": "Details for " + title,
		}, http.StatusCreated, &env)
		return env.Data
	}

	_ = createAcmePost(voterToken, featBoardID, "Open Idea Not On Roadmap")
	plannedPost := createAcmePost(voterToken, featBoardID, "Dark Mode Support")
	inProgPost := createAcmePost(adminToken, featBoardID, "Keyboard Shortcuts")
	shippedPost := createAcmePost(voterToken, bugBoardID, "Fix Mobile Menu Scroll")
	hiddenShipped := createAcmePost(adminToken, featBoardID, "Hidden Shipped Feature")

	setPostStatus := func(postID, status string, isHidden bool) {
		t.Helper()
		expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+acmeID+"/posts/"+postID, adminToken, map[string]any{
			"status":    status,
			"is_hidden": isHidden,
		}, http.StatusOK, nil)
	}

	setPostStatus(plannedPost.ID.String(), "planned", false)
	setPostStatus(inProgPost.ID.String(), "in_progress", false)
	setPostStatus(shippedPost.ID.String(), "shipped", false)
	setPostStatus(hiddenShipped.ID.String(), "shipped", true)

	// Query public roadmap as authenticated voter -> verifies viewer_voted + 3 columns + hidden exclusion
	var rmEnv struct {
		Data domain.PublicRoadmap `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/roadmap", voterToken, nil, http.StatusOK, &rmEnv)

	if len(rmEnv.Data.Planned) != 1 || rmEnv.Data.Planned[0].ID != plannedPost.ID || !rmEnv.Data.Planned[0].ViewerVoted {
		t.Fatalf("expected plannedPost with viewer_voted=true, got %+v", rmEnv.Data.Planned)
	}
	if len(rmEnv.Data.InProgress) != 1 || rmEnv.Data.InProgress[0].ID != inProgPost.ID || rmEnv.Data.InProgress[0].ViewerVoted {
		t.Fatalf("expected inProgPost with viewer_voted=false, got %+v", rmEnv.Data.InProgress)
	}
	if len(rmEnv.Data.Shipped) != 1 || rmEnv.Data.Shipped[0].ID != shippedPost.ID {
		t.Fatalf("expected only non-hidden shippedPost, got %+v", rmEnv.Data.Shipped)
	}

	// Filter roadmap by board slug ("bug-reports") -> only shippedPost remains
	var rmBoardEnv struct {
		Data domain.PublicRoadmap `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/roadmap?board=bug-reports", "", nil, http.StatusOK, &rmBoardEnv)
	if len(rmBoardEnv.Data.Planned) != 0 || len(rmBoardEnv.Data.InProgress) != 0 || len(rmBoardEnv.Data.Shipped) != 1 {
		t.Fatalf("expected board-filtered roadmap with 1 shipped item, got %+v", rmBoardEnv.Data)
	}

	// =========================================================================
	// 2. CHANGELOG CRUD, LINKED POSTS, COVER IMAGE & DRAFT FILTERING
	// =========================================================================
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+acmeID+"/changelogs", voterToken, map[string]any{
		"title":      "Unauthorized Release",
		"content_md": "Should fail",
	}, http.StatusForbidden, nil)

	// Cross-tenant post_ids linking must be rejected (Hard Invariant #1)
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+acmeID+"/changelogs", adminToken, map[string]any{
		"title":      "Cross Tenant Link Attempt",
		"content_md": "Trying to link rival post",
		"post_ids":   []string{rivalPost.Data.ID.String()},
		"publish":    true,
	}, http.StatusUnprocessableEntity, nil)

	// Create DRAFT changelog (publish: false) with cover_image_url & linked posts (including 1 hidden post)
	var draftEnv struct {
		Data domain.ChangelogItem `json:"data"`
	}
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+acmeID+"/changelogs", adminToken, map[string]any{
		"title":           "April 2026 Release",
		"content_md":      "## Highlights\n- Fixed mobile menu scroll\n- Improved dark mode tokens",
		"cover_image_url": "https://cdn.roadko.com/workspaces/acme/april-cover.png",
		"labels":          []string{"Fixed", "Improved"},
		"post_ids":        []string{shippedPost.ID.String(), hiddenShipped.ID.String()},
		"publish":         false,
	}, http.StatusCreated, &draftEnv)
	draftID := draftEnv.Data.ID.String()
	draftSlug := draftEnv.Data.Slug
	if draftEnv.Data.IsPublished || draftEnv.Data.PublishedAt != nil {
		t.Fatalf("expected draft changelog, got %+v", draftEnv.Data)
	}
	if len(draftEnv.Data.LinkedPosts) != 2 {
		t.Fatalf("admin view should see all 2 linked posts, got %d", len(draftEnv.Data.LinkedPosts))
	}

	// Draft MUST NOT appear in public list or public detail (PRD §F4 Acceptance Criteria)
	var pubListEnv struct {
		Data []domain.ChangelogItem `json:"data"`
		Meta handler.Meta           `json:"meta"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/changelogs?limit=5", "", nil, http.StatusOK, &pubListEnv)
	if len(pubListEnv.Data) != 0 {
		t.Fatalf("draft changelog must not appear publicly, got %d entries", len(pubListEnv.Data))
	}

	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/changelogs/"+draftSlug, "", nil, http.StatusNotFound, nil)

	// Admin list with ?status=draft shows the draft
	var adminListEnv struct {
		Data []domain.ChangelogItem `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/workspaces/"+acmeID+"/changelogs?status=draft", adminToken, nil, http.StatusOK, &adminListEnv)
	if len(adminListEnv.Data) != 1 || adminListEnv.Data[0].ID != draftEnv.Data.ID {
		t.Fatalf("expected 1 draft in admin list, got %+v", adminListEnv.Data)
	}

	// Publish draft via PATCH
	var publishedEnv struct {
		Data domain.ChangelogItem `json:"data"`
	}
	expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+acmeID+"/changelogs/"+draftID, adminToken, map[string]any{
		"publish": true,
	}, http.StatusOK, &publishedEnv)
	if !publishedEnv.Data.IsPublished || publishedEnv.Data.PublishedAt == nil {
		t.Fatalf("expected published changelog, got %+v", publishedEnv.Data)
	}

	// Create a second published changelog with identical title -> tests savepoint unique slug + pagination
	var secondEnv struct {
		Data domain.ChangelogItem `json:"data"`
	}
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+acmeID+"/changelogs", adminToken, map[string]any{
		"title":      "April 2026 Release",
		"content_md": "Second release note with same title.",
		"labels":     []string{"new"},
		"post_ids":   []string{plannedPost.ID.String()},
		"publish":    true,
	}, http.StatusCreated, &secondEnv)
	if secondEnv.Data.Slug == draftSlug {
		t.Fatalf("expected unique slug suffix for duplicate title, got identical %q", secondEnv.Data.Slug)
	}

	// Public list with limit=1 + cursor pagination
	var page1 struct {
		Data []domain.ChangelogItem `json:"data"`
		Meta handler.Meta           `json:"meta"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/changelogs?limit=1", "", nil, http.StatusOK, &page1)
	if len(page1.Data) != 1 || !page1.Meta.HasNext || page1.Meta.NextCursor == "" {
		t.Fatalf("expected 1 item with has_next=true, got len=%d meta=%+v", len(page1.Data), page1.Meta)
	}

	var page2 struct {
		Data []domain.ChangelogItem `json:"data"`
		Meta handler.Meta           `json:"meta"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/changelogs?limit=1&cursor="+url.QueryEscape(page1.Meta.NextCursor), "", nil, http.StatusOK, &page2)
	if len(page2.Data) != 1 || page2.Meta.HasNext || page2.Data[0].ID == page1.Data[0].ID {
		t.Fatalf("expected distinct second changelog on page 2 with has_next=false, got %+v", page2)
	}

	// Public detail by slug filters out hiddenShipped from linked_posts (only visible shippedPost shown)
	var pubDetailEnv struct {
		Data domain.ChangelogItem `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/changelogs/"+draftSlug, "", nil, http.StatusOK, &pubDetailEnv)
	if pubDetailEnv.Data.CoverImageURL != "https://cdn.roadko.com/workspaces/acme/april-cover.png" {
		t.Fatalf("unexpected cover_image_url: %q", pubDetailEnv.Data.CoverImageURL)
	}
	if len(pubDetailEnv.Data.LinkedPosts) != 1 || pubDetailEnv.Data.LinkedPosts[0].ID != shippedPost.ID {
		t.Fatalf("expected only non-hidden linked post in public detail, got %+v", pubDetailEnv.Data.LinkedPosts)
	}

	// Delete second changelog -> 204
	expectJSONStatus(t, http.MethodDelete, srv.URL+"/api/v1/workspaces/"+acmeID+"/changelogs/"+secondEnv.Data.ID.String(), adminToken, nil, http.StatusNoContent, nil)

	// =========================================================================
	// 3. HOST RESOLUTION, i18n LOCALE_DEFAULT & CUSTOM DOMAIN (Pro+ PAYWALL + CNAME)
	// =========================================================================
	var subInfo struct {
		Data domain.PublicWorkspaceInfo `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/resolve-host?host=acme.roadko.com", "", nil, http.StatusOK, &subInfo)
	if subInfo.Data.Slug != "acme" || !subInfo.Data.ShowPoweredBy || subInfo.Data.LocaleDefault != domain.LocaleEN || subInfo.Data.ResolvedBy != "subdomain" {
		t.Fatalf("unexpected subdomain resolve info: %+v", subInfo.Data)
	}

	// Update locale_default to "id" and confirm resolve-host reflects it immediately
	expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+acmeID, adminToken, map[string]any{
		"locale_default": "id",
	}, http.StatusOK, nil)

	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/resolve-host?host=acme.roadko.com", "", nil, http.StatusOK, &subInfo)
	if subInfo.Data.LocaleDefault != domain.LocaleID {
		t.Fatalf("expected locale_default=id in resolve-host, got %q", subInfo.Data.LocaleDefault)
	}

	// Free plan custom domain attempt MUST fail with 403 plan_limit_exceeded (PRD §F6 AC)
	var freeErr struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+acmeID+"/domain", adminToken, map[string]any{
		"custom_domain": "feedback.acme.com",
	}, http.StatusForbidden, &freeErr)
	if freeErr.Error.Code != "plan_limit_exceeded" {
		t.Fatalf("expected error code plan_limit_exceeded, got %q", freeErr.Error.Code)
	}

	// Upgrade Acme and Rival to Pro directly in DB to verify Pro+ custom domain flow
	if _, err := db.Pool().Exec(ctx, `UPDATE workspaces SET plan = 'pro' WHERE id IN ($1, $2)`, acmeID, rivalID); err != nil {
		t.Fatalf("upgrade workspaces to pro: %v", err)
	}

	// Pro workspace sets feedback.acme.com before DNS CNAME is ready -> 200 pending, unverified
	var domEnv struct {
		Data domain.CustomDomainResult `json:"data"`
	}
	expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+acmeID+"/domain", adminToken, map[string]any{
		"custom_domain": "feedback.acme.com",
	}, http.StatusOK, &domEnv)
	if domEnv.Data.Verified || domEnv.Data.VerificationStatus != "pending" || domEnv.Data.CNAMETarget != "cname.roadko.com" {
		t.Fatalf("expected pending custom domain result, got %+v", domEnv.Data)
	}

	// Unverified custom domain MUST NOT resolve via /resolve-host
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/resolve-host?host=feedback.acme.com", "", nil, http.StatusNotFound, nil)

	// Point DNS CNAME to cname.roadko.com and re-verify
	dnsMock.Set("feedback.acme.com", "cname.roadko.com.")
	expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+acmeID+"/domain", adminToken, map[string]any{
		"verify": true,
	}, http.StatusOK, &domEnv)
	if !domEnv.Data.Verified || domEnv.Data.VerificationStatus != "verified" || !domEnv.Data.Workspace.CustomDomainVerified {
		t.Fatalf("expected verified custom domain result, got %+v", domEnv.Data)
	}

	// Verified custom domain now resolves via /resolve-host with show_powered_by=false!
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/resolve-host?host=FEEDBACK.ACME.COM", "", nil, http.StatusOK, &subInfo)
	if subInfo.Data.Slug != "acme" || subInfo.Data.ShowPoweredBy || subInfo.Data.ResolvedBy != "custom_domain" || !subInfo.Data.CustomDomainVerified {
		t.Fatalf("unexpected verified custom domain info: %+v", subInfo.Data)
	}

	// Another Pro workspace trying to claim feedback.acme.com gets 409 domain_taken
	var conflictErr struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+rivalID+"/domain", otherOwnerToken, map[string]any{
		"custom_domain": "feedback.acme.com",
	}, http.StatusConflict, &conflictErr)
	if conflictErr.Error.Code != "domain_taken" {
		t.Fatalf("expected domain_taken code, got %q", conflictErr.Error.Code)
	}

	// Removing custom domain clears DB and stops host resolution
	var clearEnv struct {
		Data domain.CustomDomainResult `json:"data"`
	}
	expectJSONStatus(t, http.MethodPatch, srv.URL+"/api/v1/workspaces/"+acmeID+"/domain", adminToken, map[string]any{
		"custom_domain": "",
	}, http.StatusOK, &clearEnv)
	if clearEnv.Data.Verified || clearEnv.Data.VerificationStatus != "removed" || clearEnv.Data.Workspace.CustomDomain != nil {
		t.Fatalf("expected cleared custom domain, got %+v", clearEnv.Data)
	}

	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/resolve-host?host=feedback.acme.com", "", nil, http.StatusNotFound, nil)
}
