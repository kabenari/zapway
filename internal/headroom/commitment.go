package headroom

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// EstimateNote goes with every money figure of a commitment.
const EstimateNote = "Only calls through this gateway are counted."

// Warnings about a commitment.
const (
	WarnUnderUsed  = "under_used"  // a commitment the pace will not use up by its end
	WarnNearlyUsed = "nearly_used" // a credit 90% used
	WarnRunsOut    = "runs_out"    // a credit the pace uses up before its end
)

const (
	day = 24 * time.Hour
	// paceDays is how far back the pace looks, and paceMin how many of those
	// days must have spend before there is a pace.
	paceDays = 7
	paceMin  = 3
	// nearlyPercent is the share at which a credit is nearly used.
	nearlyPercent = 90
)

// Status is a commitment with what is used of it. Money is an estimate: see
// EstimateNote.
type Status struct {
	store.ProviderCommitment
	// UsedNanoUSD is UsedBeforeNanoUSD plus the cost of the gateway's calls
	// since the start.
	UsedNanoUSD int64
	// PerDayNanoUSD is the spend a day at the last 7 days' pace; 0 when there
	// is not yet a pace.
	PerDayNanoUSD int64
	Warnings      []string
}

// ReadStatus reads what is used of c from the usage rollups. Provider slugs
// are unique in one org only, so calls made with another org's keys to a
// provider of the same slug are left out.
func ReadStatus(ctx context.Context, st store.Store, c store.ProviderCommitment, now time.Time) (Status, error) {
	fail := func(err error) (Status, error) { return Status{}, fmt.Errorf("commitment: %w", err) }
	p, err := st.GetProvider(ctx, c.ProviderID)
	if err != nil {
		return fail(err)
	}
	costs, err := st.ListProviderCosts(ctx, p.Slug, c.StartsAt.Truncate(time.Minute), c.EndsAt)
	if err != nil {
		return fail(err)
	}
	orgs, err := st.ListOrgs(ctx)
	if err != nil {
		return fail(err)
	}
	others := map[string]bool{}
	for _, o := range orgs {
		if o.ID == p.OrgID {
			continue
		}
		list, err := st.ListProviders(ctx, o.ID)
		if err != nil {
			return fail(err)
		}
		for _, q := range list {
			if q.Slug != p.Slug {
				continue
			}
			keys, err := st.ListVirtualKeys(ctx, o.ID)
			if err != nil {
				return fail(err)
			}
			for _, k := range keys {
				others[k.ID] = true
			}
		}
	}
	kept := costs[:0]
	for _, r := range costs {
		if !others[r.KeyID] {
			kept = append(kept, r)
		}
	}
	return assess(c, kept, now), nil
}

// assess works out the use, pace and warnings of c from the cost since its
// start.
func assess(c store.ProviderCommitment, costs []store.ProviderCost, now time.Time) Status {
	s := Status{ProviderCommitment: c, UsedNanoUSD: c.UsedBeforeNanoUSD, Warnings: []string{}}
	now = now.UTC()
	from := now.Truncate(day).Add(-(paceDays - 1) * day)
	var recent int64
	days := map[time.Time]bool{}
	for _, r := range costs {
		s.UsedNanoUSD += r.CostNanoUSD
		if !r.Day.Before(from) && r.CostNanoUSD > 0 {
			recent += r.CostNanoUSD
			days[r.Day] = true
		}
	}
	if len(days) >= paceMin {
		if c.StartsAt.After(from) {
			from = c.StartsAt
		}
		s.PerDayNanoUSD = int64(float64(recent) / max(now.Sub(from).Hours()/24, 1))
	}
	if now.Before(c.StartsAt) || !now.Before(c.EndsAt) {
		return s
	}
	projected := float64(s.UsedNanoUSD) + float64(s.PerDayNanoUSD)*c.EndsAt.Sub(now).Hours()/24
	amount := float64(c.AmountNanoUSD)
	switch {
	case c.Kind == store.CommitmentPromised:
		if s.PerDayNanoUSD > 0 && projected < amount {
			s.Warnings = append(s.Warnings, WarnUnderUsed)
		}
	case s.UsedNanoUSD >= int64(math.Ceil(amount*nearlyPercent/100)):
		s.Warnings = append(s.Warnings, WarnNearlyUsed)
	case s.PerDayNanoUSD > 0 && projected > amount:
		s.Warnings = append(s.Warnings, WarnRunsOut)
	}
	return s
}
