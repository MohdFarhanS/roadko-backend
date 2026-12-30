package auth_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/domain"
)

const testSecret = "0123456789abcdef0123456789abcdef0123456789abcdef"

func TestTokenManager_IssueAndVerify(t *testing.T) {
	fixedNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mgr, err := auth.NewTokenManager(testSecret, 7*24*time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	mgr.WithClock(func() time.Time { return fixedNow })

	uid := uuid.New()
	token, exp, err := mgr.Issue(uid, "Founder@RoadKo.com")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !exp.Equal(fixedNow.Add(7 * 24 * time.Hour)) {
		t.Fatalf("unexpected expiry: got %v", exp)
	}

	claims, err := mgr.Verify(token)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if claims.UserID != uid {
		t.Fatalf("expected user %s, got %s", uid, claims.UserID)
	}
	if claims.Email != "founder@roadko.com" {
		t.Fatalf("expected normalized email, got %q", claims.Email)
	}
}

func TestTokenManager_RejectsTamperedExpiredAndAlgNone(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mgr, err := auth.NewTokenManager(testSecret, 10*time.Minute)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	mgr.WithClock(func() time.Time { return now })

	token, _, err := mgr.Issue(uuid.New(), "user@example.com")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	// Tampered signature
	parts := strings.Split(token, ".")
	tampered := parts[0] + "." + parts[1] + "." + parts[2][:len(parts[2])-2] + "AA"
	if _, err := mgr.Verify(tampered); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for tampered token, got %v", err)
	}

	// Wrong secret
	otherMgr, _ := auth.NewTokenManager("fedcba9876543210fedcba9876543210fedcba9876543210", 10*time.Minute)
	otherMgr.WithClock(func() time.Time { return now })
	if _, err := otherMgr.Verify(token); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for wrong secret, got %v", err)
	}

	// alg: none attack
	algNoneHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	algNoneToken := algNoneHeader + "." + parts[1] + "."
	if _, err := mgr.Verify(algNoneToken); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for alg=none, got %v", err)
	}

	// Expired token
	mgr.WithClock(func() time.Time { return now.Add(11 * time.Minute) })
	if _, err := mgr.Verify(token); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for expired token, got %v", err)
	}
}

func TestMagicTokenGenerationAndHash(t *testing.T) {
	t1, err := auth.GenerateMagicToken()
	if err != nil {
		t.Fatalf("GenerateMagicToken: %v", err)
	}
	t2, err := auth.GenerateMagicToken()
	if err != nil {
		t.Fatalf("GenerateMagicToken second: %v", err)
	}
	if len(t1) < 40 || t1 == t2 {
		t.Fatalf("expected unique high-entropy tokens, got %q and %q", t1, t2)
	}
	h1 := auth.HashToken(t1)
	if len(h1) != 64 || h1 != auth.HashToken(t1) || h1 == auth.HashToken(t2) {
		t.Fatalf("unexpected token hash: %q", h1)
	}
}
