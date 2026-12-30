package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roadko/roadko-backend/internal/domain"
)

// JobRepo implements repository.JobRepository and repository.EmailUnsubscribeRepository on PostgreSQL 16.
type JobRepo struct {
	pool *pgxpool.Pool
}

// NewJobRepo creates a PostgreSQL-backed JobRepo.
func NewJobRepo(pool *pgxpool.Pool) *JobRepo {
	return &JobRepo{pool: pool}
}

// ClaimNext atomically claims the oldest ready job using FOR UPDATE SKIP LOCKED
// and sets a visibility timeout on run_after so crashed workers can be reclaimed safely.
func (r *JobRepo) ClaimNext(ctx context.Context, maxAttempts int, visibilityTimeout time.Duration) (domain.BackgroundJob, error) {
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	timeoutMS := visibilityTimeout.Milliseconds()
	if timeoutMS <= 0 {
		timeoutMS = (5 * time.Minute).Milliseconds()
	}

	var job domain.BackgroundJob
	err := r.pool.QueryRow(ctx, `
		WITH next_job AS (
			SELECT id
			FROM background_jobs
			WHERE (
				(status = 'pending' AND run_after <= NOW())
				OR (status = 'processing' AND run_after <= NOW())
			)
			  AND attempts < $1
			ORDER BY run_after ASC, id ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE background_jobs j
		SET status = 'processing',
		    attempts = j.attempts + 1,
		    run_after = NOW() + ($2::BIGINT * INTERVAL '1 millisecond')
		FROM next_job
		WHERE j.id = next_job.id
		RETURNING j.id, j.job_type, j.payload, j.status, j.attempts, j.run_after, j.last_error, j.created_at
	`, maxAttempts, timeoutMS).Scan(
		&job.ID,
		&job.JobType,
		&job.Payload,
		&job.Status,
		&job.Attempts,
		&job.RunAfter,
		&job.LastError,
		&job.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.BackgroundJob{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.BackgroundJob{}, fmt.Errorf("postgres: claim next background job: %w", err)
	}
	return job, nil
}

// MarkDone transitions a background job to done and clears last_error.
func (r *JobRepo) MarkDone(ctx context.Context, jobID int64) error {
	if _, err := r.pool.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'done', last_error = ''
		WHERE id = $1
	`, jobID); err != nil {
		return fmt.Errorf("postgres: mark job %d done: %w", jobID, err)
	}
	return nil
}

// Reschedule returns a failed attempt to pending with updated payload (e.g. sent_user_ids)
// and computes run_after on PostgreSQL's own clock to prevent host/DB clock skew.
func (r *JobRepo) Reschedule(ctx context.Context, jobID int64, payload []byte, retryDelay time.Duration, lastError string) error {
	if len(lastError) > 1000 {
		lastError = lastError[:1000]
	}
	delayMS := retryDelay.Milliseconds()
	if delayMS < 0 {
		delayMS = 0
	}
	if _, err := r.pool.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'pending',
		    payload = $2,
		    run_after = NOW() + ($3::BIGINT * INTERVAL '1 millisecond'),
		    last_error = $4
		WHERE id = $1
	`, jobID, payload, delayMS, lastError); err != nil {
		return fmt.Errorf("postgres: reschedule job %d: %w", jobID, err)
	}
	return nil
}

