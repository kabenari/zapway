package admin

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// Analytics reads usage_rollups. The reader rule of store.UsageRollup applies:
// rows with Tag == "" are the totals and tag rows overlap them, so a query
// reads either the total rows or the slice rows of exactly one tag key.

const (
	defaultAnalyticsRange = 7 * 24 * time.Hour
	maxAnalyticsRange     = 400 * 24 * time.Hour
	maxHourlyRange        = 31 * 24 * time.Hour
	defaultGroupLimit     = 100
	maxGroupLimit         = 1000
	untaggedLabel         = "(not tagged)"
	noneLabel             = "(none)"
)

// Dimension names accepted by group_by and filter.
const (
	dimUser     = "user"
	dimKey      = "key"
	dimTeam     = "team"
	dimModel    = "model"
	dimProvider = "provider"
	dimStatus   = "status"
	dimTag      = "tag"
	// dimServiceAccount reads the rollup's user column: a service account's
	// keys record the account id there.
	dimServiceAccount = "service_account"
)

var analyticsDims = []string{dimUser, dimKey, dimTeam, dimModel, dimProvider, dimStatus, dimTag, dimServiceAccount}

type analyticsQuery struct {
	from, to  time.Time
	groupBy   []string
	tagKey    string // tag key grouped by
	tagFilter string // "k=v", or ""
	filters   map[string][]string
	interval  time.Duration // 0 = no series
	limit     int
	// onlyKey restricts every row read, tag keys included, to one key.
	onlyKey string
}

