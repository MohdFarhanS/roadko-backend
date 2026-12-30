package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
)

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ChangelogRepo implements repository.ChangelogRepository using pgxpool with strict workspace_id isolation.
type ChangelogRepo struct {
	pool *pgxpool.Pool
}

// NewChangelogRepo creates a PostgreSQL-backed ChangelogRepository.
func NewChangelogRepo(pool *pgxpool.Pool) *ChangelogRepo {
	return &ChangelogRepo{pool: pool}
}

// List returns cursor-paginated changelogs scoped to filter.WorkspaceID.
// When filter.PublicOnly is true, only published entries (published_at IS NOT NULL AND published_at <= NOW()) are returned.
func (r *ChangelogRepo) List(ctx context.Context, filter repository.ChangelogListFilter) (repository.ChangelogListPage, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}

	args := []any{filter.WorkspaceID}
	nextArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	var where strings.Builder
	where.WriteString("WHERE c.workspace_id = $1")

	var sortExpr string
	if filter.PublicOnly {
		where.WriteString(" AND c.published_at IS NOT NULL AND c.published_at <= NOW()")
		sortExpr = "c.published_at"
	} else {
		switch filter.Status {
		case "draft":
			where.WriteString(" AND c.published_at IS NULL")
		case "published":
			where.WriteString(" AND c.published_at IS NOT NULL")
		}
		sortExpr = "COALESCE(c.published_at, c.created_at)"
	}

	if lbl := strings.TrimSpace(filter.Label); lbl != "" {
		where.WriteString(" AND " + nextArg(lbl) + " = ANY(c.labels)")
	}

	if filter.Cursor != nil {
		tRef := nextArg(filter.Cursor.SortTime)
		idRef := nextArg(filter.Cursor.ID)
		fmt.Fprintf(&where, " AND (%s, c.id) < (%s, %s)", sortExpr, tRef, idRef)
	}

	limitRef := nextArg(limit + 1)

	query := fmt.Sprintf(`
		SELECT c.id, c.workspace_id, c.title, c.slug, c.content_md, c.cover_image_url,
		       c.labels, c.published_at, c.created_at,
		       %s AS sort_time
		FROM changelogs c
		%s
		ORDER BY %s DESC, c.id DESC
		LIMIT %s
	`, sortExpr, where.String(), sortExpr, limitRef)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return repository.ChangelogListPage{}, fmt.Errorf("postgres: list changelogs: %w", err)
	}
	defer rows.Close()

	now := time.Now().UTC()
	items := make([]domain.ChangelogItem, 0, limit)
	sortTimes := make([]time.Time, 0, limit)
	for rows.Next() {
		var item domain.ChangelogItem
		var sortTime time.Time
		if err := rows.Scan(
			&item.ID, &item.WorkspaceID, &item.Title, &item.Slug, &item.ContentMD,
			&item.CoverImageURL, &item.Labels, &item.PublishedAt, &item.CreatedAt,
			&sortTime,
		); err != nil {
			return repository.ChangelogListPage{}, fmt.Errorf("postgres: scan changelog item: %w", err)
		}
		if item.Labels == nil {
			item.Labels = []string{}
		}
		item.IsPublished = item.PublishedAt != nil && !item.PublishedAt.After(now)
		item.LinkedPosts = []domain.LinkedPostSummary{}
		items = append(items, item)
		sortTimes = append(sortTimes, sortTime)
	}
	if err := rows.Err(); err != nil {
		return repository.ChangelogListPage{}, fmt.Errorf("postgres: iterate changelogs: %w", err)
	}

	page := repository.ChangelogListPage{
		Items: items,
	}
	if len(items) > limit {
		page.HasNext = true
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = &repository.ChangelogCursor{
			SortTime: sortTimes[limit-1],
			ID:       last.ID,
		}
	}

	if len(page.Items) > 0 {
		ids := make([]uuid.UUID, len(page.Items))
		for i, it := range page.Items {
			ids[i] = it.ID
		}
		linksMap, err := r.fetchLinkedPostsBatch(ctx, r.pool, filter.WorkspaceID, ids, filter.PublicOnly)
		if err != nil {
			return repository.ChangelogListPage{}, err
		}
		for i := range page.Items {
			if linked, ok := linksMap[page.Items[i].ID]; ok {
				page.Items[i].LinkedPosts = linked
			}
		}
	}

	return page, nil
}

