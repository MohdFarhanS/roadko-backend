package auth_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/domain"
)

func signTestGoogleJWT(t *testing.T, priv *rsa.PrivateKey, kid string, payload map[string]any) string {
	t.Helper()
	hdrJSON, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": kid, "typ": "JWT"})
	payJSON, _ := json.Marshal(payload)

	enc := base64.RawURLEncoding
	input := enc.EncodeToString(hdrJSON) + "." + enc.EncodeToString(payJSON)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign rsa jwt: %v", err)
	}
	return input + "." + enc.EncodeToString(sig)
}

func startMockJWKSServer(t *testing.T, kid string, pub *rsa.PublicKey) *httptest.Server {
	t.Helper()
	eBytes := big.NewInt(int64(pub.E)).Bytes()
	doc := map[string]any{
		"keys": []map[string]any{
			{
				"kty": "RSA",
				"kid": kid,
				"alg": "RS256",
				"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(eBytes),
			},
		},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)
	}))
}

func TestHTTPGoogleVerifier_ValidAndInvalidTokens(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	jwksSrv := startMockJWKSServer(t, "test-kid-1", &priv.PublicKey)
	defer jwksSrv.Close()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	verifier := auth.NewHTTPGoogleVerifier("roadko-client-id.apps.googleusercontent.com", jwksSrv.Client()).
		WithCertsURL(jwksSrv.URL).
		WithClock(func() time.Time { return now })

	validToken := signTestGoogleJWT(t, priv, "test-kid-1", map[string]any{
		"iss":            "https://accounts.google.com",
		"sub":            "google-sub-123",
		"aud":            "roadko-client-id.apps.googleusercontent.com",
		"email":          "Founder@Acme.com",
		"email_verified": true,
		"name":           "Jane Founder",
		"picture":        "https://lh3.googleusercontent.com/avatar.png",
		"iat":            now.Unix(),
		"exp":            now.Add(1 * time.Hour).Unix(),
	})

	id, err := verifier.VerifyIDToken(context.Background(), validToken)
	if err != nil {
		t.Fatalf("VerifyIDToken valid: %v", err)
	}
	if id.Sub != "google-sub-123" || id.Email != "founder@acme.com" || id.Name != "Jane Founder" {
		t.Fatalf("unexpected identity: %+v", id)
	}

	// Wrong audience must fail
	wrongAud := signTestGoogleJWT(t, priv, "test-kid-1", map[string]any{
		"iss":            "https://accounts.google.com",
		"sub":            "google-sub-123",
		"aud":            "other-client.apps.googleusercontent.com",
		"email":          "founder@acme.com",
		"email_verified": true,
		"iat":            now.Unix(),
		"exp":            now.Add(1 * time.Hour).Unix(),
	})
	if _, err := verifier.VerifyIDToken(context.Background(), wrongAud); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for wrong audience, got %v", err)
	}

	// Unverified email must fail
	unverified := signTestGoogleJWT(t, priv, "test-kid-1", map[string]any{
		"iss":            "https://accounts.google.com",
		"sub":            "google-sub-123",
		"aud":            "roadko-client-id.apps.googleusercontent.com",
		"email":          "founder@acme.com",
		"email_verified": false,
		"iat":            now.Unix(),
		"exp":            now.Add(1 * time.Hour).Unix(),
	})
	if _, err := verifier.VerifyIDToken(context.Background(), unverified); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for unverified email, got %v", err)
	}

	// Missing GOOGLE_CLIENT_ID returns ErrProviderNotConfigured
	unconfigured := auth.NewHTTPGoogleVerifier("", jwksSrv.Client()).WithCertsURL(jwksSrv.URL)
	if _, err := unconfigured.VerifyIDToken(context.Background(), validToken); !errors.Is(err, domain.ErrProviderNotConfigured) {
		t.Fatalf("expected ErrProviderNotConfigured, got %v", err)
	}
}
