package admin_test

import (
	"encoding/csv"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

type uStats struct {
	Requests int64  `json:"requests"`
	Errors   int64  `json:"errors"`
	In       int64  `json:"input_tokens"`
	Cost     int64  `json:"cost_nanousd"`
	P95      *int64 `json:"latency_p95_ms"`
}

type uReport struct {
	Totals uStats `json:"totals"`
	Groups []struct {
		Dimensions []struct{ Name, Value, Label string } `json:"dimensions"`
		Stats      uStats                                `json:"stats"`
	} `json:"groups"`
	Truncated bool `json:"truncated"`
	Series    []struct {
		Time  time.Time `json:"time"`
		Stats uStats    `json:"stats"`
	} `json:"series"`
	TagKeys []string `json:"tag_keys"`
}

// sums maps "label|label" to requests and cost.
func (r uReport) sums() map[string][2]int64 {
	out := map[string][2]int64{}
	for _, g := range r.Groups {
		var labels []string
		for _, d := range g.Dimensions {
			labels = append(labels, d.Label)
		}
		out[strings.Join(labels, "|")] = [2]int64{g.Stats.Requests, g.Stats.Cost}
	}
	return out
}

func (f *fx) usage(q url.Values) uReport {
	f.t.Helper()
	r := f.do("GET", apiBase+"/analytics/usage?"+q.Encode(), nil)
	if r.Code != 200 {
		f.t.Fatalf("usage %v = %d %s", q, r.Code, r.Body)
	}
	var out uReport
	r.JSON(f.t, &out)
	return out
}

// seedUsage writes traffic on 30 and 31 May 2026 (the clock says 1 June):
//
//	team A, key k1, openai/gpt, env=prod feature=chat: 3 requests, cost 300
//	team A, key k1, openai/mini, env=dev:              2 requests, cost 20, status 500
//	team B, key k2, anthropic/opus, no tags:           1 request,  cost 1000
func seedUsage(f *fx) (teamA, teamB string) {
	f.t.Helper()
	a, err := f.st.CreateTeam(f.t.Context(), store.Team{OrgID: f.orgID, Slug: "alpha", Name: "alpha"})
	if err != nil {
		f.t.Fatal(err)
	}
	b, err := f.st.CreateTeam(f.t.Context(), store.Team{OrgID: f.orgID, Slug: "beta", Name: "beta"})
	if err != nil {
		f.t.Fatal(err)
	}
	var rows []store.UsageRollup
	add := func(at time.Time, team, key, prov, model string, status int, n, cost int64, tags ...string) {
		r := store.UsageRollup{Granularity: store.GranularityMinute, BucketStart: at, TeamID: team, KeyID: key,
			Provider: prov, Model: model, Status: status, Requests: n, InputTokens: 10 * n, CostNanoUSD: cost}
		r.LatencyBuckets[2] = n // 100-250 ms
		for _, tag := range append([]string{""}, tags...) {
			r.Tag = tag
			rows = append(rows, r)
		}
	}
	d1 := time.Date(2026, 5, 30, 23, 59, 0, 0, time.UTC)
	d2 := time.Date(2026, 5, 31, 10, 0, 0, 0, time.UTC)
	add(d1, a.ID, "k1", "openai", "gpt", 200, 1, 100, "env=prod", "feature=chat")
	add(d2, a.ID, "k1", "openai", "gpt", 200, 2, 200, "env=prod", "feature=chat")
	add(d2, a.ID, "k1", "openai", "mini", 500, 2, 20, "env=dev")
	add(d2, b.ID, "k2", "anthropic", "opus", 200, 1, 1000)
	if err := f.st.UpsertUsageRollups(f.t.Context(), rows); err != nil {
		f.t.Fatal(err)
	}
	return a.ID, b.ID
}

func wantSums(t *testing.T, got uReport, want map[string][2]int64) {
	t.Helper()
	g := got.sums()
	if len(g) != len(want) {
		t.Errorf("groups = %v, want %v", g, want)
		return
	}
	for k, v := range want {
		if g[k] != v {
			t.Errorf("group %q = %v, want %v (all: %v)", k, g[k], v, g)
		}
	}
}

func TestAnalyticsGroupBySums(t *testing.T) {
	f := newFx(t)
	teamA, _ := seedUsage(f)
	q := func(kv ...string) uReport {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Add(kv[i], kv[i+1])
		}
		return f.usage(v)
	}

	all := q()
	if s := all.Totals; s.Requests != 6 || s.Cost != 1320 || s.Errors != 2 || s.In != 60 || s.P95 == nil || *s.P95 <= 100 || *s.P95 > 250 {
		t.Errorf("totals = %+v", s)
	}
	if len(all.Groups) != 0 || strings.Join(all.TagKeys, ",") != "env,feature" {
		t.Errorf("groups %v tag keys %v", all.Groups, all.TagKeys)
	}
	wantSums(t, q("group_by", "team"), map[string][2]int64{"alpha": {5, 320}, "beta": {1, 1000}})
	wantSums(t, q("group_by", "model"), map[string][2]int64{"openai/gpt": {3, 300}, "openai/mini": {2, 20}, "anthropic/opus": {1, 1000}})
	wantSums(t, q("group_by", "tag", "tag_key", "env"), map[string][2]int64{"prod": {3, 300}, "dev": {2, 20}, "(not tagged)": {1, 1000}})
	wantSums(t, q("group_by", "tag", "tag_key", "feature"), map[string][2]int64{"chat": {3, 300}, "(not tagged)": {3, 1020}})
	wantSums(t, q("group_by", "team,tag", "tag_key", "env"), map[string][2]int64{"alpha|prod": {3, 300}, "alpha|dev": {2, 20}, "beta|(not tagged)": {1, 1000}})
	wantSums(t, q("group_by", "team,model", "filter", "team:"+teamA), map[string][2]int64{"alpha|openai/gpt": {3, 300}, "alpha|openai/mini": {2, 20}})

	tagged := q("filter", "tag:env=prod", "group_by", "model")
	if tagged.Totals.Requests != 3 || tagged.Totals.Cost != 300 {
		t.Errorf("tag filter totals = %+v", tagged.Totals)
	}
	wantSums(t, tagged, map[string][2]int64{"openai/gpt": {3, 300}})
	wantSums(t, q("filter", "tag:env=dev", "group_by", "tag", "tag_key", "env"), map[string][2]int64{"dev": {2, 20}})

	if got := q("filter", "model:openai/gpt", "filter", "model:openai/mini").Totals; got.Requests != 5 {
		t.Errorf("OR within a dimension = %+v", got)
	}
	if got := q("filter", "model:openai/gpt", "filter", "status:500").Totals; got.Requests != 0 || got.P95 != nil {
		t.Errorf("AND across dimensions = %+v", got)
	}
	if got := q("group_by", "model", "limit", "1"); !got.Truncated || len(got.Groups) != 1 || got.Totals.Requests != 6 {
		t.Errorf("limit: %+v", got)
	}
	if got := q("from", "2026-05-31T00:00:00Z").Totals; got.Requests != 5 {
		t.Errorf("from = %+v", got)
	}
	if got := q("to", "2026-05-31T00:00:00Z").Totals; got.Requests != 1 {
		t.Errorf("to = %+v", got)
	}

	series := q("from", "2026-05-30T00:00:00Z", "interval", "day").Series
	if len(series) != 3 || series[0].Stats.Requests != 1 || series[1].Stats.Requests != 5 || series[2].Stats.Requests != 0 {
		t.Errorf("series = %+v", series)
	}
}

