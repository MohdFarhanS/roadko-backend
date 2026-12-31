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
	defaultDevSessionSecret       = "roadko-dev-only-session-secret-do-not-use-in-prod"
	defaultDevPaddleWebhookSecret = "pdl_ntfset_dev_only_webhook_secret_do_not_use_in_prod"
	minSessionSecretLen           = 32
	defaultSessionTTL             = 7 * 24 * time.Hour
	defaultMagicLinkTTL           = 15 * time.Minute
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
	AppBaseURL              string
	APIBaseURL              string
	PrimaryDomain           string
	CustomDomainCNAMETarget string
	GoogleClientID          string
	ResendAPIKey            string
	EmailFrom               string

	R2AccountID       string
	R2AccessKeyID     string
	R2SecretAccessKey string
	R2BucketName      string
	R2PublicBaseURL   string
	LocalUploadDir    string

	WorkerEnabled      bool
	WorkerPollInterval time.Duration
	WorkerConcurrency  int

	PaddleEnv                 string
	PaddleAPIKey              string
	PaddleAPIBaseURL          string
	PaddleWebhookSecret       string
	PaddlePriceProMonthly     string
	PaddlePriceProYearly      string
	PaddlePriceGrowthMonthly  string
	PaddlePriceGrowthYearly   string
}

// PaddleConfigured returns true when Paddle API key and all plan price IDs are configured for live/sandbox API calls.
func (c Config) PaddleConfigured() bool {
	return c.PaddleAPIKey != "" &&
		c.PaddlePriceProMonthly != "" &&
		c.PaddlePriceProYearly != "" &&
		c.PaddlePriceGrowthMonthly != "" &&
		c.PaddlePriceGrowthYearly != ""
}

