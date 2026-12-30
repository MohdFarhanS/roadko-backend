package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
)

const trendingScoreSQL = `FLOOR((LOG10((GREATEST(p.vote_count, 0) + 1)::DOUBLE PRECISION) + (EXTRACT(EPOCH FROM p.created_at)::DOUBLE PRECISION - 1704067200.0) / 45000.0) * 1000000.0)::BIGINT`

// PostRepo implements repository.PostRepository using pgxpool with strict workspace_id isolation.
type PostRepo struct {
	pool *pgxpool.Pool
}

// NewPostRepo creates a PostgreSQL-backed PostRepository.
func NewPostRepo(pool *pgxpool.Pool) *PostRepo {
	return &PostRepo{pool: pool}
}

// List returns cursor-paginated posts scoped to filter.WorkspaceID.
func (r *PostRepo) List(ctx context.Context, filter repository.PostListFilter) (repository.PostListPage, error) {
	sortBy := filter.Sort
	if !sortBy.IsValid() {
		sortBy = domain.PostSortVotes
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	var viewerParam any
	if filter.ViewerID != nil {
		viewerParam = *filter.ViewerID
	}

	args := []any{filter.WorkspaceID, viewerParam}
	nextArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	var where strings.Builder
	where.WriteString("WHERE p.workspace_id = $1")

	if filter.PublicOnly {
		where.WriteString(" AND b.is_public = TRUE")
	}
	if !filter.IncludeHidden {
		where.WriteString(" AND p.is_hidden = FALSE")
	}
	if !filter.IncludeMerged {
		where.WriteString(" AND p.merged_into_id IS NULL")
	}
	if filter.BoardID != nil {
		where.WriteString(" AND p.board_id = " + nextArg(*filter.BoardID))
	} else if filter.BoardSlug != "" {
		where.WriteString(" AND b.slug = " + nextArg(filter.BoardSlug))
	}
	if len(filter.Statuses) > 0 {
		statusStrings := make([]string, len(filter.Statuses))
		for i, st := range filter.Statuses {
			statusStrings[i] = string(st)
		}
		where.WriteString(" AND p.status = ANY(" + nextArg(statusStrings) + ")")
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		pattern := "%" + escapeLikePattern(q) + "%"
		pRef := nextArg(pattern)
		fmt.Fprintf(&where, " AND (p.title ILIKE %s ESCAPE '\\' OR p.description ILIKE %s ESCAPE '\\')", pRef, pRef)
	}

	var orderBy string
	switch sortBy {
	case domain.PostSortNewest:
		if filter.Cursor != nil {
			cRef := nextArg(filter.Cursor.CreatedAt)
			idRef := nextArg(filter.Cursor.ID)
			fmt.Fprintf(&where, " AND (p.created_at, p.id) < (%s, %s)", cRef, idRef)
		}
		orderBy = "ORDER BY p.created_at DESC, p.id DESC"
	case domain.PostSortTrending:
		if filter.Cursor != nil {
			tRef := nextArg(filter.Cursor.TrendingScore)
			cRef := nextArg(filter.Cursor.CreatedAt)
			idRef := nextArg(filter.Cursor.ID)
			fmt.Fprintf(&where, " AND (%s, p.created_at, p.id) < (%s, %s, %s)", trendingScoreSQL, tRef, cRef, idRef)
		}
		orderBy = fmt.Sprintf("ORDER BY %s DESC, p.created_at DESC, p.id DESC", trendingScoreSQL)
	default: // PostSortVotes
		if filter.Cursor != nil {
			vRef := nextArg(filter.Cursor.VoteCount)
			cRef := nextArg(filter.Cursor.CreatedAt)
			idRef := nextArg(filter.Cursor.ID)
			fmt.Fprintf(&where, " AND (p.vote_count, p.created_at, p.id) < (%s, %s, %s)", vRef, cRef, idRef)
		}
		orderBy = "ORDER BY p.vote_count DESC, p.created_at DESC, p.id DESC"
	}

	limitRef := nextArg(limit + 1)

	query := fmt.Sprintf(`
		SELECT p.id, p.workspace_id, p.board_id, b.name, b.slug,
		       u.id, u.name, u.avatar_url,
		       EXISTS (
		           SELECT 1 FROM workspace_members wm
		           WHERE wm.workspace_id = p.workspace_id AND wm.user_id = p.author_id
		       ) AS author_is_admin,
		       p.title, p.slug, p.description, p.status, p.github_url, p.is_hidden,
		       p.vote_count, p.comment_count,
		       CASE
		           WHEN $2::UUID IS NOT NULL AND EXISTS (
		               SELECT 1 FROM votes v
		               WHERE v.post_id = p.id AND v.user_id = $2::UUID AND v.workspace_id = p.workspace_id
		           ) THEN TRUE
		           ELSE FALSE
		       END AS viewer_voted,
		       p.merged_into_id, COALESCE(mp.slug, ''), COALESCE(mp.title, ''),
		       p.created_at, p.updated_at,
		       %s AS trending_score
		FROM posts p
		JOIN boards b ON b.id = p.board_id AND b.workspace_id = p.workspace_id
		JOIN users u ON u.id = p.author_id
		LEFT JOIN posts mp ON mp.id = p.merged_into_id AND mp.workspace_id = p.workspace_id
		%s
		%s
		LIMIT %s
	`, trendingScoreSQL, where.String(), orderBy, limitRef)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return repository.PostListPage{}, fmt.Errorf("postgres: list posts: %w", err)
	}
	defer rows.Close()

	items := make([]domain.PostItem, 0, limit)
	scores := make([]int64, 0, limit)
	for rows.Next() {
		var item domain.PostItem
		var score int64
		if err := rows.Scan(
			&item.ID, &item.WorkspaceID, &item.BoardID, &item.BoardName, &item.BoardSlug,
			&item.Author.ID, &item.Author.Name, &item.Author.AvatarURL, &item.Author.IsAdmin,
			&item.Title, &item.Slug, &item.Description, &item.Status, &item.GitHubURL, &item.IsHidden,
			&item.VoteCount, &item.CommentCount, &item.ViewerVoted,
			&item.MergedIntoID, &item.MergedIntoSlug, &item.MergedIntoTitle,
			&item.CreatedAt, &item.UpdatedAt,
			&score,
		); err != nil {
			return repository.PostListPage{}, fmt.Errorf("postgres: scan post item: %w", err)
		}
		items = append(items, item)
		scores = append(scores, score)
	}
	if err := rows.Err(); err != nil {
		return repository.PostListPage{}, fmt.Errorf("postgres: iterate posts: %w", err)
	}

	page := repository.PostListPage{
		Items: items,
	}
	if len(items) > limit {
		page.HasNext = true
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = &repository.PostCursor{
			Sort:          sortBy,
			VoteCount:     last.VoteCount,
			TrendingScore: scores[limit-1],
			CreatedAt:     last.CreatedAt.UTC(),
			ID:            last.ID,
		}
	}
	return page, nil
}

