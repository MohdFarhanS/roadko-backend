package postgres_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/migrate"
	pgrepo "github.com/roadko/roadko-backend/internal/repository/postgres"
	"github.com/roadko/roadko-backend/migrations"
)

func setupMigratedPostgres(t *testing.T) *pgrepo.DB {
	t.Helper()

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
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(db.Close)

	runner, err := migrate.NewRunner(db.Pool(), migrations.Files)
	if err != nil {
		t.Fatalf("init migrator: %v", err)
	}
	if _, err := runner.Up(ctx); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	return db
}

func TestPostgresRepositories_AuthWorkspacesAndBoards(t *testing.T) {
	db := setupMigratedPostgres(t)
	ctx := context.Background()

	userRepo := pgrepo.NewUserRepo(db.Pool())
	magicRepo := pgrepo.NewMagicLinkRepo(db.Pool())
	wsRepo := pgrepo.NewWorkspaceRepo(db.Pool())
	boardRepo := pgrepo.NewBoardRepo(db.Pool())

	// 1. Magic Link single-use atomicity under concurrent consume race
	const tokenHash = "hash-concurrent-test-0123456789abcdef"
	if err := magicRepo.Create(ctx, domain.MagicLinkToken{
		Email:      "Founder@Acme.com",
		TokenHash:  tokenHash,
		RedirectTo: "/app",
		ExpiresAt:  time.Now().UTC().Add(15 * time.Minute),
	}); err != nil {
		t.Fatalf("create magic link: %v", err)
	}

	var succeeded int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := magicRepo.ConsumeByHash(ctx, tokenHash); err == nil {
				atomic.AddInt32(&succeeded, 1)
			}
		}()
	}
	wg.Wait()
	if succeeded != 1 {
		t.Fatalf("expected exactly 1 concurrent magic-link consumption to win, got %d", succeeded)
	}

	// Expired magic link must fail
	if err := magicRepo.Create(ctx, domain.MagicLinkToken{
		Email:     "expired@acme.com",
		TokenHash: "hash-expired",
		ExpiresAt: time.Now().UTC().Add(-1 * time.Minute),
	}); err != nil {
		t.Fatalf("create expired magic link: %v", err)
	}
	if _, err := magicRepo.ConsumeByHash(ctx, "hash-expired"); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for expired token, got %v", err)
	}

	// 2. User upsert by email & linking Google OAuth without duplicating user
	now := time.Now().UTC()
	u1, err := userRepo.UpsertByEmail(ctx, "Founder@Acme.com", "founder", now)
	if err != nil {
		t.Fatalf("UpsertByEmail: %v", err)
	}
	u2, err := userRepo.UpsertByGoogle(ctx, "google-sub-999", "founder@acme.com", "Jane Founder", "https://avatar.test/jane.png", now)
	if err != nil {
		t.Fatalf("UpsertByGoogle linking existing email: %v", err)
	}
	if u2.ID != u1.ID {
		t.Fatalf("expected Google login to link existing email user %s, got %s", u1.ID, u2.ID)
	}
	if u2.GoogleSub == nil || *u2.GoogleSub != "google-sub-999" {
		t.Fatalf("expected google_sub to be linked, got %v", u2.GoogleSub)
	}

	// 3. Create workspace with 2 default boards & reject duplicate slug (case-insensitive)
	defaultBoards := []domain.Board{
		{Name: "Feature Requests", Slug: "feature-requests", IsPublic: true},
		{Name: "Bug Reports", Slug: "bug-reports", IsPublic: true},
	}
	wsA, boardsA, err := wsRepo.CreateWithDefaultBoards(ctx, domain.Workspace{
		Name:          "Acme Inc",
		Slug:          "acme",
		BrandColor:    domain.DefaultBrandColor,
		LocaleDefault: domain.LocaleEN,
	}, u1.ID, defaultBoards)
	if err != nil {
		t.Fatalf("CreateWithDefaultBoards: %v", err)
	}
	if len(boardsA) != 2 {
		t.Fatalf("expected 2 default boards, got %d", len(boardsA))
	}

	if _, _, err := wsRepo.CreateWithDefaultBoards(ctx, domain.Workspace{
		Name: "Acme Duplicate",
		Slug: "ACME",
	}, u1.ID, defaultBoards); !errors.Is(err, domain.ErrSlugTaken) {
		t.Fatalf("expected ErrSlugTaken on duplicate slug, got %v", err)
	}

	// 4. Free plan board limit (max 2) must reject 3rd board
	if _, err := boardRepo.CreateWithPlanCheck(ctx, domain.Board{
		WorkspaceID: wsA.ID,
		Name:        "Integrations",
		Slug:        "integrations",
		IsPublic:    true,
		Position:    -1,
	}); !errors.Is(err, domain.ErrPlanLimitExceeded) {
		t.Fatalf("expected ErrPlanLimitExceeded for 3rd board on free plan, got %v", err)
	}

	// 5. Strict multi-tenant isolation: Workspace B cannot update/delete Workspace A's board
	uOther, err := userRepo.UpsertByEmail(ctx, "other@beta.com", "other", now)
	if err != nil {
		t.Fatalf("UpsertByEmail other: %v", err)
	}
	wsB, _, err := wsRepo.CreateWithDefaultBoards(ctx, domain.Workspace{
		Name: "Beta Co",
		Slug: "beta",
	}, uOther.ID, defaultBoards)
	if err != nil {
		t.Fatalf("create wsB: %v", err)
	}
	if err := boardRepo.Delete(ctx, wsB.ID, boardsA[0].ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound when deleting Workspace A board via Workspace B scope, got %v", err)
	}
	if _, err := boardRepo.Update(ctx, domain.Board{
		ID:          boardsA[0].ID,
		WorkspaceID: wsB.ID,
		Name:        "Hijacked",
		IsPublic:    false,
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound when updating Workspace A board via Workspace B scope, got %v", err)
	}

	// 6. Upgrade workspace A to Pro -> unlimited boards allowed (including private board excluded from public list)
	if _, err := db.Pool().Exec(ctx, `UPDATE workspaces SET plan = 'pro' WHERE id = $1`, wsA.ID); err != nil {
		t.Fatalf("upgrade wsA to pro: %v", err)
	}
	privBoard, err := boardRepo.CreateWithPlanCheck(ctx, domain.Board{
		WorkspaceID: wsA.ID,
		Name:        "Internal Ideas",
		Slug:        "internal-ideas",
		IsPublic:    false,
		Position:    -1,
	})
	if err != nil {
		t.Fatalf("create 3rd board on pro plan: %v", err)
	}
	if privBoard.Position != 2 {
		t.Fatalf("expected auto-assigned position 2, got %d", privBoard.Position)
	}

	allBoards, err := boardRepo.ListByWorkspaceID(ctx, wsA.ID)
	if err != nil || len(allBoards) != 3 {
		t.Fatalf("expected 3 total boards, got len=%d err=%v", len(allBoards), err)
	}
	pubBoards, err := boardRepo.ListPublicByWorkspaceSlug(ctx, "acme")
	if err != nil || len(pubBoards) != 2 {
		t.Fatalf("expected 2 public boards (excluding private), got len=%d err=%v", len(pubBoards), err)
	}
}
