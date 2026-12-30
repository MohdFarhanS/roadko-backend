package service

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/mailer"
	"github.com/roadko/roadko-backend/internal/repository"
)

// AuthResult is returned after successful Magic Link verification or Google OAuth sign-in.
type AuthResult struct {
	AccessToken string      `json:"access_token"`
	TokenType   string      `json:"token_type"`
	ExpiresIn   int64       `json:"expires_in"`
	RedirectTo  string      `json:"redirect_to,omitempty"`
	User        domain.User `json:"user"`
}

// MeResult represents the authenticated user profile and their workspace memberships.
type MeResult struct {
	User       domain.User                  `json:"user"`
	Workspaces []domain.WorkspaceMembership `json:"workspaces"`
}

// AuthService orchestrates Magic Link authentication, Google OAuth verification, and session issuance.
type AuthService struct {
	users          repository.UserRepository
	magicLinks     repository.MagicLinkRepository
	workspaces     repository.WorkspaceRepository
	tokens         *auth.TokenManager
	googleVerifier auth.GoogleVerifier
	mailer         mailer.Mailer
	appBaseURL     string
	magicLinkTTL   time.Duration
	now            func() time.Time
}

// AuthServiceDeps bundles dependencies required by AuthService.
type AuthServiceDeps struct {
	Users          repository.UserRepository
	MagicLinks     repository.MagicLinkRepository
	Workspaces     repository.WorkspaceRepository
	Tokens         *auth.TokenManager
	GoogleVerifier auth.GoogleVerifier
	Mailer         mailer.Mailer
	AppBaseURL     string
	MagicLinkTTL   time.Duration
}

// NewAuthService creates a new AuthService.
func NewAuthService(deps AuthServiceDeps) *AuthService {
	ttl := deps.MagicLinkTTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	return &AuthService{
		users:          deps.Users,
		magicLinks:     deps.MagicLinks,
		workspaces:     deps.Workspaces,
		tokens:         deps.Tokens,
		googleVerifier: deps.GoogleVerifier,
		mailer:         deps.Mailer,
		appBaseURL:     strings.TrimRight(deps.AppBaseURL, "/"),
		magicLinkTTL:   ttl,
		now:            func() time.Time { return time.Now().UTC() },
	}
}

// RequestMagicLink validates the email, persists a hashed single-use token, and sends the login link.
func (s *AuthService) RequestMagicLink(ctx context.Context, rawEmail, rawRedirectTo string) (int, error) {
	var violations []FieldViolation
	email, ok := validateEmail(rawEmail)
	if !ok {
		violations = append(violations, FieldViolation{
			Field:   "email",
			Message: "Must be a valid email address",
			Code:    "invalid_email",
		})
	}
	redirectTo, ok := validateSafeRedirect(rawRedirectTo)
	if !ok {
		violations = append(violations, FieldViolation{
			Field:   "redirect_to",
			Message: "Must be a relative path starting with '/'",
			Code:    "invalid_redirect",
		})
	}
	if len(violations) > 0 {
		return 0, &ValidationError{Violations: violations}
	}

	rawToken, err := auth.GenerateMagicToken()
	if err != nil {
		return 0, fmt.Errorf("service: generate magic link token: %w", err)
	}

	now := s.now().UTC()
	record := domain.MagicLinkToken{
		ID:         uuid.New(),
		Email:      email,
		TokenHash:  auth.HashToken(rawToken),
		RedirectTo: redirectTo,
		ExpiresAt:  now.Add(s.magicLinkTTL),
		CreatedAt:  now,
	}
	if err := s.magicLinks.Create(ctx, record); err != nil {
		return 0, fmt.Errorf("service: persist magic link token: %w", err)
	}

	loginURL := s.buildLoginURL(rawToken, redirectTo)
	if err := s.mailer.SendMagicLink(ctx, mailer.MagicLinkEmail{
		To:        email,
		LoginURL:  loginURL,
		ExpiresIn: s.magicLinkTTL,
	}); err != nil {
		return 0, fmt.Errorf("service: send magic link email: %w", err)
	}

	return int(s.magicLinkTTL.Seconds()), nil
}

// VerifyMagicLink atomically consumes a single-use magic link token and issues a session JWT.
func (s *AuthService) VerifyMagicLink(ctx context.Context, rawToken string) (AuthResult, error) {
	trimmed := strings.TrimSpace(rawToken)
	if trimmed == "" {
		return AuthResult{}, &ValidationError{Violations: []FieldViolation{{
			Field:   "token",
			Message: "Magic link token is required",
			Code:    "required",
		}}}
	}

	consumed, err := s.magicLinks.ConsumeByHash(ctx, auth.HashToken(trimmed))
	if err != nil {
		return AuthResult{}, err
	}

	now := s.now().UTC()
	user, err := s.users.UpsertByEmail(ctx, consumed.Email, defaultNameFromEmail(consumed.Email), now)
	if err != nil {
		return AuthResult{}, fmt.Errorf("service: upsert user from magic link: %w", err)
	}

	return s.issueAuthResult(user, consumed.RedirectTo)
}

// AuthenticateGoogle verifies a Google OAuth ID token, upserts the user, and issues a session JWT.
func (s *AuthService) AuthenticateGoogle(ctx context.Context, idToken string) (AuthResult, error) {
	trimmed := strings.TrimSpace(idToken)
	if trimmed == "" {
		return AuthResult{}, &ValidationError{Violations: []FieldViolation{{
			Field:   "id_token",
			Message: "Google id_token is required",
			Code:    "required",
		}}}
	}
	if s.googleVerifier == nil {
		return AuthResult{}, domain.ErrProviderNotConfigured
	}

	identity, err := s.googleVerifier.VerifyIDToken(ctx, trimmed)
	if err != nil {
		return AuthResult{}, err
	}

	name := identity.Name
	if name == "" {
		name = defaultNameFromEmail(identity.Email)
	}

	user, err := s.users.UpsertByGoogle(ctx, identity.Sub, identity.Email, name, identity.AvatarURL, s.now().UTC())
	if err != nil {
		return AuthResult{}, fmt.Errorf("service: upsert google user: %w", err)
	}

	return s.issueAuthResult(user, "")
}

// GetMe fetches the current authenticated user's profile and workspace memberships.
func (s *AuthService) GetMe(ctx context.Context, userID uuid.UUID) (MeResult, error) {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		return MeResult{}, err
	}
	memberships, err := s.workspaces.ListByUserID(ctx, userID)
	if err != nil {
		return MeResult{}, fmt.Errorf("service: list user workspaces: %w", err)
	}
	return MeResult{
		User:       user,
		Workspaces: memberships,
	}, nil
}

func (s *AuthService) issueAuthResult(user domain.User, redirectTo string) (AuthResult, error) {
	jwtToken, _, err := s.tokens.Issue(user.ID, user.Email)
	if err != nil {
		return AuthResult{}, fmt.Errorf("service: issue session jwt: %w", err)
	}
	return AuthResult{
		AccessToken: jwtToken,
		TokenType:   "Bearer",
		ExpiresIn:   int64(s.tokens.TTL().Seconds()),
		RedirectTo:  redirectTo,
		User:        user,
	}, nil
}

func (s *AuthService) buildLoginURL(rawToken, redirectTo string) string {
	q := url.Values{}
	q.Set("token", rawToken)
	if redirectTo != "" {
		q.Set("redirect_to", redirectTo)
	}
	return fmt.Sprintf("%s/auth/verify?%s", s.appBaseURL, q.Encode())
}