// ListRoadmap returns public posts grouped into the 3 canonical roadmap columns (planned, in_progress, shipped) in one query.
func (r *PostRepo) ListRoadmap(
	ctx context.Context,
	workspaceID uuid.UUID,
	boardID *uuid.UUID,
	boardSlug string,
	viewerID *uuid.UUID,
	limitPerColumn int,
) (domain.PublicRoadmap, error) {
	if limitPerColumn <= 0 {
		limitPerColumn = 50
	}
	if limitPerColumn > 100 {
		limitPerColumn = 100
	}

	var viewerParam any
	if viewerID != nil {
		viewerParam = *viewerID
	}

	args := []any{workspaceID, viewerParam}
	nextArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	var extraWhere strings.Builder
	if boardID != nil {
		extraWhere.WriteString(" AND p.board_id = " + nextArg(*boardID))
	} else if boardSlug != "" {
		extraWhere.WriteString(" AND b.slug = " + nextArg(boardSlug))
	}
	limitRef := nextArg(limitPerColumn)

	query := fmt.Sprintf(`
		WITH ranked AS (
			SELECT p.id, p.workspace_id, p.board_id, b.name AS board_name, b.slug AS board_slug,
			       u.id AS author_id, u.name AS author_name, u.avatar_url AS author_avatar_url,
			       EXISTS (
			           SELECT 1 FROM workspace_members wm
			           WHERE wm.workspace_id = p.workspace_id AND wm.user_id = p.author_id
			       ) AS author_is_admin,
			       p.title, p.slug, p.description, p.status, p.github_url, p.is_hidden,
			       p.vote_count, p.comment_count,
			       CASE
			           WHEN $2::UUID IS NOT NULL AND EXISTS (
			               SELECT 1 FROM votes v
			               WHERE v.post_id = p.id AND v.user_id = $2::UUID AND v.workspace_id = p.workspace_id
			           ) THEN TRUE
			           ELSE FALSE
			       END AS viewer_voted,
			       p.created_at, p.updated_at,
			       ROW_NUMBER() OVER (
			           PARTITION BY p.status
			           ORDER BY p.vote_count DESC, p.created_at DESC, p.id DESC
			       ) AS rn
			FROM posts p
			JOIN boards b ON b.id = p.board_id AND b.workspace_id = p.workspace_id
			JOIN users u ON u.id = p.author_id
			WHERE p.workspace_id = $1
			  AND b.is_public = TRUE
			  AND p.is_hidden = FALSE
			  AND p.merged_into_id IS NULL
			  AND p.status IN ('planned', 'in_progress', 'shipped')
			  %s
		)
		SELECT id, workspace_id, board_id, board_name, board_slug,
		       author_id, author_name, author_avatar_url, author_is_admin,
		       title, slug, description, status, github_url, is_hidden,
		       vote_count, comment_count, viewer_voted,
		       created_at, updated_at
		FROM ranked
		WHERE rn <= %s
		ORDER BY status, rn ASC
	`, extraWhere.String(), limitRef)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return domain.PublicRoadmap{}, fmt.Errorf("postgres: list public roadmap: %w", err)
	}
	defer rows.Close()

	roadmap := domain.PublicRoadmap{
		Planned:    make([]domain.PostItem, 0),
		InProgress: make([]domain.PostItem, 0),
		Shipped:    make([]domain.PostItem, 0),
	}

	for rows.Next() {
		var item domain.PostItem
		if err := rows.Scan(
			&item.ID, &item.WorkspaceID, &item.BoardID, &item.BoardName, &item.BoardSlug,
			&item.Author.ID, &item.Author.Name, &item.Author.AvatarURL, &item.Author.IsAdmin,
			&item.Title, &item.Slug, &item.Description, &item.Status, &item.GitHubURL, &item.IsHidden,
			&item.VoteCount, &item.CommentCount, &item.ViewerVoted,
			&item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return domain.PublicRoadmap{}, fmt.Errorf("postgres: scan roadmap item: %w", err)
		}
		switch item.Status {
		case domain.PostStatusPlanned:
			roadmap.Planned = append(roadmap.Planned, item)
		case domain.PostStatusInProgress:
			roadmap.InProgress = append(roadmap.InProgress, item)
		case domain.PostStatusShipped:
			roadmap.Shipped = append(roadmap.Shipped, item)
		}
	}
	if err := rows.Err(); err != nil {
		return domain.PublicRoadmap{}, fmt.Errorf("postgres: iterate roadmap items: %w", err)
	}

	return roadmap, nil
}

