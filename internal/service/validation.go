package service

import (
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"strings"

	"github.com/roadko/roadko-backend/internal/domain"
)

var (
	workspaceSlugRegex = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{1,48}[a-z0-9])$`)
	boardSlugRegex     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,48}[a-z0-9])?$`)
	hexColorRegex      = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
	nonSlugCharsRegex  = regexp.MustCompile(`[^a-z0-9]+`)
	githubIssuePRRegex = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/(issues|pull)/[1-9][0-9]*$`)
)

// FieldViolation represents a single field-level validation error.
type FieldViolation struct {
	Field   string
	Message string
	Code    string
}

// ValidationError collects one or more field validation violations and wraps domain.ErrValidation.
type ValidationError struct {
	Violations []FieldViolation
}

func (e *ValidationError) Error() string {
	if len(e.Violations) == 0 {
		return domain.ErrValidation.Error()
	}
	return fmt.Sprintf("validation failed: %s (%s)", e.Violations[0].Field, e.Violations[0].Message)
}

func (e *ValidationError) Unwrap() error {
	return domain.ErrValidation
}

func validateEmail(raw string) (string, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" || len(trimmed) > 254 {
		return "", false
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed {
		return "", false
	}
	at := strings.LastIndexByte(trimmed, '@')
	if at <= 0 || at >= len(trimmed)-1 {
		return "", false
	}
	domainPart := trimmed[at+1:]
	if !strings.Contains(domainPart, ".") || strings.HasPrefix(domainPart, ".") || strings.HasSuffix(domainPart, ".") {
		return "", false
	}
	return trimmed, true
}

func validateSafeRedirect(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", true
	}
	if len(trimmed) > 512 {
		return "", false
	}
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") {
		return "", false
	}
	if strings.ContainsAny(trimmed, "\\\r\n") {
		return "", false
	}
	return trimmed, true
}

func validateHexColor(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if !hexColorRegex.MatchString(trimmed) {
		return "", false
	}
	return strings.ToUpper(trimmed), true
}

func validateOptionalHTTPURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", true
	}
	if len(trimmed) > 512 {
		return "", false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", false
	}
	return trimmed, true
}

func validateOptionalGitHubURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", true
	}
	if len(trimmed) > 512 || strings.Contains(trimmed, "..") {
		return "", false
	}
	if !githubIssuePRRegex.MatchString(trimmed) {
		return "", false
	}
	return trimmed, true
}

func slugify(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	slug := nonSlugCharsRegex.ReplaceAllString(lower, "-")
	slug = strings.Trim(slug, "-")
	if len(slug) > 50 {
		slug = strings.TrimRight(slug[:50], "-")
	}
	return slug
}

func defaultNameFromEmail(email string) string {
	if at := strings.IndexByte(email, '@'); at > 0 {
		return email[:at]
	}
	return ""
}
