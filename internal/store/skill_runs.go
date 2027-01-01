package store

import (
	"context"
	"time"
)

// PrefixSkillRun starts a skill run id.
const PrefixSkillRun = "srun"

// SkillRunStatus is where a skill run is.
type SkillRunStatus string

// A run that hit a cap, the budget or a refusal is stopped; one that broke is
// failed. The last four are final.
const (
	RunQueued    SkillRunStatus = "queued"
	RunRunning   SkillRunStatus = "running"
	RunDone      SkillRunStatus = "done"
	RunStopped   SkillRunStatus = "stopped"
	RunFailed    SkillRunStatus = "failed"
	RunCancelled SkillRunStatus = "cancelled"
)

// SkillRun is one run of a skill version (WI-69). Input and Output are
// ciphertext. Money is nano-USD; ReservedNano is what a call not yet accounted
// for may have cost.
type SkillRun struct {
	ID, OrgID, SkillID string
	SkillVersion       int
	KeyID, Model       string
	CreatedBy          string
	// OrgWide lets the built-in tools read the organisation's data.
	OrgWide                        bool
	Source, TriggerID              string
	Status                         SkillRunStatus
	StopReason                     string
	Input, Output                  string
	CacheKey, CachedFrom           string
	Fresh                          bool
	MaxSteps, MaxTokens, MaxSecond int
	CostCapNano                    int64
	CostNano, ReservedNano         int64
	PromptTokens, CompletionTokens int
	CreatedAt                      time.Time
	StartedAt, FinishedAt          time.Time
}

// SkillRunStep is one model call or tool call of a run. Detail is ciphertext.
type SkillRunStep struct {
	RunID                          string
	Seq                            int
	Kind, Name, Status, Detail     string
	CostNano                       int64
	PromptTokens, CompletionTokens int
	CreatedAt                      time.Time
}

// SkillRuns keeps the run queue and history. Writes emit no change signal.
type SkillRuns interface {
	CreateSkillRun(ctx context.Context, r SkillRun) (SkillRun, error)
	GetSkillRun(ctx context.Context, id string) (SkillRun, error)
	// ListSkillRuns returns the org's newest runs.
	ListSkillRuns(ctx context.Context, orgID string, limit int) ([]SkillRun, error)
	// ListRunnableSkillRuns returns queued runs and running runs whose lease
	// ran out, oldest first.
	ListRunnableSkillRuns(ctx context.Context, now time.Time) ([]SkillRun, error)
	CountUnfinishedSkillRuns(ctx context.Context, orgID string) (int, error)
	// ClaimSkillRun takes a queued run and reports whether this call did.
	ClaimSkillRun(ctx context.Context, id string, now, leaseUntil time.Time) (bool, error)
	// ExtendSkillRunLease reports false when the run is no longer running.
	ExtendSkillRunLease(ctx context.Context, id string, until time.Time) (bool, error)
	// ReleaseSkillRun returns a running run to the queue.
	ReleaseSkillRun(ctx context.Context, id string) error
	// SaveSkillRunUsage writes the run's money, tokens and cache key.
	SaveSkillRunUsage(ctx context.Context, r SkillRun) error
	// FinishSkillRun ends a run still in status from with r's Status,
	// StopReason, Output, CachedFrom and FinishedAt, and reports whether this
	// call did.
	FinishSkillRun(ctx context.Context, r SkillRun, from SkillRunStatus) (bool, error)
	// ListCachedSkillRuns returns the newest runs that answered with the cache
	// key since since, at most 20.
	ListCachedSkillRuns(ctx context.Context, orgID, cacheKey string, since time.Time) ([]SkillRun, error)
	DeleteSkillRun(ctx context.Context, id string) error
	// PurgeSkillRuns removes runs finished before before.
	PurgeSkillRuns(ctx context.Context, before time.Time) error
	// SaveSkillRunStep inserts the step, or updates the one with its number.
	SaveSkillRunStep(ctx context.Context, s SkillRunStep) error
	ListSkillRunSteps(ctx context.Context, runID string) ([]SkillRunStep, error)
	// ListAllSkillRuns, ListAllSkillRunSteps and SetSkillRunContent serve key
	// rotation.
	ListAllSkillRuns(ctx context.Context) ([]SkillRun, error)
	ListAllSkillRunSteps(ctx context.Context) ([]SkillRunStep, error)
	SetSkillRunContent(ctx context.Context, id, input, output string) error
}
