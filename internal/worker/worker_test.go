package worker_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/domain"
	"github.com/roadko/roadko-backend/internal/mailer"
	"github.com/roadko/roadko-backend/internal/worker"
)

type memJobRepo struct {
	mu         sync.Mutex
	jobs       []domain.BackgroundJob
	postCtx    domain.PostNotificationContext
	postCtxErr error
	voters     []domain.NotificationRecipient
}

func (r *memJobRepo) ClaimNext(_ context.Context, maxAttempts int, _ time.Duration) (domain.BackgroundJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	for i := range r.jobs {
		j := &r.jobs[i]
		if j.Status == domain.JobStatusPending && !j.RunAfter.After(now) && j.Attempts < maxAttempts {
			j.Status = domain.JobStatusProcessing
			j.Attempts++
			return *j, nil
		}
	}
	return domain.BackgroundJob{}, domain.ErrNotFound
}

func (r *memJobRepo) MarkDone(_ context.Context, jobID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.jobs {
		if r.jobs[i].ID == jobID {
			r.jobs[i].Status = domain.JobStatusDone
			r.jobs[i].LastError = ""
		}
	}
	return nil
}

func (r *memJobRepo) Reschedule(_ context.Context, jobID int64, payload []byte, retryDelay time.Duration, lastError string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.jobs {
		if r.jobs[i].ID == jobID {
			r.jobs[i].Status = domain.JobStatusPending
			r.jobs[i].Payload = payload
			r.jobs[i].RunAfter = time.Now().UTC().Add(retryDelay)
			r.jobs[i].LastError = lastError
		}
	}
	return nil
}

func (r *memJobRepo) MarkFailed(_ context.Context, jobID int64, payload []byte, lastError string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.jobs {
		if r.jobs[i].ID == jobID {
			r.jobs[i].Status = domain.JobStatusFailed
			if len(payload) > 0 {
				r.jobs[i].Payload = payload
			}
			r.jobs[i].LastError = lastError
		}
	}
	return nil
}

func (r *memJobRepo) GetPostNotificationContext(_ context.Context, _, _ uuid.UUID) (domain.PostNotificationContext, error) {
	if r.postCtxErr != nil {
		return domain.PostNotificationContext{}, r.postCtxErr
	}
	return r.postCtx, nil
}

func (r *memJobRepo) ListEligibleVoters(_ context.Context, _, _ uuid.UUID) ([]domain.NotificationRecipient, error) {
	return r.voters, nil
}

type flakyMailer struct {
	mu          sync.Mutex
	sent        []mailer.PostStatusEmail
	failByEmail map[string]int
}

func (m *flakyMailer) SendMagicLink(_ context.Context, _ mailer.MagicLinkEmail) error { return nil }

func (m *flakyMailer) SendPostStatusUpdate(_ context.Context, msg mailer.PostStatusEmail) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rem := m.failByEmail[msg.To]; rem > 0 {
		m.failByEmail[msg.To] = rem - 1
		return errors.New("simulated resend 503")
	}
	m.sent = append(m.sent, msg)
	return nil
}