func parseAnalyticsQuery(q url.Values, now time.Time) (analyticsQuery, error) {
	out := analyticsQuery{filters: map[string][]string{}, limit: defaultGroupLimit, to: now.UTC()}
	var err error
	parseTime := func(name string, dst *time.Time) error {
		v := q.Get(name)
		if v == "" {
			return nil
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil || t.Year() < 1970 || t.Year() > 9999 {
			return badRequest(name + " must be an RFC 3339 timestamp")
		}
		*dst = t.UTC()
		return nil
	}
	if err := parseTime("to", &out.to); err != nil {
		return out, err
	}
	out.from = out.to.Add(-defaultAnalyticsRange)
	if err := parseTime("from", &out.from); err != nil {
		return out, err
	}
	out.from = out.from.Truncate(time.Minute)
	if !out.from.Before(out.to) {
		return out, badRequest("from must be before to")
	}
	if out.to.Sub(out.from) > maxAnalyticsRange+time.Minute {
		return out, badRequest("the time range may be at most 400 days")
	}
	if v := q.Get("group_by"); v != "" {
		for d := range strings.SplitSeq(v, ",") {
			if !slices.Contains(analyticsDims, d) || slices.Contains(out.groupBy, d) {
				return out, badRequest("group_by takes distinct values of " + strings.Join(analyticsDims, ", "))
			}
			out.groupBy = append(out.groupBy, d)
		}
	}
	if slices.Contains(out.groupBy, dimTag) {
		out.tagKey = q.Get("tag_key")
		if out.tagKey == "" || strings.Contains(out.tagKey, "=") {
			return out, badRequest("tag_key is required when grouping by tag")
		}
	}
	for _, f := range q["filter"] {
		d, v, ok := strings.Cut(f, ":")
		if !ok || !slices.Contains(analyticsDims, d) {
			return out, badRequest("filter must be dimension:value")
		}
		if d != dimTag {
			if d == dimStatus {
				if _, err := strconv.Atoi(v); err != nil {
					return out, badRequest("a status filter must be a number")
				}
			}
			out.filters[d] = append(out.filters[d], v)
			continue
		}
		k, _, ok := strings.Cut(v, "=")
		if !ok || k == "" {
			return out, badRequest("a tag filter must be tag:key=value")
		}
		if out.tagFilter != "" {
			return out, badRequest("only one tag filter is supported")
		}
		if out.tagKey != "" && out.tagKey != k {
			return out, badRequest("a tag filter and group_by=tag must use the same tag key")
		}
		out.tagFilter = v
	}
	switch q.Get("interval") {
	case "":
	case "hour":
		if out.to.Sub(out.from) > maxHourlyRange+time.Minute {
			return out, badRequest("interval=hour supports at most 31 days")
		}
		out.interval = time.Hour
	case "day":
		out.interval = 24 * time.Hour
	default:
		return out, badRequest("interval must be hour or day")
	}
	if v := q.Get("limit"); v != "" {
		out.limit, err = strconv.Atoi(v)
		if err != nil || out.limit < 1 || out.limit > maxGroupLimit {
			return out, badRequest("limit must be an integer from 1 to " + strconv.Itoa(maxGroupLimit))
		}
	}
	return out, nil
}

// usageSum is the additive counters of a set of rollup rows.
type usageSum struct {
	requests, errors, in, out, cached, cost, latSum, rejected int64
	lat                                                       [10]int64
}

func (s *usageSum) add(o usageSum, sign int64) {
	s.requests += sign * o.requests
	s.errors += sign * o.errors
	s.in += sign * o.in
	s.out += sign * o.out
	s.cached += sign * o.cached
	s.cost += sign * o.cost
	s.latSum += sign * o.latSum
	s.rejected += sign * o.rejected
	for i := range s.lat {
		s.lat[i] += sign * o.lat[i]
	}
}

func sumOf(r store.UsageRollup) usageSum {
	s := usageSum{requests: r.Requests, in: r.InputTokens, out: r.OutputTokens, cached: r.CachedTokens,
		cost: r.CostNanoUSD, latSum: r.LatencyMsSum, lat: r.LatencyBuckets, rejected: r.LimitRejections}
	if r.Status >= http.StatusBadRequest {
		s.errors = r.Requests
	}
	return s
}

// percentileMs interpolates the q-th percentile from the latency histogram.
// The open top bucket reports the last bound, a lower limit on the truth.
func percentileMs(lat [10]int64, q float64) int64 {
	var total int64
	for _, n := range lat {
		total += n
	}
	if total == 0 {
		return 0
	}
	rank := int64(math.Ceil(q * float64(total)))
	var seen, lower int64
	for i, bound := range store.LatencyBoundsMs {
		if n := lat[i]; seen+n >= rank {
			return lower + (bound-lower)*(rank-seen)/n
		} else {
			seen += n
		}
		lower = bound
	}
	return lower
}

type usageStats struct {
	Requests     int64  `json:"requests"`
	Errors       int64  `json:"errors"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	CachedTokens int64  `json:"cached_tokens"`
	CostNanoUSD  int64  `json:"cost_nanousd"`
	LatencyAvgMs *int64 `json:"latency_avg_ms"`
	LatencyP95Ms *int64 `json:"latency_p95_ms"`
	// LimitRejections counts requests the gateway's limits refused.
	LimitRejections int64 `json:"limit_rejections"`
}

func (s usageSum) stats() usageStats {
	out := usageStats{Requests: s.requests, Errors: s.errors, InputTokens: s.in, OutputTokens: s.out,
		CachedTokens: s.cached, CostNanoUSD: s.cost, LimitRejections: s.rejected}
	if s.requests > 0 {
		avg, p95 := s.latSum/s.requests, percentileMs(s.lat, 0.95)
		out.LatencyAvgMs, out.LatencyP95Ms = &avg, &p95
	}
	return out
}

type dimValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Label string `json:"label"`
}

type usageGroup struct {
	Dimensions []dimValue `json:"dimensions"`
	Stats      usageStats `json:"stats"`
	// Series is this group over time, for the largest groups when interval and
	// group_by are both set.
	Series []usagePoint `json:"series"`
}

type usagePoint struct {
	Time  time.Time  `json:"time"`
	Stats usageStats `json:"stats"`
}

type usageReport struct {
	From      time.Time    `json:"from"`
	To        time.Time    `json:"to"`
	Totals    usageStats   `json:"totals"`
	Groups    []usageGroup `json:"groups"`
	Truncated bool         `json:"truncated"`
	Series    []usagePoint `json:"series"`
	TagKeys   []string     `json:"tag_keys"`
}

func isServiceAccount(id string) bool {
	return strings.HasPrefix(id, store.PrefixServiceAccount+"_")
}

func dimensionOf(d string, r store.UsageRollup) string {
	switch d {
	case dimUser:
		if isServiceAccount(r.UserID) {
			return ""
		}
		return r.UserID
	case dimServiceAccount:
		if isServiceAccount(r.UserID) {
			return r.UserID
		}
		return ""
	case dimKey:
		return r.KeyID
	case dimTeam:
		return r.TeamID
	case dimProvider:
		return r.Provider
	case dimStatus:
		return strconv.Itoa(r.Status)
	case dimModel:
		if r.Provider == "" || r.Model == "" {
			return r.Model
		}
		return r.Provider + "/" + r.Model
	}
	return ""
}

func (q analyticsQuery) matches(r store.UsageRollup) bool {
	for d, want := range q.filters {
		if !slices.Contains(want, dimensionOf(d, r)) {
			return false
		}
	}
	return true
}

type groupAcc struct {
	values   []string // per groupBy; the tag position holds the tag value
	untagged bool
	sum      usageSum
	points   map[int64]*usageSum
}

// addAt adds s to the group and to its point in time.
func (g *groupAcc) addAt(q analyticsQuery, at time.Time, s usageSum, sign int64) {
	g.sum.add(s, sign)
	if q.interval == 0 {
		return
	}
	if g.points == nil {
		g.points = map[int64]*usageSum{}
	}
	t := at.UTC().Truncate(q.interval).Unix()
	if g.points[t] == nil {
		g.points[t] = &usageSum{}
	}
	g.points[t].add(s, sign)
}

// groupKey is unambiguous: every part is length-prefixed, so no value can
// imitate a separator.
func groupKey(values []string, skip int) string {
	var b strings.Builder
	for i, v := range values {
		if i != skip {
			fmt.Fprintf(&b, "%d:%s", len(v), v)
		}
	}
	return b.String()
}

type usageAgg struct {
	total   usageSum
	groups  []*groupAcc // sorted by cost, then requests, largest first
	points  map[int64]*usageSum
	tagKeys map[string]bool
}

// aggregate folds the rollups of q's range. It reads one UTC day at a time so
// memory is bounded by a day of rows plus the groups.
func (a *api) aggregate(ctx context.Context, q analyticsQuery) (usageAgg, error) {
	agg := usageAgg{points: map[int64]*usageSum{}, tagKeys: map[string]bool{}}
	tagAt := slices.Index(q.groupBy, dimTag)
	sliced := map[string]*groupAcc{} // the groups
	// untagged: totals per non-tag dimensions, minus the slices seen.
	rest := map[string]*groupAcc{}
	get := func(m map[string]*groupAcc, key string, values []string) *groupAcc {
		g := m[key]
		if g == nil {
			g = &groupAcc{values: values}
			m[key] = g
		}
		return g
	}
	prefix := q.tagKey + "="

	for start := q.from; start.Before(q.to); {
		end := start.Truncate(24 * time.Hour).Add(24 * time.Hour)
		if end.After(q.to) {
			end = q.to
		}
		rows, err := a.st.ListUsageRollups(ctx, store.RollupFilter{From: start, To: end})
		if err != nil {
			return agg, mapStoreError(opRead, err)
		}
		start = end
		for _, r := range rows {
			if q.onlyKey != "" && r.KeyID != q.onlyKey {
				continue
			}
			if k, _, ok := strings.Cut(r.Tag, "="); ok {
				agg.tagKeys[k] = true
			}
			if !q.matches(r) {
				continue
			}
			total := r.Tag == ""
			selected := total // counted in totals and series
			if q.tagFilter != "" {
				selected = r.Tag == q.tagFilter
			}
			// A row of the grouped tag key.
			slice := tagAt >= 0 && !total && strings.HasPrefix(r.Tag, prefix) && (q.tagFilter == "" || selected)
			if !selected && !slice {
				continue
			}
			s := sumOf(r)
			if selected {
				agg.total.add(s, 1)
				if q.interval > 0 {
					at := r.BucketStart.UTC().Truncate(q.interval).Unix()
					if agg.points[at] == nil {
						agg.points[at] = &usageSum{}
					}
					agg.points[at].add(s, 1)
				}
			}
			if len(q.groupBy) == 0 {
				continue
			}
			values := make([]string, len(q.groupBy))
			for i, d := range q.groupBy {
				values[i] = dimensionOf(d, r)
			}
			switch {
			case tagAt < 0:
				get(sliced, groupKey(values, -1), values).addAt(q, r.BucketStart, s, 1)
			case slice:
				values[tagAt] = strings.TrimPrefix(r.Tag, prefix)
				get(sliced, groupKey(values, -1), values).addAt(q, r.BucketStart, s, 1)
				if q.tagFilter == "" {
					get(rest, groupKey(values, tagAt), values).addAt(q, r.BucketStart, s, -1)
				}
			case q.tagFilter == "":
				get(rest, groupKey(values, tagAt), values).addAt(q, r.BucketStart, s, 1)
			}
		}
	}

	for _, g := range sliced {
		agg.groups = append(agg.groups, g)
	}
	for _, g := range rest {
		if g.sum.requests <= 0 {
			continue
		}
		g.values = slices.Clone(g.values)
		g.values[tagAt], g.untagged = "", true
		agg.groups = append(agg.groups, g)
	}
	slices.SortFunc(agg.groups, func(x, y *groupAcc) int {
		switch {
		case x.sum.cost != y.sum.cost:
			return compareDesc(x.sum.cost, y.sum.cost)
		case x.sum.requests != y.sum.requests:
			return compareDesc(x.sum.requests, y.sum.requests)
		}
		if c := slices.Compare(x.values, y.values); c != 0 {
			return c
		}
		if x.untagged == y.untagged {
			return 0
		}
		if x.untagged {
			return 1
		}
		return -1
	})
	return agg, nil
}

func compareDesc(x, y int64) int {
	if x > y {
		return -1
	}
	return 1
}

// labels maps key, team and user ids of the actor's org to display names. Only
// the dimensions asked for are loaded.
func (a *api) labels(ctx context.Context, dims []string) (map[string]map[string]string, error) {
	orgID := principalFrom(ctx).User.OrgID
	out := map[string]map[string]string{}
	for _, d := range dims {
		m := map[string]string{}
		switch d {
		case dimKey:
			keys, err := a.st.ListVirtualKeys(ctx, orgID)
			if err != nil {
				return nil, mapStoreError(opRead, err)
			}
			for _, k := range keys {
				m[k.ID] = k.Name
			}
		case dimTeam:
			teams, err := a.st.ListTeams(ctx, orgID)
			if err != nil {
				return nil, mapStoreError(opRead, err)
			}
			for _, t := range teams {
				m[t.ID] = t.Name
			}
		case dimUser:
			users, err := a.st.ListUsers(ctx, orgID)
			if err != nil {
				return nil, mapStoreError(opRead, err)
			}
			for _, u := range users {
				m[u.ID] = u.Email
			}
		case dimServiceAccount:
			accounts, err := a.st.ListServiceAccounts(ctx, orgID)
			if err != nil {
				return nil, mapStoreError(opRead, err)
			}
			for _, s := range accounts {
				m[s.ID] = s.Name
			}
		default:
			continue
		}
		out[d] = m
	}
	return out, nil
}

func (q analyticsQuery) describe(g *groupAcc, names map[string]map[string]string) []dimValue {
	out := make([]dimValue, len(q.groupBy))
	for i, d := range q.groupBy {
		v := g.values[i]
		label := v
		if n := names[d][v]; n != "" {
			label = n
		}
		switch {
		case d == dimTag && g.untagged:
			label = untaggedLabel
		case v == "":
			label = noneLabel
		}
		name := d
		if d == dimTag {
			name = "tag:" + q.tagKey
		}
		out[i] = dimValue{Name: name, Value: v, Label: label}
	}
	return out
}

func (a *api) getUsageAnalytics(w http.ResponseWriter, r *http.Request) error {
	q, err := parseAnalyticsQuery(r.URL.Query(), a.now())
	if err != nil {
		return err
	}
	return a.writeUsage(w, r, q)
}

// splitGroups is how many groups carry their own series.
const splitGroups = 8

// series is the points of q's range, zero-filled so a chart shows quiet periods
// as quiet.
func (q analyticsQuery) series(points map[int64]*usageSum) []usagePoint {
	out := []usagePoint{}
	if q.interval == 0 {
		return out
	}
	for t := q.from.Truncate(q.interval); t.Before(q.to); t = t.Add(q.interval) {
		var s usageSum
		if p := points[t.Unix()]; p != nil {
			s = *p
		}
		out = append(out, usagePoint{Time: t, Stats: s.stats()})
	}
	return out
}

func (a *api) writeUsage(w http.ResponseWriter, r *http.Request, q analyticsQuery) error {
	agg, err := a.aggregate(r.Context(), q)
	if err != nil {
		return err
	}
	names, err := a.labels(r.Context(), q.groupBy)
	if err != nil {
		return err
	}
	out := usageReport{From: q.from, To: q.to, Totals: agg.total.stats(), Groups: []usageGroup{},
		Series: []usagePoint{}, TagKeys: []string{}}
	for i, g := range agg.groups {
		if i == q.limit {
			out.Truncated = true
			break
		}
		group := usageGroup{Dimensions: q.describe(g, names), Stats: g.sum.stats(), Series: []usagePoint{}}
		if i < splitGroups {
			group.Series = q.series(g.points)
		}
		out.Groups = append(out.Groups, group)
	}
	out.Series = q.series(agg.points)
	for k := range agg.tagKeys {
		out.TagKeys = append(out.TagKeys, k)
	}
	slices.Sort(out.TagKeys)
	writeJSON(w, http.StatusOK, out)
	return nil
}

// csvCell stops a spreadsheet from reading caller-controlled text (tag values,
// model names) as a formula.
func csvCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func (a *api) exportUsageCSV(w http.ResponseWriter, r *http.Request) error {
	q, err := parseAnalyticsQuery(r.URL.Query(), a.now())
	if err != nil {
		return err
	}
	q.interval = 0
	agg, err := a.aggregate(r.Context(), q)
	if err != nil {
		return err
	}
	names, err := a.labels(r.Context(), q.groupBy)
	if err != nil {
		return err
	}
	named := func(d string) bool { return d == dimKey || d == dimTeam || d == dimUser }
	var header []string
	for _, d := range q.groupBy {
		switch {
		case d == dimTag:
			header = append(header, csvCell("tag:"+q.tagKey))
		case named(d):
			header = append(header, d+"_id", d)
		default:
			header = append(header, d)
		}
	}
	header = append(header, "requests", "errors", "input_tokens", "output_tokens", "cached_tokens",
		"cost_usd", "latency_avg_ms", "latency_p95_ms", "limit_rejections")
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	_ = cw.Write(header)
	opt := func(p *int64) string {
		if p == nil {
			return ""
		}
		return strconv.FormatInt(*p, 10)
	}
	row := func(dims []dimValue, s usageStats) {
		var rec []string
		for i, d := range dims {
			switch {
			case named(q.groupBy[i]):
				rec = append(rec, csvCell(d.Value), csvCell(d.Label))
			case d.Value == "":
				rec = append(rec, d.Label)
			default:
				rec = append(rec, csvCell(d.Value))
			}
		}
		n := strconv.FormatInt
		rec = append(rec, n(s.Requests, 10), n(s.Errors, 10), n(s.InputTokens, 10), n(s.OutputTokens, 10),
			n(s.CachedTokens, 10), fmt.Sprintf("%d.%09d", s.CostNanoUSD/1e9, s.CostNanoUSD%1e9),
			opt(s.LatencyAvgMs), opt(s.LatencyP95Ms), n(s.LimitRejections, 10))
		_ = cw.Write(rec)
	}
	if len(q.groupBy) == 0 {
		row(nil, agg.total.stats())
	}
	for _, g := range agg.groups {
		row(q.describe(g, names), g.sum.stats())
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="usage-`+q.from.Format("20060102")+"-"+q.to.Format("20060102")+`.csv"`)
	_, _ = w.Write(buf.Bytes())
	return nil
}

