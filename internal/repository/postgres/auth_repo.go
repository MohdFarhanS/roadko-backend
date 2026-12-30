package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roadko/roadko-backend/internal/domain"
)

const pgUniqueViolationCode = "23505"

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolationCode
}

// UserRepo implements repository.UserRepository using pgxpool.
type UserRepo struct {
	pool *pgxpool.Pool
}

// NewUserRepo creates a PostgreSQL-backed UserRepository.
func NewUserRepo(pool *pgxpool.Pool) *UserRepo {
	return &UserRepo{pool: pool}
}

// FindByID fetches a user by UUID.
func (r *UserRepo) FindByID(ctx context.Context, id uuid.UUID) (domain.User, error) {
	var u domain.User
	err := r.pool.QueryRow(ctx, `
		SELECT id, email, name, avatar_url, google_sub, email_verified_at, created_at
		FROM users
		WHERE id = $1
	`, id).Scan(&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.GoogleSub, &u.EmailVerifiedAt, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("postgres: find user by id: %w", err)
	}
	return u, nil
}

// UpsertByEmail creates or updates a verified user from a magic-link email sign-in.
func (r *UserRepo) UpsertByEmail(ctx context.Context, email, defaultName string, verifiedAt time.Time) (domain.User, error) {
	var u domain.User
	err := r.pool.QueryRow(ctx, `
		INSERT INTO users (id, email, name, email_verified_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (email) DO UPDATE
		SET email_verified_at = COALESCE(users.email_verified_at, EXCLUDED.email_verified_at),
		    name = CASE WHEN users.name = '' THEN EXCLUDED.name ELSE users.name END
		RETURNING id, email, name, avatar_url, google_sub, email_verified_at, created_at
	`, uuid.New(), email, defaultName, verifiedAt).Scan(
		&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.GoogleSub, &u.EmailVerifiedAt, &u.CreatedAt,
	)
	if err != nil {
		return domain.User{}, fmt.Errorf("postgres: upsert user by email: %w", err)
	}
	return u, nil
}

// UpsertByGoogle finds or creates a user for a verified Google OAuth identity, linking by email if needed.
func (r *UserRepo) UpsertByGoogle(ctx context.Context, sub, email, name, avatarURL string, verifiedAt time.Time) (domain.User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.User{}, fmt.Errorf("postgres: begin upsert google tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var u domain.User
	// 1. Try existing user by google_sub
	err = tx.QueryRow(ctx, `
		UPDATE users
		SET name = CASE WHEN name = '' THEN $2 ELSE name END,
		    avatar_url = CASE WHEN avatar_url = '' THEN $3 ELSE avatar_url END,
		    email_verified_at = COALESCE(email_verified_at, $4)
		WHERE google_sub = $1
		RETURNING id, email, name, avatar_url, google_sub, email_verified_at, created_at
	`, sub, name, avatarURL, verifiedAt).Scan(
		&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.GoogleSub, &u.EmailVerifiedAt, &u.CreatedAt,
	)
	if err == nil {
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return domain.User{}, fmt.Errorf("postgres: commit google sub update: %w", commitErr)
		}
		return u, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, fmt.Errorf("postgres: update user by google_sub: %w", err)
	}

	// 2. Insert or link by verified email
	err = tx.QueryRow(ctx, `
		INSERT INTO users (id, email, name, avatar_url, google_sub, email_verified_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (email) DO UPDATE
		SET google_sub = COALESCE(users.google_sub, EXCLUDED.google_sub),
		    name = CASE WHEN users.name = '' THEN EXCLUDED.name ELSE users.name END,
		    avatar_url = CASE WHEN users.avatar_url = '' THEN EXCLUDED.avatar_url ELSE users.avatar_url END,
		    email_verified_at = COALESCE(users.email_verified_at, EXCLUDED.email_verified_at)
		RETURNING id, email, name, avatar_url, google_sub, email_verified_at, created_at
	`, uuid.New(), email, name, avatarURL, sub, verifiedAt).Scan(
		&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.GoogleSub, &u.EmailVerifiedAt, &u.CreatedAt,
	)
	if err != nil {
		return domain.User{}, fmt.Errorf("postgres: upsert user by google email: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.User{}, fmt.Errorf("postgres: commit google upsert tx: %w", err)
	}
	return u, nil
}

// MagicLinkRepo implements repository.MagicLinkRepository using pgxpool.
type MagicLinkRepo struct {
	pool *pgxpool.Pool
}

// NewMagicLinkRepo creates a PostgreSQL-backed MagicLinkRepository.
func NewMagicLinkRepo(pool *pgxpool.Pool) *MagicLinkRepo {
	return &MagicLinkRepo{pool: pool}
}

// Create stores a hashed single-use magic link token.
func (r *MagicLinkRepo) Create(ctx context.Context, token domain.MagicLinkToken) error {
	if token.ID == uuid.Nil {
		token.ID = uuid.New()
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO magic_link_tokens (id, email, token_hash, redirect_to, expires_at)
		VALUES ($1, $2, $3, $4, $5)
	`, token.ID, token.Email, token.TokenHash, token.RedirectTo, token.ExpiresAt)
	if err != nil {
		return fmt.Errorf("postgres: insert magic link token: %w", err)
	}
	return nil
}

// ConsumeByHash atomically marks an unexpired, unused magic link token as used and returns it.
func (r *MagicLinkRepo) ConsumeByHash(ctx context.Context, tokenHash string) (domain.MagicLinkToken, error) {
	var t domain.MagicLinkToken
	err := r.pool.QueryRow(ctx, `
		UPDATE magic_link_tokens
		SET used_at = NOW()
		WHERE token_hash = $1
		  AND used_at IS NULL
		  AND expires_at > NOW()
		RETURNING id, email, token_hash, redirect_to, expires_at, used_at, created_at
	`, tokenHash).Scan(&t.ID, &t.Email, &t.TokenHash, &t.RedirectTo, &t.ExpiresAt, &t.UsedAt, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.MagicLinkToken{}, domain.ErrInvalidToken
	}
	if err != nil {
		return domain.MagicLinkToken{}, fmt.Errorf("postgres: consume magic link token: %w", err)
	}
	return t, nil
}
