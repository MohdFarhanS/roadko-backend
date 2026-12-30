package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
)

const (
	jwtIssuer          = "roadko"
	jwtAlgHS256        = "HS256"
	jwtClockSkew       = 1 * time.Minute
	unsubscribeTyp     = "ROADKO-UNSUB"
	unsubscribePurpose = "email_unsubscribe"
	unsubscribeTTL     = 90 * 24 * time.Hour
)

// UnsubscribeClaims identifies the workspace and user authorized to opt out of status emails.
type UnsubscribeClaims struct {
	WorkspaceID uuid.UUID
	UserID      uuid.UUID
	Issued      time.Time
	Expiry      time.Time
}

type unsubscribePayload struct {
	Wid     string `json:"wid"`
	Sub     string `json:"sub"`
	Purpose string `json:"purpose"`
	Iss     string `json:"iss"`
	Iat     int64  `json:"iat"`
	Exp     int64  `json:"exp"`
}

// Claims represents the authenticated RoadKo user session embedded inside a signed JWT.
type Claims struct {
	UserID uuid.UUID
	Email  string
	Issuer string
	Issued time.Time
	Expiry time.Time
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type jwtPayload struct {
	Sub   string `json:"sub"`
	Email string `json:"email"`
	Iss   string `json:"iss"`
	Iat   int64  `json:"iat"`
	Exp   int64  `json:"exp"`
}

// TokenManager issues and verifies HS256 session JWTs using constant-time MAC verification.
type TokenManager struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time
}

// NewTokenManager creates a TokenManager backed by the provided HMAC secret and session TTL.
func NewTokenManager(secret string, ttl time.Duration) (*TokenManager, error) {
	if len(secret) < 32 {
		return nil, errors.New("auth: session secret must be at least 32 bytes")
	}
	if ttl <= 0 {
		return nil, errors.New("auth: session ttl must be positive")
	}
	key := make([]byte, len(secret))
	copy(key, secret)
	return &TokenManager{
		secret: key,
		ttl:    ttl,
		now:    func() time.Time { return time.Now().UTC() },
	}, nil
}

// TTL returns the configured session lifetime.
func (m *TokenManager) TTL() time.Duration {
	return m.ttl
}

// WithClock overrides the current-time source (intended for deterministic tests).
func (m *TokenManager) WithClock(now func() time.Time) *TokenManager {
	if now != nil {
		m.now = now
	}
	return m
}

// Issue creates a signed HS256 JWT for the given user.
func (m *TokenManager) Issue(userID uuid.UUID, email string) (string, time.Time, error) {
	if userID == uuid.Nil {
		return "", time.Time{}, errors.New("auth: user id is required")
	}
	issuedAt := m.now().UTC()
	expiresAt := issuedAt.Add(m.ttl)

	headerBytes, err := json.Marshal(jwtHeader{Alg: jwtAlgHS256, Typ: "JWT"})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("auth: marshal header: %w", err)
	}
	payloadBytes, err := json.Marshal(jwtPayload{
		Sub:   userID.String(),
		Email: strings.ToLower(strings.TrimSpace(email)),
		Iss:   jwtIssuer,
		Iat:   issuedAt.Unix(),
		Exp:   expiresAt.Unix(),
	})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("auth: marshal payload: %w", err)
	}

	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(headerBytes) + "." + enc.EncodeToString(payloadBytes)
	sig := m.sign([]byte(signingInput))

	return signingInput + "." + enc.EncodeToString(sig), expiresAt, nil
}

