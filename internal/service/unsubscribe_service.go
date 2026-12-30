package service

import (
	"context"
	"strings"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
)

// UnsubscribeService verifies signed unsubscribe tokens and records voter opt-outs.
type UnsubscribeService struct {
	tokens       *auth.TokenManager
	unsubscribes repository.EmailUnsubscribeRepository
}

// NewUnsubscribeService constructs an UnsubscribeService.
func NewUnsubscribeService(tokens *auth.TokenManager, unsubscribes repository.EmailUnsubscribeRepository) *UnsubscribeService {
	return &UnsubscribeService{
		tokens:       tokens,
		unsubscribes: unsubscribes,
	}
}

// UnsubscribeByToken validates a signed unsubscribe token and idempotently opts the user out of workspace emails.
func (s *UnsubscribeService) UnsubscribeByToken(ctx context.Context, rawToken string) (domain.UnsubscribeResult, error) {
	trimmed := strings.TrimSpace(rawToken)
	if trimmed == "" {
		return domain.UnsubscribeResult{}, &ValidationError{Violations: []FieldViolation{{
			Field:   "token",
			Message: "Unsubscribe token is required",
			Code:    "required",
		}}}
	}

	claims, err := s.tokens.VerifyUnsubscribeToken(trimmed)
	if err != nil {
		return domain.UnsubscribeResult{}, err
	}

	return s.unsubscribes.Unsubscribe(ctx, claims.WorkspaceID, claims.UserID)
}
