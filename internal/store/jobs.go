package store

import (
	"context"
	"time"
)

// PrefixJob starts an async job id.
const PrefixJob = "job"

// JobStatus is where an async job is.
type JobStatus string

// Job statuses. The last three are final.
const (
	JobQueued    JobStatus = "queued"
	JobRunning   JobStatus = "running"
	JobSucceeded JobStatus = "succeeded"
	JobFailed    JobStatus = "failed"
	JobCanceled  JobStatus = "canceled"
)

// Webhook delivery states; "" means the job has no webhook or has not ended.
const (
	WebhookPending   = "pending"
	WebhookDelivered = "delivered"
	WebhookFailed    = "failed"
)

// Job is one async request (WI-61). Request, Result, WebhookURL and
// WebhookSecret are ciphertext: the store never sees their content.
type Job struct {
	ID, OrgID, KeyID, Endpoint string
	Status                     JobStatus
	Attempts, HTTPStatus       int
	ErrorCode                  string
	Request, Result            string
	WebhookURL, WebhookSecret  string
	WebhookState               string
	WebhookAttempts            int
	RunAfter, CreatedAt        time.Time
	FinishedAt, ExpiresAt      time.Time
}

// JobResult ends a job.
type JobResult struct {
	Status     JobStatus
	HTTPStatus int
	ErrorCode  string
	Result     string
}

// Jobs is the async job queue. Writes emit no change signal. Only the job
// routes and the job worker call it, never an inference request. Every state
// change is one conditional update, so two processes cannot both win it.
type Jobs interface {
	// CreateJob stores a queued job.
	CreateJob(ctx context.Context, j Job) error
	GetJob(ctx context.Context, id string) (Job, error)
	// CountActiveJobs counts the key's queued and running jobs.
	CountActiveJobs(ctx context.Context, keyID string, now time.Time) (int, error)
	// ListQueuedJobs returns unexpired queued jobs, the next to run first.
	ListQueuedJobs(ctx context.Context, now time.Time, limit int) ([]Job, error)
	// ClaimJob moves a due queued job to running and reports whether this call did.
	ClaimJob(ctx context.Context, id string, now, leaseUntil time.Time) (bool, error)
	// ExtendJobLease reports false when the job is no longer running.
	ExtendJobLease(ctx context.Context, id string, until time.Time) (bool, error)
	// RequeueJob returns a running job to the queue for another attempt.
	RequeueJob(ctx context.Context, id string, runAfter time.Time, httpStatus int, errorCode string) (bool, error)
	// FinishJob ends a job that is still in status from, erases its request and
	// queues its webhook. It reports whether this call did.
	FinishJob(ctx context.Context, id string, from JobStatus, r JobResult, at time.Time) (bool, error)
	// InterruptStaleJobs fails the running jobs whose lease ran out.
	InterruptStaleJobs(ctx context.Context, now time.Time) (int64, error)
	ListDueWebhooks(ctx context.Context, now time.Time, limit int) ([]Job, error)
	// ClaimWebhook counts one delivery attempt and sets the earliest next one.
	ClaimWebhook(ctx context.Context, id string, now, next time.Time) (bool, error)
	// SetWebhookState records a delivery's outcome; next is when a pending
	// webhook is due again.
	SetWebhookState(ctx context.Context, id, state string, next time.Time) error
	// PurgeJobs deletes the jobs expired at now.
	PurgeJobs(ctx context.Context, now time.Time) (int64, error)
}
