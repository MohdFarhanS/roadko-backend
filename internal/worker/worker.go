package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/mailer"
	"github.com/roadko/roadko-backend/internal/repository"
)

const (
	defaultPollInterval      = 3 * time.Second
	defaultConcurrency       = 2
	defaultMaxAttempts       = 3
	defaultVisibilityTimeout = 5 * time.Minute
)

// Options configures the PostgreSQL FOR UPDATE SKIP LOCKED background email worker.
type Options struct {
	Jobs              repository.JobRepository
	Mailer            mailer.Mailer
	Tokens            *auth.TokenManager
	AppBaseURL        string
	APIBaseURL        string
	Logger            *slog.Logger
	PollInterval      time.Duration
	Concurrency       int
	MaxAttempts       int
	VisibilityTimeout time.Duration
	RetryBackoff      func(attempt int) time.Duration
}

// Worker polls PostgreSQL background_jobs using FOR UPDATE SKIP LOCKED and dispatches voter emails.
type Worker struct {
	jobs              repository.JobRepository
	mailer            mailer.Mailer
	tokens            *auth.TokenManager
	appBaseURL        string
	apiBaseURL        string
	logger            *slog.Logger
	pollInterval      time.Duration
	concurrency       int
	maxAttempts       int
	visibilityTimeout time.Duration
	retryBackoff      func(attempt int) time.Duration
}

// New constructs a Worker with safe defaults.
func New(opts Options) *Worker {
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = defaultConcurrency
	}
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxAttempts
	}
	visibilityTimeout := opts.VisibilityTimeout
	if visibilityTimeout <= 0 {
		visibilityTimeout = defaultVisibilityTimeout
	}
	backoff := opts.RetryBackoff
	if backoff == nil {
		backoff = defaultRetryBackoff
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &Worker{
		jobs:              opts.Jobs,
		mailer:            opts.Mailer,
		tokens:            opts.Tokens,
		appBaseURL:        strings.TrimRight(strings.TrimSpace(opts.AppBaseURL), "/"),
		apiBaseURL:        strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/"),
		logger:            logger,
		pollInterval:      pollInterval,
		concurrency:       concurrency,
		maxAttempts:       maxAttempts,
		visibilityTimeout: visibilityTimeout,
		retryBackoff:      backoff,
	}
}

// Run starts the worker pool and blocks until ctx is canceled and all in-flight jobs finish cleanly.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	w.logger.Info("starting background email worker",
		slog.Int("concurrency", w.concurrency),
		slog.Duration("poll_interval", w.pollInterval),
		slog.Int("max_attempts", w.maxAttempts),
	)

	for i := range w.concurrency {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			w.runLoop(ctx, workerID)
		}(i + 1)
	}

	wg.Wait()
	w.logger.Info("background email worker stopped cleanly")
}

func (w *Worker) runLoop(ctx context.Context, workerID int) {
	timer := time.NewTimer(0)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		// Drain ready jobs back-to-back without waiting for pollInterval until queue is empty.
		for {
			if ctx.Err() != nil {
				return
			}
			processed, err := w.ProcessNext(ctx)
			if err != nil && ctx.Err() == nil {
				w.logger.Error("background_worker_poll_error",
					slog.Int("worker_id", workerID),
					slog.String("error", err.Error()),
				)
				break
			}
			if !processed {
				break
			}
		}

		timer.Reset(w.pollInterval)
	}
}

// ProcessNext claims and executes at most one ready job. Returns processed=false when queue is empty.
func (w *Worker) ProcessNext(ctx context.Context) (bool, error) {
	job, err := w.jobs.ClaimNext(ctx, w.maxAttempts, w.visibilityTimeout)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	w.executeJob(ctx, job)
	return true, nil
}

func (w *Worker) executeJob(ctx context.Context, job domain.BackgroundJob) {
	switch job.JobType {
	case domain.JobTypePostStatusNotification:
		w.handlePostStatusNotification(ctx, job)
	default:
		msg := fmt.Sprintf("unsupported job_type %q", job.JobType)
		w.logger.Error("background_job_permanent_failure",
			slog.Int64("job_id", job.ID),
			slog.String("job_type", job.JobType),
			slog.String("error", msg),
		)
		if err := w.jobs.MarkFailed(ctx, job.ID, nil, msg); err != nil {
			w.logger.Error("background_job_mark_failed_error", slog.Int64("job_id", job.ID), slog.String("error", err.Error()))
		}
	}
}