// Verify validates signature (constant-time), algorithm, issuer, and expiry of an HS256 JWT.
func (m *TokenManager) Verify(token string) (Claims, error) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return Claims{}, domain.ErrInvalidToken
	}

	enc := base64.RawURLEncoding
	headerBytes, err := enc.DecodeString(parts[0])
	if err != nil {
		return Claims{}, domain.ErrInvalidToken
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return Claims{}, domain.ErrInvalidToken
	}
	if hdr.Alg != jwtAlgHS256 || (hdr.Typ != "" && hdr.Typ != "JWT") {
		return Claims{}, domain.ErrInvalidToken
	}

	providedSig, err := enc.DecodeString(parts[2])
	if err != nil {
		return Claims{}, domain.ErrInvalidToken
	}
	expectedSig := m.sign([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(providedSig, expectedSig) {
		return Claims{}, domain.ErrInvalidToken
	}

	payloadBytes, err := enc.DecodeString(parts[1])
	if err != nil {
		return Claims{}, domain.ErrInvalidToken
	}
	var payload jwtPayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return Claims{}, domain.ErrInvalidToken
	}
	if payload.Iss != jwtIssuer {
		return Claims{}, domain.ErrInvalidToken
	}

	now := m.now().UTC()
	exp := time.Unix(payload.Exp, 0).UTC()
	iat := time.Unix(payload.Iat, 0).UTC()
	if !exp.After(now) {
		return Claims{}, domain.ErrInvalidToken
	}
	if iat.After(now.Add(jwtClockSkew)) {
		return Claims{}, domain.ErrInvalidToken
	}

	userID, err := uuid.Parse(payload.Sub)
	if err != nil || userID == uuid.Nil {
		return Claims{}, domain.ErrInvalidToken
	}

	return Claims{
		UserID: userID,
		Email:  payload.Email,
		Issuer: payload.Iss,
		Issued: iat,
		Expiry: exp,
	}, nil
}

// IssueUnsubscribeToken mints a domain-separated HS256 token authorizing one voter to unsubscribe from a workspace.
func (m *TokenManager) IssueUnsubscribeToken(workspaceID, userID uuid.UUID) (string, error) {
	if workspaceID == uuid.Nil || userID == uuid.Nil {
		return "", errors.New("auth: workspace id and user id are required")
	}
	issuedAt := m.now().UTC()
	expiresAt := issuedAt.Add(unsubscribeTTL)

	headerBytes, err := json.Marshal(jwtHeader{Alg: jwtAlgHS256, Typ: unsubscribeTyp})
	if err != nil {
		return "", fmt.Errorf("auth: marshal unsubscribe header: %w", err)
	}
	payloadBytes, err := json.Marshal(unsubscribePayload{
		Wid:     workspaceID.String(),
		Sub:     userID.String(),
		Purpose: unsubscribePurpose,
		Iss:     jwtIssuer,
		Iat:     issuedAt.Unix(),
		Exp:     expiresAt.Unix(),
	})
	if err != nil {
		return "", fmt.Errorf("auth: marshal unsubscribe payload: %w", err)
	}

	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(headerBytes) + "." + enc.EncodeToString(payloadBytes)
	sig := m.sign([]byte(signingInput))
	return signingInput + "." + enc.EncodeToString(sig), nil
}

// VerifyUnsubscribeToken validates an unsubscribe token using constant-time MAC verification.
// Session JWTs are rejected because header typ and purpose claims are strictly domain-separated.
func (m *TokenManager) VerifyUnsubscribeToken(token string) (UnsubscribeClaims, error) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}

	enc := base64.RawURLEncoding
	headerBytes, err := enc.DecodeString(parts[0])
	if err != nil {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}
	if hdr.Alg != jwtAlgHS256 || hdr.Typ != unsubscribeTyp {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}

	providedSig, err := enc.DecodeString(parts[2])
	if err != nil {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}
	expectedSig := m.sign([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(providedSig, expectedSig) {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}

	payloadBytes, err := enc.DecodeString(parts[1])
	if err != nil {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}
	var payload unsubscribePayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}
	if payload.Iss != jwtIssuer || payload.Purpose != unsubscribePurpose {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}

	now := m.now().UTC()
	exp := time.Unix(payload.Exp, 0).UTC()
	iat := time.Unix(payload.Iat, 0).UTC()
	if !exp.After(now) || iat.After(now.Add(jwtClockSkew)) {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}

	workspaceID, err := uuid.Parse(payload.Wid)
	if err != nil || workspaceID == uuid.Nil {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}
	userID, err := uuid.Parse(payload.Sub)
	if err != nil || userID == uuid.Nil {
		return UnsubscribeClaims{}, domain.ErrInvalidToken
	}

	return UnsubscribeClaims{
		WorkspaceID: workspaceID,
		UserID:      userID,
		Issued:      iat,
		Expiry:      exp,
	}, nil
}

func (m *TokenManager) sign(input []byte) []byte {
	mac := hmac.New(sha256.New, m.secret)
	_, _ = mac.Write(input)
	return mac.Sum(nil)
}

// GenerateMagicToken creates a cryptographically random 256-bit base64url token.
func GenerateMagicToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("auth: generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashToken hashes a raw secret token using SHA-256 for safe database storage.
func HashToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}
