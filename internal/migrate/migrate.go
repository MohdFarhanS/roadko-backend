package migrate

import (
	"context"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

const createSchemaMigrationsSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version    BIGINT PRIMARY KEY,
	name       TEXT NOT NULL,
	applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
`

// Migration represents a reversible SQL migration pair (<version>_<name>.up.sql and .down.sql).
type Migration struct {
	Version int64
	Name    string
	UpSQL   string
	DownSQL string
}

// Runner applies and rolls back SQL migrations against a PostgreSQL pool.
type Runner struct {
	pool       *pgxpool.Pool
	migrations []Migration
}

// NewRunner parses all .up.sql and .down.sql files from fsys into an ordered migration runner.
func NewRunner(pool *pgxpool.Pool, fsys fs.FS) (*Runner, error) {
	if pool == nil {
		return nil, fmt.Errorf("migrate: database pool is nil")
	}
	if fsys == nil {
		return nil, fmt.Errorf("migrate: migration filesystem is nil")
	}

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("migrate: read migration dir: %w", err)
	}

	byVersion := make(map[int64]*Migration)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		filename := entry.Name()
		var direction string
		var base string
		switch {
		case strings.HasSuffix(filename, ".up.sql"):
			direction = "up"
			base = strings.TrimSuffix(filename, ".up.sql")
		case strings.HasSuffix(filename, ".down.sql"):
			direction = "down"
			base = strings.TrimSuffix(filename, ".down.sql")
		default:
			continue
		}

		versionStr, name, ok := strings.Cut(base, "_")
		if !ok || name == "" {
			return nil, fmt.Errorf("migrate: invalid migration filename %q", filename)
		}
		version, err := strconv.ParseInt(versionStr, 10, 64)
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("migrate: invalid migration version in %q", filename)
		}

		raw, err := fs.ReadFile(fsys, filename)
		if err != nil {
			return nil, fmt.Errorf("migrate: read %q: %w", filename, err)
		}

		m, exists := byVersion[version]
		if !exists {
			m = &Migration{Version: version, Name: name}
			byVersion[version] = m
		} else if m.Name != name {
			return nil, fmt.Errorf("migrate: mismatched names for version %d: %q vs %q", version, m.Name, name)
		}

		if direction == "up" {
			m.UpSQL = string(raw)
		} else {
			m.DownSQL = string(raw)
		}
	}

	migrations := make([]Migration, 0, len(byVersion))
	for _, m := range byVersion {
		if strings.TrimSpace(m.UpSQL) == "" {
			return nil, fmt.Errorf("migrate: version %d (%s) missing up SQL", m.Version, m.Name)
		}
		if strings.TrimSpace(m.DownSQL) == "" {
			return nil, fmt.Errorf("migrate: version %d (%s) missing down SQL", m.Version, m.Name)
		}
		migrations = append(migrations, *m)
	}
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].Version < migrations[j].Version
	})

	return &Runner{
		pool:       pool,
		migrations: migrations,
	}, nil
}

// Up applies all pending migrations in ascending version order.
// It is idempotent and returns the number of newly applied migrations.
func (r *Runner) Up(ctx context.Context) (int, error) {
	if _, err := r.pool.Exec(ctx, createSchemaMigrationsSQL); err != nil {
		return 0, fmt.Errorf("migrate: ensure schema_migrations: %w", err)
	}

	applied, err := r.appliedSet(ctx)
	if err != nil {
		return 0, err
	}

	count := 0
	for _, m := range r.migrations {
		if applied[m.Version] {
			continue
		}

		tx, err := r.pool.Begin(ctx)
		if err != nil {
			return count, fmt.Errorf("migrate: begin up %d: %w", m.Version, err)
		}

		if _, err := tx.Exec(ctx, m.UpSQL); err != nil {
			_ = tx.Rollback(ctx)
			return count, fmt.Errorf("migrate: exec up %d_%s: %w", m.Version, m.Name, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, name) VALUES ($1, $2)`, m.Version, m.Name); err != nil {
			_ = tx.Rollback(ctx)
			return count, fmt.Errorf("migrate: record up %d_%s: %w", m.Version, m.Name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return count, fmt.Errorf("migrate: commit up %d_%s: %w", m.Version, m.Name, err)
		}
		count++
	}

	return count, nil
}

// Down rolls back up to steps applied migrations in descending version order.
// Passing steps <= 0 rolls back all applied migrations.
func (r *Runner) Down(ctx context.Context, steps int) (int, error) {
	if _, err := r.pool.Exec(ctx, createSchemaMigrationsSQL); err != nil {
		return 0, fmt.Errorf("migrate: ensure schema_migrations: %w", err)
	}

	applied, err := r.appliedSet(ctx)
	if err != nil {
		return 0, err
	}

	rolledBack := 0
	for i := len(r.migrations) - 1; i >= 0; i-- {
		if steps > 0 && rolledBack >= steps {
			break
		}
		m := r.migrations[i]
		if !applied[m.Version] {
			continue
		}

		tx, err := r.pool.Begin(ctx)
		if err != nil {
			return rolledBack, fmt.Errorf("migrate: begin down %d: %w", m.Version, err)
		}

		if _, err := tx.Exec(ctx, m.DownSQL); err != nil {
			_ = tx.Rollback(ctx)
			return rolledBack, fmt.Errorf("migrate: exec down %d_%s: %w", m.Version, m.Name, err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM schema_migrations WHERE version = $1`, m.Version); err != nil {
			_ = tx.Rollback(ctx)
			return rolledBack, fmt.Errorf("migrate: delete version %d_%s: %w", m.Version, m.Name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return rolledBack, fmt.Errorf("migrate: commit down %d_%s: %w", m.Version, m.Name, err)
		}
		rolledBack++
	}

	return rolledBack, nil
}

// AppliedVersions returns all applied migration versions in ascending order.
func (r *Runner) AppliedVersions(ctx context.Context) ([]int64, error) {
	if _, err := r.pool.Exec(ctx, createSchemaMigrationsSQL); err != nil {
		return nil, fmt.Errorf("migrate: ensure schema_migrations: %w", err)
	}

	rows, err := r.pool.Query(ctx, `SELECT version FROM schema_migrations ORDER BY version ASC`)
	if err != nil {
		return nil, fmt.Errorf("migrate: query applied versions: %w", err)
	}
	defer rows.Close()

	var versions []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("migrate: scan version: %w", err)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migrate: iterate versions: %w", err)
	}
	return versions, nil
}

func (r *Runner) appliedSet(ctx context.Context) (map[int64]bool, error) {
	versions, err := r.AppliedVersions(ctx)
	if err != nil {
		return nil, err
	}
	set := make(map[int64]bool, len(versions))
	for _, v := range versions {
		set[v] = true
	}
	return set, nil
}
