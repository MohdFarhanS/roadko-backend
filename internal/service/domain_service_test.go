package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/service"
)

type stubDNSResolver struct {
	records map[string]string
	err     error
}

func (r *stubDNSResolver) LookupCNAME(_ context.Context, host string) (string, error) {
	if r.err != nil {
		return "", r.err
	}
	target, ok := r.records[host]
	if !ok {
		return "", errors.New("no such host")
	}
	return target, nil
}

func TestDomainService_ResolveHost(t *testing.T) {
	wsRepo := newMemWorkspaceRepo()
	ownerID := uuid.New()

	freeWS, _, err := wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name:          "Acme Free",
		Slug:          "acme",
		BrandColor:    "#C2410C",
		Plan:          domain.PlanFree,
		LocaleDefault: domain.LocaleID,
	}, ownerID, nil)
	if err != nil {
		t.Fatalf("seed free workspace: %v", err)
	}

	proWS, _, err := wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name:          "Beta Pro",
		Slug:          "beta",
		BrandColor:    "#111111",
		Plan:          domain.PlanPro,
		LocaleDefault: domain.LocaleEN,
	}, uuid.New(), nil)
	if err != nil {
		t.Fatalf("seed pro workspace: %v", err)
	}

	verifiedDomain := "feedback.beta.io"
	if _, err := wsRepo.UpdateCustomDomain(context.Background(), proWS.ID, &verifiedDomain, true); err != nil {
		t.Fatalf("seed verified domain: %v", err)
	}

	unverifiedWS, _, err := wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name: "Gamma Pro",
		Slug: "gamma",
		Plan: domain.PlanPro,
	}, uuid.New(), nil)
	if err != nil {
		t.Fatalf("seed gamma workspace: %v", err)
	}
	unverifiedDomain := "feedback.gamma.io"
	if _, err := wsRepo.UpdateCustomDomain(context.Background(), unverifiedWS.ID, &unverifiedDomain, false); err != nil {
		t.Fatalf("seed unverified domain: %v", err)
	}

	svc := service.NewDomainService(wsRepo, &stubDNSResolver{}, "roadko.com", "cname.roadko.com")

	// 1. Subdomain resolution strips port and exposes show_powered_by + locale_default
	info, err := svc.ResolveHost(context.Background(), "ACME.RoadKo.com:3000")
	if err != nil {
		t.Fatalf("ResolveHost subdomain: %v", err)
	}
	if info.ID != freeWS.ID || info.ResolvedBy != "subdomain" || !info.ShowPoweredBy || info.LocaleDefault != domain.LocaleID {
		t.Fatalf("unexpected subdomain info: %+v", info)
	}

	// 2. Verified custom domain resolution
	proInfo, err := svc.ResolveHost(context.Background(), "feedback.beta.io.")
	if err != nil {
		t.Fatalf("ResolveHost custom domain: %v", err)
	}
	if proInfo.ID != proWS.ID || proInfo.ResolvedBy != "custom_domain" || proInfo.ShowPoweredBy {
		t.Fatalf("unexpected custom domain info: %+v", proInfo)
	}

	// 3. Unverified custom domain must not resolve (prevents domain hijacking)
	if _, err := svc.ResolveHost(context.Background(), "feedback.gamma.io"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unverified custom domain, got %v", err)
	}

	// 4. Apex & reserved subdomains return ErrNotFound
	for _, h := range []string{"roadko.com", "app.roadko.com", "api.roadko.com", "a.b.roadko.com"} {
		if _, err := svc.ResolveHost(context.Background(), h); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("expected ErrNotFound for host %q, got %v", h, err)
		}
	}

	// 5. Malformed host returns ErrValidation
	for _, bad := range []string{"", "http://acme.roadko.com", "not a host", "localhost"} {
		if _, err := svc.ResolveHost(context.Background(), bad); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("expected ErrValidation for bad host %q, got %v", bad, err)
		}
	}
}

