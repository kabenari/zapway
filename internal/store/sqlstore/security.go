package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// ListHourlyUsage implements store.Usage.
func (s *Store) ListHourlyUsage(ctx context.Context, from, to time.Time) ([]store.HourlyUsage, error) {
	rows, err := s.r.ListHourlyUsage(ctx, sqlcgen.ListHourlyUsageParams{FromTs: from.Unix(), ToTs: to.Unix()})
	return many(s.d, "list hourly usage", rows, err, func(r sqlcgen.ListHourlyUsageRow) store.HourlyUsage {
		return store.HourlyUsage{Hour: time.Unix(r.Hour, 0).UTC(), KeyID: r.KeyID, Provider: r.Provider, Model: r.Model,
			Status: int(r.Status), Requests: r.Requests, CostNanoUSD: r.CostNanousd}
	})
}

// SaveSecurityFinding implements store.SecurityFindings.
func (s *Store) SaveSecurityFinding(ctx context.Context, f store.SecurityFinding) error {
	for field, v := range map[string]string{"org_id": f.OrgID, "dedup_key": f.DedupKey, "kind": f.Kind, "title": f.Title} {
		if err := required(field, v); err != nil {
			return fmt.Errorf("save security finding: %w", err)
		}
	}
	detail, err := jsonText("detail", f.Detail)
	if err != nil {
		return fmt.Errorf("save security finding: %w", err)
	}
	status := f.Status
	if status == "" {
		status = store.FindingOpen
	}
	seen := tsOr(f.LastSeen, s.now())
	return s.write(ctx, "save security finding", false, func(q *sqlcgen.Queries) error {
		// Names come partly from clients; Postgres refuses NUL and invalid UTF-8.
		return q.UpsertSecurityFinding(ctx, sqlcgen.UpsertSecurityFindingParams{
			ID: idOr(f.ID, store.PrefixFinding), OrgID: f.OrgID, DedupKey: cleanText(f.DedupKey), Kind: f.Kind,
			Severity: string(f.Severity), SubjectType: f.SubjectType, SubjectID: f.SubjectID,
			Title: cleanText(f.Title), Detail: cleanText(detail), Status: string(status),
			FirstSeen: tsOr(f.FirstSeen, time.UnixMilli(seen)), LastSeen: seen,
		})
	})
}

func findingFrom(r sqlcgen.SecurityFinding) store.SecurityFinding {
	return store.SecurityFinding{ID: r.ID, OrgID: r.OrgID, DedupKey: r.DedupKey, Kind: r.Kind,
		Severity: store.Severity(r.Severity), SubjectType: r.SubjectType, SubjectID: r.SubjectID, Title: r.Title,
		Detail: jsonRaw(r.Detail), Status: store.FindingStatus(r.Status), FirstSeen: fromMS(r.FirstSeen), LastSeen: fromMS(r.LastSeen),
		AlertedAt: fromMS(r.AlertedAt)}
}

// GetSecurityFinding implements store.SecurityFindings.
func (s *Store) GetSecurityFinding(ctx context.Context, orgID, id string) (store.SecurityFinding, error) {
	r, err := s.r.GetSecurityFinding(ctx, sqlcgen.GetSecurityFindingParams{OrgID: orgID, ID: id})
	return one(s.d, "get security finding", r, err, findingFrom)
}

// ListSecurityFindings implements store.SecurityFindings.
func (s *Store) ListSecurityFindings(ctx context.Context, orgID string, status store.FindingStatus, limit int) ([]store.SecurityFinding, error) {
	rows, err := s.r.ListSecurityFindings(ctx, sqlcgen.ListSecurityFindingsParams{OrgID: orgID, Status: string(status), MaxRows: int64(limit)})
	return many(s.d, "list security findings", rows, err, findingFrom)
}

// SetSecurityFindingStatus implements store.SecurityFindings.
func (s *Store) SetSecurityFindingStatus(ctx context.Context, orgID, id string, status store.FindingStatus) error {
	if !status.Valid() {
		return fmt.Errorf("set security finding status: %w: invalid status %q", store.ErrInvalid, status)
	}
	return s.write(ctx, "set security finding status", false, func(q *sqlcgen.Queries) error {
		n, err := q.SetSecurityFindingStatus(ctx, sqlcgen.SetSecurityFindingStatusParams{Status: string(status), OrgID: orgID, ID: id})
		if err == nil && n == 0 {
			return sql.ErrNoRows
		}
		return err
	})
}

// ResolveSecurityFinding implements store.SecurityFindings.
func (s *Store) ResolveSecurityFinding(ctx context.Context, orgID, id string) error {
	return s.write(ctx, "resolve security finding", false, func(q *sqlcgen.Queries) error {
		return q.ResolveSecurityFinding(ctx, sqlcgen.ResolveSecurityFindingParams{OrgID: orgID, ID: id})
	})
}

// PruneSecurityFindings implements store.SecurityFindings.
func (s *Store) PruneSecurityFindings(ctx context.Context, before time.Time) error {
	return s.write(ctx, "prune security findings", false, func(q *sqlcgen.Queries) error {
		return q.PruneSecurityFindings(ctx, before.UnixMilli())
	})
}

// SaveAdvisoryFeed implements store.AdvisoryFeeds.
func (s *Store) SaveAdvisoryFeed(ctx context.Context, f store.AdvisoryFeed) error {
	if err := required("source", f.Source); err != nil {
		return fmt.Errorf("save advisory feed: %w", err)
	}
	advisories := "[]"
	if len(f.Advisories) > 0 {
		var err error
		if advisories, err = jsonText("advisories", f.Advisories); err != nil {
			return fmt.Errorf("save advisory feed: %w", err)
		}
	}
	return s.write(ctx, "save advisory feed", false, func(q *sqlcgen.Queries) error {
		return q.SaveAdvisoryFeed(ctx, sqlcgen.SaveAdvisoryFeedParams{
			Source: f.Source, FetchedAt: toMS(f.FetchedAt), AttemptedAt: toMS(f.AttemptedAt),
			ComponentsHash: f.ComponentsHash, Error: cleanText(f.Error), Advisories: cleanText(advisories),
		})
	})
}

// ListAdvisoryFeeds implements store.AdvisoryFeeds.
func (s *Store) ListAdvisoryFeeds(ctx context.Context) ([]store.AdvisoryFeed, error) {
	rows, err := s.r.ListAdvisoryFeeds(ctx)
	return many(s.d, "list advisory feeds", rows, err, func(r sqlcgen.AdvisoryFeed) store.AdvisoryFeed {
		return store.AdvisoryFeed{Source: r.Source, FetchedAt: fromMS(r.FetchedAt), AttemptedAt: fromMS(r.AttemptedAt),
			ComponentsHash: r.ComponentsHash, Error: r.Error, Advisories: jsonRaw(r.Advisories)}
	})
}
