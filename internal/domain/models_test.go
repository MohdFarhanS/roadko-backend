package domain_test

import (
	"testing"

	"github.com/roadko/roadko-backend/internal/domain"
)

func TestWorkspacePlanRules(t *testing.T) {
	if !domain.PlanFree.IsValid() || !domain.PlanPro.IsValid() || !domain.PlanGrowth.IsValid() {
		t.Fatal("expected known plans to be valid")
	}
	if domain.WorkspacePlan("enterprise").IsValid() {
		t.Fatal("expected unknown plan to be invalid")
	}
	if domain.PlanFree.AllowsCustomDomain() {
		t.Fatal("free plan must not allow custom domain")
	}
	if !domain.PlanPro.AllowsCustomDomain() || !domain.PlanGrowth.AllowsCustomDomain() {
		t.Fatal("pro and growth plans must allow custom domain")
	}
	if domain.PlanFree.MaxBoards() != 2 || domain.PlanPro.MaxBoards() != 0 {
		t.Fatalf("unexpected board limits: free=%d pro=%d", domain.PlanFree.MaxBoards(), domain.PlanPro.MaxBoards())
	}
	if domain.PlanFree.MaxWorkspaces() != 1 || domain.PlanPro.MaxWorkspaces() != 1 || domain.PlanGrowth.MaxWorkspaces() != 3 {
		t.Fatalf("unexpected workspace limits: free=%d pro=%d growth=%d", domain.PlanFree.MaxWorkspaces(), domain.PlanPro.MaxWorkspaces(), domain.PlanGrowth.MaxWorkspaces())
	}
	if domain.PlanFree.MaxAttachmentsPerPost() != 2 || domain.PlanPro.MaxAttachmentsPerPost() != 5 {
		t.Fatalf("unexpected attachment limits: free=%d pro=%d", domain.PlanFree.MaxAttachmentsPerPost(), domain.PlanPro.MaxAttachmentsPerPost())
	}
}

func TestPostStatusAndLocaleValidation(t *testing.T) {
	for _, s := range []domain.PostStatus{
		domain.PostStatusOpen,
		domain.PostStatusUnderReview,
		domain.PostStatusPlanned,
		domain.PostStatusInProgress,
		domain.PostStatusShipped,
		domain.PostStatusClosed,
	} {
		if !s.IsValid() {
			t.Fatalf("expected status %q to be valid", s)
		}
	}
	if domain.PostStatus("pending").IsValid() {
		t.Fatal("expected 'pending' status to be invalid")
	}
	if !domain.PostStatusPlanned.TriggersVoterEmail() || !domain.PostStatusShipped.TriggersVoterEmail() {
		t.Fatal("planned and shipped must trigger voter email")
	}
	if domain.PostStatusOpen.TriggersVoterEmail() || domain.PostStatusClosed.TriggersVoterEmail() {
		t.Fatal("open and closed must not trigger voter email")
	}
	if !domain.LocaleEN.IsValid() || !domain.LocaleID.IsValid() || domain.Locale("fr").IsValid() {
		t.Fatal("locale validation mismatch")
	}
	for _, lbl := range []domain.ChangelogLabel{
		domain.ChangelogLabelNew,
		domain.ChangelogLabelImproved,
		domain.ChangelogLabelFixed,
	} {
		if !lbl.IsValid() {
			t.Fatalf("expected changelog label %q to be valid", lbl)
		}
	}
	if domain.ChangelogLabel("breaking").IsValid() {
		t.Fatal("expected unknown changelog label to be invalid")
	}
}

func TestReservedWorkspaceSlugs(t *testing.T) {
	for _, slug := range []string{"app", "API", "www", "admin", "status", "  billing "} {
		if !domain.IsReservedWorkspaceSlug(slug) {
			t.Fatalf("expected %q to be reserved", slug)
		}
	}
	for _, slug := range []string{"acme", "roadko-demo", "my-startup"} {
		if domain.IsReservedWorkspaceSlug(slug) {
			t.Fatalf("expected %q to be allowed", slug)
		}
	}
}
