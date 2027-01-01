package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func guardrailFrom(r sqlcgen.Guardrail) store.Guardrail {
	return store.Guardrail{ID: r.ID, OrgID: r.OrgID, Name: r.Name, Template: r.Template, Rules: jsonRaw(r.Rules),
		Enabled: r.Enabled, Check: checkRaw(r.CheckConfig), Secret: r.Secret, CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt)}
}

// checkRaw is the stored check, nil for none.
func checkRaw(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

// CreateGuardrail implements store.Guardrails.
func (s *Store) CreateGuardrail(ctx context.Context, g store.Guardrail) (store.Guardrail, error) {
	for field, v := range map[string]string{"org_id": g.OrgID, "name": g.Name, "template": g.Template} {
		if err := required(field, v); err != nil {
			return store.Guardrail{}, fmt.Errorf("create guardrail: %w", err)
		}
	}
	rules, err := jsonText("rules", g.Rules)
	if err != nil {
		return store.Guardrail{}, fmt.Errorf("create guardrail: %w", err)
	}
	now := s.now()
	var row sqlcgen.Guardrail
	err = s.write(ctx, "create guardrail", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateGuardrail(ctx, sqlcgen.CreateGuardrailParams{ID: idOr(g.ID, store.PrefixGuardrail), OrgID: g.OrgID,
			Name: g.Name, Template: g.Template, Rules: rules, Enabled: g.Enabled,
			CreatedAt: tsOr(g.CreatedAt, now), UpdatedAt: tsOr(g.UpdatedAt, now),
			CheckConfig: string(g.Check), Secret: g.Secret})
		return err
	})
	if err != nil {
		return store.Guardrail{}, err
	}
	return guardrailFrom(row), nil
}

// GetGuardrail implements store.Guardrails.
func (s *Store) GetGuardrail(ctx context.Context, id string) (store.Guardrail, error) {
	row, err := s.r.GetGuardrail(ctx, id)
	return one(s.d, "get guardrail", row, err, guardrailFrom)
}

// ListGuardrails implements store.Guardrails.
func (s *Store) ListGuardrails(ctx context.Context) ([]store.Guardrail, error) {
	rows, err := s.r.ListGuardrails(ctx)
	return many(s.d, "list guardrails", rows, err, guardrailFrom)
}

// UpdateGuardrail implements store.Guardrails.
func (s *Store) UpdateGuardrail(ctx context.Context, g store.Guardrail) (store.Guardrail, error) {
	if err := required("name", g.Name); err != nil {
		return store.Guardrail{}, fmt.Errorf("update guardrail: %w", err)
	}
	rules, err := jsonText("rules", g.Rules)
	if err != nil {
		return store.Guardrail{}, fmt.Errorf("update guardrail: %w", err)
	}
	var row sqlcgen.Guardrail
	err = s.write(ctx, "update guardrail", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateGuardrail(ctx, sqlcgen.UpdateGuardrailParams{Name: g.Name, Rules: rules, Enabled: g.Enabled,
			UpdatedAt: s.now().UnixMilli(), CheckConfig: string(g.Check), Secret: g.Secret, ID: g.ID})
		return err
	})
	if err != nil {
		return store.Guardrail{}, err
	}
	return guardrailFrom(row), nil
}

// DeleteGuardrail implements store.Guardrails.
func (s *Store) DeleteGuardrail(ctx context.Context, id string) error {
	return s.del(ctx, "delete guardrail", func(q *sqlcgen.Queries) (int64, error) {
		if err := q.DeleteGuardrailHits(ctx, id); err != nil {
			return 0, err
		}
		return q.DeleteGuardrail(ctx, id)
	})
}

// ListGuardrailTargets implements store.Guardrails.
func (s *Store) ListGuardrailTargets(ctx context.Context) ([]store.GuardrailTarget, error) {
	rows, err := s.r.ListGuardrailTargets(ctx)
	return many(s.d, "list guardrail targets", rows, err, func(r sqlcgen.GuardrailTarget) store.GuardrailTarget {
		return store.GuardrailTarget{GuardrailID: r.GuardrailID, Scope: store.GuardrailScope(r.Scope), ScopeID: r.ScopeID}
	})
}

// SetGuardrailTargets implements store.Guardrails.
func (s *Store) SetGuardrailTargets(ctx context.Context, id string, targets []store.GuardrailTarget) error {
	return s.write(ctx, "set guardrail targets", true, func(q *sqlcgen.Queries) error {
		if err := q.DeleteGuardrailTargets(ctx, id); err != nil {
			return err
		}
		for _, t := range targets {
			switch t.Scope {
			case store.GuardrailOrg, store.GuardrailPolicy, store.GuardrailTeam, store.GuardrailKey:
			default:
				return fmt.Errorf("%w: invalid target scope", store.ErrInvalid)
			}
			if err := q.CreateGuardrailTarget(ctx, sqlcgen.CreateGuardrailTargetParams{GuardrailID: id, Scope: string(t.Scope), ScopeID: t.ScopeID}); err != nil {
				return err
			}
		}
		return nil
	})
}

// AddGuardrailHits implements store.Guardrails. It emits no change signal.
func (s *Store) AddGuardrailHits(ctx context.Context, hits []store.GuardrailHit) error {
	if len(hits) == 0 {
		return nil
	}
	return s.write(ctx, "add guardrail hits", false, func(q *sqlcgen.Queries) error {
		for _, h := range hits {
			err := q.AddGuardrailHit(ctx, sqlcgen.AddGuardrailHitParams{GuardrailID: h.GuardrailID, Hour: h.Hour.Unix(),
				Direction: h.Direction, Verdict: h.Verdict, Requests: h.Requests})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// ListGuardrailHits implements store.Guardrails.
func (s *Store) ListGuardrailHits(ctx context.Context, id string, since time.Time) ([]store.GuardrailHit, error) {
	rows, err := s.r.ListGuardrailHits(ctx, sqlcgen.ListGuardrailHitsParams{GuardrailID: id, Hour: since.Unix()})
	return many(s.d, "list guardrail hits", rows, err, func(r sqlcgen.GuardrailHit) store.GuardrailHit {
		return store.GuardrailHit{GuardrailID: r.GuardrailID, Hour: time.Unix(r.Hour, 0).UTC(),
			Direction: r.Direction, Verdict: r.Verdict, Requests: r.Requests}
	})
}

// SumGuardrailHits implements store.Guardrails.
func (s *Store) SumGuardrailHits(ctx context.Context, orgID string, since time.Time) (map[string]int64, error) {
	rows, err := s.r.SumGuardrailHits(ctx, sqlcgen.SumGuardrailHitsParams{OrgID: orgID, Hour: since.Unix()})
	if err != nil {
		return nil, s.d.mapErr("sum guardrail hits", err)
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.GuardrailID] = r.Requests
	}
	return out, nil
}

// DeleteGuardrailHitsBefore implements store.Guardrails. It emits no change
// signal.
func (s *Store) DeleteGuardrailHitsBefore(ctx context.Context, t time.Time) error {
	return s.write(ctx, "delete old guardrail hits", false, func(q *sqlcgen.Queries) error {
		return q.DeleteGuardrailHitsBefore(ctx, t.Unix())
	})
}