func TestAnalyticsBadQueries(t *testing.T) {
	f := newFx(t)
	for _, q := range []string{
		"from=yesterday", "from=2026-05-02T00:00:00Z&to=2026-05-01T00:00:00Z", "from=2020-01-01T00:00:00Z",
		"group_by=colour", "group_by=team,team", "group_by=tag", "filter=team", "filter=colour:red", "filter=status:ok",
		"filter=tag:env", "filter=tag:env%3Da&filter=tag:env%3Db", "group_by=tag&tag_key=a&filter=tag:env%3Da",
		"interval=week", "interval=hour&from=2026-01-01T00:00:00Z", "limit=0",
	} {
		for _, path := range []string{"/analytics/usage?", "/analytics/usage.csv?"} {
			if strings.HasSuffix(path, "csv?") && (strings.HasPrefix(q, "interval") || strings.HasPrefix(q, "limit")) {
				continue
			}
			if r := f.do("GET", apiBase+path+q, nil); r.Code != 400 {
				t.Errorf("%s%s = %d %s", path, q, r.Code, r.Body)
			}
		}
	}
	for _, path := range []string{"/analytics/usage", "/analytics/usage.csv", "/analytics/budgets"} {
		if r := f.send(req{method: "GET", path: apiBase + path}); r.Code != 401 {
			t.Errorf("anonymous %s = %d", path, r.Code)
		}
	}
}

