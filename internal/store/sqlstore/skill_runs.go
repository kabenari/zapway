package sqlstore

import (
	"context"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// Skill runs are not part of the config snapshot: no lock, no change signal.

func skillRunFrom(r sqlcgen.SkillRun) store.SkillRun {
	return store.SkillRun{ID: r.ID, OrgID: r.OrgID, SkillID: r.SkillID, SkillVersion: int(r.SkillVersion), KeyID: r.KeyID,
		Model: r.Model, CreatedBy: r.CreatedBy, OrgWide: r.OrgWide, Source: r.Source, TriggerID: r.TriggerID,
		Status: store.SkillRunStatus(r.Status), StopReason: r.StopReason, Input: r.Input, Output: r.Output, CacheKey: r.CacheKey,
		CachedFrom: r.CachedFrom, Fresh: r.Fresh, MaxSteps: int(r.MaxSteps), MaxTokens: int(r.MaxTokens),
		MaxSecond: int(r.MaxSeconds), CostCapNano: r.CostCapNano, CostNano: r.CostNano, ReservedNano: r.ReservedNano,
		PromptTokens: int(r.PromptTokens), CompletionTokens: int(r.CompletionTokens), CreatedAt: fromMS(r.CreatedAt),
		StartedAt: fromMS(r.StartedAt), FinishedAt: fromMS(r.FinishedAt)}
}

func skillRunStepFrom(r sqlcgen.SkillRunStep) store.SkillRunStep {
	return store.SkillRunStep{RunID: r.RunID, Seq: int(r.Seq), Kind: r.Kind, Name: r.Name, Status: r.Status, Detail: r.Detail,
		CostNano: r.CostNano, PromptTokens: int(r.PromptTokens), CompletionTokens: int(r.CompletionTokens), CreatedAt: fromMS(r.CreatedAt)}
}

// CreateSkillRun implements store.SkillRuns.
func (s *Store) CreateSkillRun(ctx context.Context, r store.SkillRun) (store.SkillRun, error) {
	for field, v := range map[string]string{"org_id": r.OrgID, "skill_id": r.SkillID, "key_id": r.KeyID, "model": r.Model} {
		if err := required(field, v); err != nil {
			return store.SkillRun{}, err
		}
	}
	r.ID, r.CreatedAt, r.Status = idOr(r.ID, store.PrefixSkillRun), s.now(), store.RunQueued
	err := s.write(ctx, "create skill run", false, func(q *sqlcgen.Queries) error {
		return q.CreateSkillRun(ctx, sqlcgen.CreateSkillRunParams{ID: r.ID, OrgID: r.OrgID, SkillID: r.SkillID,
			SkillVersion: int64(r.SkillVersion), KeyID: r.KeyID, Model: r.Model, CreatedBy: r.CreatedBy, OrgWide: r.OrgWide,
			Source: r.Source, TriggerID: r.TriggerID, Input: r.Input, Fresh: r.Fresh, MaxSteps: int64(r.MaxSteps),
			MaxTokens: int64(r.MaxTokens), MaxSeconds: int64(r.MaxSecond), CostCapNano: r.CostCapNano, CreatedAt: r.CreatedAt.UnixMilli()})
	})
	if err != nil {
		return store.SkillRun{}, err
	}
	return r, nil
}

// GetSkillRun implements store.SkillRuns.
func (s *Store) GetSkillRun(ctx context.Context, id string) (store.SkillRun, error) {
	row, err := s.r.GetSkillRun(ctx, id)
	return one(s.d, "get skill run", row, err, skillRunFrom)
}

// ListSkillRuns implements store.SkillRuns.
func (s *Store) ListSkillRuns(ctx context.Context, orgID string, limit int) ([]store.SkillRun, error) {
	rows, err := s.r.ListSkillRuns(ctx, sqlcgen.ListSkillRunsParams{OrgID: orgID, Limit: int64(limit)})
	return many(s.d, "list skill runs", rows, err, skillRunFrom)
}

// ListAllSkillRuns implements store.SkillRuns.
func (s *Store) ListAllSkillRuns(ctx context.Context) ([]store.SkillRun, error) {
	rows, err := s.r.ListAllSkillRuns(ctx)
	return many(s.d, "list all skill runs", rows, err, skillRunFrom)
}

// ListRunnableSkillRuns implements store.SkillRuns.
func (s *Store) ListRunnableSkillRuns(ctx context.Context, now time.Time) ([]store.SkillRun, error) {
	rows, err := s.r.ListRunnableSkillRuns(ctx, now.UnixMilli())
	return many(s.d, "list runnable skill runs", rows, err, skillRunFrom)
}

// CountUnfinishedSkillRuns implements store.SkillRuns.
func (s *Store) CountUnfinishedSkillRuns(ctx context.Context, orgID string) (int, error) {
	n, err := s.r.CountUnfinishedSkillRuns(ctx, orgID)
	if err != nil {
		return 0, s.d.mapErr("count skill runs", err)
	}
	return int(n), nil
}

// ClaimSkillRun implements store.SkillRuns.
func (s *Store) ClaimSkillRun(ctx context.Context, id string, now, leaseUntil time.Time) (bool, error) {
	n, err := s.jobRows(ctx, "claim skill run", func(q *sqlcgen.Queries) (int64, error) {
		return q.ClaimSkillRun(ctx, sqlcgen.ClaimSkillRunParams{ID: id, Now: now.UnixMilli(), LeaseUntil: leaseUntil.UnixMilli()})
	})
	return n == 1, err
}

// ExtendSkillRunLease implements store.SkillRuns.
func (s *Store) ExtendSkillRunLease(ctx context.Context, id string, until time.Time) (bool, error) {
	n, err := s.jobRows(ctx, "extend skill run lease", func(q *sqlcgen.Queries) (int64, error) {
		return q.ExtendSkillRunLease(ctx, sqlcgen.ExtendSkillRunLeaseParams{ID: id, LeaseUntil: until.UnixMilli()})
	})
	return n == 1, err
}

// ReleaseSkillRun implements store.SkillRuns.
func (s *Store) ReleaseSkillRun(ctx context.Context, id string) error {
	_, err := s.jobRows(ctx, "release skill run", func(q *sqlcgen.Queries) (int64, error) { return q.ReleaseSkillRun(ctx, id) })
	return err
}

// SaveSkillRunUsage implements store.SkillRuns.
func (s *Store) SaveSkillRunUsage(ctx context.Context, r store.SkillRun) error {
	_, err := s.jobRows(ctx, "save skill run usage", func(q *sqlcgen.Queries) (int64, error) {
		return q.SaveSkillRunUsage(ctx, sqlcgen.SaveSkillRunUsageParams{ID: r.ID, CostNano: r.CostNano, ReservedNano: r.ReservedNano,
			PromptTokens: int64(r.PromptTokens), CompletionTokens: int64(r.CompletionTokens), CacheKey: r.CacheKey})
	})
	return err
}

// FinishSkillRun implements store.SkillRuns.
func (s *Store) FinishSkillRun(ctx context.Context, r store.SkillRun, from store.SkillRunStatus) (bool, error) {
	n, err := s.jobRows(ctx, "finish skill run", func(q *sqlcgen.Queries) (int64, error) {
		return q.FinishSkillRun(ctx, sqlcgen.FinishSkillRunParams{ID: r.ID, ToStatus: string(r.Status), StopReason: r.StopReason,
			Output: r.Output, CachedFrom: r.CachedFrom, FinishedAt: r.FinishedAt.UnixMilli(), FromStatus: string(from)})
	})
	return n == 1, err
}

// ListCachedSkillRuns implements store.SkillRuns.
func (s *Store) ListCachedSkillRuns(ctx context.Context, orgID, cacheKey string, since time.Time) ([]store.SkillRun, error) {
	rows, err := s.r.ListCachedSkillRuns(ctx, sqlcgen.ListCachedSkillRunsParams{OrgID: orgID, CacheKey: cacheKey, FinishedAt: since.UnixMilli()})
	return many(s.d, "list cached skill runs", rows, err, skillRunFrom)
}

// DeleteSkillRun implements store.SkillRuns.
func (s *Store) DeleteSkillRun(ctx context.Context, id string) error {
	n, err := s.jobRows(ctx, "delete skill run", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteSkillRun(ctx, id) })
	if err == nil && n == 0 {
		return store.ErrNotFound
	}
	return err
}

