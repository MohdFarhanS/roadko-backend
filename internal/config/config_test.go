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
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.LoadFromLookup(mapLookup(tc.env)); err == nil {
				t.Fatalf("expected error for case %q, got nil", tc.name)
			}
		})
	}
}
