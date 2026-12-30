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

// BoardRepo implements repository.BoardRepository using pgxpool with strict workspace_id scoping.
type BoardRepo struct {
	pool *pgxpool.Pool
}

// NewBoardRepo creates a PostgreSQL-backed BoardRepository.
func NewBoardRepo(pool *pgxpool.Pool) *BoardRepo {
	return &BoardRepo{pool: pool}
}

// ListByWorkspaceID lists all boards belonging to workspaceID ordered by position.
func (r *BoardRepo) ListByWorkspaceID(ctx context.Context, workspaceID uuid.UUID) ([]domain.Board, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, workspace_id, name, slug, description, is_public, position, created_at
		FROM boards
		WHERE workspace_id = $1
		ORDER BY position ASC, created_at ASC
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list boards by workspace: %w", err)
	}
	defer rows.Close()

	return scanBoards(rows)
}

// ListPublicByWorkspaceSlug lists public boards for a workspace identified by its slug.
func (r *BoardRepo) ListPublicByWorkspaceSlug(ctx context.Context, workspaceSlug string) ([]domain.Board, error) {
	var workspaceID uuid.UUID
	err := r.pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug = $1`, workspaceSlug).Scan(&workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: lookup workspace for public boards: %w", err)
	}

	rows, err := r.pool.Query(ctx, `
		SELECT id, workspace_id, name, slug, description, is_public, position, created_at
		FROM boards
		WHERE workspace_id = $1 AND is_public = TRUE
		ORDER BY position ASC, created_at ASC
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list public boards: %w", err)
	}
	defer rows.Close()

	return scanBoards(rows)
}

// CreateWithPlanCheck atomically verifies the workspace plan board limit (locking the workspace row)
// and inserts the new board.
func (r *BoardRepo) CreateWithPlanCheck(ctx context.Context, board domain.Board) (domain.Board, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.Board{}, fmt.Errorf("postgres: begin create board tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var plan domain.WorkspacePlan
	err = tx.QueryRow(ctx, `
		SELECT plan
		FROM workspaces
		WHERE id = $1
		FOR UPDATE
	`, board.WorkspaceID).Scan(&plan)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Board{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Board{}, fmt.Errorf("postgres: lock workspace for board creation: %w", err)
	}

	maxBoards := plan.MaxBoards()
	if maxBoards > 0 {
		var currentCount int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM boards WHERE workspace_id = $1`, board.WorkspaceID).Scan(&currentCount); err != nil {
			return domain.Board{}, fmt.Errorf("postgres: count boards: %w", err)
		}
		if currentCount >= maxBoards {
			return domain.Board{}, domain.ErrPlanLimitExceeded
		}
	}

	pos := board.Position
	if pos < 0 {
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(position) + 1, 0) FROM boards WHERE workspace_id = $1`, board.WorkspaceID).Scan(&pos); err != nil {
			return domain.Board{}, fmt.Errorf("postgres: compute next board position: %w", err)
		}
	}

	if board.ID == uuid.Nil {
		board.ID = uuid.New()
	}

	var created domain.Board
	err = tx.QueryRow(ctx, `
		INSERT INTO boards (id, workspace_id, name, slug, description, is_public, position)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, workspace_id, name, slug, description, is_public, position, created_at
	`, board.ID, board.WorkspaceID, board.Name, board.Slug, board.Description, board.IsPublic, pos).Scan(
		&created.ID,
		&created.WorkspaceID,
		&created.Name,
		&created.Slug,
		&created.Description,
		&created.IsPublic,
		&created.Position,
		&created.CreatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.Board{}, domain.ErrBoardSlugTaken
		}
		return domain.Board{}, fmt.Errorf("postgres: insert board: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Board{}, fmt.Errorf("postgres: commit create board tx: %w", err)
	}
	return created, nil
}

// Update modifies a board strictly scoped by both id and workspace_id.
func (r *BoardRepo) Update(ctx context.Context, board domain.Board) (domain.Board, error) {
	var updated domain.Board
	err := r.pool.QueryRow(ctx, `
		UPDATE boards
		SET name = $3,
		    description = $4,
		    is_public = $5,
		    position = $6
		WHERE id = $1 AND workspace_id = $2
		RETURNING id, workspace_id, name, slug, description, is_public, position, created_at
	`, board.ID, board.WorkspaceID, board.Name, board.Description, board.IsPublic, board.Position).Scan(
		&updated.ID,
		&updated.WorkspaceID,
		&updated.Name,
		&updated.Slug,
		&updated.Description,
		&updated.IsPublic,
		&updated.Position,
		&updated.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Board{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Board{}, fmt.Errorf("postgres: update board: %w", err)
	}
	return updated, nil
}

// Delete removes a board strictly scoped by both id and workspace_id.
func (r *BoardRepo) Delete(ctx context.Context, workspaceID, boardID uuid.UUID) error {
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM boards
		WHERE id = $1 AND workspace_id = $2
	`, boardID, workspaceID)
	if err != nil {
		return fmt.Errorf("postgres: delete board: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func scanBoards(rows pgx.Rows) ([]domain.Board, error) {
	boards := make([]domain.Board, 0)
	for rows.Next() {
		var b domain.Board
		if err := rows.Scan(
			&b.ID,
			&b.WorkspaceID,
			&b.Name,
			&b.Slug,
			&b.Description,
			&b.IsPublic,
			&b.Position,
			&b.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("postgres: scan board: %w", err)
		}
		boards = append(boards, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: iterate boards: %w", err)
	}
	return boards, nil
}
