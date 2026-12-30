package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/roadko/roadko-backend/internal/mailer"
	"github.com/roadko/roadko-backend/internal/migrate"
	pgrepo "github.com/roadko/roadko-backend/internal/repository/postgres"
	"github.com/roadko/roadko-backend/internal/service"
	"github.com/roadko/roadko-backend/migrations"
)

type captureMailer struct {
	mu   sync.Mutex
	sent []mailer.MagicLinkEmail
}

func (m *captureMailer) SendMagicLink(_ context.Context, msg mailer.MagicLinkEmail) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

func (m *captureMailer) SendPostStatusUpdate(_ context.Context, _ mailer.PostStatusEmail) error {
	return nil
}

func (m *captureMailer) lastToken(t *testing.T) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sent) == 0 {
		t.Fatal("expected at least one magic link email to be sent")
	}
	u, err := url.Parse(m.sent[len(m.sent)-1].LoginURL)
	if err != nil {
		t.Fatalf("parse login url: %v", err)
	}
	tok := u.Query().Get("token")
	if tok == "" {
		t.Fatalf("expected non-empty token in login url %q", m.sent[len(m.sent)-1].LoginURL)
	}
	return tok
}

type testGoogleVerifier struct {
	identities map[string]auth.GoogleIdentity
}

func (v testGoogleVerifier) VerifyIDToken(_ context.Context, idToken string) (auth.GoogleIdentity, error) {
	id, ok := v.identities[idToken]
	if !ok {
		return auth.GoogleIdentity{}, domain.ErrInvalidToken
	}
	return id, nil
}

func doJSONRequest(t *testing.T, method, endpoint, bearer string, payload any) *http.Response {
	t.Helper()
	var body *bytes.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		body = bytes.NewReader(raw)
	} else {
		body = bytes.NewReader(nil)
	}

	req, err := http.NewRequest(method, endpoint, body)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, endpoint, err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request %s %s: %v", method, endpoint, err)
	}
	return resp
}

