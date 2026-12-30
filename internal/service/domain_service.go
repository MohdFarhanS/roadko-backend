package service

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
)

const dnsLookupTimeout = 5 * time.Second

// DNSResolver resolves CNAME records for custom domain verification.
type DNSResolver interface {
	LookupCNAME(ctx context.Context, host string) (string, error)
}

// NetDNSResolver delegates CNAME lookups to Go's standard net.DefaultResolver.
type NetDNSResolver struct{}

// LookupCNAME resolves the canonical CNAME target for host.
func (NetDNSResolver) LookupCNAME(ctx context.Context, host string) (string, error) {
	return net.DefaultResolver.LookupCNAME(ctx, host)
}

// ConfigureCustomDomainInput holds admin request parameters for PATCH /api/v1/workspaces/{wid}/domain.
type ConfigureCustomDomainInput struct {
	CustomDomain *string
	Verify       *bool
}

// DomainService handles tenant host resolution (subdomain & verified custom domain)
// and Pro+/Growth custom domain configuration with DNS CNAME verification.
type DomainService struct {
	workspaces    repository.WorkspaceRepository
	dns           DNSResolver
	primaryDomain string
	cnameTarget   string
}

// NewDomainService constructs a DomainService with safe defaults for primaryDomain, cnameTarget, and DNS resolver.
func NewDomainService(
	workspaces repository.WorkspaceRepository,
	dns DNSResolver,
	primaryDomain string,
	cnameTarget string,
) *DomainService {
	p := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(primaryDomain)), ".")
	if p == "" {
		p = "roadko.com"
	}
	c := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(cnameTarget)), ".")
	if c == "" {
		c = "cname." + p
	}
	if dns == nil {
		dns = NetDNSResolver{}
	}
	return &DomainService{
		workspaces:    workspaces,
		dns:           dns,
		primaryDomain: p,
		cnameTarget:   c,
	}
}

// ResolveHost maps an incoming HTTP host (either <slug>.<primaryDomain> or a verified Pro+ custom domain)
// to public workspace branding and locale settings.
func (s *DomainService) ResolveHost(ctx context.Context, rawHost string) (domain.PublicWorkspaceInfo, error) {
	host, ok := normalizeLookupHost(rawHost)
	if !ok {
		return domain.PublicWorkspaceInfo{}, &ValidationError{Violations: []FieldViolation{{
			Field:   "host",
			Message: "Host must be a valid domain hostname",
			Code:    "invalid_format",
		}}}
	}

	if host == s.primaryDomain {
		return domain.PublicWorkspaceInfo{}, domain.ErrNotFound
	}

	suffix := "." + s.primaryDomain
	if strings.HasSuffix(host, suffix) {
		sub := strings.TrimSuffix(host, suffix)
		if sub == "" || strings.Contains(sub, ".") || domain.IsReservedWorkspaceSlug(sub) {
			return domain.PublicWorkspaceInfo{}, domain.ErrNotFound
		}
		ws, err := s.workspaces.FindBySlug(ctx, sub)
		if err != nil {
			return domain.PublicWorkspaceInfo{}, err
		}
		return toPublicWorkspaceInfo(ws, "subdomain"), nil
	}

	ws, err := s.workspaces.FindByVerifiedCustomDomain(ctx, host)
	if err != nil {
		return domain.PublicWorkspaceInfo{}, err
	}
	if !ws.Plan.AllowsCustomDomain() {
		return domain.PublicWorkspaceInfo{}, domain.ErrNotFound
	}
	return toPublicWorkspaceInfo(ws, "custom_domain"), nil
}

