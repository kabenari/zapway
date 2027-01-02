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
		picks, err := q.DeleteRoutePicksBefore(ctx, before.UnixMilli())
		if err != nil {
			return err
		}
		n += picks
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

func routePickFrom(r sqlcgen.RoutePick) store.RoutePick {
	return store.RoutePick{ID: r.ID, OrgID: r.OrgID, CreatedAt: fromMS(r.CreatedAt), TraceID: r.TraceID, ConfigID: r.ConfigID,
		KeyID: r.KeyID, TeamID: r.TeamID, Reason: r.Reason, Kind: r.Kind, KindConfidence: r.KindConfidence,
		Difficulty: r.Difficulty, DifficultyConfidence: r.DifficultyConfidence, Target: r.Target, Provider: r.Provider,
		Model: r.Model, LabelModel: r.LabelModel, LabelCostNanoUSD: r.LabelCostNanousd, LabelMillis: r.LabelMs}
}

// AddRoutePick implements store.RequestTypes.
func (s *Store) AddRoutePick(ctx context.Context, p store.RoutePick) error {
	for field, x := range map[string]string{"org_id": p.OrgID, "config_id": p.ConfigID, "key_id": p.KeyID,
		"reason": p.Reason, "target": p.Target} {
		if err := required(field, x); err != nil {
			return fmt.Errorf("add route pick: %w", err)
		}
	}
	return s.write(ctx, "add route pick", false, func(q *sqlcgen.Queries) error {
		return q.AddRoutePick(ctx, sqlcgen.AddRoutePickParams{ID: idOr(p.ID, store.PrefixRoutePick), OrgID: p.OrgID,
			CreatedAt: tsOr(p.CreatedAt, s.now()), TraceID: p.TraceID, ConfigID: p.ConfigID, KeyID: p.KeyID, TeamID: p.TeamID,
			Reason: p.Reason, Kind: cleanText(p.Kind), KindConfidence: p.KindConfidence, Difficulty: cleanText(p.Difficulty),
			DifficultyConfidence: p.DifficultyConfidence, Target: cleanText(p.Target), Provider: cleanText(p.Provider),
			Model: cleanText(p.Model), LabelModel: cleanText(p.LabelModel), LabelCostNanousd: p.LabelCostNanoUSD,
			LabelMs: p.LabelMillis})
	})
}

// ListRoutePicks implements store.RequestTypes.
func (s *Store) ListRoutePicks(ctx context.Context, orgID, configID string, limit int) ([]store.RoutePick, error) {
	all := int64(0)
	if configID == "" {
		all = 1
	}
	rows, err := s.r.ListRoutePicks(ctx, sqlcgen.ListRoutePicksParams{OrgID: orgID, ConfigID: configID, AnyConfig: all,
		Max: int64(limit)})
	return many(s.d, "list route picks", rows, err, routePickFrom)
}

// SummarizeRoutePicks implements store.RequestTypes. The 95th percentile is the
// nearest rank.
func (s *Store) SummarizeRoutePicks(ctx context.Context, orgID, configID string, from, to time.Time) (store.RoutePickSummary, error) {
	var out store.RoutePickSummary
	since, until := from.UnixMilli(), to.UnixMilli()
	fail := func(err error) (store.RoutePickSummary, error) {
		return store.RoutePickSummary{}, s.d.mapErr("summarize route picks", err)
	}
	groups, err := s.r.GroupRoutePicks(ctx, sqlcgen.GroupRoutePicksParams{OrgID: orgID, ConfigID: configID, Since: since, Until: until})
	if err != nil {
		return fail(err)
	}
	for _, g := range groups {
		out.Groups = append(out.Groups, store.RoutePickGroup{Reason: g.Reason, Target: g.Target, Count: g.Picks,
			LabelCostNanoUSD: g.CostNanousd})
	}
	delays, err := s.r.CountRoutePickDelays(ctx, sqlcgen.CountRoutePickDelaysParams{OrgID: orgID, ConfigID: configID, Since: since, Until: until})
	if err != nil {
		return fail(err)
	}
	if delays.Asked == 0 {
		return out, nil
	}
	out.Asked, out.MeanLabelMillis = delays.Asked, delays.TotalMs/delays.Asked
	out.P95LabelMillis, err = s.r.GetRoutePickDelayAt(ctx, sqlcgen.GetRoutePickDelayAtParams{OrgID: orgID, ConfigID: configID,
		Since: since, Until: until, Skip: (delays.Asked*95+99)/100 - 1})
	// A prune between the two reads leaves the percentile unknown, not wrong.
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fail(err)
	}
	return out, nil
}