func TestAnalyticsCSV(t *testing.T) {
	f := newFx(t)
	teamA, _ := seedUsage(f)
	evil := store.UsageRollup{Granularity: store.GranularityMinute, BucketStart: f.clock.Now().Add(-time.Hour),
		Requests: 1, CostNanoUSD: 2_000_000_005}
	sliced := evil
	sliced.Tag = `env==HYPERLINK("x")`
	if err := f.st.UpsertUsageRollups(t.Context(), []store.UsageRollup{evil, sliced}); err != nil {
		t.Fatal(err)
	}
	get := func(q string) [][]string {
		t.Helper()
		r := f.do("GET", apiBase+"/analytics/usage.csv?"+q, nil)
		if r.Code != 200 || r.Header.Get("Content-Type") != "text/csv; charset=utf-8" ||
			!strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment; filename=") {
			t.Fatalf("csv = %d %v %s", r.Code, r.Header, r.Body)
		}
		recs, err := csv.NewReader(strings.NewReader(string(r.Body))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		return recs
	}

	recs := get("group_by=team,tag&tag_key=env")
	if got := strings.Join(recs[0], ","); got != "team_id,team,tag:env,requests,errors,input_tokens,output_tokens,cached_tokens,cost_usd,latency_avg_ms,latency_p95_ms,limit_rejections" {
		t.Errorf("header = %s", got)
	}
	rows := map[string]string{} // team/tag -> cost
	for _, r := range recs[1:] {
		rows[r[1]+"/"+r[2]] = r[8]
	}
	want := map[string]string{
		`(none)/'=HYPERLINK("x")`: "2.000000005",
		"beta/(not tagged)":       "0.000001000",
		"alpha/prod":              "0.000000300",
		"alpha/dev":               "0.000000020",
	}
	for k, v := range want {
		if rows[k] != v {
			t.Errorf("row %s cost = %q, want %q (%v)", k, rows[k], v, rows)
		}
	}
	if total := get("filter=team:" + teamA); len(total) != 2 || total[1][0] != "5" {
		t.Errorf("totals csv = %v", total)
	}
}

func TestAnalyticsBudgets(t *testing.T) {
	f := newFx(t)
	teamA, _ := seedUsage(f)
	for _, b := range []store.Budget{
		{ScopeType: store.ScopeOrg, ScopeID: f.orgID, Period: store.PeriodMonthly, LimitNanoUSD: 100, SpentNanoUSD: 40, ResetAt: f.clock.Now().Add(time.Hour)},
		{ScopeType: store.ScopeTeam, ScopeID: teamA, Period: store.PeriodDaily, LimitNanoUSD: 50, SpentNanoUSD: 9, ResetAt: f.clock.Now().Add(-time.Hour)},
		{ScopeType: store.ScopeKey, ScopeID: "deleted", Period: store.PeriodTotal, LimitNanoUSD: 1},
	} {
		if _, err := f.st.UpsertBudget(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	var out struct {
		Data []struct {
			Label string
			Spent int64 `json:"spent_nanousd"`
		}
	}
	f.do("GET", apiBase+"/analytics/budgets", nil).JSON(t, &out)
	got := map[string]int64{}
	for _, b := range out.Data {
		got[b.Label] = b.Spent
	}
	if len(got) != 2 || got["Organization"] != 40 || got["alpha"] != 0 {
		t.Errorf("budgets = %v", got)
	}
}

// TestAnalyticsFromPipeline runs events through the real usage pipeline, so the
// API is checked against the rows the gateway writes, not only hand-made ones.
func TestAnalyticsFromPipeline(t *testing.T) {
	f := newFx(t)
	p := telemetry.New(f.st, telemetry.Options{})
	ev := telemetry.Event{Time: f.clock.Now().Add(-time.Minute), KeyID: "k1", TeamID: "t1", ProviderSlug: "openai",
		Model: "gpt", Status: 200, Outcome: telemetry.OutcomeOK, CostNanoUSD: 7, Latency: time.Second,
		Usage: canonical.Usage{PromptTokens: 3, CompletionTokens: 4}, Tags: map[string]string{"env": "prod", "app": "a"}}
	p.Emit(ev)
	p.Emit(ev)
	ev.Tags = nil
	p.Emit(ev)
	if err := p.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantSums(t, f.usage(url.Values{"group_by": {"team"}}), map[string][2]int64{"t1": {3, 21}})
	wantSums(t, f.usage(url.Values{"group_by": {"model"}}), map[string][2]int64{"openai/gpt": {3, 21}})
	wantSums(t, f.usage(url.Values{"group_by": {"tag"}, "tag_key": {"env"}}), map[string][2]int64{"prod": {2, 14}, "(not tagged)": {1, 7}})
}