// FindSimilar returns up to limit public, non-hidden, non-merged posts matching query via pg_trgm.
func (r *PostRepo) FindSimilar(ctx context.Context, workspaceID uuid.UUID, query string, limit int) ([]domain.SimilarPost, error) {
	if limit <= 0 {
		limit = 3
	}
	likePattern := "%" + escapeLikePattern(query) + "%"

	rows, err := r.pool.Query(ctx, `
		SELECT p.id, p.board_id, b.slug, p.title, p.slug, p.status, p.vote_count,
		       GREATEST(similarity(p.title, $2), word_similarity($2, p.title))::DOUBLE PRECISION AS sim_score
		FROM posts p
		JOIN boards b ON b.id = p.board_id AND b.workspace_id = p.workspace_id
		WHERE p.workspace_id = $1
		  AND b.is_public = TRUE
		  AND p.is_hidden = FALSE
		  AND p.merged_into_id IS NULL
		  AND (
		      p.title % $2
		      OR $2 <% p.title
		      OR p.title ILIKE $3 ESCAPE '\'
		      OR GREATEST(similarity(p.title, $2), word_similarity($2, p.title)) >= 0.20
		  )
		ORDER BY sim_score DESC, p.vote_count DESC, p.created_at DESC
		LIMIT $4
	`, workspaceID, query, likePattern, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres: find similar posts: %w", err)
	}
	defer rows.Close()

	results := make([]domain.SimilarPost, 0, limit)
	for rows.Next() {
		var sp domain.SimilarPost
		if err := rows.Scan(
			&sp.ID, &sp.BoardID, &sp.BoardSlug, &sp.Title, &sp.Slug, &sp.Status, &sp.VoteCount, &sp.Similarity,
		); err != nil {
			return nil, fmt.Errorf("postgres: scan similar post: %w", err)
		}
		results = append(results, sp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: iterate similar posts: %w", err)
	}
	return results, nil
}

// FindPublicDetailBySlug fetches a public post by workspace_id and slug, including attachments and public comments.
func (r *PostRepo) FindPublicDetailBySlug(ctx context.Context, workspaceID uuid.UUID, postSlug string, viewerID *uuid.UUID) (domain.PostDetail, error) {
	post, err := r.fetchPostItem(ctx, r.pool, workspaceID, nil, postSlug, viewerID, true)
	if err != nil {
		return domain.PostDetail{}, err
	}
	return r.hydratePostDetail(ctx, post, false)
}

// FindAdminDetailByID fetches any post in workspaceID by UUID, including hidden posts and internal admin notes.
func (r *PostRepo) FindAdminDetailByID(ctx context.Context, workspaceID, postID uuid.UUID, viewerID *uuid.UUID) (domain.PostDetail, error) {
	post, err := r.fetchPostItem(ctx, r.pool, workspaceID, &postID, "", viewerID, false)
	if err != nil {
		return domain.PostDetail{}, err
	}
	return r.hydratePostDetail(ctx, post, true)
}

// CreateWithAutoVote atomically validates board visibility, creates a post with a unique workspace slug,
// and casts the author's initial upvote in a single transaction.
func (r *PostRepo) CreateWithAutoVote(ctx context.Context, post domain.Post, isAdmin bool) (domain.PostItem, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.PostItem{}, fmt.Errorf("postgres: begin create post tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var boardPublic bool
	err = tx.QueryRow(ctx, `
		SELECT is_public
		FROM boards
		WHERE id = $1 AND workspace_id = $2
	`, post.BoardID, post.WorkspaceID).Scan(&boardPublic)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PostItem{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PostItem{}, fmt.Errorf("postgres: verify board for post creation: %w", err)
	}
	if !boardPublic && !isAdmin {
		return domain.PostItem{}, domain.ErrNotFound
	}

	if post.ID == uuid.Nil {
		post.ID = uuid.New()
	}
	if post.Status == "" {
		post.Status = domain.PostStatusOpen
	}

	baseSlug := post.Slug
	if baseSlug == "" {
		baseSlug = "post"
	}

	var insertedID uuid.UUID
	for attempt := range 6 {
		candidateSlug := baseSlug
		if attempt > 0 {
			suffix, randErr := randomHexSuffix(3)
			if randErr != nil {
				return domain.PostItem{}, fmt.Errorf("postgres: generate slug suffix: %w", randErr)
			}
			candidateSlug = truncateSlug(baseSlug, 53) + "-" + suffix
		}

		if _, err := tx.Exec(ctx, `SAVEPOINT sp_insert_post`); err != nil {
			return domain.PostItem{}, fmt.Errorf("postgres: create savepoint: %w", err)
		}

		err = tx.QueryRow(ctx, `
			INSERT INTO posts (id, workspace_id, board_id, author_id, title, slug, description, status, vote_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1)
			RETURNING id
		`, post.ID, post.WorkspaceID, post.BoardID, post.AuthorID, post.Title, candidateSlug, post.Description, post.Status).Scan(&insertedID)
		if err == nil {
			if _, relErr := tx.Exec(ctx, `RELEASE SAVEPOINT sp_insert_post`); relErr != nil {
				return domain.PostItem{}, fmt.Errorf("postgres: release savepoint: %w", relErr)
			}
			break
		}
		if isUniqueViolation(err) {
			if _, rbErr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT sp_insert_post`); rbErr != nil {
				return domain.PostItem{}, fmt.Errorf("postgres: rollback savepoint: %w", rbErr)
			}
			continue
		}
		return domain.PostItem{}, fmt.Errorf("postgres: insert post: %w", err)
	}
	if insertedID == uuid.Nil {
		return domain.PostItem{}, domain.ErrConflict
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO votes (post_id, user_id, workspace_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (post_id, user_id) DO NOTHING
	`, insertedID, post.AuthorID, post.WorkspaceID); err != nil {
		return domain.PostItem{}, fmt.Errorf("postgres: insert author auto-vote: %w", err)
	}

	viewerID := post.AuthorID
	created, err := r.fetchPostItem(ctx, tx, post.WorkspaceID, &insertedID, "", &viewerID, false)
	if err != nil {
		return domain.PostItem{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.PostItem{}, fmt.Errorf("postgres: commit create post tx: %w", err)
	}
	return created, nil
}

// Upvote idempotently casts a vote for userID on postID in one atomic transaction resistant to concurrent races.
func (r *PostRepo) Upvote(ctx context.Context, workspaceID, postID, userID uuid.UUID, isAdmin bool) (domain.VoteResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.VoteResult{}, fmt.Errorf("postgres: begin upvote tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var voteCount int
	var isHidden bool
	var mergedIntoID *uuid.UUID
	var boardPublic bool
	err = tx.QueryRow(ctx, `
		SELECT p.vote_count, p.is_hidden, p.merged_into_id, b.is_public
		FROM posts p
		JOIN boards b ON b.id = p.board_id AND b.workspace_id = p.workspace_id
		WHERE p.id = $1 AND p.workspace_id = $2
		FOR UPDATE OF p
	`, postID, workspaceID).Scan(&voteCount, &isHidden, &mergedIntoID, &boardPublic)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.VoteResult{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.VoteResult{}, fmt.Errorf("postgres: lock post for upvote: %w", err)
	}
	if (isHidden || !boardPublic) && !isAdmin {
		return domain.VoteResult{}, domain.ErrNotFound
	}
	if mergedIntoID != nil {
		return domain.VoteResult{}, domain.ErrPostMerged
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO votes (post_id, user_id, workspace_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (post_id, user_id) DO NOTHING
	`, postID, userID, workspaceID)
	if err != nil {
		return domain.VoteResult{}, fmt.Errorf("postgres: insert vote: %w", err)
	}

	if tag.RowsAffected() == 1 {
		if err := tx.QueryRow(ctx, `
			UPDATE posts
			SET vote_count = vote_count + 1, updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2
			RETURNING vote_count
		`, postID, workspaceID).Scan(&voteCount); err != nil {
			return domain.VoteResult{}, fmt.Errorf("postgres: increment vote_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.VoteResult{}, fmt.Errorf("postgres: commit upvote tx: %w", err)
	}
	return domain.VoteResult{
		PostID:      postID,
		VoteCount:   voteCount,
		ViewerVoted: true,
	}, nil
}

// Unvote idempotently removes userID's vote on postID in one atomic transaction.
func (r *PostRepo) Unvote(ctx context.Context, workspaceID, postID, userID uuid.UUID, isAdmin bool) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres: begin unvote tx: %w", err)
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
	`, postID, workspaceID).Scan(&isHidden, &mergedIntoID, &boardPublic)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("postgres: lock post for unvote: %w", err)
	}
	if (isHidden || !boardPublic) && !isAdmin {
		return domain.ErrNotFound
	}
	if mergedIntoID != nil {
		return domain.ErrPostMerged
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM votes
		WHERE post_id = $1 AND user_id = $2 AND workspace_id = $3
	`, postID, userID, workspaceID)
	if err != nil {
		return fmt.Errorf("postgres: delete vote: %w", err)
	}

	if tag.RowsAffected() == 1 {
		if _, err := tx.Exec(ctx, `
			UPDATE posts
			SET vote_count = GREATEST(vote_count - 1, 0), updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2
		`, postID, workspaceID); err != nil {
			return fmt.Errorf("postgres: decrement vote_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("postgres: commit unvote tx: %w", err)
	}
	return nil
}

// UpdateAdmin applies partial admin updates to a post and atomically enqueues a background_jobs row
// when status transitions to planned or shipped.
func (r *PostRepo) UpdateAdmin(ctx context.Context, params repository.PostUpdateParams, viewerID *uuid.UUID) (domain.PostItem, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.PostItem{}, fmt.Errorf("postgres: begin update post tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var curBoardID uuid.UUID
	var curTitle, curDesc, curGitHubURL string
	var curStatus domain.PostStatus
	var curHidden bool
	err = tx.QueryRow(ctx, `
		SELECT board_id, title, description, status, github_url, is_hidden
		FROM posts
		WHERE id = $1 AND workspace_id = $2
		FOR UPDATE
	`, params.PostID, params.WorkspaceID).Scan(
		&curBoardID, &curTitle, &curDesc, &curStatus, &curGitHubURL, &curHidden,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PostItem{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PostItem{}, fmt.Errorf("postgres: lock post for admin update: %w", err)
	}

	newBoardID := curBoardID
	if params.BoardID != nil && *params.BoardID != curBoardID {
		var exists bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM boards WHERE id = $1 AND workspace_id = $2)
		`, *params.BoardID, params.WorkspaceID).Scan(&exists)
		if err != nil {
			return domain.PostItem{}, fmt.Errorf("postgres: verify target board: %w", err)
		}
		if !exists {
			return domain.PostItem{}, domain.ErrNotFound
		}
		newBoardID = *params.BoardID
	}

	newTitle := curTitle
	if params.Title != nil {
		newTitle = *params.Title
	}
	newDesc := curDesc
	if params.Description != nil {
		newDesc = *params.Description
	}
	newStatus := curStatus
	if params.Status != nil {
		newStatus = *params.Status
	}
	newGitHubURL := curGitHubURL
	if params.GitHubURL != nil {
		newGitHubURL = *params.GitHubURL
	}
	newHidden := curHidden
	if params.IsHidden != nil {
		newHidden = *params.IsHidden
	}

	if _, err := tx.Exec(ctx, `
		UPDATE posts
		SET board_id = $3,
		    title = $4,
		    description = $5,
		    status = $6,
		    github_url = $7,
		    is_hidden = $8,
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
	`, params.PostID, params.WorkspaceID, newBoardID, newTitle, newDesc, newStatus, newGitHubURL, newHidden); err != nil {
		return domain.PostItem{}, fmt.Errorf("postgres: update post: %w", err)
	}

	if newStatus != curStatus && newStatus.TriggersVoterEmail() {
		payloadBytes, err := json.Marshal(domain.PostStatusNotificationPayload{
			WorkspaceID: params.WorkspaceID,
			PostID:      params.PostID,
			OldStatus:   curStatus,
			NewStatus:   newStatus,
		})
		if err != nil {
			return domain.PostItem{}, fmt.Errorf("postgres: marshal status notification job: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO background_jobs (job_type, payload, status)
			VALUES ($1, $2, $3)
		`, domain.JobTypePostStatusNotification, payloadBytes, domain.JobStatusPending); err != nil {
			return domain.PostItem{}, fmt.Errorf("postgres: enqueue status notification job: %w", err)
		}
	}

	updated, err := r.fetchPostItem(ctx, tx, params.WorkspaceID, &params.PostID, "", viewerID, false)
	if err != nil {
		return domain.PostItem{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.PostItem{}, fmt.Errorf("postgres: commit update post tx: %w", err)
	}
	return updated, nil
}

// Merge atomically merges sourcePostID into targetPostID within workspaceID, transferring unique voters
// without duplication and updating target vote_count accurately.
func (r *PostRepo) Merge(ctx context.Context, workspaceID, sourcePostID, targetPostID uuid.UUID, viewerID *uuid.UUID) (domain.MergePostResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.MergePostResult{}, fmt.Errorf("postgres: begin merge tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock both post rows in deterministic UUID order to prevent deadlocks under concurrent operations.
	rows, err := tx.Query(ctx, `
		SELECT id, merged_into_id
		FROM posts
		WHERE workspace_id = $1 AND id IN ($2, $3)
		ORDER BY id ASC
		FOR UPDATE
	`, workspaceID, sourcePostID, targetPostID)
	if err != nil {
		return domain.MergePostResult{}, fmt.Errorf("postgres: lock posts for merge: %w", err)
	}
	found := 0
	var alreadyMerged bool
	for rows.Next() {
		var id uuid.UUID
		var mergedInto *uuid.UUID
		if err := rows.Scan(&id, &mergedInto); err != nil {
			rows.Close()
			return domain.MergePostResult{}, fmt.Errorf("postgres: scan locked posts for merge: %w", err)
		}
		found++
		if mergedInto != nil {
			alreadyMerged = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return domain.MergePostResult{}, fmt.Errorf("postgres: iterate locked posts for merge: %w", err)
	}
	if found != 2 {
		return domain.MergePostResult{}, domain.ErrNotFound
	}
	if alreadyMerged {
		return domain.MergePostResult{}, domain.ErrPostMerged
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO votes (post_id, user_id, workspace_id, created_at)
		SELECT $1, user_id, workspace_id, created_at
		FROM votes
		WHERE post_id = $2 AND workspace_id = $3
		ON CONFLICT (post_id, user_id) DO NOTHING
	`, targetPostID, sourcePostID, workspaceID)
	if err != nil {
		return domain.MergePostResult{}, fmt.Errorf("postgres: transfer unique votes: %w", err)
	}
	transferred := int(tag.RowsAffected())

	if _, err := tx.Exec(ctx, `
		DELETE FROM votes
		WHERE post_id = $1 AND workspace_id = $2
	`, sourcePostID, workspaceID); err != nil {
		return domain.MergePostResult{}, fmt.Errorf("postgres: clear source post votes: %w", err)
	}

	// Flatten any previously merged posts that pointed at sourcePostID so there are no multi-hop merge chains.
	if _, err := tx.Exec(ctx, `
		UPDATE posts
		SET merged_into_id = $1, updated_at = NOW()
		WHERE workspace_id = $2 AND merged_into_id = $3
	`, targetPostID, workspaceID, sourcePostID); err != nil {
		return domain.MergePostResult{}, fmt.Errorf("postgres: flatten merged post chain: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE posts
		SET merged_into_id = $1,
		    status = $2,
		    vote_count = 0,
		    updated_at = NOW()
		WHERE id = $3 AND workspace_id = $4
	`, targetPostID, domain.PostStatusClosed, sourcePostID, workspaceID); err != nil {
		return domain.MergePostResult{}, fmt.Errorf("postgres: mark source post merged: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE posts
		SET vote_count = (SELECT COUNT(*) FROM votes WHERE post_id = $1 AND workspace_id = $2),
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
	`, targetPostID, workspaceID); err != nil {
		return domain.MergePostResult{}, fmt.Errorf("postgres: recalculate target vote_count: %w", err)
	}

	targetItem, err := r.fetchPostItem(ctx, tx, workspaceID, &targetPostID, "", viewerID, false)
	if err != nil {
		return domain.MergePostResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.MergePostResult{}, fmt.Errorf("postgres: commit merge tx: %w", err)
	}
	return domain.MergePostResult{
		TargetPost:       targetItem,
		MergedPostID:     sourcePostID,
		TransferredVotes: transferred,
	}, nil
}

// Delete hard-deletes a post strictly scoped to workspaceID.
func (r *PostRepo) Delete(ctx context.Context, workspaceID, postID uuid.UUID) error {
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM posts
		WHERE id = $1 AND workspace_id = $2
	`, postID, workspaceID)
	if err != nil {
		return fmt.Errorf("postgres: delete post: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (r *PostRepo) fetchPostItem(
	ctx context.Context,
	qr queryRower,
	workspaceID uuid.UUID,
	postID *uuid.UUID,
	postSlug string,
	viewerID *uuid.UUID,
	publicOnly bool,
) (domain.PostItem, error) {
	var viewerParam any
	if viewerID != nil {
		viewerParam = *viewerID
	}

	var filterClause string
	var lookupArg any
	if postID != nil {
		filterClause = "p.id = $3"
		lookupArg = *postID
	} else {
		filterClause = "p.slug = $3"
		lookupArg = postSlug
	}
	if publicOnly {
		filterClause += " AND b.is_public = TRUE AND p.is_hidden = FALSE"
	}

	query := fmt.Sprintf(`
		SELECT p.id, p.workspace_id, p.board_id, b.name, b.slug,
		       u.id, u.name, u.avatar_url,
		       EXISTS (
		           SELECT 1 FROM workspace_members wm
		           WHERE wm.workspace_id = p.workspace_id AND wm.user_id = p.author_id
		       ) AS author_is_admin,
		       p.title, p.slug, p.description, p.status, p.github_url, p.is_hidden,
		       p.vote_count, p.comment_count,
		       CASE
		           WHEN $2::UUID IS NOT NULL AND EXISTS (
		               SELECT 1 FROM votes v
		               WHERE v.post_id = p.id AND v.user_id = $2::UUID AND v.workspace_id = p.workspace_id
		           ) THEN TRUE
		           ELSE FALSE
		       END AS viewer_voted,
		       p.merged_into_id, COALESCE(mp.slug, ''), COALESCE(mp.title, ''),
		       p.created_at, p.updated_at
		FROM posts p
		JOIN boards b ON b.id = p.board_id AND b.workspace_id = p.workspace_id
		JOIN users u ON u.id = p.author_id
		LEFT JOIN posts mp ON mp.id = p.merged_into_id AND mp.workspace_id = p.workspace_id
		WHERE p.workspace_id = $1 AND %s
	`, filterClause)

	var item domain.PostItem
	err := qr.QueryRow(ctx, query, workspaceID, viewerParam, lookupArg).Scan(
		&item.ID, &item.WorkspaceID, &item.BoardID, &item.BoardName, &item.BoardSlug,
		&item.Author.ID, &item.Author.Name, &item.Author.AvatarURL, &item.Author.IsAdmin,
		&item.Title, &item.Slug, &item.Description, &item.Status, &item.GitHubURL, &item.IsHidden,
		&item.VoteCount, &item.CommentCount, &item.ViewerVoted,
		&item.MergedIntoID, &item.MergedIntoSlug, &item.MergedIntoTitle,
		&item.CreatedAt, &item.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PostItem{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PostItem{}, fmt.Errorf("postgres: fetch post item: %w", err)
	}
	return item, nil
}

func (r *PostRepo) hydratePostDetail(ctx context.Context, post domain.PostItem, includeInternal bool) (domain.PostDetail, error) {
	attRows, err := r.pool.Query(ctx, `
		SELECT id, workspace_id, post_id, r2_key, public_url, content_type, size_bytes, created_at
		FROM post_attachments
		WHERE workspace_id = $1 AND post_id = $2
		ORDER BY created_at ASC
	`, post.WorkspaceID, post.ID)
	if err != nil {
		return domain.PostDetail{}, fmt.Errorf("postgres: list post attachments: %w", err)
	}
	defer attRows.Close()

	attachments := make([]domain.PostAttachment, 0)
	for attRows.Next() {
		var a domain.PostAttachment
		if err := attRows.Scan(
			&a.ID, &a.WorkspaceID, &a.PostID, &a.R2Key, &a.PublicURL, &a.ContentType, &a.SizeBytes, &a.CreatedAt,
		); err != nil {
			return domain.PostDetail{}, fmt.Errorf("postgres: scan post attachment: %w", err)
		}
		attachments = append(attachments, a)
	}
	if err := attRows.Err(); err != nil {
		return domain.PostDetail{}, fmt.Errorf("postgres: iterate post attachments: %w", err)
	}

	commentQuery := `
		SELECT c.id, c.workspace_id, c.post_id,
		       u.id, u.name, u.avatar_url,
		       EXISTS (
		           SELECT 1 FROM workspace_members wm
		           WHERE wm.workspace_id = c.workspace_id AND wm.user_id = c.author_id
		       ) AS author_is_admin,
		       c.body, c.is_internal, c.created_at
		FROM comments c
		JOIN users u ON u.id = c.author_id
		WHERE c.workspace_id = $1 AND c.post_id = $2
	`
	if !includeInternal {
		commentQuery += " AND c.is_internal = FALSE"
	}
	commentQuery += " ORDER BY c.created_at ASC, c.id ASC"

	commentRows, err := r.pool.Query(ctx, commentQuery, post.WorkspaceID, post.ID)
	if err != nil {
		return domain.PostDetail{}, fmt.Errorf("postgres: list post comments: %w", err)
	}
	defer commentRows.Close()

	comments := make([]domain.CommentItem, 0)
	for commentRows.Next() {
		var c domain.CommentItem
		if err := commentRows.Scan(
			&c.ID, &c.WorkspaceID, &c.PostID,
			&c.Author.ID, &c.Author.Name, &c.Author.AvatarURL, &c.Author.IsAdmin,
			&c.Body, &c.IsInternal, &c.CreatedAt,
		); err != nil {
			return domain.PostDetail{}, fmt.Errorf("postgres: scan comment: %w", err)
		}
		comments = append(comments, c)
	}
	if err := commentRows.Err(); err != nil {
		return domain.PostDetail{}, fmt.Errorf("postgres: iterate comments: %w", err)
	}

	return domain.PostDetail{
		Post:        post,
		Attachments: attachments,
		Comments:    comments,
	}, nil
}

func escapeLikePattern(s string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(s)
}

func randomHexSuffix(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func truncateSlug(slug string, maxLen int) string {
	if len(slug) <= maxLen {
		return slug
	}
	trimmed := strings.TrimRight(slug[:maxLen], "-")
	if trimmed == "" {
		return "post"
	}
	return trimmed
}
