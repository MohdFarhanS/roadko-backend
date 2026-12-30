package service_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/service"
)

type stubAttachmentRepo struct {
	verifyErr error
	createErr error
	created   []domain.PostAttachment
}

func (r *stubAttachmentRepo) VerifyCanAttach(_ context.Context, _, _, _ uuid.UUID, _ bool) error {
	return r.verifyErr
}

func (r *stubAttachmentRepo) CreateWithPlanCheck(_ context.Context, att domain.PostAttachment, _ uuid.UUID, _ bool) (domain.PostAttachment, error) {
	if r.createErr != nil {
		return domain.PostAttachment{}, r.createErr
	}
	att.CreatedAt = time.Now().UTC()
	r.created = append(r.created, att)
	return att, nil
}

type stubObjectStore struct {
	putKeys     []string
	deletedKeys []string
	putErr      error
}

func (s *stubObjectStore) PutObject(_ context.Context, key string, _ []byte, _ string) (string, error) {
	if s.putErr != nil {
		return "", s.putErr
	}
	s.putKeys = append(s.putKeys, key)
	return "https://cdn.roadko.com/" + key, nil
}

func (s *stubObjectStore) DeleteObject(_ context.Context, key string) error {
	s.deletedKeys = append(s.deletedKeys, key)
	return nil
}

type stubUnsubRepo struct {
	calledWS   uuid.UUID
	calledUser uuid.UUID
	err        error
}

func (r *stubUnsubRepo) Unsubscribe(_ context.Context, workspaceID, userID uuid.UUID) (domain.UnsubscribeResult, error) {
	r.calledWS = workspaceID
	r.calledUser = userID
	if r.err != nil {
		return domain.UnsubscribeResult{}, r.err
	}
	return domain.UnsubscribeResult{
		Unsubscribed:  true,
		WorkspaceID:   workspaceID,
		WorkspaceName: "Acme",
	}, nil
}

func (r *stubUnsubRepo) IsUnsubscribed(_ context.Context, _, _ uuid.UUID) (bool, error) {
	return false, nil
}

func samplePNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 194, G: 65, B: 12, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestUploadService_StandaloneAndPostAttachments(t *testing.T) {
	wsRepo := newMemWorkspaceRepo()
	ownerID := uuid.New()
	voterID := uuid.New()
	ws, _, _ := wsRepo.CreateWithDefaultBoards(context.Background(), domain.Workspace{
		Name: "Acme", Slug: "acme", Plan: domain.PlanFree,
	}, ownerID, nil)

	attRepo := &stubAttachmentRepo{}
	store := &stubObjectStore{}
	svc := service.NewUploadService(wsRepo, attRepo, store)

	// Non-admin cannot upload unlinked image without post_id
	if _, err := svc.UploadImage(context.Background(), voterID, ws.ID, nil, samplePNGBytes(t)); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for voter standalone upload, got %v", err)
	}
	if len(store.putKeys) != 0 {
		t.Fatalf("expected zero uploads on forbidden request, got %d", len(store.putKeys))
	}

	// Admin can upload standalone cover image
	res, err := svc.UploadImage(context.Background(), ownerID, ws.ID, nil, samplePNGBytes(t))
	if err != nil {
		t.Fatalf("admin standalone upload: %v", err)
	}
	if res.ID != nil || res.PostID != nil || res.ContentType != "image/png" || res.SizeBytes <= 0 {
		t.Fatalf("unexpected standalone upload result: %+v", res)
	}

	// Spoofed HTML file is rejected with ValidationError without touching object store
	prevPuts := len(store.putKeys)
	postID := uuid.New()
	_, err = svc.UploadImage(context.Background(), voterID, ws.ID, &postID, []byte("<html><script>alert(1)</script></html>"))
	var valErr *service.ValidationError
	if !errors.As(err, &valErr) || len(valErr.Violations) == 0 || valErr.Violations[0].Code != "invalid_file_type" {
		t.Fatalf("expected invalid_file_type ValidationError, got %v", err)
	}
	if len(store.putKeys) != prevPuts {
		t.Fatal("spoofed upload must not write to object store")
	}

	// If DB CreateWithPlanCheck fails after PutObject (concurrent quota race), orphan object is deleted.
	attRepo.createErr = domain.ErrPlanLimitExceeded
	if _, err := svc.UploadImage(context.Background(), voterID, ws.ID, &postID, samplePNGBytes(t)); !errors.Is(err, domain.ErrPlanLimitExceeded) {
		t.Fatalf("expected ErrPlanLimitExceeded, got %v", err)
	}
	if len(store.deletedKeys) != 1 {
		t.Fatalf("expected orphan object cleanup via DeleteObject, got %d deletions", len(store.deletedKeys))
	}
}

func TestUnsubscribeService_TokenValidation(t *testing.T) {
	mgr, err := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", 7*24*time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	repo := &stubUnsubRepo{}
	svc := service.NewUnsubscribeService(mgr, repo)

	// Empty token -> validation error
	var valErr *service.ValidationError
	if _, err := svc.UnsubscribeByToken(context.Background(), "   "); !errors.As(err, &valErr) {
		t.Fatalf("expected ValidationError for empty token, got %v", err)
	}

	// Session JWT -> ErrInvalidToken
	sessionTok, _, _ := mgr.Issue(uuid.New(), "voter@example.com")
	if _, err := svc.UnsubscribeByToken(context.Background(), sessionTok); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for session JWT, got %v", err)
	}

	// Valid unsubscribe token -> succeeds
	wsID := uuid.New()
	uid := uuid.New()
	unsubTok, err := mgr.IssueUnsubscribeToken(wsID, uid)
	if err != nil {
		t.Fatalf("IssueUnsubscribeToken: %v", err)
	}
	res, err := svc.UnsubscribeByToken(context.Background(), unsubTok)
	if err != nil {
		t.Fatalf("UnsubscribeByToken: %v", err)
	}
	if !res.Unsubscribed || repo.calledWS != wsID || repo.calledUser != uid {
		t.Fatalf("unexpected unsubscribe result=%+v repo=(%s,%s)", res, repo.calledWS, repo.calledUser)
	}
}
