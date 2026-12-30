package migrate_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/roadko/roadko-backend/internal/migrate"
	"github.com/roadko/roadko-backend/migrations"
)

func startPostgresPool(t *testing.T) *pgxpool.Pool {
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

	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Fatalf("create pgx pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	return pool
}

func TestMigration000001_UpConstraintsAndDown(t *testing.T) {
	pool := startPostgresPool(t)
	ctx := context.Background()

	runner, err := migrate.NewRunner(pool, migrations.Files)
	if err != nil {
		t.Fatalf("NewRunner failed: %v", err)
	}

	// 1. Apply Up migrations (000001_init + 000002_magic_links)
	applied, err := runner.Up(ctx)
	if err != nil {
		t.Fatalf("Up failed: %v", err)
	}
	if applied != 2 {
		t.Fatalf("expected 2 applied migrations, got %d", applied)
	}

	// 2. Re-running Up must be idempotent (0 new migrations)
	reapplied, err := runner.Up(ctx)
	if err != nil {
		t.Fatalf("second Up failed: %v", err)
	}
	if reapplied != 0 {
		t.Fatalf("expected 0 newly applied migrations on repeat Up, got %d", reapplied)
	}

	// 3. Verify all 15 domain tables exist
	expectedTables := []string{
		"users",
		"workspaces",
		"workspace_members",
		"boards",
		"posts",
		"post_attachments",
		"votes",
		"comments",
		"changelogs",
		"changelog_posts",
		"email_unsubscribes",
		"subscriptions",
		"webhook_events",
		"background_jobs",
		"magic_link_tokens",
	}
	for _, table := range expectedTables {
		var exists bool
		err := pool.QueryRow(
			ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)`,
			table,
		).Scan(&exists)
		if err != nil {
			t.Fatalf("check table %q: %v", table, err)
		}
		if !exists {
			t.Fatalf("expected table %q to exist after Up", table)
		}
	}

	// 4. Verify extensions pg_trgm and citext exist
	for _, ext := range []string{"pg_trgm", "citext"} {
		var exists bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = $1)`, ext).Scan(&exists)
		if err != nil {
			t.Fatalf("check extension %q: %v", ext, err)
		}
		if !exists {
			t.Fatalf("expected extension %q to be installed", ext)
		}
	}

	// 5. Verify key invariants on real PostgreSQL 16
	userID := uuid.New()
	workspaceID := uuid.New()
	boardID := uuid.New()
	postID := uuid.New()

	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, $3)`, userID, "Founder@RoadKo.com", "Founder"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	// CITEXT must reject case-insensitive duplicate email
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, $3)`, uuid.New(), "founder@roadko.com", "Dup"); err == nil {
		t.Fatal("expected citext duplicate email to fail")
	}

	if _, err := pool.Exec(ctx, `INSERT INTO workspaces (id, name, slug) VALUES ($1, $2, $3)`, workspaceID, "Acme", "AcmeApp"); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	// CITEXT must reject case-insensitive duplicate slug
	if _, err := pool.Exec(ctx, `INSERT INTO workspaces (id, name, slug) VALUES ($1, $2, $3)`, uuid.New(), "Acme 2", "acmeapp"); err == nil {
		t.Fatal("expected citext duplicate slug to fail")
	}

	if _, err := pool.Exec(ctx, `INSERT INTO boards (id, workspace_id, name, slug) VALUES ($1, $2, $3, $4)`, boardID, workspaceID, "Feature Requests", "feature-requests"); err != nil {
		t.Fatalf("insert board: %v", err)
	}
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO posts (id, workspace_id, board_id, author_id, title, slug) VALUES ($1, $2, $3, $4, $5, $6)`,
		postID, workspaceID, boardID, userID, "Dark mode support for dashboard", "dark-mode-support",
	); err != nil {
		t.Fatalf("insert post: %v", err)
	}

	// pg_trgm similarity query must work on posts.title
	var matchedTitle string
	if err := pool.QueryRow(
		ctx,
		`SELECT title FROM posts WHERE workspace_id = $1 AND similarity(title, $2) > 0.2 ORDER BY similarity(title, $2) DESC LIMIT 1`,
		workspaceID, "dark mode dashbord",
	).Scan(&matchedTitle); err != nil {
		t.Fatalf("pg_trgm similarity query failed: %v", err)
	}
	if matchedTitle != "Dark mode support for dashboard" {
		t.Fatalf("unexpected pg_trgm match: %q", matchedTitle)
	}

	// PRIMARY KEY (post_id, user_id) enforces idempotent single vote per user/post
	if _, err := pool.Exec(ctx, `INSERT INTO votes (post_id, user_id, workspace_id) VALUES ($1, $2, $3)`, postID, userID, workspaceID); err != nil {
		t.Fatalf("insert first vote: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO votes (post_id, user_id, workspace_id) VALUES ($1, $2, $3)`, postID, userID, workspaceID); err == nil {
		t.Fatal("expected duplicate vote on same (post_id, user_id) to fail")
	}

	// post_attachments size_bytes CHECK <= 5 MiB (5242880)
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO post_attachments (id, workspace_id, post_id, r2_key, public_url, content_type, size_bytes)
		 VALUES ($1, $2, $3, 'k1', 'https://cdn.example/k1.png', 'image/png', 5242881)`,
		uuid.New(), workspaceID, postID,
	); err == nil {
		t.Fatal("expected attachment larger than 5 MiB to fail CHECK constraint")
	}

	// webhook_events UNIQUE (provider, event_id) enforces idempotent webhook handling
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO webhook_events (id, provider, event_id, event_type, payload) VALUES ($1, 'paddle', 'evt_123', 'subscription.activated', '{}'::jsonb)`,
		uuid.New(),
	); err != nil {
		t.Fatalf("insert webhook_event: %v", err)
	}
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO webhook_events (id, provider, event_id, event_type, payload) VALUES ($1, 'paddle', 'evt_123', 'subscription.activated', '{}'::jsonb)`,
		uuid.New(),
	); err == nil {
		t.Fatal("expected duplicate (provider, event_id) webhook event to fail")
	}

	// background_jobs supports FOR UPDATE SKIP LOCKED dequeue pattern
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO background_jobs (job_type, payload) VALUES ('post_status_email', '{"post_id":"1"}'::jsonb)`,
	); err != nil {
		t.Fatalf("insert background_job: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx for skip locked: %v", err)
	}
	var jobID int64
	if err := tx.QueryRow(
		ctx,
		`SELECT id FROM background_jobs WHERE status = 'pending' AND run_after <= NOW() ORDER BY run_after ASC FOR UPDATE SKIP LOCKED LIMIT 1`,
	).Scan(&jobID); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("select background job with SKIP LOCKED: %v", err)
	}
	if jobID <= 0 {
		_ = tx.Rollback(ctx)
		t.Fatalf("expected positive job id, got %d", jobID)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback skip locked tx: %v", err)
	}

	// 6. Roll back Down migrations cleanly
	rolledBack, err := runner.Down(ctx, 0)
	if err != nil {
		t.Fatalf("Down failed: %v", err)
	}
	if rolledBack != 2 {
		t.Fatalf("expected 2 rolled back migrations, got %d", rolledBack)
	}

	for _, table := range expectedTables {
		var exists bool
		err := pool.QueryRow(
			ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)`,
			table,
		).Scan(&exists)
		if err != nil {
			t.Fatalf("check dropped table %q: %v", table, err)
		}
		if exists {
			t.Fatalf("expected table %q to be dropped after Down", table)
		}
	}

	// 7. Re-apply Up after Down to prove full reversibility
	reup, err := runner.Up(ctx)
	if err != nil {
		t.Fatalf("Up after Down failed: %v", err)
	}
	if reup != 2 {
		t.Fatalf("expected 2 applied migrations after Down, got %d", reup)
	}
}