func TestWorker_PartialFailureRetryAvoidsDuplicateEmails(t *testing.T) {
	wsID := uuid.New()
	postID := uuid.New()
	u1 := uuid.New()
	u2 := uuid.New()

	payloadBytes, _ := json.Marshal(domain.PostStatusNotificationPayload{
		WorkspaceID: wsID,
		PostID:      postID,
		OldStatus:   domain.PostStatusOpen,
		NewStatus:   domain.PostStatusShipped,
	})

	repo := &memJobRepo{
		jobs: []domain.BackgroundJob{{
			ID:       1,
			JobType:  domain.JobTypePostStatusNotification,
			Payload:  payloadBytes,
			Status:   domain.JobStatusPending,
			RunAfter: time.Now().UTC().Add(-time.Second),
		}},
		postCtx: domain.PostNotificationContext{
			WorkspaceID:   wsID,
			WorkspaceName: "Acme SaaS",
			WorkspaceSlug: "acme",
			LocaleDefault: domain.LocaleEN,
			PostID:        postID,
			PostTitle:     "Dark mode support",
			PostSlug:      "dark-mode-support",
			PostStatus:    domain.PostStatusShipped,
		},
		voters: []domain.NotificationRecipient{
			{UserID: u1, Email: "voter1@example.com", Name: "Voter 1"},
			{UserID: u2, Email: "voter2@example.com", Name: "Voter 2"},
		},
	}

	m := &flakyMailer{
		failByEmail: map[string]int{"voter2@example.com": 1},
	}
	tokens, err := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", 7*24*time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}

	w := worker.New(worker.Options{
		Jobs:         repo,
		Mailer:       m,
		Tokens:       tokens,
		AppBaseURL:   "https://roadko.com",
		APIBaseURL:   "https://api.roadko.com",
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		MaxAttempts:  3,
		RetryBackoff: func(int) time.Duration { return 0 },
	})

	// Attempt 1: voter1 succeeds, voter2 fails -> rescheduled with SentUserIDs=[u1]
	processed, err := w.ProcessNext(context.Background())
	if err != nil || !processed {
		t.Fatalf("attempt 1 ProcessNext: processed=%v err=%v", processed, err)
	}
	if repo.jobs[0].Status != domain.JobStatusPending || repo.jobs[0].Attempts != 1 {
		t.Fatalf("expected rescheduled pending job after attempt 1, got %+v", repo.jobs[0])
	}

	// Attempt 2: voter1 skipped (no duplicate!), voter2 succeeds -> marked done
	processed, err = w.ProcessNext(context.Background())
	if err != nil || !processed {
		t.Fatalf("attempt 2 ProcessNext: processed=%v err=%v", processed, err)
	}
	if repo.jobs[0].Status != domain.JobStatusDone || repo.jobs[0].Attempts != 2 {
		t.Fatalf("expected done job after attempt 2, got %+v", repo.jobs[0])
	}
	if len(m.sent) != 2 {
		t.Fatalf("expected exactly 2 total emails (zero duplicates), got %d", len(m.sent))
	}
	if m.sent[0].PostURL != "https://acme.roadko.com/posts/dark-mode-support" {
		t.Fatalf("unexpected post URL: %q", m.sent[0].PostURL)
	}
	if !strings.HasPrefix(m.sent[0].UnsubscribeURL, "https://api.roadko.com/api/v1/public/unsubscribe?token=") {
		t.Fatalf("unexpected unsubscribe URL: %q", m.sent[0].UnsubscribeURL)
	}
}

func TestWorker_MarksFailedAfterMaxAttemptsAndHandlesMalformedJobs(t *testing.T) {
	wsID := uuid.New()
	postID := uuid.New()
	payloadBytes, _ := json.Marshal(domain.PostStatusNotificationPayload{
		WorkspaceID: wsID,
		PostID:      postID,
		OldStatus:   domain.PostStatusOpen,
		NewStatus:   domain.PostStatusPlanned,
	})

	repo := &memJobRepo{
		jobs: []domain.BackgroundJob{
			{
				ID:       10,
				JobType:  domain.JobTypePostStatusNotification,
				Payload:  payloadBytes,
				Status:   domain.JobStatusPending,
				RunAfter: time.Now().UTC().Add(-time.Second),
			},
			{
				ID:       11,
				JobType:  "unknown_type",
				Payload:  []byte(`{}`),
				Status:   domain.JobStatusPending,
				RunAfter: time.Now().UTC().Add(-time.Second),
			},
		},
		postCtx: domain.PostNotificationContext{
			WorkspaceID:   wsID,
			WorkspaceName: "Acme",
			WorkspaceSlug: "acme",
			LocaleDefault: domain.LocaleID,
			PostID:        postID,
			PostTitle:     "SSO",
			PostSlug:      "sso",
		},
		voters: []domain.NotificationRecipient{
			{UserID: uuid.New(), Email: "alwaysfail@example.com"},
		},
	}

	m := &flakyMailer{
		failByEmail: map[string]int{"alwaysfail@example.com": 10},
	}
	tokens, _ := auth.NewTokenManager("0123456789abcdef0123456789abcdef0123456789abcdef", 7*24*time.Hour)
	w := worker.New(worker.Options{
		Jobs:         repo,
		Mailer:       m,
		Tokens:       tokens,
		AppBaseURL:   "http://localhost:3000",
		APIBaseURL:   "http://localhost:8080",
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		MaxAttempts:  3,
		RetryBackoff: func(int) time.Duration { return 0 },
	})

	for range 4 {
		_, _ = w.ProcessNext(context.Background())
	}

	if repo.jobs[0].Status != domain.JobStatusFailed || repo.jobs[0].Attempts != 3 {
		t.Fatalf("expected job 10 failed after 3 attempts, got status=%s attempts=%d", repo.jobs[0].Status, repo.jobs[0].Attempts)
	}
	if repo.jobs[1].Status != domain.JobStatusFailed {
		t.Fatalf("expected unknown job type immediately failed, got %s", repo.jobs[1].Status)
	}
}
