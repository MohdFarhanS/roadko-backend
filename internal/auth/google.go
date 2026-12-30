package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/roadko/roadko-backend/internal/domain"
)

const (
	defaultGoogleCertsURL = "https://www.googleapis.com/oauth2/v3/certs"
	maxJWKSBodyBytes      = 1 << 20 // 1 MiB
	defaultJWKSCacheTTL   = 1 * time.Hour
	maxJWKSCacheTTL       = 6 * time.Hour
)

// GoogleIdentity holds verified user attributes extracted from a Google OAuth ID token.
type GoogleIdentity struct {
	Sub           string
	Email         string
	EmailVerified bool
	Name          string
	AvatarURL     string
}

// GoogleVerifier validates Google OAuth ID tokens.
type GoogleVerifier interface {
	VerifyIDToken(ctx context.Context, idToken string) (GoogleIdentity, error)
}

type googleJWTHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

type googleJWTPayload struct {
	Iss           string `json:"iss"`
	Sub           string `json:"sub"`
	Aud           string `json:"aud"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	Picture       string `json:"picture"`
	Iat           int64  `json:"iat"`
	Exp           int64  `json:"exp"`
}

type jwksResponse struct {
	Keys []jwkKey `json:"keys"`
}

type jwkKey struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// HTTPGoogleVerifier verifies RS256 Google ID tokens directly against Google's JWKS endpoint.
type HTTPGoogleVerifier struct {
	clientID   string
	certsURL   string
	httpClient *http.Client
	now        func() time.Time

	mu        sync.RWMutex
	keys      map[string]*rsa.PublicKey
	expiresAt time.Time
}

// NewHTTPGoogleVerifier constructs a Google ID token verifier bound to clientID.
func NewHTTPGoogleVerifier(clientID string, httpClient *http.Client) *HTTPGoogleVerifier {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &HTTPGoogleVerifier{
		clientID:   strings.TrimSpace(clientID),
		certsURL:   defaultGoogleCertsURL,
		httpClient: httpClient,
		now:        func() time.Time { return time.Now().UTC() },
		keys:       make(map[string]*rsa.PublicKey),
	}
}

// WithCertsURL overrides the Google JWKS endpoint URL (useful for unit tests).
func (v *HTTPGoogleVerifier) WithCertsURL(certsURL string) *HTTPGoogleVerifier {
	if strings.TrimSpace(certsURL) != "" {
		v.certsURL = strings.TrimSpace(certsURL)
	}
	return v
}

// WithClock overrides the current time source (useful for deterministic tests).
func (v *HTTPGoogleVerifier) WithClock(now func() time.Time) *HTTPGoogleVerifier {
	if now != nil {
		v.now = now
	}
	return v
}

// VerifyIDToken validates signature, audience, issuer, expiry, and email_verified claim of a Google ID token.
func (v *HTTPGoogleVerifier) VerifyIDToken(ctx context.Context, idToken string) (GoogleIdentity, error) {
	if v.clientID == "" {
		return GoogleIdentity{}, domain.ErrProviderNotConfigured
	}

	parts := strings.Split(strings.TrimSpace(idToken), ".")
	if len(parts) != 3 {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}

	enc := base64.RawURLEncoding
	hdrBytes, err := enc.DecodeString(parts[0])
	if err != nil {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}
	var hdr googleJWTHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}
	if hdr.Alg != "RS256" || hdr.Kid == "" {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}

	sigBytes, err := enc.DecodeString(parts[2])
	if err != nil {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}

	pubKey, err := v.getPublicKey(ctx, hdr.Kid)
	if err != nil {
		return GoogleIdentity{}, err
	}

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pubKey, crypto.SHA256, digest[:], sigBytes); err != nil {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}

	payloadBytes, err := enc.DecodeString(parts[1])
	if err != nil {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}
	var payload googleJWTPayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}

	if payload.Iss != "https://accounts.google.com" && payload.Iss != "accounts.google.com" {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}
	if subtle.ConstantTimeCompare([]byte(payload.Aud), []byte(v.clientID)) != 1 {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}

	now := v.now().UTC()
	exp := time.Unix(payload.Exp, 0).UTC()
	iat := time.Unix(payload.Iat, 0).UTC()
	if !exp.After(now) || iat.After(now.Add(jwtClockSkew)) {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}

	email := strings.ToLower(strings.TrimSpace(payload.Email))
	if !payload.EmailVerified || payload.Sub == "" || email == "" {
		return GoogleIdentity{}, domain.ErrInvalidToken
	}

	return GoogleIdentity{
		Sub:           payload.Sub,
		Email:         email,
		EmailVerified: payload.EmailVerified,
		Name:          strings.TrimSpace(payload.Name),
		AvatarURL:     strings.TrimSpace(payload.Picture),
	}, nil
}

func (v *HTTPGoogleVerifier) getPublicKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	now := v.now().UTC()
	v.mu.RLock()
	if now.Before(v.expiresAt) {
		if k, ok := v.keys[kid]; ok {
			v.mu.RUnlock()
			return k, nil
		}
	}
	v.mu.RUnlock()

	if err := v.refreshKeys(ctx); err != nil {
		return nil, err
	}

	v.mu.RLock()
	defer v.mu.RUnlock()
	k, ok := v.keys[kid]
	if !ok {
		return nil, domain.ErrInvalidToken
	}
	return k, nil
}

func (v *HTTPGoogleVerifier) refreshKeys(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.certsURL, nil)
	if err != nil {
		return fmt.Errorf("auth: build google jwks request: %w", err)
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("auth: fetch google jwks: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("auth: google jwks returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBodyBytes))
	if err != nil {
		return fmt.Errorf("auth: read google jwks: %w", err)
	}

	var doc jwksResponse
	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("auth: decode google jwks: %w", err)
	}

	parsed := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || k.Kid == "" {
			continue
		}
		pub, err := parseRSAPublicKey(k.N, k.E)
		if err != nil {
			continue
		}
		parsed[k.Kid] = pub
	}

	ttl := parseMaxAge(resp.Header.Get("Cache-Control"))
	v.mu.Lock()
	v.keys = parsed
	v.expiresAt = v.now().UTC().Add(ttl)
	v.mu.Unlock()
	return nil
}

func parseRSAPublicKey(nB64, eB64 string) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(nB64)
	if err != nil {
		return nil, err
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(eB64)
	if err != nil {
		return nil, err
	}
	var e int
	for _, b := range eBytes {
		e = (e << 8) | int(b)
	}
	if e < 3 || len(nBytes) < 128 {
		return nil, fmt.Errorf("auth: invalid rsa jwk")
	}
	return &rsa.PublicKey{
		N: new(big.Int).SetBytes(nBytes),
		E: e,
	}, nil
}

func parseMaxAge(cacheControl string) time.Duration {
	for _, part := range strings.Split(cacheControl, ",") {
		part = strings.TrimSpace(strings.ToLower(part))
		if strings.HasPrefix(part, "max-age=") {
			secs, err := strconv.Atoi(strings.TrimPrefix(part, "max-age="))
			if err == nil && secs > 0 {
				d := time.Duration(secs) * time.Second
				if d > maxJWKSCacheTTL {
					return maxJWKSCacheTTL
				}
				return d
			}
		}
	}
	return defaultJWKSCacheTTL
}
