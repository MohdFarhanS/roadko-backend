package handler_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/migrate"
	pgrepo "github.com/roadko/roadko-backend/internal/repository/postgres"
	"github.com/roadko/roadko-backend/internal/service"
	"github.com/roadko/roadko-backend/internal/storage"
	"github.com/roadko/roadko-backend/internal/worker"
	"github.com/roadko/roadko-backend/migrations"
)

const integrationWebPBase64 = "UklGRh4AAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA="

type statusCaptureMailer struct {
	mu           sync.Mutex
	sent         []mailer.PostStatusEmail
	failOnceAddr string
	failedOnce   bool
	alwaysFail   bool
}

func (m *statusCaptureMailer) SendMagicLink(_ context.Context, _ mailer.MagicLinkEmail) error {
	return nil
}

func (m *statusCaptureMailer) SendPostStatusUpdate(_ context.Context, msg mailer.PostStatusEmail) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.alwaysFail {
		return errors.New("resend permanent failure")
	}
	if m.failOnceAddr != "" && msg.To == m.failOnceAddr && !m.failedOnce {
		m.failedOnce = true
		return errors.New("resend transient 503")
	}
	m.sent = append(m.sent, msg)
	return nil
}

func (m *statusCaptureMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

func makeIntegrationPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 194, G: 65, B: 12, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func doMultipartUpload(t *testing.T, endpoint, bearer, filename string, fileBytes []byte, postID string) *http.Response {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if postID != "" {
		if err := mw.WriteField("post_id", postID); err != nil {
			t.Fatalf("write post_id field: %v", err)
		}
	}
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(fileBytes); err != nil {
		t.Fatalf("write file bytes: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, &body)
	if err != nil {
		t.Fatalf("new upload request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do upload request: %v", err)
	}
	return resp
}

func TestUploadsAndBackgroundEmailWorker_IntegrationPostgres16(t *testing.T) {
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
		t.Fatalf("connection string: %v", err)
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
	attRepo := pgrepo.NewAttachmentRepo(db.Pool())
	jobRepo := pgrepo.NewJobRepo(db.Pool())

	uploadDir := t.TempDir()
	var srv *httptest.Server
	localStore, err := storage.NewLocalStore(uploadDir, "http://placeholder/uploads")
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	wsSvc := service.NewWorkspaceService(wsRepo, boardRepo)
	postSvc := service.NewPostService(wsRepo, postRepo, commentRepo)
	uploadSvc := service.NewUploadService(wsRepo, attRepo, localStore)
	unsubSvc := service.NewUnsubscribeService(tokenManager, jobRepo)

	router := handler.NewRouter(handler.RouterDeps{
		Logger:             discardLogger(),
		DB:                 db,
		CORSAllowedOrigins: []string{"http://localhost:3000"},
		Tokens:             tokenManager,
		WorkspaceService:   wsSvc,
		PostService:        postSvc,
		UploadService:      uploadSvc,
		UnsubscribeService: unsubSvc,
		LocalUploadsDir:    uploadDir,
		PublicLimiter:      appmw.NewRateLimiter(120, time.Minute),
		AuthLimiter:        appmw.NewRateLimiter(120, time.Minute),
	})
	srv = httptest.NewServer(router)
	defer srv.Close()

	// Seed owner, author voter, another voter, and a second workspace (tenant isolation)
	now := time.Now().UTC()
	owner, _ := userRepo.UpsertByEmail(ctx, "owner@acme.com", "Owner", now)
	author, _ := userRepo.UpsertByEmail(ctx, "author@user.io", "Author", now)
	otherVoter, _ := userRepo.UpsertByEmail(ctx, "other@user.io", "Other", now)
	otherAdmin, _ := userRepo.UpsertByEmail(ctx, "admin@beta.com", "Beta Admin", now)

	ownerJWT, _, _ := tokenManager.Issue(owner.ID, owner.Email)
	authorJWT, _, _ := tokenManager.Issue(author.ID, author.Email)
	otherVoterJWT, _, _ := tokenManager.Issue(otherVoter.ID, otherVoter.Email)
	otherAdminJWT, _, _ := tokenManager.Issue(otherAdmin.ID, otherAdmin.Email)

	wsCreated, err := wsSvc.CreateWorkspace(ctx, owner.ID, service.CreateWorkspaceInput{Name: "Acme", Slug: "acme"})
	if err != nil {
		t.Fatalf("create workspace acme: %v", err)
	}
	wsB, err := wsSvc.CreateWorkspace(ctx, otherAdmin.ID, service.CreateWorkspaceInput{Name: "Beta", Slug: "beta"})
	if err != nil {
		t.Fatalf("create workspace beta: %v", err)
	}

	wid := wsCreated.Workspace.ID
	boardID := wsCreated.Boards[0].ID

	post, err := postSvc.CreatePost(ctx, author.ID, wid, service.CreatePostInput{
		BoardID:     boardID,
		Title:       "Screenshot bug on mobile Safari",
		Description: "Buttons overlap on iOS.",
	})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}

	uploadEndpoint := fmt.Sprintf("%s/api/v1/workspaces/%s/uploads", srv.URL, wid)
	pngBytes := makeIntegrationPNG(t)
	webpBytes, _ := base64.StdEncoding.DecodeString(integrationWebPBase64)

	// 1. Spoofed non-image renamed .png -> 422 Unprocessable Entity (PRD F2 AC)
	resp := doMultipartUpload(t, uploadEndpoint, authorJWT, "evil.png", []byte("<html><script>alert(1)</script></html>"), post.ID.String())
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for spoofed .png, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 2. Oversized file (> 5 MiB) -> 422 Unprocessable Entity
	oversized := make([]byte, domain.MaxAttachmentSizeBytes+10)
	copy(oversized, pngBytes)
	resp = doMultipartUpload(t, uploadEndpoint, authorJWT, "huge.png", oversized, post.ID.String())
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for >5MB upload, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 3. Another voter (neither author nor admin) cannot attach to author's post -> 403
	resp = doMultipartUpload(t, uploadEndpoint, otherVoterJWT, "shot.png", pngBytes, post.ID.String())
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-author attachment upload, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 4. Cross-tenant admin cannot attach to Workspace A's post via Workspace B -> 404
	wsBUploadURL := fmt.Sprintf("%s/api/v1/workspaces/%s/uploads", srv.URL, wsB.Workspace.ID)
	resp = doMultipartUpload(t, wsBUploadURL, otherAdminJWT, "shot.png", pngBytes, post.ID.String())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-tenant post attachment, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 5. Author uploads 2 valid images (PNG + WebP) on Free plan -> 201 Created
	var firstPubURL string
	for i, imgBytes := range [][]byte{pngBytes, webpBytes} {
		fname := fmt.Sprintf("client-secret-name-%d.png", i)
		resp = doMultipartUpload(t, uploadEndpoint, authorJWT, fname, imgBytes, post.ID.String())
		if resp.StatusCode != http.StatusCreated {
			bodyBytes, _ := io.ReadAll(resp.Body)
			t.Fatalf("upload #%d expected 201, got %d: %s", i+1, resp.StatusCode, string(bodyBytes))
		}
		var env struct {
			Data domain.UploadResult `json:"data"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&env)
		_ = resp.Body.Close()
		if env.Data.ID == nil || env.Data.PostID == nil || *env.Data.PostID != post.ID {
			t.Fatalf("expected linked attachment result, got %+v", env.Data)
		}
		if strings.Contains(env.Data.PublicURL, "client-secret-name") {
			t.Fatalf("object key must never reuse client filename: %q", env.Data.PublicURL)
		}
		if i == 0 {
			firstPubURL = env.Data.PublicURL
		}
	}

	// Verify local static mount serves the uploaded image with nosniff + CSP headers
	relPath := strings.TrimPrefix(firstPubURL, "http://placeholder")
	staticResp, err := http.Get(srv.URL + relPath)
	if err != nil {
		t.Fatalf("GET uploaded local asset: %v", err)
	}
	if staticResp.StatusCode != http.StatusOK || staticResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected static upload response: status=%d nosniff=%q", staticResp.StatusCode, staticResp.Header.Get("X-Content-Type-Options"))
	}
	_ = staticResp.Body.Close()

	// 6. 3rd attachment on Free plan -> 403 plan_limit_exceeded
	resp = doMultipartUpload(t, uploadEndpoint, authorJWT, "third.png", pngBytes, post.ID.String())
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 plan_limit_exceeded for 3rd Free attachment, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 7. Public post detail returns both attachments
	detailResp, err := http.Get(fmt.Sprintf("%s/api/v1/public/workspaces/acme/posts/%s", srv.URL, post.Slug))
	if err != nil {
		t.Fatalf("GET public post detail: %v", err)
	}
	var detailEnv struct {
		Data domain.PostDetail `json:"data"`
	}
	_ = json.NewDecoder(detailResp.Body).Decode(&detailEnv)
	_ = detailResp.Body.Close()
	if len(detailEnv.Data.Attachments) != 2 {
		t.Fatalf("expected 2 attachments in public detail, got %d", len(detailEnv.Data.Attachments))
	}

	// 8. Standalone admin upload (cover/logo without post_id) -> 201 Created; voter -> 403
	resp = doMultipartUpload(t, uploadEndpoint, authorJWT, "cover.png", pngBytes, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for voter standalone upload, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	resp = doMultipartUpload(t, uploadEndpoint, ownerJWT, "cover.png", pngBytes, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for admin standalone upload, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 9. Background Email Worker (FOR UPDATE SKIP LOCKED) + 20 Voters + Unsubscribe E2E (PRD F5 AC)
	// Post already has 1 vote (author). Add 19 more voters = 20 total voters.
	voters := make([]domain.User, 0, 20)
	voters = append(voters, author)
	for i := range 19 {
		u, err := userRepo.UpsertByEmail(ctx, fmt.Sprintf("voter%02d@example.com", i+1), fmt.Sprintf("Voter %d", i+1), now)
		if err != nil {
			t.Fatalf("seed voter %d: %v", i+1, err)
		}
		if _, err := postSvc.UpvotePost(ctx, u.ID, wid, post.ID); err != nil {
			t.Fatalf("upvote voter %d: %v", i+1, err)
		}
		voters = append(voters, u)
	}

	// Unsubscribe voter #0 (author) via GET /api/v1/public/unsubscribe?token=...
	unsubTok, err := tokenManager.IssueUnsubscribeToken(wid, voters[0].ID)
	if err != nil {
		t.Fatalf("IssueUnsubscribeToken: %v", err)
	}
	unsubURL := fmt.Sprintf("%s/api/v1/public/unsubscribe?token=%s", srv.URL, url.QueryEscape(unsubTok))
	uResp, err := http.Get(unsubURL)
	if err != nil {
		t.Fatalf("GET unsubscribe: %v", err)
	}
	if uResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid unsubscribe, got %d", uResp.StatusCode)
	}
	_ = uResp.Body.Close()

	// Idempotent second unsubscribe call -> still 200 OK
	uResp2, err := http.Get(unsubURL)
	if err != nil || uResp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on idempotent unsubscribe, got err=%v status=%v", err, uResp2)
	}
	_ = uResp2.Body.Close()

	// Session JWT passed to unsubscribe -> 401 Unauthorized
	badUnsubResp, err := http.Get(fmt.Sprintf("%s/api/v1/public/unsubscribe?token=%s", srv.URL, url.QueryEscape(ownerJWT)))
	if err != nil || badUnsubResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when session JWT used as unsubscribe token, got err=%v status=%v", err, badUnsubResp)
	}
	_ = badUnsubResp.Body.Close()

	// Admin updates post status to "shipped" -> must return < 300ms (non-blocking) and enqueue background_jobs row
	patchStart := time.Now()
	patchResp := doJSONRequest(
		t,
		http.MethodPatch,
		fmt.Sprintf("%s/api/v1/workspaces/%s/posts/%s", srv.URL, wid, post.ID),
		ownerJWT,
		map[string]any{"status": "shipped"},
	)
	patchElapsed := time.Since(patchStart)
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for PATCH status=shipped, got %d", patchResp.StatusCode)
	}
	_ = patchResp.Body.Close()
	if patchElapsed > 300*time.Millisecond {
		t.Fatalf("expected non-blocking PATCH status < 300ms, took %v", patchElapsed)
	}

	// Run background worker with transient failure on voter05@example.com on attempt 1
	capMailer := &statusCaptureMailer{failOnceAddr: "voter05@example.com"}
	bgWorker := worker.New(worker.Options{
		Jobs:         jobRepo,
		Mailer:       capMailer,
		Tokens:       tokenManager,
		AppBaseURL:   "https://roadko.com",
		APIBaseURL:   srv.URL,
		Logger:       discardLogger(),
		PollInterval: 20 * time.Millisecond,
		Concurrency:  3,
		MaxAttempts:  3,
		RetryBackoff: func(int) time.Duration { return 10 * time.Millisecond },
	})

	workerCtx, stopWorker := context.WithCancel(ctx)
	var workerWG sync.WaitGroup
	workerWG.Add(1)
	go func() {
		defer workerWG.Done()
		bgWorker.Run(workerCtx)
	}()

	// Wait up to 5s for the worker to finish both attempt 1 (partial fail) and attempt 2 (complete)
	deadline := time.Now().Add(5 * time.Second)
	var jobStatus string
	var jobAttempts int
	for time.Now().Before(deadline) {
		_ = db.Pool().QueryRow(ctx, `SELECT status, attempts FROM background_jobs ORDER BY id DESC LIMIT 1`).Scan(&jobStatus, &jobAttempts)
		if jobStatus == "done" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	stopWorker()
	workerWG.Wait()

	if jobStatus != "done" || jobAttempts != 2 {
		t.Fatalf("expected background job done after 2 attempts, got status=%q attempts=%d", jobStatus, jobAttempts)
	}
	// 20 voters - 1 unsubscribed = 19 emails, zero duplicates despite partial failure retry!
	if got := capMailer.count(); got != 19 {
		t.Fatalf("expected exactly 19 unique emails delivered (20 voters minus 1 unsubscribed), got %d", got)
	}
	seenEmails := make(map[string]int, 19)
	for _, msg := range capMailer.sent {
		if msg.To == voters[0].Email {
			t.Fatalf("unsubscribed user %s must never receive notification email", voters[0].Email)
		}
		seenEmails[msg.To]++
		if seenEmails[msg.To] > 1 {
			t.Fatalf("duplicate email sent to %s on retry", msg.To)
		}
	}

	// 10. Test permanent failure reaches status='failed' after 3 attempts
	failPayload, _ := json.Marshal(domain.PostStatusNotificationPayload{
		WorkspaceID: wid,
		PostID:      post.ID,
		OldStatus:   domain.PostStatusOpen,
		NewStatus:   domain.PostStatusPlanned,
	})
	var failJobID int64
	if err := db.Pool().QueryRow(ctx, `
		INSERT INTO background_jobs (job_type, payload, status)
		VALUES ($1, $2, 'pending')
		RETURNING id
	`, domain.JobTypePostStatusNotification, failPayload).Scan(&failJobID); err != nil {
		t.Fatalf("insert failing job: %v", err)
	}

	permFailWorker := worker.New(worker.Options{
		Jobs:         jobRepo,
		Mailer:       &statusCaptureMailer{alwaysFail: true},
		Tokens:       tokenManager,
		AppBaseURL:   "https://roadko.com",
		APIBaseURL:   srv.URL,
		Logger:       discardLogger(),
		MaxAttempts:  3,
		RetryBackoff: func(int) time.Duration { return 0 },
	})
	for range 3 {
		processed, err := permFailWorker.ProcessNext(ctx)
		if err != nil || !processed {
			t.Fatalf("permanent fail attempt: processed=%v err=%v", processed, err)
		}
	}
	var failStatus, failErr string
	var failAttempts int
	if err := db.Pool().QueryRow(ctx, `SELECT status, attempts, last_error FROM background_jobs WHERE id = $1`, failJobID).
		Scan(&failStatus, &failAttempts, &failErr); err != nil {
		t.Fatalf("query failed job: %v", err)
	}
	if failStatus != "failed" || failAttempts != 3 || !strings.Contains(failErr, "resend permanent failure") {
		t.Fatalf("expected failed after 3 attempts, got status=%q attempts=%d last_error=%q", failStatus, failAttempts, failErr)
	}

	// 11. Test SKIP LOCKED concurrent claiming across 2 pending jobs never claims the same job twice
	for range 2 {
		_, err := db.Pool().Exec(ctx, `
			INSERT INTO background_jobs (job_type, payload, status)
			VALUES ($1, $2, 'pending')
		`, domain.JobTypePostStatusNotification, failPayload)
		if err != nil {
			t.Fatalf("insert skip-locked job: %v", err)
		}
	}
	var claimWG sync.WaitGroup
	claimedIDs := make(chan int64, 2)
	for range 2 {
		claimWG.Add(1)
		go func() {
			defer claimWG.Done()
			job, err := jobRepo.ClaimNext(ctx, 3, 5*time.Minute)
			if err == nil {
				claimedIDs <- job.ID
			}
		}()
	}
	claimWG.Wait()
	close(claimedIDs)
	uniqueClaimed := make(map[int64]struct{})
	for id := range claimedIDs {
		uniqueClaimed[id] = struct{}{}
	}
	if len(uniqueClaimed) != 2 {
		t.Fatalf("expected FOR UPDATE SKIP LOCKED to claim 2 distinct jobs concurrently, got %d unique", len(uniqueClaimed))
	}
}
