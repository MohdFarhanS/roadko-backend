package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/repository"
	"github.com/roadko/roadko-backend/internal/storage"
)

// UploadService validates uploaded image bytes (magic bytes + decoding + 5 MiB limit),
// stores them in Cloudflare R2 (or local dev store) under a server-generated UUID key,
// and optionally links them to a post_attachments row with atomic plan-limit enforcement.
type UploadService struct {
	workspaces  repository.WorkspaceRepository
	attachments repository.AttachmentRepository
	store       storage.ObjectStore
}

// NewUploadService constructs an UploadService.
func NewUploadService(
	workspaces repository.WorkspaceRepository,
	attachments repository.AttachmentRepository,
	store storage.ObjectStore,
) *UploadService {
	return &UploadService{
		workspaces:  workspaces,
		attachments: attachments,
		store:       store,
	}
}

// UploadImage validates raw image bytes, checks tenant/post permissions and plan limits,
// writes to ObjectStore under a random UUID key, and records post_attachments when postID is given.
func (s *UploadService) UploadImage(
	ctx context.Context,
	userID, workspaceID uuid.UUID,
	postID *uuid.UUID,
	rawData []byte,
) (domain.UploadResult, error) {
	isAdmin, err := s.isWorkspaceAdmin(ctx, workspaceID, userID)
	if err != nil {
		return domain.UploadResult{}, err
	}

	// Standalone uploads without post_id (e.g., changelog cover images or workspace logo) are admin-only
	// so anonymous voters cannot abuse R2 storage with unlinked files.
	if postID == nil {
		if !isAdmin {
			return domain.UploadResult{}, domain.ErrForbidden
		}
	} else {
		if *postID == uuid.Nil {
			return domain.UploadResult{}, &ValidationError{Violations: []FieldViolation{{
				Field:   "post_id",
				Message: "Post ID must be a valid UUID",
				Code:    "invalid_format",
			}}}
		}
		if err := s.attachments.VerifyCanAttach(ctx, workspaceID, *postID, userID, isAdmin); err != nil {
			return domain.UploadResult{}, err
		}
	}

	validated, err := storage.ValidateAndSanitizeImage(rawData)
	if err != nil {
		return domain.UploadResult{}, mapImageValidationError(err)
	}

	key := storage.GenerateObjectKey(workspaceID, validated.Extension)
	publicURL, err := s.store.PutObject(ctx, key, validated.Data, validated.ContentType)
	if err != nil {
		return domain.UploadResult{}, fmt.Errorf("service: upload image to object store: %w", err)
	}

	if postID == nil {
		return domain.UploadResult{
			WorkspaceID: workspaceID,
			PublicURL:   publicURL,
			ContentType: validated.ContentType,
			SizeBytes:   len(validated.Data),
			CreatedAt:   time.Now().UTC(),
		}, nil
	}

	att, err := s.attachments.CreateWithPlanCheck(ctx, domain.PostAttachment{
		ID:          uuid.New(),
		WorkspaceID: workspaceID,
		PostID:      *postID,
		R2Key:       key,
		PublicURL:   publicURL,
		ContentType: validated.ContentType,
		SizeBytes:   len(validated.Data),
	}, userID, isAdmin)
	if err != nil {
		// Best-effort cleanup so failed or race-lost DB inserts do not leave orphan files in R2.
		_ = s.store.DeleteObject(ctx, key)
		return domain.UploadResult{}, err
	}

	attID := att.ID
	pid := att.PostID
	return domain.UploadResult{
		ID:          &attID,
		WorkspaceID: att.WorkspaceID,
		PostID:      &pid,
		PublicURL:   att.PublicURL,
		ContentType: att.ContentType,
		SizeBytes:   att.SizeBytes,
		CreatedAt:   att.CreatedAt,
	}, nil
}

func (s *UploadService) isWorkspaceAdmin(ctx context.Context, workspaceID, userID uuid.UUID) (bool, error) {
	_, err := s.workspaces.GetMemberRole(ctx, workspaceID, userID)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, domain.ErrForbidden) {
		return false, nil
	}
	return false, fmt.Errorf("service: check workspace admin membership: %w", err)
}

func mapImageValidationError(err error) error {
	switch {
	case errors.Is(err, storage.ErrEmptyImage):
		return &ValidationError{Violations: []FieldViolation{{
			Field:   "file",
			Message: "Image file is required",
			Code:    "required",
		}}}
	case errors.Is(err, storage.ErrImageTooLarge):
		return &ValidationError{Violations: []FieldViolation{{
			Field:   "file",
			Message: "Image must be 5 MB or smaller",
			Code:    "file_too_large",
		}}}
	case errors.Is(err, storage.ErrInvalidImageType):
		return &ValidationError{Violations: []FieldViolation{{
			Field:   "file",
			Message: "Only valid JPEG, PNG, WebP, or GIF images are allowed",
			Code:    "invalid_file_type",
		}}}
	case errors.Is(err, storage.ErrImageDimensionsExceeded):
		return &ValidationError{Violations: []FieldViolation{{
			Field:   "file",
			Message: "Image dimensions exceed maximum allowed limits",
			Code:    "dimensions_exceeded",
		}}}
	default:
		return &ValidationError{Violations: []FieldViolation{{
			Field:   "file",
			Message: "Image file is corrupted or could not be decoded",
			Code:    "corrupt_image",
		}}}
	}
}
