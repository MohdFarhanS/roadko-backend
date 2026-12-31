package config_test

import (
	"testing"

	"github.com/roadko/roadko-backend/internal/config"
)

func mapLookup(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := values[key]
		return v, ok
	}
}

func TestLoadFromLookup_Defaults(t *testing.T) {
	cfg, err := config.LoadFromLookup(mapLookup(map[string]string{
		"DATABASE_URL": "postgres://roadko:pass@localhost:5432/roadko?sslmode=disable",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.AppEnv != "development" {
		t.Fatalf("expected AppEnv=development, got %q", cfg.AppEnv)
	}
	if cfg.Port != "8080" {
		t.Fatalf("expected Port=8080, got %q", cfg.Port)
	}
	if cfg.DBMaxConns != 10 || cfg.DBMinConns != 2 {
		t.Fatalf("unexpected pool defaults: max=%d min=%d", cfg.DBMaxConns, cfg.DBMinConns)
	}
	if cfg.AutoMigrate {
		t.Fatal("expected AutoMigrate=false by default")
	}
	if len(cfg.CORSAllowedOrigins) != 1 || cfg.CORSAllowedOrigins[0] != "http://localhost:3000" {
		t.Fatalf("unexpected CORS defaults: %#v", cfg.CORSAllowedOrigins)
	}
	if len(cfg.SessionSecret) < 32 {
		t.Fatalf("expected dev fallback session secret >= 32 chars, got %d", len(cfg.SessionSecret))
	}
	if cfg.AppBaseURL != "http://localhost:3000" {
		t.Fatalf("unexpected AppBaseURL default: %q", cfg.AppBaseURL)
	}
	if cfg.APIBaseURL != "http://localhost:8080" {
		t.Fatalf("unexpected APIBaseURL default: %q", cfg.APIBaseURL)
	}
	if cfg.PrimaryDomain != "roadko.com" || cfg.CustomDomainCNAMETarget != "cname.roadko.com" {
		t.Fatalf("unexpected domain defaults: primary=%q cname=%q", cfg.PrimaryDomain, cfg.CustomDomainCNAMETarget)
	}
	if cfg.R2Configured() {
		t.Fatal("expected R2Configured=false by default")
	}
	if !cfg.WorkerEnabled || cfg.WorkerConcurrency != 2 {
		t.Fatalf("unexpected worker defaults: enabled=%v concurrency=%d", cfg.WorkerEnabled, cfg.WorkerConcurrency)
	}
	if cfg.PaddleEnv != "sandbox" || cfg.PaddleAPIBaseURL != "https://sandbox-api.paddle.com" {
		t.Fatalf("unexpected paddle defaults: env=%q base=%q", cfg.PaddleEnv, cfg.PaddleAPIBaseURL)
	}
	if cfg.PaddleWebhookSecret == "" {
		t.Fatal("expected dev fallback PaddleWebhookSecret in development")
	}
	if cfg.PaddleConfigured() {
		t.Fatal("expected PaddleConfigured=false by default")
	}
}

func TestLoadFromLookup_Overrides(t *testing.T) {
	cfg, err := config.LoadFromLookup(mapLookup(map[string]string{
		"APP_ENV":              "production",
		"PORT":                 "9090",
		"DATABASE_URL":         "postgres://roadko:pass@localhost:5432/roadko",
		"DB_MAX_CONNS":         "25",
		"DB_MIN_CONNS":         "5",
		"AUTO_MIGRATE":         "true",
		"CORS_ALLOWED_ORIGINS": "https://roadko.com, https://app.roadko.com",
		"SESSION_SECRET":       "0123456789abcdef0123456789abcdef0123456789abcdef",
		"APP_BASE_URL":               "https://roadko.com/",
		"API_BASE_URL":               "https://api.roadko.com/",
		"PRIMARY_DOMAIN":             "RoadKo.io.",
		"CUSTOM_DOMAIN_CNAME_TARGET": "custom.RoadKo.io.",
		"GOOGLE_CLIENT_ID":     "client-123.apps.googleusercontent.com",
		"RESEND_API_KEY":       "re_live_123",
		"EMAIL_FROM":           "RoadKo <auth@roadko.com>",
		"R2_ACCOUNT_ID":        "acct_123",
		"R2_ACCESS_KEY_ID":     "r2_key_id",
		"R2_SECRET_ACCESS_KEY": "r2_secret",
		"R2_BUCKET_NAME":       "roadko-media",
		"R2_PUBLIC_BASE_URL":   "https://cdn.roadko.com/",
		"WORKER_ENABLED":       "false",
		"WORKER_POLL_INTERVAL": "500ms",
		"WORKER_CONCURRENCY":   "4",
		"PADDLE_ENV":                 "production",
		"PADDLE_API_KEY":             "pdl_live_apikey_test",
		"PADDLE_WEBHOOK_SECRET":      "pdl_ntfset_live_real_secret_value",
		"PADDLE_PRICE_PRO_MONTHLY":   "pri_pro_mo",
		"PADDLE_PRICE_PRO_YEARLY":    "pri_pro_yr",
		"PADDLE_PRICE_GROWTH_MONTHLY": "pri_growth_mo",
		"PADDLE_PRICE_GROWTH_YEARLY":  "pri_growth_yr",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.AppEnv != "production" || cfg.Port != "9090" {
		t.Fatalf("unexpected app settings: env=%q port=%q", cfg.AppEnv, cfg.Port)
	}
	if !cfg.AutoMigrate {
		t.Fatal("expected AutoMigrate=true")
	}
	if len(cfg.CORSAllowedOrigins) != 2 || cfg.CORSAllowedOrigins[1] != "https://app.roadko.com" {
		t.Fatalf("unexpected CORS origins: %#v", cfg.CORSAllowedOrigins)
	}
	if cfg.AppBaseURL != "https://roadko.com" || cfg.APIBaseURL != "https://api.roadko.com" {
		t.Fatalf("expected trimmed URLs, got app=%q api=%q", cfg.AppBaseURL, cfg.APIBaseURL)
	}
	if cfg.PrimaryDomain != "roadko.io" || cfg.CustomDomainCNAMETarget != "custom.roadko.io" {
		t.Fatalf("unexpected domain overrides: primary=%q cname=%q", cfg.PrimaryDomain, cfg.CustomDomainCNAMETarget)
	}
	if !cfg.R2Configured() || cfg.R2PublicBaseURL != "https://cdn.roadko.com" {
		t.Fatalf("expected R2 configured with trimmed public url, got %+v", cfg)
	}
	if cfg.WorkerEnabled || cfg.WorkerConcurrency != 4 {
		t.Fatalf("unexpected worker overrides: enabled=%v concurrency=%d", cfg.WorkerEnabled, cfg.WorkerConcurrency)
	}
	if cfg.GoogleClientID != "client-123.apps.googleusercontent.com" || cfg.ResendAPIKey != "re_live_123" {
		t.Fatalf("unexpected auth/mailer settings: %+v", cfg)
	}
	if cfg.PaddleEnv != "production" || cfg.PaddleAPIBaseURL != "https://api.paddle.com" || !cfg.PaddleConfigured() {
		t.Fatalf("unexpected paddle overrides: env=%q base=%q configured=%v", cfg.PaddleEnv, cfg.PaddleAPIBaseURL, cfg.PaddleConfigured())
	}
}

func TestLoadFromLookup_ValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "missing DATABASE_URL",
			env:  map[string]string{},
		},
		{
			name: "invalid PORT",
			env: map[string]string{
				"DATABASE_URL": "postgres://localhost/roadko",
				"PORT":         "not-a-port",
			},
		},
		{
			name: "min conns greater than max conns",
			env: map[string]string{
				"DATABASE_URL": "postgres://localhost/roadko",
				"DB_MAX_CONNS": "4",
				"DB_MIN_CONNS": "8",
			},
		},
		{
			name: "invalid AUTO_MIGRATE",
			env: map[string]string{
				"DATABASE_URL": "postgres://localhost/roadko",
				"AUTO_MIGRATE": "sometimes",
			},
		},
		{
			name: "production missing SESSION_SECRET",
			env: map[string]string{
				"APP_ENV":      "production",
				"DATABASE_URL": "postgres://localhost/roadko",
			},
		},
		{
			name: "production placeholder SESSION_SECRET",
			env: map[string]string{
				"APP_ENV":        "production",
				"DATABASE_URL":   "postgres://localhost/roadko",
				"SESSION_SECRET": "change-me-to-a-long-random-secret-at-least-32-chars",
			},
		},
		{
			name: "short SESSION_SECRET",
			env: map[string]string{
				"DATABASE_URL":   "postgres://localhost/roadko",
				"SESSION_SECRET": "too-short",
			},
		},
		{
			name: "invalid APP_BASE_URL",
			env: map[string]string{
				"DATABASE_URL": "postgres://localhost/roadko",
				"APP_BASE_URL": "not-a-url",
			},
		},
		{
			name: "partial R2 credentials",
			env: map[string]string{
				"DATABASE_URL":  "postgres://localhost/roadko",
				"R2_ACCOUNT_ID": "acct_only",
			},
		},
		{
			name: "invalid R2_PUBLIC_BASE_URL",
			env: map[string]string{
				"DATABASE_URL":       "postgres://localhost/roadko",
				"R2_PUBLIC_BASE_URL": "ftp://invalid",
			},
		},
		{
			name: "worker poll interval too short",
			env: map[string]string{
				"DATABASE_URL":         "postgres://localhost/roadko",
				"WORKER_POLL_INTERVAL": "10ms",
			},
		},
		{
			name: "worker concurrency out of range",
			env: map[string]string{
				"DATABASE_URL":       "postgres://localhost/roadko",
				"WORKER_CONCURRENCY": "0",
			},
		},
		{
			name: "invalid PRIMARY_DOMAIN",
			env: map[string]string{
				"DATABASE_URL":   "postgres://localhost/roadko",
				"PRIMARY_DOMAIN": "https://roadko.com",
			},
		},
		{
			name: "invalid CUSTOM_DOMAIN_CNAME_TARGET",
			env: map[string]string{
				"DATABASE_URL":               "postgres://localhost/roadko",
				"CUSTOM_DOMAIN_CNAME_TARGET": "localhost",
			},
		},
		{
			name: "invalid PADDLE_ENV",
			env: map[string]string{
				"DATABASE_URL": "postgres://localhost/roadko",
				"PADDLE_ENV":   "staging",
			},
		},
		{
			name: "invalid PADDLE_API_BASE_URL",
			env: map[string]string{
				"DATABASE_URL":        "postgres://localhost/roadko",
				"PADDLE_API_BASE_URL": "ftp://paddle.invalid",
			},
		},
		{
			name: "production placeholder PADDLE_WEBHOOK_SECRET",
			env: map[string]string{
				"APP_ENV":               "production",
				"DATABASE_URL":          "postgres://localhost/roadko",
				"SESSION_SECRET":        "0123456789abcdef0123456789abcdef0123456789abcdef",
				"PADDLE_WEBHOOK_SECRET": "pdl_ntfset_dev_only_webhook_secret_do_not_use_in_prod",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.LoadFromLookup(mapLookup(tc.env)); err == nil {
				t.Fatalf("expected error for case %q, got nil", tc.name)
			}
		})
	}
}
