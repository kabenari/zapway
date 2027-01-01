package sqlstore

import (
	"context"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// Skill triggers are not part of the config snapshot: no lock, no change signal.

func optMS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func skillTriggerFrom(r sqlcgen.SkillTrigger) store.SkillTrigger {
	return store.SkillTrigger{ID: r.ID, OrgID: r.OrgID, SkillID: r.SkillID, KeyID: r.KeyID, Model: r.Model, Kind: r.Kind,
		EveryCalls: int(r.EveryCalls), EveryMinutes: int(r.EveryMinutes), Finding: r.Finding, Input: r.Input,
		MaxCostNano: r.MaxCostNano, MinGapMinutes: int(r.MinGapMinutes), Notify: r.Notify, OrgWide: r.OrgWide,
		CreatedBy: r.CreatedBy, Pending: r.Pending, NextAt: fromMS(r.NextAt), LastRunAt: fromMS(r.LastRunAt),
		LastRunID: r.LastRunID, Seen: r.Seen, Note: r.Note, Revision: int(r.Revision), CreatedAt: fromMS(r.CreatedAt)}
}

// CreateSkillTrigger implements store.SkillTriggers.
func (s *Store) CreateSkillTrigger(ctx context.Context, t store.SkillTrigger) (store.SkillTrigger, error) {
	for field, v := range map[string]string{"org_id": t.OrgID, "skill_id": t.SkillID, "key_id": t.KeyID, "model": t.Model} {
		if err := required(field, v); err != nil {
			return store.SkillTrigger{}, err
		}
	}
	t.ID, t.CreatedAt, t.Revision = idOr(t.ID, store.PrefixSkillTrigger), s.now(), 1
	err := s.write(ctx, "create skill trigger", false, func(q *sqlcgen.Queries) error {
		return q.CreateSkillTrigger(ctx, sqlcgen.CreateSkillTriggerParams{ID: t.ID, OrgID: t.OrgID, SkillID: t.SkillID,
			KeyID: t.KeyID, Model: t.Model, Kind: t.Kind, EveryCalls: int64(t.EveryCalls), EveryMinutes: int64(t.EveryMinutes),
			Finding: t.Finding, Input: t.Input, MaxCostNano: t.MaxCostNano, MinGapMinutes: int64(t.MinGapMinutes),
			Notify: t.Notify, OrgWide: t.OrgWide, CreatedBy: t.CreatedBy, NextAt: optMS(t.NextAt), Seen: t.Seen,
			CreatedAt: t.CreatedAt.UnixMilli()})
	})
	if err != nil {
		return store.SkillTrigger{}, err
	}
	return t, nil
}

// GetSkillTrigger implements store.SkillTriggers.
func (s *Store) GetSkillTrigger(ctx context.Context, id string) (store.SkillTrigger, error) {
	row, err := s.r.GetSkillTrigger(ctx, id)
	return one(s.d, "get skill trigger", row, err, skillTriggerFrom)
}

// ListSkillTriggers implements store.SkillTriggers.
func (s *Store) ListSkillTriggers(ctx context.Context) ([]store.SkillTrigger, error) {
	rows, err := s.r.ListSkillTriggers(ctx)
	return many(s.d, "list skill triggers", rows, err, skillTriggerFrom)
}

// DeleteSkillTrigger implements store.SkillTriggers.
func (s *Store) DeleteSkillTrigger(ctx context.Context, id string) error {
	n, err := s.jobRows(ctx, "delete skill trigger", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteSkillTrigger(ctx, id) })
	if err == nil && n == 0 {
		return store.ErrNotFound
	}
	return err
}

// AddSkillTriggerCalls implements store.SkillTriggers.
func (s *Store) AddSkillTriggerCalls(ctx context.Context, keyID string, calls int64) error {
	_, err := s.jobRows(ctx, "count skill trigger calls", func(q *sqlcgen.Queries) (int64, error) {
		return q.AddSkillTriggerCalls(ctx, sqlcgen.AddSkillTriggerCallsParams{KeyID: keyID, Calls: calls})
	})
	return err
}

// ClaimSkillTrigger implements store.SkillTriggers.
func (s *Store) ClaimSkillTrigger(ctx context.Context, t store.SkillTrigger, used int64) (bool, error) {
	n, err := s.jobRows(ctx, "claim skill trigger", func(q *sqlcgen.Queries) (int64, error) {
		return q.ClaimSkillTrigger(ctx, sqlcgen.ClaimSkillTriggerParams{ID: t.ID, Used: used, NextAt: optMS(t.NextAt),
			LastRunAt: optMS(t.LastRunAt), Seen: t.Seen, Revision: int64(t.Revision)})
	})
	return n == 1, err
}

// NoteSkillTrigger implements store.SkillTriggers.
func (s *Store) NoteSkillTrigger(ctx context.Context, id, note, lastRunID string) error {
	_, err := s.jobRows(ctx, "note skill trigger", func(q *sqlcgen.Queries) (int64, error) {
		return q.NoteSkillTrigger(ctx, sqlcgen.NoteSkillTriggerParams{ID: id, Note: note, LastRunID: lastRunID})
	})
	return err
}

// SetSkillTriggerInput implements store.SkillTriggers.
func (s *Store) SetSkillTriggerInput(ctx context.Context, id, input string) error {
	_, err := s.jobRows(ctx, "set skill trigger input", func(q *sqlcgen.Queries) (int64, error) {
		return q.SetSkillTriggerInput(ctx, sqlcgen.SetSkillTriggerInputParams{ID: id, Input: input})
	})
	return err
}

// CountUnfinishedSkillRunsFor implements store.SkillTriggers.
func (s *Store) CountUnfinishedSkillRunsFor(ctx context.Context, skillID, keyID string) (int, error) {
	n, err := s.r.CountUnfinishedSkillRunsFor(ctx, sqlcgen.CountUnfinishedSkillRunsForParams{SkillID: skillID, KeyID: keyID})
	if err != nil {
		return 0, s.d.mapErr("count skill runs", err)
	}
	return int(n), nil
}
