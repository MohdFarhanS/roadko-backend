package domain

import "errors"

var (
	ErrNotFound              = errors.New("resource not found")
	ErrConflict              = errors.New("resource conflict")
	ErrForbidden             = errors.New("forbidden")
	ErrUnauthorized          = errors.New("unauthorized")
	ErrValidation            = errors.New("validation failed")
	ErrPlanLimitExceeded     = errors.New("plan limit exceeded")
	ErrInvalidToken          = errors.New("invalid or expired token")
	ErrReservedSlug          = errors.New("slug is reserved")
	ErrSlugTaken             = errors.New("workspace slug is already taken")
	ErrBoardSlugTaken        = errors.New("board slug already exists in this workspace")
	ErrDomainTaken           = errors.New("custom domain is already claimed by another workspace")
	ErrInvalidLinkedPost       = errors.New("one or more linked post IDs do not belong to this workspace")
	ErrPostMerged              = errors.New("post has been merged into another post")
	ErrProviderNotConfigured   = errors.New("provider is not configured")
	ErrInvalidWebhookSignature = errors.New("invalid or expired webhook signature")
	ErrBillingProviderError    = errors.New("billing provider request failed")
)