func TestAuthWorkspacesBoards_IntegrationPostgres16(t *testing.T) {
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
		t.Fatalf("run migrations: %v", err)
	}

	tokenManager, err := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", 7*24*time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	mailSpy := &captureMailer{}
	googleStub := testGoogleVerifier{
		identities: map[string]auth.GoogleIdentity{
			"google-valid-token": {
				Sub:           "google-sub-second-user",
				Email:         "outsider@beta.io",
				EmailVerified: true,
				Name:          "Beta User",
				AvatarURL:     "https://img.test/beta.png",
			},
		},
	}

	userRepo := pgrepo.NewUserRepo(db.Pool())
	magicRepo := pgrepo.NewMagicLinkRepo(db.Pool())
	wsRepo := pgrepo.NewWorkspaceRepo(db.Pool())
	boardRepo := pgrepo.NewBoardRepo(db.Pool())

	authSvc := service.NewAuthService(service.AuthServiceDeps{
		Users:          userRepo,
		MagicLinks:     magicRepo,
		Workspaces:     wsRepo,
		Tokens:         tokenManager,
		GoogleVerifier: googleStub,
		Mailer:         mailSpy,
		AppBaseURL:     "http://localhost:3000",
		MagicLinkTTL:   15 * time.Minute,
	})
	wsSvc := service.NewWorkspaceService(wsRepo, boardRepo)

	router := handler.NewRouter(handler.RouterDeps{
		Logger:             discardLogger(),
		DB:                 db,
		CORSAllowedOrigins: []string{"http://localhost:3000"},
		Tokens:             tokenManager,
		AuthService:        authSvc,
		WorkspaceService:   wsSvc,
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	// 1. Magic Link request & rate limit (5/min/IP)
	badResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/auth/magic-link", "", map[string]any{"email": "bad-email"})
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for bad email, got %d", badResp.StatusCode)
	}

	// That bad request consumed 1 of 5 IP slots; send 4 valid requests -> all 202
	for i := range 4 {
		resp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/auth/magic-link", "", map[string]any{
			"email":       "founder@acme.com",
			"redirect_to": "/dashboard",
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("magic link #%d: expected 202, got %d", i+1, resp.StatusCode)
		}
		if resp.Header.Get("X-RateLimit-Limit") != "5" {
			t.Fatalf("expected X-RateLimit-Limit=5, got %q", resp.Header.Get("X-RateLimit-Limit"))
		}
	}

	// 6th request from same IP must hit 429 Too Many Requests
	rateLimitedResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/auth/magic-link", "", map[string]any{
		"email": "founder@acme.com",
	})
	rateLimitedResp.Body.Close()
	if rateLimitedResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 6th magic-link request, got %d", rateLimitedResp.StatusCode)
	}
	if rateLimitedResp.Header.Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429")
	}

	// 2. Verify magic link once -> 200 OK; replay -> 401
	rawToken := mailSpy.lastToken(t)
	verifyResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/auth/verify", "", map[string]any{"token": rawToken})
	if verifyResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on verify, got %d", verifyResp.StatusCode)
	}
	var verifyEnvelope struct {
		Data service.AuthResult `json:"data"`
	}
	if err := json.NewDecoder(verifyResp.Body).Decode(&verifyEnvelope); err != nil {
		t.Fatalf("decode verify response: %v", err)
	}
	verifyResp.Body.Close()
	ownerToken := verifyEnvelope.Data.AccessToken
	if ownerToken == "" || verifyEnvelope.Data.RedirectTo != "/dashboard" {
		t.Fatalf("unexpected verify payload: %+v", verifyEnvelope.Data)
	}

	replayResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/auth/verify", "", map[string]any{"token": rawToken})
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed magic link token, got %d", replayResp.StatusCode)
	}

	// 3. Google OAuth login for second user
	badGoogle := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/auth/google", "", map[string]any{"id_token": "bogus"})
	badGoogle.Body.Close()
	if badGoogle.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid google token, got %d", badGoogle.StatusCode)
	}

	googleResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/auth/google", "", map[string]any{"id_token": "google-valid-token"})
	if googleResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on google auth, got %d", googleResp.StatusCode)
	}
	var googleEnvelope struct {
		Data service.AuthResult `json:"data"`
	}
	if err := json.NewDecoder(googleResp.Body).Decode(&googleEnvelope); err != nil {
		t.Fatalf("decode google response: %v", err)
	}
	googleResp.Body.Close()
	outsiderToken := googleEnvelope.Data.AccessToken

	// 4. GET /api/v1/me requires auth
	unauthMe := doJSONRequest(t, http.MethodGet, srv.URL+"/api/v1/me", "", nil)
	unauthMe.Body.Close()
	if unauthMe.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /me, got %d", unauthMe.StatusCode)
	}

	// 5. Create workspace: reserved slug 422, valid 201 + 2 default boards, duplicate slug 409
	reservedResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/workspaces", ownerToken, map[string]any{
		"name": "Admin Workspace",
		"slug": "admin",
	})
	reservedResp.Body.Close()
	if reservedResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for reserved slug, got %d", reservedResp.StatusCode)
	}

	createWSResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/workspaces", ownerToken, map[string]any{
		"name":           "Acme SaaS",
		"slug":           "acme",
		"locale_default": "id",
	})
	if createWSResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on workspace create, got %d", createWSResp.StatusCode)
	}
	var wsEnvelope struct {
		Data service.WorkspaceDetailResult `json:"data"`
	}
	if err := json.NewDecoder(createWSResp.Body).Decode(&wsEnvelope); err != nil {
		t.Fatalf("decode create workspace: %v", err)
	}
	createWSResp.Body.Close()
	wsID := wsEnvelope.Data.Workspace.ID.String()
	if len(wsEnvelope.Data.Boards) != 2 || createWSResp.Header.Get("Location") == "" {
		t.Fatalf("expected 2 default boards and Location header, got %+v", wsEnvelope.Data)
	}

	// Duplicate slug from another user -> 409 Conflict
	dupSlugResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/workspaces", outsiderToken, map[string]any{
		"name": "Acme Copycat",
		"slug": "ACME",
	})
	dupSlugResp.Body.Close()
	if dupSlugResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate slug, got %d", dupSlugResp.StatusCode)
	}

	// GET /api/v1/me now lists the created workspace
	meResp := doJSONRequest(t, http.MethodGet, srv.URL+"/api/v1/me", ownerToken, nil)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /me, got %d", meResp.StatusCode)
	}
	var meEnvelope struct {
		Data service.MeResult `json:"data"`
	}
	if err := json.NewDecoder(meResp.Body).Decode(&meEnvelope); err != nil {
		t.Fatalf("decode /me: %v", err)
	}
	meResp.Body.Close()
	if len(meEnvelope.Data.Workspaces) != 1 || meEnvelope.Data.Workspaces[0].Workspace.Slug != "acme" {
		t.Fatalf("unexpected /me workspaces: %+v", meEnvelope.Data.Workspaces)
	}

	// 6. Multi-tenant isolation & Free plan board limit (max 2)
	outsiderGet := doJSONRequest(t, http.MethodGet, srv.URL+"/api/v1/workspaces/"+wsID, outsiderToken, nil)
	outsiderGet.Body.Close()
	if outsiderGet.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for outsider accessing workspace, got %d", outsiderGet.StatusCode)
	}

	thirdBoardResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+wsID+"/boards", ownerToken, map[string]any{
		"name": "Integrations",
	})
	var limitErr handler.ErrorEnvelope
	_ = json.NewDecoder(thirdBoardResp.Body).Decode(&limitErr)
	thirdBoardResp.Body.Close()
	if thirdBoardResp.StatusCode != http.StatusForbidden || limitErr.Error.Code != "plan_limit_exceeded" {
		t.Fatalf("expected 403 plan_limit_exceeded for 3rd free board, got %d %+v", thirdBoardResp.StatusCode, limitErr)
	}

	// Delete 1 default board -> create private board succeeds -> public endpoint only returns 1 public board
	delBoardID := wsEnvelope.Data.Boards[1].ID.String()
	delResp := doJSONRequest(t, http.MethodDelete, srv.URL+"/api/v1/workspaces/"+wsID+"/boards/"+delBoardID, ownerToken, nil)
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 on board delete, got %d", delResp.StatusCode)
	}

	isPrivate := false
	newBoardResp := doJSONRequest(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+wsID+"/boards", ownerToken, map[string]any{
		"name":      "Internal Roadmap",
		"is_public": isPrivate,
	})
	if newBoardResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on new board after delete, got %d", newBoardResp.StatusCode)
	}
	newBoardResp.Body.Close()

	pubBoardsResp := doJSONRequest(t, http.MethodGet, srv.URL+"/api/v1/public/workspaces/acme/boards", "", nil)
	if pubBoardsResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on public boards, got %d", pubBoardsResp.StatusCode)
	}
	var pubBoardsEnvelope struct {
		Data []domain.Board `json:"data"`
	}
	if err := json.NewDecoder(pubBoardsResp.Body).Decode(&pubBoardsEnvelope); err != nil {
		t.Fatalf("decode public boards: %v", err)
	}
	pubBoardsResp.Body.Close()
	if len(pubBoardsEnvelope.Data) != 1 || pubBoardsEnvelope.Data[0].Slug != "feature-requests" {
		t.Fatalf("expected only 1 public board, got %+v", pubBoardsEnvelope.Data)
	}
}