// PurgeSkillRuns implements store.SkillRuns.
func (s *Store) PurgeSkillRuns(ctx context.Context, before time.Time) error {
	_, err := s.jobRows(ctx, "purge skill runs", func(q *sqlcgen.Queries) (int64, error) { return q.PurgeSkillRuns(ctx, before.UnixMilli()) })
	return err
}

// SetSkillRunContent implements store.SkillRuns.
func (s *Store) SetSkillRunContent(ctx context.Context, id, input, output string) error {
	_, err := s.jobRows(ctx, "set skill run content", func(q *sqlcgen.Queries) (int64, error) {
		return q.SetSkillRunContent(ctx, sqlcgen.SetSkillRunContentParams{ID: id, Input: input, Output: output})
	})
	return err
}

// SaveSkillRunStep implements store.SkillRuns.
func (s *Store) SaveSkillRunStep(ctx context.Context, st store.SkillRunStep) error {
	return s.write(ctx, "save skill run step", false, func(q *sqlcgen.Queries) error {
		return q.SaveSkillRunStep(ctx, sqlcgen.SaveSkillRunStepParams{RunID: st.RunID, Seq: int64(st.Seq), Kind: st.Kind,
			Name: st.Name, Status: st.Status, Detail: st.Detail, CostNano: st.CostNano, PromptTokens: int64(st.PromptTokens),
			CompletionTokens: int64(st.CompletionTokens), CreatedAt: s.now().UnixMilli()})
	})
}

// ListSkillRunSteps implements store.SkillRuns.
func (s *Store) ListSkillRunSteps(ctx context.Context, runID string) ([]store.SkillRunStep, error) {
	rows, err := s.r.ListSkillRunSteps(ctx, runID)
	return many(s.d, "list skill run steps", rows, err, skillRunStepFrom)
}

// ListAllSkillRunSteps implements store.SkillRuns.
func (s *Store) ListAllSkillRunSteps(ctx context.Context) ([]store.SkillRunStep, error) {
	rows, err := s.r.ListAllSkillRunSteps(ctx)
	return many(s.d, "list all skill run steps", rows, err, skillRunStepFrom)
}
