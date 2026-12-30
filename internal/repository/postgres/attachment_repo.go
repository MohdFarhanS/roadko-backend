package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roadko/roadko-backend/internal/domain"
)

// AttachmentRepo implements repository.AttachmentRepository with atomic plan-limit checks
// and strict workspace_id tenant isolation.
type AttachmentRepo struct {
	pool *pgxpool.Pool
}

// NewAttachmentRepo creates a PostgreSQL-backed AttachmentRepository.
func NewAttachmentRepo(pool *pgxpool.Pool) *AttachmentRepo {
	return &AttachmentRepo{pool: pool}
}

// VerifyCanAttach checks post ownership/visibility and plan attachment quota before uploading bytes to R2.
func (r *AttachmentRepo) VerifyCanAttach(ctx context.Context, workspaceID, postID, userID uuid.UUID, isAdmin bool) error {
	var plan domain.WorkspacePlan
	var authorID uuid.UUID
	var isHidden bool
	var mergedIntoID *uuid.UUID
	var boardPublic bool
	var existingCount int

	err := r.pool.QueryRow(ctx, `
		SELECT w.plan, p.author_id, p.is_hidden, p.merged_into_id, b.is_public,
		       (SELECT COUNT(*) FROM post_attachments pa WHERE pa.workspace_id = p.workspace_id AND pa.post_id = p.id)
		FROM posts p
		JOIN workspaces w ON w.id = p.workspace_id
		JOIN boards b ON b.id = p.board_id AND b.workspace_id = p.workspace_id
		WHERE p.id = $1 AND p.workspace_id = $2
	`, postID, workspaceID).Scan(&plan, &authorID, &isHidden, &mergedIntoID, &boardPublic, &existingCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("postgres: verify attach permission: %w", err)
	}

	if (isHidden || !boardPublic) && !isAdmin {
		return domain.ErrNotFound
	}
	if mergedIntoID != nil {
		return domain.ErrPostMerged
	}
	if !isAdmin && authorID != userID {
		return domain.ErrForbidden
	}
	if existingCount >= plan.MaxAttachmentsPerPost() {
		return domain.ErrPlanLimitExceeded
	}
	return nil
}

// CreateWithPlanCheck atomically locks the workspace and post rows, enforces the plan attachment limit
// (Free max 2/post, Pro/Growth max 5/post), and inserts the post_attachments record.
func (r *AttachmentRepo) CreateWithPlanCheck(
	ctx context.Context,
	attachment domain.PostAttachment,
	userID uuid.UUID,
	isAdmin bool,
) (domain.PostAttachment, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.PostAttachment{}, fmt.Errorf("postgres: begin create attachment tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var plan domain.WorkspacePlan
	err = tx.QueryRow(ctx, `
		SELECT plan
		FROM workspaces
		WHERE id = $1
		FOR UPDATE
	`, attachment.WorkspaceID).Scan(&plan)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PostAttachment{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PostAttachment{}, fmt.Errorf("postgres: lock workspace for attachment: %w", err)
	}

	var authorID uuid.UUID
	var isHidden bool
	var mergedIntoID *uuid.UUID
	var boardPublic bool
	err = tx.QueryRow(ctx, `
		SELECT p.author_id, p.is_hidden, p.merged_into_id, b.is_public
		FROM posts p
		JOIN boards b ON b.id = p.board_id AND b.workspace_id = p.workspace_id
		WHERE p.id = $1 AND p.workspace_id = $2
		FOR UPDATE OF p
	`, attachment.PostID, attachment.WorkspaceID).Scan(&authorID, &isHidden, &mergedIntoID, &boardPublic)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PostAttachment{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PostAttachment{}, fmt.Errorf("postgres: lock post for attachment: %w", err)
	}

	if (isHidden || !boardPublic) && !isAdmin {
		return domain.PostAttachment{}, domain.ErrNotFound
	}
	if mergedIntoID != nil {
		return domain.PostAttachment{}, domain.ErrPostMerged
	}
	if !isAdmin && authorID != userID {
		return domain.PostAttachment{}, domain.ErrForbidden
	}

	var existingCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM post_attachments
		WHERE workspace_id = $1 AND post_id = $2
	`, attachment.WorkspaceID, attachment.PostID).Scan(&existingCount); err != nil {
		return domain.PostAttachment{}, fmt.Errorf("postgres: count post attachments: %w", err)
	}
	if existingCount >= plan.MaxAttachmentsPerPost() {
		return domain.PostAttachment{}, domain.ErrPlanLimitExceeded
	}

	if attachment.ID == uuid.Nil {
		attachment.ID = uuid.New()
	}

	var created domain.PostAttachment
	err = tx.QueryRow(ctx, `
		INSERT INTO post_attachments (id, workspace_id, post_id, r2_key, public_url, content_type, size_bytes)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, workspace_id, post_id, r2_key, public_url, content_type, size_bytes, created_at
	`,
		attachment.ID,
		attachment.WorkspaceID,
		attachment.PostID,
		attachment.R2Key,
		attachment.PublicURL,
		attachment.ContentType,
		attachment.SizeBytes,
	).Scan(
		&created.ID,
		&created.WorkspaceID,
		&created.PostID,
		&created.R2Key,
		&created.PublicURL,
		&created.ContentType,
		&created.SizeBytes,
		&created.CreatedAt,
	)
	if err != nil {
		return domain.PostAttachment{}, fmt.Errorf("postgres: insert post attachment: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.PostAttachment{}, fmt.Errorf("postgres: commit create attachment tx: %w", err)
	}
	return created, nil
}
