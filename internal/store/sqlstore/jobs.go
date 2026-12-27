package sqlstore

import (
	"context"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// Job writes are not config writes: no lock, no change signal.

func jobFrom(r sqlcgen.Job) store.Job {
	return store.Job{ID: r.ID, OrgID: r.OrgID, KeyID: r.KeyID, Endpoint: r.Endpoint, Status: store.JobStatus(r.Status),
		Attempts: int(r.Attempts), HTTPStatus: int(r.HttpStatus), ErrorCode: r.ErrorCode, Request: r.Request, Result: r.Result,
		WebhookURL: r.WebhookUrl, WebhookSecret: r.WebhookSecret, WebhookState: r.WebhookState,
		WebhookAttempts: int(r.WebhookAttempts), RunAfter: fromMS(r.RunAfter), CreatedAt: fromMS(r.CreatedAt),
		FinishedAt: fromMS(r.FinishedAt), ExpiresAt: fromMS(r.ExpiresAt)}
}

// jobRows runs a conditional job update and returns how many rows it changed.
func (s *Store) jobRows(ctx context.Context, op string, fn func(q *sqlcgen.Queries) (int64, error)) (n int64, err error) {
	err = s.write(ctx, op, false, func(q *sqlcgen.Queries) (err error) {
		n, err = fn(q)
		return err
	})
	return n, err
}

// CreateJob implements store.Jobs.
func (s *Store) CreateJob(ctx context.Context, j store.Job) error {
	for field, v := range map[string]string{"id": j.ID, "org_id": j.OrgID, "key_id": j.KeyID, "request": j.Request} {
		if err := required(field, v); err != nil {
			return err
		}
	}
	return s.write(ctx, "create job", false, func(q *sqlcgen.Queries) error {
		return q.CreateJob(ctx, sqlcgen.CreateJobParams{ID: j.ID, OrgID: j.OrgID, KeyID: j.KeyID, Endpoint: j.Endpoint,
			Request: j.Request, WebhookUrl: j.WebhookURL, WebhookSecret: j.WebhookSecret,
			RunAfter: toMS(j.RunAfter), CreatedAt: tsOr(j.CreatedAt, s.now()), ExpiresAt: toMS(j.ExpiresAt)})
	})
}

// GetJob implements store.Jobs.
func (s *Store) GetJob(ctx context.Context, id string) (store.Job, error) {
	r, err := s.r.GetJob(ctx, id)
	return one(s.d, "get job", r, err, jobFrom)
}

// CountActiveJobs implements store.Jobs.
func (s *Store) CountActiveJobs(ctx context.Context, keyID string, now time.Time) (int, error) {
	n, err := s.r.CountActiveJobs(ctx, sqlcgen.CountActiveJobsParams{KeyID: keyID, ExpiresAt: now.UnixMilli()})
	if err != nil {
		return 0, s.d.mapErr("count jobs", err)
	}
	return int(n), nil
}

// ListQueuedJobs implements store.Jobs.
func (s *Store) ListQueuedJobs(ctx context.Context, now time.Time, limit int) ([]store.Job, error) {
	rows, err := s.r.ListQueuedJobs(ctx, sqlcgen.ListQueuedJobsParams{Now: now.UnixMilli(), MaxRows: int64(limit)})
	return many(s.d, "list queued jobs", rows, err, jobFrom)
}

// ClaimJob implements store.Jobs.
func (s *Store) ClaimJob(ctx context.Context, id string, now, leaseUntil time.Time) (bool, error) {
	n, err := s.jobRows(ctx, "claim job", func(q *sqlcgen.Queries) (int64, error) {
		return q.ClaimJob(ctx, sqlcgen.ClaimJobParams{ID: id, Now: now.UnixMilli(), LeaseUntil: leaseUntil.UnixMilli()})
	})
	return n == 1, err
}

// ExtendJobLease implements store.Jobs.
func (s *Store) ExtendJobLease(ctx context.Context, id string, until time.Time) (bool, error) {
	n, err := s.jobRows(ctx, "extend job lease", func(q *sqlcgen.Queries) (int64, error) {
		return q.ExtendJobLease(ctx, sqlcgen.ExtendJobLeaseParams{ID: id, LeaseUntil: until.UnixMilli()})
	})
	return n == 1, err
}

// RequeueJob implements store.Jobs.
func (s *Store) RequeueJob(ctx context.Context, id string, runAfter time.Time, httpStatus int, errorCode string) (bool, error) {
	n, err := s.jobRows(ctx, "requeue job", func(q *sqlcgen.Queries) (int64, error) {
		return q.RequeueJob(ctx, sqlcgen.RequeueJobParams{ID: id, RunAfter: toMS(runAfter), HttpStatus: int64(httpStatus), ErrorCode: cleanText(errorCode)})
	})
	return n == 1, err
}

// FinishJob implements store.Jobs.
func (s *Store) FinishJob(ctx context.Context, id string, from store.JobStatus, r store.JobResult, at time.Time) (bool, error) {
	n, err := s.jobRows(ctx, "finish job", func(q *sqlcgen.Queries) (int64, error) {
		return q.FinishJob(ctx, sqlcgen.FinishJobParams{ID: id, FromStatus: string(from), Status: string(r.Status),
			HttpStatus: int64(r.HTTPStatus), ErrorCode: cleanText(r.ErrorCode), Result: r.Result, FinishedAt: at.UnixMilli()})
	})
	return n == 1, err
}

// InterruptStaleJobs implements store.Jobs.
func (s *Store) InterruptStaleJobs(ctx context.Context, now time.Time) (int64, error) {
	return s.jobRows(ctx, "interrupt jobs", func(q *sqlcgen.Queries) (int64, error) {
		return q.InterruptStaleJobs(ctx, now.UnixMilli())
	})
}

// ListDueWebhooks implements store.Jobs.
func (s *Store) ListDueWebhooks(ctx context.Context, now time.Time, limit int) ([]store.Job, error) {
	rows, err := s.r.ListDueWebhooks(ctx, sqlcgen.ListDueWebhooksParams{Now: now.UnixMilli(), MaxRows: int64(limit)})
	return many(s.d, "list due webhooks", rows, err, jobFrom)
}

// ClaimWebhook implements store.Jobs.
func (s *Store) ClaimWebhook(ctx context.Context, id string, now, next time.Time) (bool, error) {
	n, err := s.jobRows(ctx, "claim webhook", func(q *sqlcgen.Queries) (int64, error) {
		return q.ClaimWebhook(ctx, sqlcgen.ClaimWebhookParams{ID: id, Now: now.UnixMilli(), NextAt: next.UnixMilli()})
	})
	return n == 1, err
}

// SetWebhookState implements store.Jobs.
func (s *Store) SetWebhookState(ctx context.Context, id, state string, next time.Time) error {
	return s.write(ctx, "set webhook state", false, func(q *sqlcgen.Queries) error {
		return q.SetWebhookState(ctx, sqlcgen.SetWebhookStateParams{ID: id, WebhookState: state, WebhookNextAt: toMS(next)})
	})
}

// PurgeJobs implements store.Jobs.
func (s *Store) PurgeJobs(ctx context.Context, now time.Time) (int64, error) {
	return s.jobRows(ctx, "purge jobs", func(q *sqlcgen.Queries) (int64, error) {
		return q.PurgeJobs(ctx, now.UnixMilli())
	})
}