// FindPublicBySlug fetches a single published changelog entry by slug for workspaceID.
func (r *ChangelogRepo) FindPublicBySlug(ctx context.Context, workspaceID uuid.UUID, slug string) (domain.ChangelogItem, error) {
	var item domain.ChangelogItem
	err := r.pool.QueryRow(ctx, `
		SELECT id, workspace_id, title, slug, content_md, cover_image_url, labels, published_at, created_at
		FROM changelogs
		WHERE workspace_id = $1
		  AND slug = $2
		  AND published_at IS NOT NULL
		  AND published_at <= NOW()
	`, workspaceID, slug).Scan(
		&item.ID, &item.WorkspaceID, &item.Title, &item.Slug, &item.ContentMD,
		&item.CoverImageURL, &item.Labels, &item.PublishedAt, &item.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ChangelogItem{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.ChangelogItem{}, fmt.Errorf("postgres: find public changelog by slug: %w", err)
	}
	if item.Labels == nil {
		item.Labels = []string{}
	}
	item.IsPublished = true
	item.LinkedPosts = []domain.LinkedPostSummary{}

	linksMap, err := r.fetchLinkedPostsBatch(ctx, r.pool, workspaceID, []uuid.UUID{item.ID}, true)
	if err != nil {
		return domain.ChangelogItem{}, err
	}
	if linked, ok := linksMap[item.ID]; ok {
		item.LinkedPosts = linked
	}
	return item, nil
}

// FindAdminByID fetches any changelog entry (draft or published) scoped to workspaceID.
func (r *ChangelogRepo) FindAdminByID(ctx context.Context, workspaceID, changelogID uuid.UUID) (domain.ChangelogItem, error) {
	return r.findAdminByID(ctx, r.pool, workspaceID, changelogID)
}

func (r *ChangelogRepo) findAdminByID(ctx context.Context, q rowQuerier, workspaceID, changelogID uuid.UUID) (domain.ChangelogItem, error) {
	var item domain.ChangelogItem
	err := q.QueryRow(ctx, `
		SELECT id, workspace_id, title, slug, content_md, cover_image_url, labels, published_at, created_at
		FROM changelogs
		WHERE id = $1 AND workspace_id = $2
	`, changelogID, workspaceID).Scan(
		&item.ID, &item.WorkspaceID, &item.Title, &item.Slug, &item.ContentMD,
		&item.CoverImageURL, &item.Labels, &item.PublishedAt, &item.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ChangelogItem{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.ChangelogItem{}, fmt.Errorf("postgres: find admin changelog by id: %w", err)
	}
	if item.Labels == nil {
		item.Labels = []string{}
	}
	item.IsPublished = item.PublishedAt != nil && !item.PublishedAt.After(time.Now().UTC())
	item.LinkedPosts = []domain.LinkedPostSummary{}

	linksMap, err := r.fetchLinkedPostsBatch(ctx, q, workspaceID, []uuid.UUID{item.ID}, false)
	if err != nil {
		return domain.ChangelogItem{}, err
	}
	if linked, ok := linksMap[item.ID]; ok {
		item.LinkedPosts = linked
	}
	return item, nil
}

// Create atomically validates tenant-scoped linkedPostIDs, inserts a changelog with a unique slug, and writes changelog_posts links.
func (r *ChangelogRepo) Create(ctx context.Context, entry domain.Changelog, linkedPostIDs []uuid.UUID) (domain.ChangelogItem, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.ChangelogItem{}, fmt.Errorf("postgres: begin create changelog tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if entry.ID == uuid.Nil {
		entry.ID = uuid.New()
	}
	if entry.Labels == nil {
		entry.Labels = []string{}
	}

	if err := verifyWorkspacePostsExist(ctx, tx, entry.WorkspaceID, linkedPostIDs); err != nil {
		return domain.ChangelogItem{}, err
	}

	baseSlug := entry.Slug
	if baseSlug == "" {
		baseSlug = "release"
	}

	var insertedID uuid.UUID
	for attempt := range 6 {
		candidateSlug := baseSlug
		if attempt > 0 {
			suffix, randErr := randomHexSuffix(3)
			if randErr != nil {
				return domain.ChangelogItem{}, fmt.Errorf("postgres: generate changelog slug suffix: %w", randErr)
			}
			candidateSlug = truncateSlug(baseSlug, 53) + "-" + suffix
		}

		if _, err := tx.Exec(ctx, `SAVEPOINT sp_insert_changelog`); err != nil {
			return domain.ChangelogItem{}, fmt.Errorf("postgres: create changelog savepoint: %w", err)
		}

		err = tx.QueryRow(ctx, `
			INSERT INTO changelogs (id, workspace_id, title, slug, content_md, cover_image_url, labels, published_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			RETURNING id
		`, entry.ID, entry.WorkspaceID, entry.Title, candidateSlug, entry.ContentMD, entry.CoverImageURL, entry.Labels, entry.PublishedAt).Scan(&insertedID)
		if err == nil {
			if _, relErr := tx.Exec(ctx, `RELEASE SAVEPOINT sp_insert_changelog`); relErr != nil {
				return domain.ChangelogItem{}, fmt.Errorf("postgres: release changelog savepoint: %w", relErr)
			}
			break
		}
		if isUniqueViolation(err) {
			if _, rbErr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT sp_insert_changelog`); rbErr != nil {
				return domain.ChangelogItem{}, fmt.Errorf("postgres: rollback changelog savepoint: %w", rbErr)
			}
			continue
		}
		return domain.ChangelogItem{}, fmt.Errorf("postgres: insert changelog: %w", err)
	}
	if insertedID == uuid.Nil {
		return domain.ChangelogItem{}, domain.ErrConflict
	}

	for _, pid := range linkedPostIDs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO changelog_posts (changelog_id, post_id)
			VALUES ($1, $2)
			ON CONFLICT (changelog_id, post_id) DO NOTHING
		`, insertedID, pid); err != nil {
			return domain.ChangelogItem{}, fmt.Errorf("postgres: link changelog post: %w", err)
		}
	}

	created, err := r.findAdminByID(ctx, tx, entry.WorkspaceID, insertedID)
	if err != nil {
		return domain.ChangelogItem{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.ChangelogItem{}, fmt.Errorf("postgres: commit create changelog tx: %w", err)
	}
	return created, nil
}

// Update atomically modifies a changelog entry and optionally replaces its changelog_posts links.
func (r *ChangelogRepo) Update(ctx context.Context, params repository.ChangelogUpdateParams) (domain.ChangelogItem, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.ChangelogItem{}, fmt.Errorf("postgres: begin update changelog tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var current domain.Changelog
	err = tx.QueryRow(ctx, `
		SELECT id, workspace_id, title, slug, content_md, cover_image_url, labels, published_at, created_at
		FROM changelogs
		WHERE id = $1 AND workspace_id = $2
		FOR UPDATE
	`, params.ChangelogID, params.WorkspaceID).Scan(
		&current.ID, &current.WorkspaceID, &current.Title, &current.Slug, &current.ContentMD,
		&current.CoverImageURL, &current.Labels, &current.PublishedAt, &current.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ChangelogItem{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.ChangelogItem{}, fmt.Errorf("postgres: lock changelog for update: %w", err)
	}

	if params.Title != nil {
		current.Title = *params.Title
	}
	if params.ContentMD != nil {
		current.ContentMD = *params.ContentMD
	}
	if params.CoverImageURL != nil {
		current.CoverImageURL = *params.CoverImageURL
	}
	if params.Labels != nil {
		current.Labels = *params.Labels
	}
	if current.Labels == nil {
		current.Labels = []string{}
	}
	if params.SetPublishedAt {
		current.PublishedAt = params.PublishedAt
	}

	if params.ReplacePostLinks {
		if err := verifyWorkspacePostsExist(ctx, tx, params.WorkspaceID, params.LinkedPostIDs); err != nil {
			return domain.ChangelogItem{}, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM changelog_posts WHERE changelog_id = $1`, params.ChangelogID); err != nil {
			return domain.ChangelogItem{}, fmt.Errorf("postgres: clear changelog_posts: %w", err)
		}
		for _, pid := range params.LinkedPostIDs {
			if _, err := tx.Exec(ctx, `
				INSERT INTO changelog_posts (changelog_id, post_id)
				VALUES ($1, $2)
				ON CONFLICT (changelog_id, post_id) DO NOTHING
			`, params.ChangelogID, pid); err != nil {
				return domain.ChangelogItem{}, fmt.Errorf("postgres: re-insert changelog_posts: %w", err)
			}
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE changelogs
		SET title = $3,
		    content_md = $4,
		    cover_image_url = $5,
		    labels = $6,
		    published_at = $7
		WHERE id = $1 AND workspace_id = $2
	`, params.ChangelogID, params.WorkspaceID, current.Title, current.ContentMD, current.CoverImageURL, current.Labels, current.PublishedAt); err != nil {
		return domain.ChangelogItem{}, fmt.Errorf("postgres: update changelog: %w", err)
	}

	updated, err := r.findAdminByID(ctx, tx, params.WorkspaceID, params.ChangelogID)
	if err != nil {
		return domain.ChangelogItem{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.ChangelogItem{}, fmt.Errorf("postgres: commit update changelog tx: %w", err)
	}
	return updated, nil
}

// Delete removes a changelog entry scoped to workspaceID (cascading changelog_posts).
func (r *ChangelogRepo) Delete(ctx context.Context, workspaceID, changelogID uuid.UUID) error {
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM changelogs
		WHERE id = $1 AND workspace_id = $2
	`, changelogID, workspaceID)
	if err != nil {
		return fmt.Errorf("postgres: delete changelog: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func verifyWorkspacePostsExist(ctx context.Context, tx pgx.Tx, workspaceID uuid.UUID, postIDs []uuid.UUID) error {
	if len(postIDs) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM posts
		WHERE workspace_id = $1 AND id = ANY($2)
	`, workspaceID, postIDs).Scan(&count)
	if err != nil {
		return fmt.Errorf("postgres: verify linked posts ownership: %w", err)
	}
	if count != len(postIDs) {
		return domain.ErrInvalidLinkedPost
	}
	return nil
}

func (r *ChangelogRepo) fetchLinkedPostsBatch(
	ctx context.Context,
	q rowQuerier,
	workspaceID uuid.UUID,
	changelogIDs []uuid.UUID,
	publicOnly bool,
) (map[uuid.UUID][]domain.LinkedPostSummary, error) {
	result := make(map[uuid.UUID][]domain.LinkedPostSummary, len(changelogIDs))
	if len(changelogIDs) == 0 {
		return result, nil
	}

	extraFilter := ""
	if publicOnly {
		extraFilter = " AND b.is_public = TRUE AND p.is_hidden = FALSE"
	}

	query := fmt.Sprintf(`
		SELECT cp.changelog_id, p.id, p.board_id, b.slug, p.title, p.slug, p.status, p.vote_count
		FROM changelog_posts cp
		JOIN posts p ON p.id = cp.post_id
		JOIN boards b ON b.id = p.board_id AND b.workspace_id = p.workspace_id
		WHERE cp.changelog_id = ANY($1)
		  AND p.workspace_id = $2
		  %s
		ORDER BY p.vote_count DESC, p.created_at DESC
	`, extraFilter)

	rows, err := q.Query(ctx, query, changelogIDs, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("postgres: batch fetch changelog linked posts: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var cid uuid.UUID
		var summary domain.LinkedPostSummary
		if err := rows.Scan(
			&cid, &summary.ID, &summary.BoardID, &summary.BoardSlug,
			&summary.Title, &summary.Slug, &summary.Status, &summary.VoteCount,
		); err != nil {
			return nil, fmt.Errorf("postgres: scan linked post summary: %w", err)
		}
		result[cid] = append(result[cid], summary)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: iterate linked post summaries: %w", err)
	}
	return result, nil
}
