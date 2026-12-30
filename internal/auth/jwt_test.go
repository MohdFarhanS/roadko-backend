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

func TestTokenManager_UnsubscribeTokenDomainSeparation(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mgr, err := auth.NewTokenManager(testSecret, 7*24*time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	mgr.WithClock(func() time.Time { return now })

	wsID := uuid.New()
	userID := uuid.New()

	unsubTok, err := mgr.IssueUnsubscribeToken(wsID, userID)
	if err != nil {
		t.Fatalf("IssueUnsubscribeToken: %v", err)
	}

	claims, err := mgr.VerifyUnsubscribeToken(unsubTok)
	if err != nil {
		t.Fatalf("VerifyUnsubscribeToken: %v", err)
	}
	if claims.WorkspaceID != wsID || claims.UserID != userID {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Unsubscribe token MUST NOT be accepted as a session JWT.
	if _, err := mgr.Verify(unsubTok); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected unsubscribe token to fail session Verify, got %v", err)
	}

	// Session JWT MUST NOT be accepted as an unsubscribe token.
	sessionTok, _, err := mgr.Issue(userID, "voter@example.com")
	if err != nil {
		t.Fatalf("Issue session: %v", err)
	}
	if _, err := mgr.VerifyUnsubscribeToken(sessionTok); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected session token to fail VerifyUnsubscribeToken, got %v", err)
	}

	// Tampered signature must fail.
	parts := strings.Split(unsubTok, ".")
	tampered := parts[0] + "." + parts[1] + "." + parts[2][:len(parts[2])-2] + "ZZ"
	if _, err := mgr.VerifyUnsubscribeToken(tampered); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for tampered unsubscribe token, got %v", err)
	}

	// Expired after 90 days must fail.
	mgr.WithClock(func() time.Time { return now.Add(91 * 24 * time.Hour) })
	if _, err := mgr.VerifyUnsubscribeToken(unsubTok); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for expired unsubscribe token, got %v", err)
	}
}
