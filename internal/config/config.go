package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

const (
	defaultDevSessionSecret = "roadko-dev-only-session-secret-do-not-use-in-prod"
	minSessionSecretLen     = 32
	defaultSessionTTL       = 7 * 24 * time.Hour
	defaultMagicLinkTTL     = 15 * time.Minute
)

// Config holds runtime configuration for the RoadKo API server.
type Config struct {
	AppEnv             string
	Port               string
	DatabaseURL        string
	DBMaxConns         int32
	DBMinConns         int32
	AutoMigrate        bool
	CORSAllowedOrigins []string
	ReadTimeout        time.Duration
	WriteTimeout       time.Duration
	IdleTimeout        time.Duration

	SessionSecret  string
	SessionTTL     time.Duration
	MagicLinkTTL   time.Duration
	AppBaseURL     string
	GoogleClientID string
	ResendAPIKey   string
	EmailFrom      string
}

// Load reads configuration from environment variables (and .env in non-production environments).
func Load() (Config, error) {
	if os.Getenv("APP_ENV") != "production" {
		_ = godotenv.Load()
	}

	return LoadFromLookup(os.LookupEnv)
}

// LoadFromLookup builds and validates Config using a custom environment lookup function (useful for tests).
func LoadFromLookup(lookup func(string) (string, bool)) (Config, error) {
	getOrDefault := func(key, fallback string) string {
		if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return fallback
	}

	appEnv := getOrDefault("APP_ENV", "development")

	maxConns, err := parseInt32(getOrDefault("DB_MAX_CONNS", "10"), "DB_MAX_CONNS")
	if err != nil {
		return Config{}, err
	}
	minConns, err := parseInt32(getOrDefault("DB_MIN_CONNS", "2"), "DB_MIN_CONNS")
	if err != nil {
		return Config{}, err
	}
	autoMigrate, err := strconv.ParseBool(getOrDefault("AUTO_MIGRATE", "false"))
	if err != nil {
		return Config{}, fmt.Errorf("config: invalid AUTO_MIGRATE: %w", err)
	}

	rawOrigins := getOrDefault("CORS_ALLOWED_ORIGINS", "http://localhost:3000")
	origins := parseCSV(rawOrigins)

	sessionSecret := getOrDefault("SESSION_SECRET", "")
	if sessionSecret == "" && appEnv != "production" {
		sessionSecret = defaultDevSessionSecret
	}

	appBaseURL := strings.TrimRight(getOrDefault("APP_BASE_URL", "http://localhost:3000"), "/")

	cfg := Config{
		AppEnv:             appEnv,
		Port:               getOrDefault("PORT", "8080"),
		DatabaseURL:        getOrDefault("DATABASE_URL", ""),
		DBMaxConns:         maxConns,
		DBMinConns:         minConns,
		AutoMigrate:        autoMigrate,
		CORSAllowedOrigins: origins,
		ReadTimeout:        10 * time.Second,
		WriteTimeout:       30 * time.Second,
		IdleTimeout:        60 * time.Second,

		SessionSecret:  sessionSecret,
		SessionTTL:     defaultSessionTTL,
		MagicLinkTTL:   defaultMagicLinkTTL,
		AppBaseURL:     appBaseURL,
		GoogleClientID: getOrDefault("GOOGLE_CLIENT_ID", ""),
		ResendAPIKey:   getOrDefault("RESEND_API_KEY", ""),
		EmailFrom:      getOrDefault("EMAIL_FROM", "RoadKo <noreply@roadko.com>"),
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks invariants required before starting the server.
func (c Config) Validate() error {
	if c.DatabaseURL == "" {
		return fmt.Errorf("config: DATABASE_URL is required")
	}
	portNum, err := strconv.Atoi(c.Port)
	if err != nil || portNum < 1 || portNum > 65535 {
		return fmt.Errorf("config: PORT must be a valid TCP port (1-65535), got %q", c.Port)
	}
	if c.DBMaxConns < 1 {
		return fmt.Errorf("config: DB_MAX_CONNS must be >= 1, got %d", c.DBMaxConns)
	}
	if c.DBMinConns < 0 || c.DBMinConns > c.DBMaxConns {
		return fmt.Errorf("config: DB_MIN_CONNS must be between 0 and DB_MAX_CONNS (%d), got %d", c.DBMaxConns, c.DBMinConns)
	}
	if len(c.SessionSecret) < minSessionSecretLen {
		return fmt.Errorf("config: SESSION_SECRET must be at least %d characters", minSessionSecretLen)
	}
	if c.AppEnv == "production" && strings.HasPrefix(strings.ToLower(c.SessionSecret), "change-me") {
		return fmt.Errorf("config: SESSION_SECRET must not use placeholder value in production")
	}
	parsedBaseURL, err := url.Parse(c.AppBaseURL)
	if err != nil || (parsedBaseURL.Scheme != "http" && parsedBaseURL.Scheme != "https") || parsedBaseURL.Host == "" {
		return fmt.Errorf("config: APP_BASE_URL must be a valid http/https URL, got %q", c.AppBaseURL)
	}
	return nil
}

func parseInt32(raw, name string) (int32, error) {
	v, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("config: invalid %s: %w", name, err)
	}
	return int32(v), nil
}

func parseCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

