package security

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// The thresholds of the behaviour checks.
const (
	baselineSpan = 30 * day
	// spikeFactor times a key's 95th percentile of active hours is abnormal,
	// above a floor that keeps quiet keys from alarming.
	spikeFactor = 3
	floorCost   = 1 * nanoPerUSD
	floorCount  = 100
	// A new key is learning: only fixed ceilings apply to it.
	learnAge   = 7 * day
	learnHours = 24
	ceilCost   = 20 * nanoPerUSD
	ceilCount  = 5000
	// Error and refusal jumps need this many answers and this share of the hour.
	jumpCount = 20
	jumpShare = 0.2
	// Unusual hours need a key with this many active days.
	hourDays     = 7
	hourRequests = 10
	dormantAfter = 14 * day

	nanoPerUSD = 1_000_000_000
)

type modelRef struct{ provider, model string }

// hourStat is one key's usage in one clock hour.
type hourStat struct {
	requests, cost, errors, refused int64
	models                          map[modelRef]bool // answered successfully
}

// series is one key's hours, by Unix time of their start.
type series map[int64]*hourStat

func bySeries(rows []store.HourlyUsage) map[string]series {
	out := map[string]series{}
	for _, r := range rows {
		s := out[r.KeyID]
		if s == nil {
			s = series{}
			out[r.KeyID] = s
		}
		h := s[r.Hour.Unix()]
		if h == nil {
			h = &hourStat{models: map[modelRef]bool{}}
			s[r.Hour.Unix()] = h
		}
		h.requests += r.Requests
		h.cost += r.CostNanoUSD
		switch {
		case r.Status >= 500:
			h.errors += r.Requests
		case r.Status == 499: // the caller went away
		case r.Status >= 400:
			h.refused += r.Requests
		case r.Status >= 200 && r.Provider != "":
			h.models[modelRef{r.Provider, r.Model}] = true
		}
	}
	return out
}

// evaluateFrom is the first hour a scan judges: the start of yesterday (UTC),
// so that the findings of one day are always built from the whole day.
func evaluateFrom(now time.Time) time.Time { return now.Truncate(day).Add(-day) }

// baseline summarises the 30 days before one hour.
type baseline struct {
	hours, days               int
	requests, errors, refused int64
	p95Count, p95Cost         int64
	models                    map[modelRef]bool
	hourOfDay                 [24]bool
	recent                    bool // used in the dormant window
}

func baselineOf(s series, times []int64, at time.Time) baseline {
	b := baseline{models: map[modelRef]bool{}}
	from, _ := slices.BinarySearch(times, at.Add(-baselineSpan).Unix())
	to, _ := slices.BinarySearch(times, at.Unix())
	var counts, costs []int64
	days := map[int64]bool{}
	for _, t := range times[from:to] {
		h := s[t]
		b.hours++
		days[t/int64(day/time.Second)] = true
		b.requests += h.requests
		b.errors += h.errors
		b.refused += h.refused
		counts, costs = append(counts, h.requests), append(costs, h.cost)
		maps.Copy(b.models, h.models)
		b.hourOfDay[time.Unix(t, 0).UTC().Hour()] = true
		if t >= at.Add(-dormantAfter).Unix() {
			b.recent = true
		}
	}
	b.days, b.p95Count, b.p95Cost = len(days), p95(counts), p95(costs)
	return b
}

func p95(v []int64) int64 {
	if len(v) == 0 {
		return 0
	}
	slices.Sort(v)
	return v[(len(v)*95+99)/100-1]
}

func usd(nano int64) float64 { return float64(nano) / nanoPerUSD }

