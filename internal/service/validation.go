package service

import (
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
)

var (
	workspaceSlugRegex = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{1,48}[a-z0-9])$`)
	boardSlugRegex     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,48}[a-z0-9])?$`)
	hexColorRegex      = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
	nonSlugCharsRegex  = regexp.MustCompile(`[^a-z0-9]+`)
	githubIssuePRRegex = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/(issues|pull)/[1-9][0-9]*$`)
	domainLabelRegex   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	tldLabelRegex      = regexp.MustCompile(`^[a-z]{2,63}$`)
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

// normalizeLookupHost strips optional port, whitespace, and trailing dot, and checks basic hostname validity.
func normalizeLookupHost(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " /\\?#") {
		return "", false
	}
	host := trimmed
	if strings.Contains(host, ":") {
		h, _, err := net.SplitHostPort(host)
		if err != nil {
			return "", false
		}
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if !isValidHostname(host) {
		return "", false
	}
	return host, true
}

// validateCustomDomain strictly validates a tenant custom domain, rejecting schemes, ports, IPs,
// reserved local TLDs, and RoadKo's own primary domain or subdomains.
func validateCustomDomain(raw, primaryDomain string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " /\\:?#") {
		return "", false
	}
	host := strings.TrimSuffix(strings.ToLower(trimmed), ".")
	if !isValidHostname(host) {
		return "", false
	}
	if net.ParseIP(host) != nil {
		return "", false
	}
	if host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") {
		return "", false
	}
	primary := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(primaryDomain)), ".")
	if primary != "" && (host == primary || strings.HasSuffix(host, "."+primary)) {
		return "", false
	}
	return host, true
}

func isValidHostname(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if !domainLabelRegex.MatchString(label) {
			return false
		}
	}
	tld := labels[len(labels)-1]
	return tldLabelRegex.MatchString(tld)
}

func validateChangelogLabels(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return []string{}, true
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		normalized := strings.ToLower(strings.TrimSpace(item))
		if normalized == "" {
			return nil, false
		}
		lbl := domain.ChangelogLabel(normalized)
		if !lbl.IsValid() {
			return nil, false
		}
		if _, exists := seen[normalized]; !exists {
			seen[normalized] = struct{}{}
			out = append(out, normalized)
		}
	}
	return out, true
}

func dedupeUUIDs(ids []uuid.UUID) []uuid.UUID {
	if len(ids) == 0 {
		return []uuid.UUID{}
	}
	seen := make(map[uuid.UUID]struct{}, len(ids))
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id == uuid.Nil {
			continue
		}
		if _, exists := seen[id]; !exists {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}
