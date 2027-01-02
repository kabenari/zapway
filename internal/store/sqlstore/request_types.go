package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func requestSettingsFrom(r sqlcgen.RequestTypeSetting) store.RequestTypeSettings {
	out := store.RequestTypeSettings{OrgID: r.OrgID, Enabled: r.Enabled, Model: r.Model, Backup: r.Backup,
		PayKeyID: r.PayKeyID, Share: int(r.Share), KeyIDs: textList(r.KeyIds), PolicyIDs: textList(r.PolicyIds),
		DailyCapNanoUSD: r.DailyCapNanousd, UpdatedAt: fromMS(r.UpdatedAt)}
	// Both were written by PutRequestTypeSettings.
	_ = json.Unmarshal([]byte(r.Answers), &out.Answers)
	_ = json.Unmarshal([]byte(r.Compare), &out.Compare)
	return out
}

func requestLabelFrom(r sqlcgen.RequestLabel) store.RequestLabel {
	return store.RequestLabel{ID: r.ID, OrgID: r.OrgID, CreatedAt: fromMS(r.CreatedAt), KeyID: r.KeyID, TeamID: r.TeamID,
		ServiceAccountID: r.ServiceAccountID, Provider: r.Provider, Model: r.Model, Status: r.Status,
		Difficulty: r.Difficulty, DifficultyConfidence: r.DifficultyConfidence, Kind: r.Kind, KindConfidence: r.KindConfidence,
		InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CostNanoUSD: r.CostNanousd,
		LabelModel: r.LabelModel, LabelCostNanoUSD: r.LabelCostNanousd, LabelMillis: r.LabelMs}
}

// PutRequestTypeSettings implements store.RequestTypes.
func (s *Store) PutRequestTypeSettings(ctx context.Context, v store.RequestTypeSettings) (store.RequestTypeSettings, error) {
	for field, x := range map[string]string{"org_id": v.OrgID, "model": v.Model, "pay_key_id": v.PayKeyID} {
		if err := required(field, x); err != nil {
			return store.RequestTypeSettings{}, fmt.Errorf("put request type settings: %w", err)
		}
	}
	answers, err := json.Marshal(v.Answers)
	if err != nil {
		return store.RequestTypeSettings{}, fmt.Errorf("put request type settings: %w", err)
	}
	compare, err := json.Marshal(v.Compare)
	if err != nil {
		return store.RequestTypeSettings{}, fmt.Errorf("put request type settings: %w", err)
	}
	var row sqlcgen.RequestTypeSetting
	err = s.write(ctx, "put request type settings", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.PutRequestTypeSettings(ctx, sqlcgen.PutRequestTypeSettingsParams{OrgID: v.OrgID, Enabled: v.Enabled,
			Model: v.Model, Backup: v.Backup, PayKeyID: v.PayKeyID, Share: int64(v.Share), KeyIds: listText(v.KeyIDs),
			PolicyIds: listText(v.PolicyIDs), DailyCapNanousd: v.DailyCapNanoUSD, Answers: string(answers),
			Compare: string(compare), UpdatedAt: s.now().UnixMilli()})
		return err
	})
	if err != nil {
		return store.RequestTypeSettings{}, err
	}
	return requestSettingsFrom(row), nil
}

// GetRequestTypeSettings implements store.RequestTypes.
func (s *Store) GetRequestTypeSettings(ctx context.Context, orgID string) (store.RequestTypeSettings, error) {
	row, err := s.r.GetRequestTypeSettings(ctx, orgID)
	return one(s.d, "get request type settings", row, err, requestSettingsFrom)
}

// ListRequestTypeSettings implements store.RequestTypes.
func (s *Store) ListRequestTypeSettings(ctx context.Context) ([]store.RequestTypeSettings, error) {
	rows, err := s.r.ListRequestTypeSettings(ctx)
	return many(s.d, "list request type settings", rows, err, requestSettingsFrom)
}