// behaviour judges one key's hours since the start of yesterday.
func behaviour(k store.VirtualKey, s series, now time.Time) []finding {
	if len(s) == 0 {
		return nil
	}
	times := slices.Sorted(maps.Keys(s))
	// One finding per dedup key: the hour with the highest score wins.
	best := map[string]finding{}
	score := map[string]float64{}
	first, _ := slices.BinarySearch(times, evaluateFrom(now).Unix())
	for _, t := range times[first:] {
		at := time.Unix(t, 0).UTC()
		h, b := s[t], baselineOf(s, times, at)
		add := func(kind string, sev store.Severity, rank float64, subject, title string, detail map[string]any) {
			dedup := fmt.Sprintf("%s:%s:%s%s", kind, k.ID, subject, at.Format(time.DateOnly))
			if old, ok := score[dedup]; ok && old >= rank {
				return
			}
			detail["key_id"], detail["key_name"], detail["hour"] = k.ID, k.Name, at.Format(time.RFC3339)
			score[dedup] = rank
			best[dedup] = finding{kind: kind, severity: sev, subjectType: "key", subjectID: k.ID, dedup: dedup,
				title: fmt.Sprintf("Key %q: %s", k.Name, title), detail: detail, seen: at}
		}
		learned := at.Sub(k.CreatedAt) >= learnAge && b.hours >= learnHours

		costLimit, countLimit := int64(ceilCost), int64(ceilCount)
		if learned {
			costLimit, countLimit = max(spikeFactor*b.p95Cost, floorCost), max(spikeFactor*b.p95Count, floorCount)
		}
		if h.cost > costLimit {
			d := map[string]any{"cost_usd": usd(h.cost), "threshold_usd": usd(costLimit), "learning": !learned}
			if learned {
				d["normal_usd"] = usd(b.p95Cost)
			}
			add("cost_spike", store.SeverityHigh, float64(h.cost), "",
				fmt.Sprintf("spent $%.2f in one hour, over the limit of $%.2f", usd(h.cost), usd(costLimit)), d)
		}
		if h.requests > countLimit {
			d := map[string]any{"requests": h.requests, "threshold": countLimit, "learning": !learned}
			if learned {
				d["normal_requests"] = b.p95Count
			}
			add("volume_spike", store.SeverityMedium, float64(h.requests), "",
				fmt.Sprintf("%d requests in one hour, over the limit of %d", h.requests, countLimit), d)
		}

		jump := func(kind, what string, n, before int64) {
			share := float64(n) / float64(max(h.requests, 1))
			normal := float64(before) / float64(max(b.requests, 1))
			if n < jumpCount || share < jumpShare || share < spikeFactor*normal {
				return
			}
			add(kind, store.SeverityMedium, float64(n), "",
				fmt.Sprintf("%d of %d requests in one hour %s", n, h.requests, what),
				map[string]any{"count": n, "requests": h.requests, "share": share, "normal_share": normal})
		}
		jump("error_spike", "failed with a server error", h.errors, b.errors)
		jump("refusal_spike", "were refused or rate-limited", h.refused, b.refused)

		if learned {
			for m := range h.models {
				if b.models[m] {
					continue
				}
				newProvider := true
				for old := range b.models {
					newProvider = newProvider && old.provider != m.provider
				}
				add("model_first_use", store.SeverityLow, 1, m.provider+"/"+m.model+":",
					fmt.Sprintf("first use of %s/%s", m.provider, m.model),
					map[string]any{"provider": m.provider, "model": m.model, "new_provider": newProvider})
			}
		}

		hr := at.Hour()
		if h.requests >= hourRequests && b.days >= hourDays &&
			!b.hourOfDay[hr] && !b.hourOfDay[(hr+1)%24] && !b.hourOfDay[(hr+23)%24] {
			add("unusual_hour", store.SeverityLow, float64(h.requests), "",
				fmt.Sprintf("%d requests at %02d:00 UTC, an hour it is not normally used", h.requests, hr),
				map[string]any{"requests": h.requests, "active_days": b.days})
		}

		if at.Sub(k.CreatedAt) >= dormantAfter && !b.recent {
			add("dormant_key", store.SeverityMedium, float64(h.requests), "",
				fmt.Sprintf("used again after at least %d quiet days", int(dormantAfter/day)),
				map[string]any{"requests": h.requests, "quiet_days_at_least": int(dormantAfter / day)})
		}
	}
	out := make([]finding, 0, len(best))
	for _, key := range slices.Sorted(maps.Keys(best)) {
		out = append(out, best[key])
	}
	return out
}