// MarkFailed marks a job permanently failed after exhausting retries or hitting an unrecoverable payload error.
func (r *JobRepo) MarkFailed(ctx context.Context, jobID int64, payload []byte, lastError string) error {
	if len(lastError) > 1000 {
		lastError = lastError[:1000]
	}
	if len(payload) > 0 {
		if _, err := r.pool.Exec(ctx, `
			UPDATE background_jobs
			SET status = 'failed',
			    payload = $2,
			    last_error = $3
			WHERE id = $1
		`, jobID, payload, lastError); err != nil {
			return fmt.Errorf("postgres: mark job %d failed: %w", jobID, err)
		}
		return nil
	}
	if _, err := r.pool.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'failed',
		    last_error = $2
		WHERE id = $1
	`, jobID, lastError); err != nil {
		return fmt.Errorf("postgres: mark job %d failed: %w", jobID, err)
	}
	return nil
}

// GetPostNotificationContext fetches tenant-scoped workspace and post details for status notification emails.
func (r *JobRepo) GetPostNotificationContext(ctx context.Context, workspaceID, postID uuid.UUID) (domain.PostNotificationContext, error) {
	var out domain.PostNotificationContext
	err := r.pool.QueryRow(ctx, `
		SELECT w.id, w.name, w.slug, w.custom_domain, w.custom_domain_verified, w.locale_default,
		       p.id, p.title, p.slug, p.status, p.is_hidden
		FROM posts p
		JOIN workspaces w ON w.id = p.workspace_id
		WHERE p.id = $1 AND p.workspace_id = $2
	`, postID, workspaceID).Scan(
		&out.WorkspaceID,
		&out.WorkspaceName,
		&out.WorkspaceSlug,
		&out.CustomDomain,
		&out.CustomDomainVerified,
		&out.LocaleDefault,
		&out.PostID,
		&out.PostTitle,
		&out.PostSlug,
		&out.PostStatus,
		&out.PostIsHidden,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PostNotificationContext{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PostNotificationContext{}, fmt.Errorf("postgres: get post notification context: %w", err)
	}
	return out, nil
}

// ListEligibleVoters returns voters for postID inside workspaceID who have NOT unsubscribed from workspaceID.
func (r *JobRepo) ListEligibleVoters(ctx context.Context, workspaceID, postID uuid.UUID) ([]domain.NotificationRecipient, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT u.id, u.email, u.name
		FROM votes v
		JOIN users u ON u.id = v.user_id
		LEFT JOIN email_unsubscribes eu
		  ON eu.workspace_id = v.workspace_id
		 AND eu.user_id = v.user_id
		WHERE v.workspace_id = $1
		  AND v.post_id = $2
		  AND eu.user_id IS NULL
		ORDER BY v.created_at ASC, u.id ASC
	`, workspaceID, postID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list eligible voters: %w", err)
	}
	defer rows.Close()

	recipients := make([]domain.NotificationRecipient, 0)
	for rows.Next() {
		var rec domain.NotificationRecipient
		if err := rows.Scan(&rec.UserID, &rec.Email, &rec.Name); err != nil {
			return nil, fmt.Errorf("postgres: scan eligible voter: %w", err)
		}
		recipients = append(recipients, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: iterate eligible voters: %w", err)
	}
	return recipients, nil
}

// Unsubscribe idempotently records a voter's opt-out from workspaceID's email notifications.
func (r *JobRepo) Unsubscribe(ctx context.Context, workspaceID, userID uuid.UUID) (domain.UnsubscribeResult, error) {
	var wsName string
	err := r.pool.QueryRow(ctx, `
		SELECT w.name
		FROM workspaces w
		JOIN users u ON u.id = $2
		WHERE w.id = $1
	`, workspaceID, userID).Scan(&wsName)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.UnsubscribeResult{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.UnsubscribeResult{}, fmt.Errorf("postgres: verify workspace and user for unsubscribe: %w", err)
	}

	if _, err := r.pool.Exec(ctx, `
		INSERT INTO email_unsubscribes (workspace_id, user_id)
		VALUES ($1, $2)
		ON CONFLICT (workspace_id, user_id) DO NOTHING
	`, workspaceID, userID); err != nil {
		return domain.UnsubscribeResult{}, fmt.Errorf("postgres: insert email_unsubscribe: %w", err)
	}

	return domain.UnsubscribeResult{
		Unsubscribed:  true,
		WorkspaceID:   workspaceID,
		WorkspaceName: wsName,
	}, nil
}

// IsUnsubscribed checks whether userID has opted out of workspaceID status emails.
func (r *JobRepo) IsUnsubscribed(ctx context.Context, workspaceID, userID uuid.UUID) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM email_unsubscribes
			WHERE workspace_id = $1 AND user_id = $2
		)
	`, workspaceID, userID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("postgres: check email_unsubscribes: %w", err)
	}
	return exists, nil
}