// AddRequestLabel implements store.RequestTypes.
func (s *Store) AddRequestLabel(ctx context.Context, l store.RequestLabel) error {
	for field, x := range map[string]string{"org_id": l.OrgID, "key_id": l.KeyID, "status": l.Status} {
		if err := required(field, x); err != nil {
			return fmt.Errorf("add request label: %w", err)
		}
	}
	return s.write(ctx, "add request label", false, func(q *sqlcgen.Queries) error {
		return q.AddRequestLabel(ctx, sqlcgen.AddRequestLabelParams{ID: idOr(l.ID, store.PrefixRequestLabel), OrgID: l.OrgID,
			CreatedAt: tsOr(l.CreatedAt, s.now()), KeyID: l.KeyID, TeamID: l.TeamID, ServiceAccountID: l.ServiceAccountID,
			Provider: cleanText(l.Provider), Model: cleanText(l.Model), Status: l.Status, Difficulty: cleanText(l.Difficulty),
			DifficultyConfidence: l.DifficultyConfidence, Kind: cleanText(l.Kind), KindConfidence: l.KindConfidence,
			InputTokens: l.InputTokens, OutputTokens: l.OutputTokens, CostNanousd: l.CostNanoUSD,
			LabelModel: cleanText(l.LabelModel), LabelCostNanousd: l.LabelCostNanoUSD, LabelMs: l.LabelMillis})
	})
}

// ListRequestLabels implements store.RequestTypes.
func (s *Store) ListRequestLabels(ctx context.Context, orgID string, afterAt time.Time, afterID string, until time.Time, limit int) ([]store.RequestLabel, error) {
	rows, err := s.r.ListRequestLabels(ctx, sqlcgen.ListRequestLabelsParams{OrgID: orgID, Until: until.UnixMilli(),
		AfterAt: toMS(afterAt), AfterID: afterID, Max: int64(limit)})
	return many(s.d, "list request labels", rows, err, requestLabelFrom)
}

// PruneRequestTypes implements store.RequestTypes.
func (s *Store) PruneRequestTypes(ctx context.Context, before time.Time) (int64, error) {
	var n int64
	err := s.write(ctx, "prune request types", false, func(q *sqlcgen.Queries) (err error) {
		if n, err = q.DeleteRequestLabelsBefore(ctx, before.UnixMilli()); err != nil {
			return err
		}
		return q.DeleteRequestTypeSpendBefore(ctx, before.UTC().Format(time.DateOnly))
	})
	return n, err
}

// ReserveRequestTypeSpend implements store.RequestTypes.
func (s *Store) ReserveRequestTypeSpend(ctx context.Context, orgID, day string, nano, capNano int64) (bool, error) {
	var n int64
	err := s.write(ctx, "reserve request type spend", false, func(q *sqlcgen.Queries) (err error) {
		if err = q.StartRequestTypeSpend(ctx, sqlcgen.StartRequestTypeSpendParams{OrgID: orgID, Day: day}); err != nil {
			return err
		}
		n, err = q.ReserveRequestTypeSpend(ctx, sqlcgen.ReserveRequestTypeSpendParams{Amount: nano, OrgID: orgID, Day: day, Cap: capNano})
		return err
	})
	return err == nil && n == 1, err
}

// SettleRequestTypeSpend implements store.RequestTypes.
func (s *Store) SettleRequestTypeSpend(ctx context.Context, orgID, day string, delta int64) error {
	return s.write(ctx, "settle request type spend", false, func(q *sqlcgen.Queries) error {
		return q.SettleRequestTypeSpend(ctx, sqlcgen.SettleRequestTypeSpendParams{Delta: delta, OrgID: orgID, Day: day})
	})
}

// GetRequestTypeSpend implements store.RequestTypes. A day with none is 0.
func (s *Store) GetRequestTypeSpend(ctx context.Context, orgID, day string) (int64, error) {
	n, err := s.r.GetRequestTypeSpend(ctx, sqlcgen.GetRequestTypeSpendParams{OrgID: orgID, Day: day})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, s.d.mapErr("get request type spend", err)
	}
	return n, nil
}
