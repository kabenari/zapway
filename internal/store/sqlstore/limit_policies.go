package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func limitPolicyFrom(r sqlcgen.LimitPolicy) store.LimitPolicy {
	return store.LimitPolicy{
		ID: r.ID, OrgID: r.OrgID, Name: r.Name, BudgetMode: store.BudgetMode(r.BudgetMode), Body: json.RawMessage(r.Body),
		SharedBudgetID: strPtr(r.SharedBudgetID), CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func policyRequestFrom(r sqlcgen.PolicyRequest) store.PolicyRequest {
	return store.PolicyRequest{
		ID: r.ID, OrgID: r.OrgID, KeyID: r.KeyID, PolicyID: r.PolicyID, RequestedBy: r.RequestedBy, Reason: r.Reason,
		Status: r.Status, DecidedBy: r.DecidedBy, Note: r.Note, CreatedAt: fromMS(r.CreatedAt), DecidedAt: fromMS(r.DecidedAt),
	}
}

func recentFrom(r sqlcgen.RecentRequest) store.RecentRequest {
	out := store.RecentRequest{
		TraceID: r.TraceID, OrgID: r.OrgID, KeyID: r.KeyID, UserID: r.UserID, TeamID: r.TeamID, TS: fromMS(r.Ts),
		Provider: r.Provider, Model: r.Model, Status: int(r.Status), Outcome: r.Outcome, ErrorKind: r.ErrorKind,
		Stream: r.Stream, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CachedTokens: r.CachedTokens, RouteReason: r.RouteReason,
		CostNanoUSD: r.CostNanousd, LatencyMs: r.LatencyMs,
	}
	_ = json.Unmarshal([]byte(r.Tags), &out.Tags) // written by us
	return out
}

func checkLimitPolicy(p store.LimitPolicy) (body string, err error) {
	if err := required("policy name", p.Name); err != nil {
		return "", err
	}
	if p.BudgetMode != store.BudgetPerKey && p.BudgetMode != store.BudgetShared {
		return "", fmt.Errorf("%w: invalid budget_mode", store.ErrInvalid)
	}
	return jsonText("policy body", p.Body)
}

// CreateLimitPolicy implements store.LimitPolicies.
func (s *Store) CreateLimitPolicy(ctx context.Context, p store.LimitPolicy) (store.LimitPolicy, error) {
	body, err := checkLimitPolicy(p)
	if err != nil {
		return store.LimitPolicy{}, fmt.Errorf("create limit policy: %w", err)
	}
	now := s.now()
	var row sqlcgen.LimitPolicy
	err = s.write(ctx, "create limit policy", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateLimitPolicy(ctx, sqlcgen.CreateLimitPolicyParams{
			ID: idOr(p.ID, store.PrefixLimitPolicy), OrgID: p.OrgID, Name: p.Name, BudgetMode: string(p.BudgetMode), Body: body,
			SharedBudgetID: nullStr(p.SharedBudgetID), CreatedAt: tsOr(p.CreatedAt, now), UpdatedAt: tsOr(p.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.LimitPolicy{}, err
	}
	return limitPolicyFrom(row), nil
}

// GetLimitPolicy implements store.LimitPolicies.
func (s *Store) GetLimitPolicy(ctx context.Context, id string) (store.LimitPolicy, error) {
	row, err := s.r.GetLimitPolicy(ctx, id)
	return one(s.d, "get limit policy", row, err, limitPolicyFrom)
}

// ListLimitPolicies implements store.LimitPolicies.
func (s *Store) ListLimitPolicies(ctx context.Context, orgID string) ([]store.LimitPolicy, error) {
	rows, err := s.r.ListLimitPolicies(ctx, orgID)
	return many(s.d, "list limit policies", rows, err, limitPolicyFrom)
}

// UpdateLimitPolicy implements store.LimitPolicies.
func (s *Store) UpdateLimitPolicy(ctx context.Context, p store.LimitPolicy) (store.LimitPolicy, error) {
	body, err := checkLimitPolicy(p)
	if err != nil {
		return store.LimitPolicy{}, fmt.Errorf("update limit policy: %w", err)
	}
	var row sqlcgen.LimitPolicy
	err = s.write(ctx, "update limit policy", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateLimitPolicy(ctx, sqlcgen.UpdateLimitPolicyParams{
			Name: p.Name, BudgetMode: string(p.BudgetMode), Body: body, SharedBudgetID: nullStr(p.SharedBudgetID),
			UpdatedAt: s.now().UnixMilli(), ID: p.ID,
		})
		return err
	})
	if err != nil {
		return store.LimitPolicy{}, err
	}
	return limitPolicyFrom(row), nil
}

// DeleteLimitPolicy implements store.LimitPolicies.
func (s *Store) DeleteLimitPolicy(ctx context.Context, id string) error {
	return s.del(ctx, "delete limit policy", func(q *sqlcgen.Queries) (int64, error) {
		n, err := q.DeleteLimitPolicy(ctx, id)
		if err != nil || n == 0 {
			return n, err
		}
		return n, q.DeleteGuardrailTargetsForScope(ctx, sqlcgen.DeleteGuardrailTargetsForScopeParams{Scope: string(store.GuardrailPolicy), ScopeID: id})
	})
}

// CreatePolicyRequest implements store.LimitPolicies.
func (s *Store) CreatePolicyRequest(ctx context.Context, r store.PolicyRequest) (store.PolicyRequest, error) {
	now := s.now()
	var row sqlcgen.PolicyRequest
	err := s.write(ctx, "create policy request", false, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreatePolicyRequest(ctx, sqlcgen.CreatePolicyRequestParams{
			ID: idOr(r.ID, store.PrefixPolicyRequest), OrgID: r.OrgID, KeyID: r.KeyID, PolicyID: r.PolicyID,
			RequestedBy: r.RequestedBy, Reason: r.Reason, Status: store.RequestPending, CreatedAt: tsOr(r.CreatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.PolicyRequest{}, err
	}
	return policyRequestFrom(row), nil
}

// GetPolicyRequest implements store.LimitPolicies.
func (s *Store) GetPolicyRequest(ctx context.Context, id string) (store.PolicyRequest, error) {
	row, err := s.r.GetPolicyRequest(ctx, id)
	return one(s.d, "get policy request", row, err, policyRequestFrom)
}

// ListPolicyRequests implements store.LimitPolicies.
func (s *Store) ListPolicyRequests(ctx context.Context, orgID string) ([]store.PolicyRequest, error) {
	rows, err := s.r.ListPolicyRequests(ctx, orgID)
	return many(s.d, "list policy requests", rows, err, policyRequestFrom)
}

// DecidePolicyRequest implements store.LimitPolicies.
func (s *Store) DecidePolicyRequest(ctx context.Context, r store.PolicyRequest) error {
	if r.Status != store.RequestApproved && r.Status != store.RequestRejected {
		return fmt.Errorf("decide policy request: %w: invalid status", store.ErrInvalid)
	}
	return s.del(ctx, "decide policy request", func(q *sqlcgen.Queries) (int64, error) {
		return q.DecidePolicyRequest(ctx, sqlcgen.DecidePolicyRequestParams{
			Status: r.Status, DecidedBy: r.DecidedBy, Note: r.Note, DecidedAt: s.now().UnixMilli(), ID: r.ID,
		})
	})
}

// SaveRecentRequests implements store.RecentRequests. It emits no change signal.
func (s *Store) SaveRecentRequests(ctx context.Context, rows []store.RecentRequest, keep int) error {
	if len(rows) == 0 {
		return nil
	}
	if keep < 1 {
		return fmt.Errorf("save recent requests: %w: keep must be positive", store.ErrInvalid)
	}
	return s.write(ctx, "save recent requests", false, func(q *sqlcgen.Queries) error {
		keys := map[string]bool{}
		for _, r := range rows {
			tags, err := json.Marshal(r.Tags)
			if err != nil {
				return err
			}
			keys[r.KeyID] = true
			err = q.InsertRecentRequest(ctx, sqlcgen.InsertRecentRequestParams{
				ID: store.NewID(store.PrefixRecentRequest), TraceID: cleanText(r.TraceID), OrgID: r.OrgID, KeyID: r.KeyID,
				UserID: cleanText(r.UserID), TeamID: r.TeamID, Ts: toMS(r.TS), Provider: cleanText(r.Provider),
				Model: cleanText(r.Model), Status: int64(r.Status), Outcome: r.Outcome, ErrorKind: cleanText(r.ErrorKind),
				Stream: r.Stream, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CachedTokens: r.CachedTokens,
				CostNanousd: r.CostNanoUSD, LatencyMs: r.LatencyMs, Tags: cleanText(string(tags)), RouteReason: cleanText(r.RouteReason),
			})
			if err != nil {
				return err
			}
		}
		// A fixed order, so replicas cannot deadlock.
		for _, id := range slices.Sorted(maps.Keys(keys)) {
			if err := q.PruneRecentRequests(ctx, sqlcgen.PruneRecentRequestsParams{OfKey: id, Keep: int64(keep)}); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListRecentRequests implements store.RecentRequests.
func (s *Store) ListRecentRequests(ctx context.Context, orgID, keyID string, limit int) ([]store.RecentRequest, error) {
	rows, err := s.r.ListRecentRequests(ctx, sqlcgen.ListRecentRequestsParams{OrgID: orgID, KeyID: keyID, MaxRows: int64(limit)})
	return many(s.d, "list recent requests", rows, err, recentFrom)
}