func TestDomainService_ConfigureCustomDomain_PaywallValidationAndDNS(t *testing.T) {
	wsRepo := newMemWorkspaceRepo()
	freeOwner := uuid.New()
	proOwner := uuid.New()
	outsider := uuid.New()

	freeWS, _, _ := wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name: "Free Co",
		Slug: "freeco",
		Plan: domain.PlanFree,
	}, freeOwner, nil)

	proWS, _, _ := wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name: "Pro Co",
		Slug: "proco",
		Plan: domain.PlanPro,
	}, proOwner, nil)

	dns := &stubDNSResolver{
		records: map[string]string{},
	}
	svc := service.NewDomainService(wsRepo, dns, "roadko.com", "cname.roadko.com")

	// 1. Non-member -> ErrForbidden
	d := "feedback.proco.com"
	if _, err := svc.ConfigureCustomDomain(context.Background(), outsider, proWS.ID, service.ConfigureCustomDomainInput{
		CustomDomain: &d,
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-member, got %v", err)
	}

	// 2. Free plan -> ErrPlanLimitExceeded (403 plan_limit_exceeded)
	if _, err := svc.ConfigureCustomDomain(context.Background(), freeOwner, freeWS.ID, service.ConfigureCustomDomainInput{
		CustomDomain: &d,
	}); !errors.Is(err, domain.ErrPlanLimitExceeded) {
		t.Fatalf("expected ErrPlanLimitExceeded for free workspace, got %v", err)
	}

	// 3. Invalid custom domains rejected
	for _, invalid := range []string{
		"https://feedback.proco.com",
		"feedback.roadko.com",
		"roadko.com",
		"127.0.0.1",
		"localhost",
		"feedback.proco.com:8443",
		"-bad.proco.com",
	} {
		cand := invalid
		if _, err := svc.ConfigureCustomDomain(context.Background(), proOwner, proWS.ID, service.ConfigureCustomDomainInput{
			CustomDomain: &cand,
		}); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("expected ErrValidation for invalid custom domain %q, got %v", invalid, err)
		}
	}

	// 4. Pro workspace sets domain before CNAME exists -> saved with verified=false, pending
	pendingRes, err := svc.ConfigureCustomDomain(context.Background(), proOwner, proWS.ID, service.ConfigureCustomDomainInput{
		CustomDomain: &d,
	})
	if err != nil {
		t.Fatalf("ConfigureCustomDomain pending: %v", err)
	}
	if pendingRes.Verified || pendingRes.VerificationStatus != "pending" || pendingRes.CNAMETarget != "cname.roadko.com" {
		t.Fatalf("expected pending verification result, got %+v", pendingRes)
	}

	// 5. Wrong CNAME target reports observed_cname and remains unverified
	dns.records["feedback.proco.com"] = "other.provider.net."
	wrongRes, err := svc.ConfigureCustomDomain(context.Background(), proOwner, proWS.ID, service.ConfigureCustomDomainInput{})
	if err != nil {
		t.Fatalf("ConfigureCustomDomain wrong cname: %v", err)
	}
	if wrongRes.Verified || wrongRes.ObservedCNAME != "other.provider.net" || wrongRes.VerificationStatus != "pending" {
		t.Fatalf("expected mismatch result with observed_cname, got %+v", wrongRes)
	}

	// 6. Correct CNAME verifies domain on re-check without resending custom_domain
	dns.records["feedback.proco.com"] = "CNAME.RoadKo.com."
	okRes, err := svc.ConfigureCustomDomain(context.Background(), proOwner, proWS.ID, service.ConfigureCustomDomainInput{})
	if err != nil {
		t.Fatalf("ConfigureCustomDomain verified: %v", err)
	}
	if !okRes.Verified || okRes.VerificationStatus != "verified" || okRes.ObservedCNAME != "cname.roadko.com" {
		t.Fatalf("expected verified result, got %+v", okRes)
	}

	// 7. Removing custom domain clears it
	empty := ""
	remRes, err := svc.ConfigureCustomDomain(context.Background(), proOwner, proWS.ID, service.ConfigureCustomDomainInput{
		CustomDomain: &empty,
	})
	if err != nil {
		t.Fatalf("ConfigureCustomDomain remove: %v", err)
	}
	if remRes.Verified || remRes.VerificationStatus != "removed" || remRes.Workspace.CustomDomain != nil {
		t.Fatalf("expected removed state, got %+v", remRes)
	}
}
