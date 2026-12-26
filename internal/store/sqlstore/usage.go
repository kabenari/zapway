package sqlstore

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func validateRollup(r store.UsageRollup) error {
	if !r.Granularity.Valid() {
		return fmt.Errorf("%w: invalid granularity %q", store.ErrInvalid, r.Granularity)
	}
	if r.BucketStart.IsZero() {
		return fmt.Errorf("%w: rollup bucket_start is required", store.ErrInvalid)
	}
	counters := []int64{
		r.Requests, r.CacheHits, r.InputTokens, r.OutputTokens, r.CachedTokens, r.CostNanoUSD, r.LatencyMsSum, r.LimitRejections,
	}
	counters = append(counters, r.LatencyBuckets[:]...)
	for _, c := range counters {
		if c < 0 {
			return fmt.Errorf("%w: rollup counters must not be negative", store.ErrInvalid)
		}
	}
	return nil
}

// cleanText drops NUL and replaces invalid UTF-8.
func cleanText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

// compareRollupKeys orders rollup rows by their primary key.
func compareRollupKeys(a, b store.UsageRollup) int {
	return cmp.Or(
		cmp.Compare(a.Granularity, b.Granularity), a.BucketStart.Compare(b.BucketStart),
		cmp.Compare(a.KeyID, b.KeyID), cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.TeamID, b.TeamID),
		cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Model, b.Model),
		cmp.Compare(a.Status, b.Status), cmp.Compare(a.Tag, b.Tag),
	)
}

// UpsertUsageRollups implements store.Usage. Counters add on conflict. The
// batch runs in one transaction after every row validates, so one invalid row
// writes nothing. It emits no change signal.
func (s *Store) UpsertUsageRollups(ctx context.Context, rows []store.UsageRollup) error {
	for _, r := range rows {
		if err := validateRollup(r); err != nil {
			return fmt.Errorf("upsert usage rollups: %w", err)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	// Dimensions come partly from clients, and Postgres refuses text holding
	// NUL or invalid UTF-8. The order is fixed so two gateway replicas writing
	// the same buckets take row locks in the same order and cannot deadlock.
	sorted := make([]store.UsageRollup, len(rows))
	for i, r := range rows {
		r.KeyID, r.UserID, r.TeamID = cleanText(r.KeyID), cleanText(r.UserID), cleanText(r.TeamID)
		r.Provider, r.Model, r.Tag = cleanText(r.Provider), cleanText(r.Model), cleanText(r.Tag)
		r.BucketStart = r.BucketStart.UTC().Truncate(r.Granularity.Width())
		sorted[i] = r
	}
	slices.SortFunc(sorted, compareRollupKeys)
	return s.write(ctx, "upsert usage rollups", false, func(q *sqlcgen.Queries) error {
		for _, r := range sorted {
			b := r.LatencyBuckets
			err := q.UpsertUsageRollup(ctx, sqlcgen.UpsertUsageRollupParams{
				Granularity: string(r.Granularity), BucketStart: r.BucketStart.Unix(),
				KeyID: r.KeyID, UserID: r.UserID, TeamID: r.TeamID, Provider: r.Provider, Model: r.Model,
				Status: int64(r.Status), Tag: r.Tag,
				Requests: r.Requests, CacheHits: r.CacheHits, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
				CachedTokens: r.CachedTokens, CostNanousd: r.CostNanoUSD, LatencyMsSum: r.LatencyMsSum,
				LatLe50ms: b[0], LatLe100ms: b[1], LatLe250ms: b[2], LatLe500ms: b[3], LatLe1s: b[4],
				LatLe2500ms: b[5], LatLe5s: b[6], LatLe10s: b[7], LatLe30s: b[8], LatGt30s: b[9],
				LimitRejections: r.LimitRejections,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// ListUsageRollups implements store.Usage.
func (s *Store) ListUsageRollups(ctx context.Context, f store.RollupFilter) ([]store.UsageRollup, error) {
	if f.Granularity != "" && !f.Granularity.Valid() {
		return nil, fmt.Errorf("list usage rollups: %w: invalid granularity %q", store.ErrInvalid, f.Granularity)
	}
	from, to := int64(0), int64(math.MaxInt64)
	if !f.From.IsZero() {
		from = f.From.Unix()
	}
	if !f.To.IsZero() {
		to = f.To.Unix()
	}
	rows, err := s.r.ListUsageRollups(ctx, sqlcgen.ListUsageRollupsParams{Granularity: string(f.Granularity), FromTs: from, ToTs: to})
	return many(s.d, "list usage rollups", rows, err, rollupFrom)
}