// ConfigureCustomDomain sets, verifies (via DNS CNAME), or removes a workspace custom domain.
// Free plan workspaces are rejected with domain.ErrPlanLimitExceeded (403 plan_limit_exceeded).
func (s *DomainService) ConfigureCustomDomain(
	ctx context.Context,
	userID, workspaceID uuid.UUID,
	in ConfigureCustomDomainInput,
) (domain.CustomDomainResult, error) {
	if _, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID); err != nil {
		return domain.CustomDomainResult{}, err
	}

	ws, err := s.workspaces.FindByID(ctx, workspaceID)
	if err != nil {
		return domain.CustomDomainResult{}, err
	}

	if !ws.Plan.AllowsCustomDomain() {
		return domain.CustomDomainResult{}, domain.ErrPlanLimitExceeded
	}

	// Determine target domain: explicit update (including "" to remove) or re-verify existing domain.
	var targetDomain string
	removing := false
	if in.CustomDomain != nil {
		trimmed := strings.TrimSpace(*in.CustomDomain)
		if trimmed == "" {
			removing = true
		} else {
			validated, ok := validateCustomDomain(trimmed, s.primaryDomain)
			if !ok {
				return domain.CustomDomainResult{}, &ValidationError{Violations: []FieldViolation{{
					Field:   "custom_domain",
					Message: fmt.Sprintf("Custom domain must be a valid external domain (for example feedback.acme.com) and cannot be under %s", s.primaryDomain),
					Code:    "invalid_domain",
				}}}
			}
			targetDomain = validated
		}
	} else {
		if ws.CustomDomain == nil || strings.TrimSpace(*ws.CustomDomain) == "" {
			return domain.CustomDomainResult{}, &ValidationError{Violations: []FieldViolation{{
				Field:   "custom_domain",
				Message: "Custom domain is required because no custom domain is currently configured",
				Code:    "required",
			}}}
		}
		targetDomain = strings.ToLower(strings.TrimSpace(*ws.CustomDomain))
	}

	if removing {
		updated, err := s.workspaces.UpdateCustomDomain(ctx, workspaceID, nil, false)
		if err != nil {
			return domain.CustomDomainResult{}, err
		}
		return domain.CustomDomainResult{
			Workspace:           updated,
			CustomDomain:        "",
			Verified:            false,
			CNAMETarget:         s.cnameTarget,
			VerificationStatus:  "removed",
			VerificationMessage: "Custom domain has been removed from this workspace.",
		}, nil
	}

	shouldVerify := true
	if in.Verify != nil {
		shouldVerify = *in.Verify
	}

	verified := false
	observedCNAME := ""
	status := "pending"
	message := fmt.Sprintf("Add a CNAME DNS record pointing %s to %s, then trigger verification.", targetDomain, s.cnameTarget)

	if shouldVerify {
		lookupCtx, cancel := context.WithTimeout(ctx, dnsLookupTimeout)
		cname, lookupErr := s.dns.LookupCNAME(lookupCtx, targetDomain)
		cancel()

		normalizedObserved := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(cname)), ".")
		if lookupErr == nil && normalizedObserved != "" && normalizedObserved != targetDomain {
			observedCNAME = normalizedObserved
		}

		if lookupErr == nil && normalizedObserved == s.cnameTarget {
			verified = true
			status = "verified"
			message = fmt.Sprintf("DNS CNAME verified. %s now points to %s.", targetDomain, s.cnameTarget)
		} else if observedCNAME != "" {
			message = fmt.Sprintf("Found CNAME %s pointing to %s instead of %s. Update your DNS record and verify again.", targetDomain, observedCNAME, s.cnameTarget)
		}
	}

	domainCopy := targetDomain
	updated, err := s.workspaces.UpdateCustomDomain(ctx, workspaceID, &domainCopy, verified)
	if err != nil {
		return domain.CustomDomainResult{}, err
	}

	return domain.CustomDomainResult{
		Workspace:           updated,
		CustomDomain:        targetDomain,
		Verified:            verified,
		CNAMETarget:         s.cnameTarget,
		ObservedCNAME:       observedCNAME,
		VerificationStatus:  status,
		VerificationMessage: message,
	}, nil
}

func toPublicWorkspaceInfo(ws domain.Workspace, resolvedBy string) domain.PublicWorkspaceInfo {
	var customDomain *string
	if ws.CustomDomain != nil && ws.CustomDomainVerified {
		v := *ws.CustomDomain
		customDomain = &v
	}
	return domain.PublicWorkspaceInfo{
		ID:                   ws.ID,
		Name:                 ws.Name,
		Slug:                 ws.Slug,
		CustomDomain:         customDomain,
		CustomDomainVerified: ws.CustomDomainVerified,
		BrandColor:           ws.BrandColor,
		LogoURL:              ws.LogoURL,
		LocaleDefault:        ws.LocaleDefault,
		ShowPoweredBy:        ws.Plan == domain.PlanFree,
		ResolvedBy:           resolvedBy,
	}
}