func (w *Worker) handlePostStatusNotification(ctx context.Context, job domain.BackgroundJob) {
	var payload domain.PostStatusNotificationPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil ||
		payload.WorkspaceID == uuid.Nil ||
		payload.PostID == uuid.Nil {
		errMsg := "malformed post_status_notification payload"
		if err != nil {
			errMsg = fmt.Sprintf("%s: %v", errMsg, err)
		}
		w.logger.Error("background_job_invalid_payload",
			slog.Int64("job_id", job.ID),
			slog.String("error", errMsg),
		)
		if markErr := w.jobs.MarkFailed(ctx, job.ID, nil, errMsg); markErr != nil {
			w.logger.Error("background_job_mark_failed_error", slog.Int64("job_id", job.ID), slog.String("error", markErr.Error()))
		}
		return
	}

	postCtx, err := w.jobs.GetPostNotificationContext(ctx, payload.WorkspaceID, payload.PostID)
	if errors.Is(err, domain.ErrNotFound) {
		// Post or workspace was deleted before notification delivery; complete cleanly.
		if markErr := w.jobs.MarkDone(ctx, job.ID); markErr != nil {
			w.logger.Error("background_job_mark_done_error", slog.Int64("job_id", job.ID), slog.String("error", markErr.Error()))
		}
		return
	}
	if err != nil {
		w.handleRetryOrFail(ctx, job, payload, fmt.Errorf("load notification context: %w", err))
		return
	}

	if postCtx.PostIsHidden {
		if markErr := w.jobs.MarkDone(ctx, job.ID); markErr != nil {
			w.logger.Error("background_job_mark_done_error", slog.Int64("job_id", job.ID), slog.String("error", markErr.Error()))
		}
		return
	}

	recipients, err := w.jobs.ListEligibleVoters(ctx, payload.WorkspaceID, payload.PostID)
	if err != nil {
		w.handleRetryOrFail(ctx, job, payload, fmt.Errorf("list eligible voters: %w", err))
		return
	}

	alreadySent := make(map[uuid.UUID]struct{}, len(payload.SentUserIDs))
	for _, uid := range payload.SentUserIDs {
		alreadySent[uid] = struct{}{}
	}

	postURL := buildPostPublicURL(w.appBaseURL, postCtx)
	var firstErr error
	sentCount := 0

	for _, rec := range recipients {
		if _, done := alreadySent[rec.UserID]; done {
			continue
		}

		unsubToken, err := w.tokens.IssueUnsubscribeToken(postCtx.WorkspaceID, rec.UserID)
		if err != nil {
			firstErr = fmt.Errorf("issue unsubscribe token for %s: %w", rec.UserID, err)
			break
		}
		unsubURL := fmt.Sprintf("%s/api/v1/public/unsubscribe?token=%s", w.apiBaseURL, url.QueryEscape(unsubToken))

		sendErr := w.mailer.SendPostStatusUpdate(ctx, mailer.PostStatusEmail{
			To:             rec.Email,
			RecipientName:  rec.Name,
			WorkspaceName:  postCtx.WorkspaceName,
			PostTitle:      postCtx.PostTitle,
			NewStatus:      payload.NewStatus,
			PostURL:        postURL,
			UnsubscribeURL: unsubURL,
			Locale:         postCtx.LocaleDefault,
		})
		if sendErr != nil {
			firstErr = fmt.Errorf("send email to %s: %w", rec.Email, sendErr)
			break
		}

		alreadySent[rec.UserID] = struct{}{}
		payload.SentUserIDs = append(payload.SentUserIDs, rec.UserID)
		sentCount++
	}

	if firstErr != nil {
		w.handleRetryOrFail(ctx, job, payload, firstErr)
		return
	}

	if err := w.jobs.MarkDone(ctx, job.ID); err != nil {
		w.logger.Error("background_job_mark_done_error", slog.Int64("job_id", job.ID), slog.String("error", err.Error()))
		return
	}

	w.logger.Info("background_job_post_status_notified",
		slog.Int64("job_id", job.ID),
		slog.String("workspace_id", payload.WorkspaceID.String()),
		slog.String("post_id", payload.PostID.String()),
		slog.String("new_status", string(payload.NewStatus)),
		slog.Int("emails_sent", sentCount),
	)
}

func (w *Worker) handleRetryOrFail(
	ctx context.Context,
	job domain.BackgroundJob,
	updatedPayload domain.PostStatusNotificationPayload,
	cause error,
) {
	payloadBytes, marshalErr := json.Marshal(updatedPayload)
	if marshalErr != nil {
		payloadBytes = job.Payload
	}

	if job.Attempts >= w.maxAttempts {
		w.logger.Error("background_job_failed_exhausted",
			slog.Int64("job_id", job.ID),
			slog.Int("attempts", job.Attempts),
			slog.String("error", cause.Error()),
		)
		if err := w.jobs.MarkFailed(ctx, job.ID, payloadBytes, cause.Error()); err != nil {
			w.logger.Error("background_job_mark_failed_error", slog.Int64("job_id", job.ID), slog.String("error", err.Error()))
		}
		return
	}

	delay := w.retryBackoff(job.Attempts)
	w.logger.Warn("background_job_rescheduled",
		slog.Int64("job_id", job.ID),
		slog.Int("attempt", job.Attempts),
		slog.Duration("retry_in", delay),
		slog.String("error", cause.Error()),
	)
	if err := w.jobs.Reschedule(ctx, job.ID, payloadBytes, delay, cause.Error()); err != nil {
		w.logger.Error("background_job_reschedule_error", slog.Int64("job_id", job.ID), slog.String("error", err.Error()))
	}
}

func defaultRetryBackoff(attempt int) time.Duration {
	switch attempt {
	case 1:
		return 30 * time.Second
	case 2:
		return 2 * time.Minute
	default:
		return 5 * time.Minute
	}
}

func buildPostPublicURL(appBaseURL string, ctx domain.PostNotificationContext) string {
	if ctx.CustomDomainVerified && ctx.CustomDomain != nil && strings.TrimSpace(*ctx.CustomDomain) != "" {
		return fmt.Sprintf("https://%s/posts/%s", strings.TrimSpace(*ctx.CustomDomain), ctx.PostSlug)
	}
	parsed, err := url.Parse(appBaseURL)
	if err == nil && parsed.Host != "" {
		hostOnly := parsed.Hostname()
		if hostOnly != "localhost" && net.ParseIP(hostOnly) == nil {
			return fmt.Sprintf("%s://%s.%s/posts/%s", parsed.Scheme, ctx.WorkspaceSlug, parsed.Host, ctx.PostSlug)
		}
	}
	return fmt.Sprintf("%s/%s/posts/%s", strings.TrimRight(appBaseURL, "/"), ctx.WorkspaceSlug, ctx.PostSlug)
}