// R2Configured returns true when all Cloudflare R2 S3 credentials and public URL are configured.
func (c Config) R2Configured() bool {
	return c.R2AccountID != "" &&
		c.R2AccessKeyID != "" &&
		c.R2SecretAccessKey != "" &&
		c.R2BucketName != "" &&
		c.R2PublicBaseURL != ""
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
	port := getOrDefault("PORT", "8080")
	apiBaseURL := strings.TrimRight(getOrDefault("API_BASE_URL", "http://localhost:"+port), "/")
	primaryDomain := strings.TrimSuffix(strings.ToLower(getOrDefault("PRIMARY_DOMAIN", "roadko.com")), ".")
	cnameTarget := strings.TrimSuffix(strings.ToLower(getOrDefault("CUSTOM_DOMAIN_CNAME_TARGET", "cname."+primaryDomain)), ".")

	workerEnabled, err := strconv.ParseBool(getOrDefault("WORKER_ENABLED", "true"))
	if err != nil {
		return Config{}, fmt.Errorf("config: invalid WORKER_ENABLED: %w", err)
	}
	workerPollInterval, err := time.ParseDuration(getOrDefault("WORKER_POLL_INTERVAL", "3s"))
	if err != nil {
		return Config{}, fmt.Errorf("config: invalid WORKER_POLL_INTERVAL: %w", err)
	}
	workerConcurrency, err := strconv.Atoi(getOrDefault("WORKER_CONCURRENCY", "2"))
	if err != nil {
		return Config{}, fmt.Errorf("config: invalid WORKER_CONCURRENCY: %w", err)
	}

	paddleEnv := strings.ToLower(getOrDefault("PADDLE_ENV", "sandbox"))
	defaultPaddleBaseURL := "https://sandbox-api.paddle.com"
	if paddleEnv == "production" {
		defaultPaddleBaseURL = "https://api.paddle.com"
	}
	paddleAPIBaseURL := strings.TrimRight(getOrDefault("PADDLE_API_BASE_URL", defaultPaddleBaseURL), "/")

	paddleWebhookSecret := getOrDefault("PADDLE_WEBHOOK_SECRET", "")
	if paddleWebhookSecret == "" && appEnv != "production" {
		paddleWebhookSecret = defaultDevPaddleWebhookSecret
	}

	cfg := Config{
		AppEnv:             appEnv,
		Port:               port,
		DatabaseURL:        getOrDefault("DATABASE_URL", ""),
		DBMaxConns:         maxConns,
		DBMinConns:         minConns,
		AutoMigrate:        autoMigrate,
		CORSAllowedOrigins: origins,
		ReadTimeout:        10 * time.Second,
		WriteTimeout:       30 * time.Second,
		IdleTimeout:        60 * time.Second,

		SessionSecret:           sessionSecret,
		SessionTTL:              defaultSessionTTL,
		MagicLinkTTL:            defaultMagicLinkTTL,
		AppBaseURL:              appBaseURL,
		APIBaseURL:              apiBaseURL,
		PrimaryDomain:           primaryDomain,
		CustomDomainCNAMETarget: cnameTarget,
		GoogleClientID:          getOrDefault("GOOGLE_CLIENT_ID", ""),
		ResendAPIKey:            getOrDefault("RESEND_API_KEY", ""),
		EmailFrom:               getOrDefault("EMAIL_FROM", "RoadKo <noreply@roadko.com>"),

		R2AccountID:       getOrDefault("R2_ACCOUNT_ID", ""),
		R2AccessKeyID:     getOrDefault("R2_ACCESS_KEY_ID", ""),
		R2SecretAccessKey: getOrDefault("R2_SECRET_ACCESS_KEY", ""),
		R2BucketName:      getOrDefault("R2_BUCKET_NAME", "roadko-media"),
		R2PublicBaseURL:   strings.TrimRight(getOrDefault("R2_PUBLIC_BASE_URL", ""), "/"),
		LocalUploadDir:    getOrDefault("LOCAL_UPLOAD_DIR", "./tmp/uploads"),

		WorkerEnabled:      workerEnabled,
		WorkerPollInterval: workerPollInterval,
		WorkerConcurrency:  workerConcurrency,

		PaddleEnv:                paddleEnv,
		PaddleAPIKey:             getOrDefault("PADDLE_API_KEY", ""),
		PaddleAPIBaseURL:         paddleAPIBaseURL,
		PaddleWebhookSecret:      paddleWebhookSecret,
		PaddlePriceProMonthly:    getOrDefault("PADDLE_PRICE_PRO_MONTHLY", ""),
		PaddlePriceProYearly:     getOrDefault("PADDLE_PRICE_PRO_YEARLY", ""),
		PaddlePriceGrowthMonthly: getOrDefault("PADDLE_PRICE_GROWTH_MONTHLY", ""),
		PaddlePriceGrowthYearly:  getOrDefault("PADDLE_PRICE_GROWTH_YEARLY", ""),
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
	parsedAPIURL, err := url.Parse(c.APIBaseURL)
	if err != nil || (parsedAPIURL.Scheme != "http" && parsedAPIURL.Scheme != "https") || parsedAPIURL.Host == "" {
		return fmt.Errorf("config: API_BASE_URL must be a valid http/https URL, got %q", c.APIBaseURL)
	}
	if !isValidDomainHost(c.PrimaryDomain) {
		return fmt.Errorf("config: PRIMARY_DOMAIN must be a valid domain hostname, got %q", c.PrimaryDomain)
	}
	if !isValidDomainHost(c.CustomDomainCNAMETarget) {
		return fmt.Errorf("config: CUSTOM_DOMAIN_CNAME_TARGET must be a valid domain hostname, got %q", c.CustomDomainCNAMETarget)
	}
	if c.R2PublicBaseURL != "" {
		parsedR2URL, err := url.Parse(c.R2PublicBaseURL)
		if err != nil || (parsedR2URL.Scheme != "http" && parsedR2URL.Scheme != "https") || parsedR2URL.Host == "" {
			return fmt.Errorf("config: R2_PUBLIC_BASE_URL must be a valid http/https URL, got %q", c.R2PublicBaseURL)
		}
	}
	r2AnyCred := c.R2AccountID != "" || c.R2AccessKeyID != "" || c.R2SecretAccessKey != ""
	if r2AnyCred && !c.R2Configured() {
		return fmt.Errorf("config: R2_ACCOUNT_ID, R2_ACCESS_KEY_ID, R2_SECRET_ACCESS_KEY, R2_BUCKET_NAME, and R2_PUBLIC_BASE_URL must all be set together")
	}
	if c.WorkerPollInterval < 100*time.Millisecond {
		return fmt.Errorf("config: WORKER_POLL_INTERVAL must be >= 100ms, got %s", c.WorkerPollInterval)
	}
	if c.WorkerConcurrency < 1 || c.WorkerConcurrency > 16 {
		return fmt.Errorf("config: WORKER_CONCURRENCY must be between 1 and 16, got %d", c.WorkerConcurrency)
	}
	if c.PaddleEnv != "sandbox" && c.PaddleEnv != "production" {
		return fmt.Errorf("config: PADDLE_ENV must be 'sandbox' or 'production', got %q", c.PaddleEnv)
	}
	parsedPaddleURL, err := url.Parse(c.PaddleAPIBaseURL)
	if err != nil || (parsedPaddleURL.Scheme != "http" && parsedPaddleURL.Scheme != "https") || parsedPaddleURL.Host == "" {
		return fmt.Errorf("config: PADDLE_API_BASE_URL must be a valid http/https URL, got %q", c.PaddleAPIBaseURL)
	}
	if c.AppEnv == "production" && c.PaddleWebhookSecret != "" {
		lowerSecret := strings.ToLower(c.PaddleWebhookSecret)
		if strings.HasPrefix(lowerSecret, "pdl_ntfset_dev_only") || strings.HasPrefix(lowerSecret, "change-me") {
			return fmt.Errorf("config: PADDLE_WEBHOOK_SECRET must not use placeholder value in production")
		}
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

func isValidDomainHost(host string) bool {
	if host == "" || len(host) > 253 || strings.ContainsAny(host, " /:\\") {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '-' {
				return false
			}
		}
	}
	return true
}