type budgetStatus struct {
	ScopeType    string     `json:"scope_type"`
	ScopeID      string     `json:"scope_id"`
	Label        string     `json:"label"`
	Period       string     `json:"period"`
	LimitNanoUSD int64      `json:"limit_nanousd"`
	SpentNanoUSD int64      `json:"spent_nanousd"`
	ResetAt      *time.Time `json:"reset_at"`
}

func (a *api) listBudgetStatus(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	orgID := principalFrom(ctx).User.OrgID
	budgets, err := a.st.ListBudgets(ctx)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	names, err := a.labels(ctx, []string{dimKey, dimTeam, dimServiceAccount})
	if err != nil {
		return err
	}
	sharedBudgets, err := a.st.ListSharedBudgets(ctx, orgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	shared := make(map[string]string, len(sharedBudgets))
	for _, b := range sharedBudgets {
		shared[b.ID] = b.Name
	}
	out := []budgetStatus{}
	for _, b := range budgets {
		var label string
		switch b.ScopeType {
		case store.ScopeOrg:
			if b.ScopeID != orgID {
				continue
			}
			label = "Organization"
		case store.ScopeShared:
			name, ok := shared[b.ScopeID]
			if !ok {
				continue // another org's, or deleted
			}
			label = name
		case store.ScopeTeam, store.ScopeKey, store.ScopeServiceAccount:
			d := dimTeam
			switch b.ScopeType {
			case store.ScopeKey:
				d = dimKey
			case store.ScopeServiceAccount:
				d = dimServiceAccount
			}
			name, ok := names[d][b.ScopeID]
			if !ok {
				continue // another org's, or deleted
			}
			label = name
		}
		s := budgetStatus{ScopeType: string(b.ScopeType), ScopeID: b.ScopeID, Label: label,
			Period: string(b.Period), LimitNanoUSD: b.LimitNanoUSD, SpentNanoUSD: b.SpentNanoUSD}
		if !b.ResetAt.IsZero() {
			t := b.ResetAt.UTC()
			s.ResetAt = &t
			// A passed reset means the stored spend belongs to the old window.
			if !t.After(a.now()) {
				s.SpentNanoUSD, s.ResetAt = 0, nil
			}
		}
		out = append(out, s)
	}
	writeJSON(w, http.StatusOK, struct {
		Data []budgetStatus `json:"data"`
	}{out})
	return nil
}
