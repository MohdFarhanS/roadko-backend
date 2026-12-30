package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// ObjectStore persists and removes uploaded media assets (Cloudflare R2 in production, local disk mock in dev).
type ObjectStore interface {
	PutObject(ctx context.Context, key string, data []byte, contentType string) (string, error)
	DeleteObject(ctx context.Context, key string) error
}

// R2Config configures the AWS SDK v2 S3-compatible Cloudflare R2 client.
type R2Config struct {
	AccountID       string
	AccessKeyID     string
	SecretAccessKey string
	BucketName      string
	PublicBaseURL   string
	Endpoint        string       // Optional override for custom endpoints or unit tests
	HTTPClient      *http.Client // Optional custom HTTP client
}

// R2Store uploads validated media objects to Cloudflare R2 using AWS SDK for Go v2.
type R2Store struct {
	client        *s3.Client
	bucket        string
	publicBaseURL string
}

// NewR2Store initializes an AWS SDK v2 S3 client configured for Cloudflare R2.
// Explicit aws.Config construction avoids reading unrelated host AWS profiles or EC2 IMDS metadata.
func NewR2Store(_ context.Context, cfg R2Config) (*R2Store, error) {
	if strings.TrimSpace(cfg.BucketName) == "" {
		return nil, errors.New("storage: R2 bucket name is required")
	}
	if strings.TrimSpace(cfg.AccessKeyID) == "" || strings.TrimSpace(cfg.SecretAccessKey) == "" {
		return nil, errors.New("storage: R2 access credentials are required")
	}
	if strings.TrimSpace(cfg.PublicBaseURL) == "" {
		return nil, errors.New("storage: R2 public base URL is required")
	}

	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		if strings.TrimSpace(cfg.AccountID) == "" {
			return nil, errors.New("storage: R2 account ID or explicit endpoint is required")
		}
		endpoint = fmt.Sprintf("https://%s.r2.cloudflarestorage.com", strings.TrimSpace(cfg.AccountID))
	}

	awsCfg := aws.Config{
		Region: "auto",
		Credentials: credentials.NewStaticCredentialsProvider(
			strings.TrimSpace(cfg.AccessKeyID),
			strings.TrimSpace(cfg.SecretAccessKey),
			"",
		),
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}
	if cfg.HTTPClient != nil {
		awsCfg.HTTPClient = cfg.HTTPClient
	}

	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	})

	return &R2Store{
		client:        client,
		bucket:        strings.TrimSpace(cfg.BucketName),
		publicBaseURL: strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/"),
	}, nil
}

// PutObject uploads data to Cloudflare R2 with server-verified Content-Type and immutable cache headers.
func (s *R2Store) PutObject(ctx context.Context, key string, data []byte, contentType string) (string, error) {
	cleanKey, err := sanitizeObjectKey(key)
	if err != nil {
		return "", err
	}

	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(cleanKey),
		Body:          bytes.NewReader(data),
		ContentType:   aws.String(contentType),
		ContentLength: aws.Int64(int64(len(data))),
		CacheControl:  aws.String("public, max-age=31536000, immutable"),
	})
	if err != nil {
		return "", fmt.Errorf("storage: R2 PutObject %q: %w", cleanKey, err)
	}

	return s.publicBaseURL + "/" + cleanKey, nil
}

// DeleteObject removes an object from Cloudflare R2.
func (s *R2Store) DeleteObject(ctx context.Context, key string) error {
	cleanKey, err := sanitizeObjectKey(key)
	if err != nil {
		return err
	}
	_, err = s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(cleanKey),
	})
	if err != nil {
		return fmt.Errorf("storage: R2 DeleteObject %q: %w", cleanKey, err)
	}
	return nil
}

// LocalStore persists uploaded media files on local disk for development/testing when R2 is unconfigured.
type LocalStore struct {
	baseDir       string
	publicBaseURL string
}

// NewLocalStore creates a local filesystem ObjectStore rooted at baseDir.
func NewLocalStore(baseDir, publicBaseURL string) (*LocalStore, error) {
	absBase, err := filepath.Abs(strings.TrimSpace(baseDir))
	if err != nil {
		return nil, fmt.Errorf("storage: resolve local upload dir: %w", err)
	}
	if err := os.MkdirAll(absBase, 0o750); err != nil {
		return nil, fmt.Errorf("storage: create local upload dir: %w", err)
	}
	return &LocalStore{
		baseDir:       absBase,
		publicBaseURL: strings.TrimRight(strings.TrimSpace(publicBaseURL), "/"),
	}, nil
}

// BaseDir returns the absolute local directory storing uploaded files.
func (s *LocalStore) BaseDir() string {
	return s.baseDir
}

// PutObject writes data safely beneath BaseDir and returns its dev public URL.
func (s *LocalStore) PutObject(_ context.Context, key string, data []byte, _ string) (string, error) {
	cleanKey, err := sanitizeObjectKey(key)
	if err != nil {
		return "", err
	}

	fullPath, err := s.resolveSafePath(cleanKey)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o750); err != nil {
		return "", fmt.Errorf("storage: create local object parent dir: %w", err)
	}
	if err := os.WriteFile(fullPath, data, 0o640); err != nil {
		return "", fmt.Errorf("storage: write local object: %w", err)
	}

	return s.publicBaseURL + "/" + cleanKey, nil
}

// DeleteObject removes a previously written local object (idempotent if already absent).
func (s *LocalStore) DeleteObject(_ context.Context, key string) error {
	cleanKey, err := sanitizeObjectKey(key)
	if err != nil {
		return err
	}
	fullPath, err := s.resolveSafePath(cleanKey)
	if err != nil {
		return err
	}
	if err := os.Remove(fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("storage: delete local object: %w", err)
	}
	return nil
}

func (s *LocalStore) resolveSafePath(cleanKey string) (string, error) {
	fullPath := filepath.Join(s.baseDir, filepath.FromSlash(cleanKey))
	rel, err := filepath.Rel(s.baseDir, fullPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("storage: object key escapes base directory")
	}
	return fullPath, nil
}

func sanitizeObjectKey(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "\\") || strings.HasPrefix(trimmed, "/") {
		return "", errors.New("storage: invalid object key")
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", errors.New("storage: invalid object key")
	}
	return cleaned, nil
}
