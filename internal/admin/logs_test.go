package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/requestlog"
)

type fakeLogs struct {
	org    string
	filter requestlog.Filter
}

func (l *fakeLogs) record() requestlog.Record {
	return requestlog.Record{TraceID: "t1", Time: time.Unix(0, 0).UTC(), Model: "m", Priced: true, CostNanoUSD: 2_000_000_000,
		RequestBody: "the request body", ResponseBody: "the response body"}
}

func (l *fakeLogs) List(_ context.Context, org string, f requestlog.Filter) (requestlog.Page, error) {
	l.org, l.filter = org, f
	if f.Cursor == "bad" {
		return requestlog.Page{}, requestlog.ErrBadCursor
	}
	return requestlog.Page{Records: []requestlog.Record{l.record()}, Next: "n"}, nil
}

func (l *fakeLogs) Get(_ context.Context, org, id string) (requestlog.Record, error) {
	l.org = org
	if id != "t1" {
		return requestlog.Record{}, requestlog.ErrNotFound
	}
	return l.record(), nil
}

func TestLogs(t *testing.T) {
	l := &fakeLogs{}
	f := newFx(t, func(d *admin.Deps, _ *fx) { d.Logs = l })

	r := f.do("GET", apiBase+"/logs?model=m&outcome=ok&limit=5&from=2026-01-01T00:00:00Z", nil)
	if r.Code != 200 || strings.Contains(string(r.Body), "body") || !strings.Contains(string(r.Body), `"next_after":"n"`) ||
		!strings.Contains(string(r.Body), `"cost_usd":2,`) {
		t.Fatalf("list = %d %s", r.Code, r.Body)
	}
	if l.org != f.orgID || l.filter.Model != "m" || l.filter.Outcome != "ok" || l.filter.Limit != 5 || l.filter.From.IsZero() {
		t.Errorf("filter = %+v for org %s", l.filter, l.org)
	}
	for _, q := range []string{"limit=0", "limit=201", "from=yesterday", "after=bad"} {
		if r := f.do("GET", apiBase+"/logs?"+q, nil); r.Code != http.StatusBadRequest {
			t.Errorf("?%s = %d", q, r.Code)
		}
	}
	r = f.do("GET", apiBase+"/logs/t1", nil)
	if r.Code != 200 || !strings.Contains(string(r.Body), "the request body") {
		t.Fatalf("get = %d %s", r.Code, r.Body)
	}
	if logs := f.logs.String(); !strings.Contains(logs, "request log read") || strings.Contains(logs, "the request body") {
		t.Error("the read is not logged, or a body was")
	}
	if r := f.do("GET", apiBase+"/logs/other", nil); r.Code != http.StatusNotFound {
		t.Errorf("unknown trace = %d", r.Code)
	}
}

func TestLogsWithoutSink(t *testing.T) {
	f := newFx(t)
	r := f.do("GET", apiBase+"/logs", nil)
	if r.Code != 200 || strings.TrimSpace(string(r.Body)) != `{"data":[],"next_after":null,"sink_configured":false}` {
		t.Fatalf("list = %d %s", r.Code, r.Body)
	}
	if r := f.do("GET", apiBase+"/logs/t1", nil); r.Code != http.StatusNotFound {
		t.Errorf("get = %d", r.Code)
	}
}

func TestOrgPolicy(t *testing.T) {
	f := newFx(t)
	get := func() string {
		r := f.do("GET", apiBase+"/org/policy", nil)
		if r.Code != 200 {
			t.Fatalf("get = %d %s", r.Code, r.Body)
		}
		return strings.TrimSpace(string(r.Body))
	}
	if got := get(); got != "{}" {
		t.Fatalf("no policy = %s", got)
	}
	body := json.RawMessage(`{"tracing":true,"zero_retention":false}`)
	if r := f.do("PUT", apiBase+"/org/policy", body); r.Code != 200 {
		t.Fatalf("put = %d %s", r.Code, r.Body)
	}
	if got := get(); got != `{"tracing":true,"zero_retention":false}` {
		t.Fatalf("policy = %s", got)
	}
	for _, bad := range []string{`{"tracing":"on"}`, `{"zero_retentoin":true}`} {
		if r := f.do("PUT", apiBase+"/org/policy", json.RawMessage(bad)); r.Code != 400 {
			t.Errorf("put %s = %d", bad, r.Code)
		}
	}
	if r := f.do("PUT", apiBase+"/org/policy", json.RawMessage(`{}`)); r.Code != 200 || get() != "{}" {
		t.Fatalf("remove = %d", r.Code)
	}
	if r := f.do("PUT", apiBase+"/teams/nothing/policy", body); r.Code != 404 {
		t.Errorf("unknown team = %d", r.Code)
	}
}
