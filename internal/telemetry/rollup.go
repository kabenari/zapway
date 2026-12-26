package telemetry

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// item is what travels through the queue: the event without its Tags map
// (the pipeline never holds a reference to the caller's map) plus the slice
// labels already reduced from it.
type item struct {
	ev   Event
	tags []string
}

// rowKey identifies one rollup row. tag is "" for the total row of a
// dimension set and "k=v" for a tag-slice row.
type rowKey struct {
	bucket                           int64 // unix seconds, truncated to the minute, UTC
	key, user, team, provider, model string
	status                           int
	tag                              string
}

// rowVal holds the additive counters of one rollup row.
type rowVal struct {
	requests, in, out, cached, cost, latSum, rejected int64
	lat                                               [10]int64
}

func (v *rowVal) addVal(o rowVal) {
	v.requests += o.requests
	v.in += o.in
	v.out += o.out
	v.cached += o.cached
	v.cost += o.cost
	v.latSum += o.latSum
	v.rejected += o.rejected
	for i := range v.lat {
		v.lat[i] += o.lat[i]
	}
}

// aggregator folds events into per-minute rollup rows. It is not safe for
// concurrent use; callers guard it.
type aggregator struct {
	rows   map[rowKey]*rowVal
	slices int   // number of rows with a non-empty tag
	events int64 // events folded in, counting each event once
}

func newAggregator() *aggregator {
	return &aggregator{rows: make(map[rowKey]*rowVal)}
}

// clampNonNeg64 is clampNonNeg for int64 values.
func clampNonNeg64(n int64) int64 {
	if n < 0 {
		return 0
	}
	return n
}

// clampNonNeg returns n, or 0 when n is negative, so the store never sees a
// negative counter (store.ErrInvalid).
func clampNonNeg(n int) int64 {
	if n < 0 {
		return 0
	}
	return int64(n)
}

// add folds one event into the aggregator: one total row plus one slice row
// per tag in it.tags (at most maxSlices). Slice rows are refused once
// maxSliceRows slice rows exist; totals are always accepted. It returns how
// many slice rows were refused.
func (a *aggregator) add(it item, maxSlices, maxSliceRows int) (droppedSlices int) {
	ev := it.ev
	ms := max(ev.Latency.Milliseconds(), 0)
	d := rowVal{
		requests: 1,
		in:       clampNonNeg(ev.Usage.PromptTokens),
		out:      clampNonNeg(ev.Usage.CompletionTokens),
		cached:   clampNonNeg(ev.Usage.CachedTokens),
		cost:     clampNonNeg64(ev.CostNanoUSD),
		latSum:   ms,
	}
	d.lat[store.LatencyBucket(ms)] = 1
	if ev.LimitRejected {
		d.rejected = 1
	}
	// WI-36 adds the cache-hit flag as one line here.

	k := rowKey{
		bucket:   ev.Time.UTC().Truncate(time.Minute).Unix(),
		key:      ev.KeyID,
		user:     ev.UserID,
		team:     ev.TeamID,
		provider: ev.ProviderSlug,
		model:    ev.Model,
		status:   rollupStatus(ev),
	}
	a.events++
	if r, ok := a.rows[k]; ok {
		r.addVal(d)
	} else {
		v := d
		a.rows[k] = &v
	}

	tags := it.tags
	if len(tags) > maxSlices {
		tags = tags[:maxSlices]
	}
	for _, tag := range tags {
		k.tag = tag
		if r, ok := a.rows[k]; ok {
			r.addVal(d)
			continue
		}
		if a.slices >= maxSliceRows {
			droppedSlices++
			continue
		}
		a.slices++
		v := d
		a.rows[k] = &v
	}
	return droppedSlices
}

// merge adds every row of b into a. Slice rows are accepted without the cap:
// both sides were already capped when they were built.
func (a *aggregator) merge(b *aggregator) {
	for k, v := range b.rows {
		if r, ok := a.rows[k]; ok {
			r.addVal(*v)
			continue
		}
		if k.tag != "" {
			a.slices++
		}
		c := *v
		a.rows[k] = &c
	}
	a.events += b.events
}

// remove deletes the given rows, used after a partial write.
func (a *aggregator) remove(keys []rowKey) {
	for _, k := range keys {
		if _, ok := a.rows[k]; !ok {
			continue
		}
		if k.tag != "" {
			a.slices--
		}
		delete(a.rows, k)
	}
}

// build returns the rows and the key each came from, in matching order.
func (a *aggregator) build() (keys []rowKey, rows []store.UsageRollup) {
	keys = make([]rowKey, 0, len(a.rows))
	for k := range a.rows {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return lessKey(keys[i], keys[j]) })
	rows = make([]store.UsageRollup, len(keys))
	for i, k := range keys {
		v := a.rows[k]
		rows[i] = store.UsageRollup{
			Granularity:  store.GranularityMinute,
			BucketStart:  time.Unix(k.bucket, 0).UTC(),
			KeyID:        k.key,
			UserID:       k.user,
			TeamID:       k.team,
			Provider:     k.provider,
			Model:        k.model,
			Status:       k.status,
			Tag:          k.tag,
			Requests:     v.requests,
			InputTokens:  v.in,
			OutputTokens: v.out,
			CachedTokens: v.cached,
			CostNanoUSD:  v.cost,
			LatencyMsSum: v.latSum,

			LimitRejections: v.rejected,
			LatencyBuckets:  v.lat,
		}
	}
	return keys, rows
}

// rollups returns the aggregated rows as store rows (Granularity minute).
func (a *aggregator) rollups() []store.UsageRollup {
	_, rows := a.build()
	return rows
}

func lessKey(a, b rowKey) bool {
	switch {
	case a.bucket != b.bucket:
		return a.bucket < b.bucket
	case a.key != b.key:
		return a.key < b.key
	case a.user != b.user:
		return a.user < b.user
	case a.team != b.team:
		return a.team < b.team
	case a.provider != b.provider:
		return a.provider < b.provider
	case a.model != b.model:
		return a.model < b.model
	case a.status != b.status:
		return a.status < b.status
	}
	return a.tag < b.tag
}

// rollupStatus is the status written to the rollup. It is the event's status,
// except that failures the wire status would hide are made visible to an
// error-rate query: a client that went away is 499 (the event's 0 means "no
// response sent") and a stream that failed after its 200 is 502.
func rollupStatus(ev Event) int {
	switch ev.Outcome {
	case OutcomeClientClosed:
		return 499
	case OutcomeStreamError:
		return 502
	}
	return ev.Status
}

// sourceTagKey is dataplane.TagSource, which telemetry cannot import.
const sourceTagKey = "gw.source"

// sliceTags reduces tags to at most limit "key=value" labels, sorted by key,
// with sourceTagKey first. Keys that are empty or contain "=" are skipped, so a label always splits on
// its first "=". The result does not depend on map iteration order.
func sliceTags(tags map[string]string, limit int) []string {
	if len(tags) == 0 || limit <= 0 {
		return nil
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		if k == "" || strings.Contains(k, "=") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	// The gateway's own source tag takes a slice first, so a request with many
	// metadata keys still shows as, say, playground traffic.
	if i, ok := slices.BinarySearch(keys, sourceTagKey); ok {
		copy(keys[1:i+1], keys[:i])
		keys[0] = sourceTagKey
	}
	if len(keys) > limit {
		keys = keys[:limit]
	}
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + "=" + tags[k]
	}
	return out
}
