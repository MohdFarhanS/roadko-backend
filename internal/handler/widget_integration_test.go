package handler_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

func TestPublicWidgetFeed_IntegrationPostgres16(t *testing.T) {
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

	tm, err := auth.NewTokenManager("step23-widget-integration-secret-at-least-32-bytes", 24*time.Hour)
	if err != nil {
		t.Fatalf("new token manager: %v", err)
	}

	userRepo := pgrepo.NewUserRepo(db.Pool())
	wsRepo := pgrepo.NewWorkspaceRepo(db.Pool())
	boardRepo := pgrepo.NewBoardRepo(db.Pool())
	clRepo := pgrepo.NewChangelogRepo(db.Pool())

	wsService := service.NewWorkspaceService(wsRepo, boardRepo)
	clService := service.NewChangelogService(wsRepo, clRepo).WithPrimaryDomain("roadko.com")

	router := handler.NewRouter(handler.RouterDeps{
		DB:                 db,
		CORSAllowedOrigins: []string{"https://roadko.com"},
		Tokens:             tm,
		WorkspaceService:   wsService,
		ChangelogService:   clService,
		PublicLimiter:      appmw.NewRateLimiter(120, time.Minute),
		AuthLimiter:        appmw.NewRateLimiter(120, time.Minute),
	})

	srv := httptest.NewServer(router)
	defer srv.Close()

	// Seed admin user and workspace with a custom brand_color while still on Free plan.
	adminUser, err := userRepo.UpsertByEmail(ctx, "founder@widget-acme.example", "Founder", time.Now().UTC())
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	adminJWT, _, err := tm.Issue(adminUser.ID, adminUser.Email)
	if err != nil {
		t.Fatalf("issue jwt: %v", err)
	}

	var wsResp struct {
		Data struct {
			Workspace domain.Workspace `json:"workspace"`
		} `json:"data"`
	}
	expectJSONStatus(t, http.MethodPost, srv.URL+"/api/v1/workspaces", adminJWT, map[string]any{
		"name":           "Widget Acme",
		"slug":           "widget-acme",
		"brand_color":    "#0F766E",
		"locale_default": "en",
	}, http.StatusCreated, &wsResp)
	wsID := wsResp.Data.Workspace.ID

	// Create 6 published changelogs + 1 draft + 1 future-scheduled entry.
	baseTime := time.Now().UTC().Add(-24 * time.Hour)
	for i := 1; i <= 6; i++ {
		pubAt := baseTime.Add(time.Duration(i) * time.Hour)
		expectJSONStatus(t, http.MethodPost, fmt.Sprintf("%s/api/v1/workspaces/%s/changelogs", srv.URL, wsID), adminJWT, map[string]any{
			"title":        fmt.Sprintf("Release v1.%d", i),
			"content_md":   fmt.Sprintf("Shipped feature **#%d** for customers.", i),
			"labels":       []string{"new"},
			"publish":      true,
			"published_at": pubAt,
		}, http.StatusCreated, nil)
	}
	expectJSONStatus(t, http.MethodPost, fmt.Sprintf("%s/api/v1/workspaces/%s/changelogs", srv.URL, wsID), adminJWT, map[string]any{
		"title":      "Unpublished Draft Release",
		"content_md": "Should never appear in widget",
		"labels":     []string{"fixed"},
		"publish":    false,
	}, http.StatusCreated, nil)
	futureAt := time.Now().UTC().Add(24 * time.Hour)
	expectJSONStatus(t, http.MethodPost, fmt.Sprintf("%s/api/v1/workspaces/%s/changelogs", srv.URL, wsID), adminJWT, map[string]any{
		"title":        "Scheduled Future Release",
		"content_md":   "Scheduled for tomorrow",
		"labels":       []string{"improved"},
		"publish":      true,
		"published_at": futureAt,
	}, http.StatusCreated, nil)

	// 1. Third-party CORS GET on Free plan returns 5 newest published changelogs, default accent, and show_powered_by=true.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/public/workspaces/widget-acme/widget", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Origin", "https://app.customer-site.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("expected ACAO=*, got %q", got)
	}
	if got := resp.Header.Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("expected empty Access-Control-Allow-Credentials, got %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got == "" {
		t.Fatalf("expected Cache-Control header on widget endpoint")
	}

	var freePayload struct {
		Data domain.WidgetPayload `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&freePayload); err != nil {
		t.Fatalf("decode free widget payload: %v", err)
	}
	if freePayload.Data.Workspace.AccentColor != domain.DefaultBrandColor {
		t.Fatalf("expected Free plan forced accent %s, got %s", domain.DefaultBrandColor, freePayload.Data.Workspace.AccentColor)
	}
	if freePayload.Data.Workspace.CustomAccentAllowed || !freePayload.Data.Workspace.ShowPoweredBy {
		t.Fatalf("expected Free plan paywall flags, got %+v", freePayload.Data.Workspace)
	}
	if freePayload.Data.Workspace.PortalURL != "https://widget-acme.roadko.com" {
		t.Fatalf("expected subdomain portal URL, got %s", freePayload.Data.Workspace.PortalURL)
	}
	if len(freePayload.Data.Changelogs) != 5 {
		t.Fatalf("expected exactly 5 latest published changelogs, got %d", len(freePayload.Data.Changelogs))
	}
	if freePayload.Data.Changelogs[0].Title != "Release v1.6" || freePayload.Data.Changelogs[4].Title != "Release v1.2" {
		t.Fatalf("expected releases v1.6..v1.2 in descending order, got first=%q last=%q",
			freePayload.Data.Changelogs[0].Title, freePayload.Data.Changelogs[4].Title)
	}

	// 2. Upgrade workspace to Pro with a verified custom domain -> unlocks custom brand_color, hides badge, switches portal_url.
	if _, err := db.Pool().Exec(ctx,
		`UPDATE workspaces SET plan = 'pro', custom_domain = 'feedback.widget-acme.example', custom_domain_verified = TRUE WHERE id = $1`,
		wsID,
	); err != nil {
		t.Fatalf("upgrade workspace to pro: %v", err)
	}

	var proPayload struct {
		Data domain.WidgetPayload `json:"data"`
	}
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/widget-acme/widget", "", nil, http.StatusOK, &proPayload)
	if proPayload.Data.Workspace.AccentColor != "#0F766E" {
		t.Fatalf("expected Pro custom accent #0F766E, got %s", proPayload.Data.Workspace.AccentColor)
	}
	if !proPayload.Data.Workspace.CustomAccentAllowed || proPayload.Data.Workspace.ShowPoweredBy {
		t.Fatalf("expected Pro widget branding flags, got %+v", proPayload.Data.Workspace)
	}
	if proPayload.Data.Workspace.PortalURL != "https://feedback.widget-acme.example" {
		t.Fatalf("expected verified custom domain portal URL, got %s", proPayload.Data.Workspace.PortalURL)
	}

	// 3. Unknown workspace returns 404.
	expectJSONStatus(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/does-not-exist/widget", "", nil, http.StatusNotFound, nil)
}
