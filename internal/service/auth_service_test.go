package service_test

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/mailer"
	"github.com/roadko/roadko-backend/internal/service"
)

type memUserRepo struct {
	users map[uuid.UUID]domain.User
}

func newMemUserRepo() *memUserRepo {
	return &memUserRepo{users: make(map[uuid.UUID]domain.User)}
}

func (r *memUserRepo) FindByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	u, ok := r.users[id]
	if !ok {
		return domain.User{}, domain.ErrNotFound
	}
	return u, nil
}

func (r *memUserRepo) UpsertByEmail(_ context.Context, email, defaultName string, verifiedAt time.Time) (domain.User, error) {
	for id, u := range r.users {
		if u.Email == email {
			u.EmailVerifiedAt = &verifiedAt
			r.users[id] = u
			return u, nil
		}
	}
	u := domain.User{
		ID:              uuid.New(),
		Email:           email,
		Name:            defaultName,
		EmailVerifiedAt: &verifiedAt,
		CreatedAt:       verifiedAt,
	}
	r.users[u.ID] = u
	return u, nil
}

func (r *memUserRepo) UpsertByGoogle(_ context.Context, sub, email, name, avatarURL string, verifiedAt time.Time) (domain.User, error) {
	for id, u := range r.users {
		if (u.GoogleSub != nil && *u.GoogleSub == sub) || u.Email == email {
			u.GoogleSub = &sub
			if u.Name == "" {
				u.Name = name
			}
			if u.AvatarURL == "" {
				u.AvatarURL = avatarURL
			}
			u.EmailVerifiedAt = &verifiedAt
			r.users[id] = u
			return u, nil
		}
	}
	u := domain.User{
		ID:              uuid.New(),
		Email:           email,
		Name:            name,
		AvatarURL:       avatarURL,
		GoogleSub:       &sub,
		EmailVerifiedAt: &verifiedAt,
		CreatedAt:       verifiedAt,
	}
	r.users[u.ID] = u
	return u, nil
}

type memMagicLinkRepo struct {
	byHash map[string]domain.MagicLinkToken
}

func newMemMagicLinkRepo() *memMagicLinkRepo {
	return &memMagicLinkRepo{byHash: make(map[string]domain.MagicLinkToken)}
}

func (r *memMagicLinkRepo) Create(_ context.Context, token domain.MagicLinkToken) error {
	r.byHash[token.TokenHash] = token
	return nil
}

func (r *memMagicLinkRepo) ConsumeByHash(_ context.Context, tokenHash string) (domain.MagicLinkToken, error) {
	t, ok := r.byHash[tokenHash]
	if !ok || t.UsedAt != nil || !t.ExpiresAt.After(time.Now().UTC()) {
		return domain.MagicLinkToken{}, domain.ErrInvalidToken
	}
	now := time.Now().UTC()
	t.UsedAt = &now
	r.byHash[tokenHash] = t
	return t, nil
}

type memMailer struct {
	sent []mailer.MagicLinkEmail
}

func (m *memMailer) SendMagicLink(_ context.Context, msg mailer.MagicLinkEmail) error {
	m.sent = append(m.sent, msg)
	return nil
}

func (m *memMailer) SendPostStatusUpdate(_ context.Context, _ mailer.PostStatusEmail) error {
	return nil
}

type stubGoogleVerifier struct {
	identity auth.GoogleIdentity
	err      error
}

func (v stubGoogleVerifier) VerifyIDToken(_ context.Context, _ string) (auth.GoogleIdentity, error) {
	return v.identity, v.err
}

func TestAuthService_MagicLinkLifecycleAndValidation(t *testing.T) {
	users := newMemUserRepo()
	magic := newMemMagicLinkRepo()
	wsRepo := newMemWorkspaceRepo()
	ml := &memMailer{}
	tokens, err := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", 7*24*time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}

	svc := service.NewAuthService(service.AuthServiceDeps{
		Users:        users,
		MagicLinks:   magic,
		Workspaces:   wsRepo,
		Tokens:       tokens,
		Mailer:       ml,
		AppBaseURL:   "https://roadko.com",
		MagicLinkTTL: 15 * time.Minute,
	})

	// Reject invalid email and open-redirect URL
	if _, err := svc.RequestMagicLink(context.Background(), "not-an-email", "https://evil.com"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for bad email/redirect, got %v", err)
	}
	if _, err := svc.RequestMagicLink(context.Background(), "ok@acme.com", "//evil.com"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for protocol-relative redirect, got %v", err)
	}

	// Happy path request
	ttlSec, err := svc.RequestMagicLink(context.Background(), "Founder@Acme.com", "/app/acme")
	if err != nil {
		t.Fatalf("RequestMagicLink: %v", err)
	}
	if ttlSec != 900 || len(ml.sent) != 1 {
		t.Fatalf("expected 900s ttl and 1 sent email, got ttl=%d sent=%d", ttlSec, len(ml.sent))
	}

	parsedURL, err := url.Parse(ml.sent[0].LoginURL)
	if err != nil {
		t.Fatalf("parse login url: %v", err)
	}
	rawToken := parsedURL.Query().Get("token")
	if rawToken == "" {
		t.Fatalf("missing token query param in %q", ml.sent[0].LoginURL)
	}

	// Verify once succeeds and returns valid JWT
	res, err := svc.VerifyMagicLink(context.Background(), rawToken)
	if err != nil {
		t.Fatalf("VerifyMagicLink: %v", err)
	}
	if res.RedirectTo != "/app/acme" || res.User.Email != "founder@acme.com" {
		t.Fatalf("unexpected verify result: %+v", res)
	}
	claims, err := tokens.Verify(res.AccessToken)
	if err != nil || claims.UserID != res.User.ID {
		t.Fatalf("issued jwt failed verification: %v", err)
	}

	// Reusing single-use token must fail
	if _, err := svc.VerifyMagicLink(context.Background(), rawToken); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken on token replay, got %v", err)
	}
}

func TestAuthService_GoogleAuth(t *testing.T) {
	users := newMemUserRepo()
	magic := newMemMagicLinkRepo()
	wsRepo := newMemWorkspaceRepo()
	tokens, _ := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", 7*24*time.Hour)

	svc := service.NewAuthService(service.AuthServiceDeps{
		Users:      users,
		MagicLinks: magic,
		Workspaces: wsRepo,
		Tokens:     tokens,
		GoogleVerifier: stubGoogleVerifier{
			identity: auth.GoogleIdentity{
				Sub:           "g-sub-1",
				Email:         "dev@acme.com",
				EmailVerified: true,
				Name:          "Dev",
				AvatarURL:     "https://img.test/a.png",
			},
		},
		Mailer:     &memMailer{},
		AppBaseURL: "https://roadko.com",
	})

	res, err := svc.AuthenticateGoogle(context.Background(), "fake-valid-id-token")
	if err != nil {
		t.Fatalf("AuthenticateGoogle: %v", err)
	}
	if res.User.Email != "dev@acme.com" || res.AccessToken == "" {
		t.Fatalf("unexpected google auth result: %+v", res)
	}

	me, err := svc.GetMe(context.Background(), res.User.ID)
	if err != nil || me.User.ID != res.User.ID {
		t.Fatalf("GetMe failed: %v", err)
	}
}
