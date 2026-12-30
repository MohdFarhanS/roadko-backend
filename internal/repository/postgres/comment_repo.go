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

// CommentRepo implements repository.CommentRepository using pgxpool with strict workspace_id isolation.
type CommentRepo struct {
	pool *pgxpool.Pool
}

// NewCommentRepo creates a PostgreSQL-backed CommentRepository.
func NewCommentRepo(pool *pgxpool.Pool) *CommentRepo {
	return &CommentRepo{pool: pool}
}

// Create atomically validates post visibility, inserts a comment, and increments posts.comment_count for public comments.
func (r *CommentRepo) Create(ctx context.Context, comment domain.Comment, isAdmin bool) (domain.CommentItem, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.CommentItem{}, fmt.Errorf("postgres: begin create comment tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var isHidden bool
	var mergedIntoID *uuid.UUID
	var boardPublic bool
	err = tx.QueryRow(ctx, `
		SELECT p.is_hidden, p.merged_into_id, b.is_public
		FROM posts p
		JOIN boards b ON b.id = p.board_id AND b.workspace_id = p.workspace_id
		WHERE p.id = $1 AND p.workspace_id = $2
		FOR UPDATE OF p
	`, comment.PostID, comment.WorkspaceID).Scan(&isHidden, &mergedIntoID, &boardPublic)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.CommentItem{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.CommentItem{}, fmt.Errorf("postgres: lock post for comment: %w", err)
	}
	if (isHidden || !boardPublic) && !isAdmin {
		return domain.CommentItem{}, domain.ErrNotFound
	}
	if mergedIntoID != nil {
		return domain.CommentItem{}, domain.ErrPostMerged
	}

	if comment.ID == uuid.Nil {
		comment.ID = uuid.New()
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO comments (id, workspace_id, post_id, author_id, body, is_internal)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, comment.ID, comment.WorkspaceID, comment.PostID, comment.AuthorID, comment.Body, comment.IsInternal); err != nil {
		return domain.CommentItem{}, fmt.Errorf("postgres: insert comment: %w", err)
	}

	// Only public comments increment the public comment_count counter so internal admin notes never skew public counts.
	if !comment.IsInternal {
		if _, err := tx.Exec(ctx, `
			UPDATE posts
			SET comment_count = comment_count + 1, updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2
		`, comment.PostID, comment.WorkspaceID); err != nil {
			return domain.CommentItem{}, fmt.Errorf("postgres: increment comment_count: %w", err)
		}
	}

	var item domain.CommentItem
	err = tx.QueryRow(ctx, `
		SELECT c.id, c.workspace_id, c.post_id,
		       u.id, u.name, u.avatar_url,
		       EXISTS (
		           SELECT 1 FROM workspace_members wm
		           WHERE wm.workspace_id = c.workspace_id AND wm.user_id = c.author_id
		       ) AS author_is_admin,
		       c.body, c.is_internal, c.created_at
		FROM comments c
		JOIN users u ON u.id = c.author_id
		WHERE c.id = $1 AND c.workspace_id = $2
	`, comment.ID, comment.WorkspaceID).Scan(
		&item.ID, &item.WorkspaceID, &item.PostID,
		&item.Author.ID, &item.Author.Name, &item.Author.AvatarURL, &item.Author.IsAdmin,
		&item.Body, &item.IsInternal, &item.CreatedAt,
	)
	if err != nil {
		return domain.CommentItem{}, fmt.Errorf("postgres: fetch created comment: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.CommentItem{}, fmt.Errorf("postgres: commit create comment tx: %w", err)
	}
	return item, nil
}
