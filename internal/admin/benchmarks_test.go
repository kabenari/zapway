package admin_test

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/benchmark"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
)

// benchUpstream is a fake provider that answers by model and remembers every body.
type benchUpstream struct {
	mu     sync.Mutex
	bodies []map[string]any
	answer func(model, prompt string) string
	delay  time.Duration
}

func (u *benchUpstream) handler(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &body)
	u.mu.Lock()
	u.bodies = append(u.bodies, body)
	u.mu.Unlock()
	time.Sleep(u.delay)
	msgs := body["messages"].([]any)
	prompt := msgs[len(msgs)-1].(map[string]any)["content"].(string)
	answer, _ := json.Marshal(u.answer(body["model"].(string), prompt))
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"id":"x","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`, answer)
}

// sent counts the calls per model and prompt.
func (u *benchUpstream) sent() map[string]int {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := map[string]int{}
	for _, b := range u.bodies {
		msgs := b["messages"].([]any)
		out[b["model"].(string)+" "+msgs[len(msgs)-1].(map[string]any)["content"].(string)]++
	}
	return out
}

func (u *benchUpstream) reset() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.bodies = nil
}

type events struct {
	mu  sync.Mutex
	all []telemetry.Event
}

func (e *events) Emit(ev telemetry.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.all = append(e.all, ev)
}

type benchFx struct {
	*pgFx
	datasetFx
	up      *benchUpstream
	usage   *events
	dataset string
}

const rows = 6

func newBenchFx(t *testing.T) *benchFx {
	t.Helper()
	up := &benchUpstream{answer: func(model, _ string) string {
		if model == "a" {
			return "pong"
		}
		return "no"
	}}
	p := newPgFx(t, up.handler)
	b := &benchFx{pgFx: p, datasetFx: newDatasetFx(p.fx), up: up, usage: &events{}}
	content := "prompt,expected\n"
	for i := range rows {
		content += fmt.Sprintf("q%d,pong\n", i)
	}
	b.dataset = p.must(p.do("POST", apiBase+"/datasets", csvDataset(b.team, content)), 201)
	b.publishUsage()
	return b
}

// publishUsage builds the data plane with a sink that keeps the usage events.
func (b *benchFx) publishUsage() {
	t := b.pgFx.t
	t.Helper()
	mgr := snapshot.NewManager(b.pgFx.st, b.pgFx.cipher, snapshot.Options{})
	if err := mgr.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Stop)
	b.runner.g = dataplane.New(dataplane.Deps{Snapshots: mgr.Holder(), Usage: b.usage, Options: dataplane.Options{Guard: admin.TestGuard}})
}

func (b *benchFx) input(extra map[string]any) map[string]any {
	in := map[string]any{"dataset_id": b.dataset, "key_id": b.keyID, "models": []string{"pg/a", "pg/b"},
		"scorer": "exact", "max_output_tokens": 100, "cost_cap_usd": 1}
	for k, v := range extra {
		in[k] = v
	}
	return in
}

func (b *benchFx) start(extra map[string]any) string {
	return b.pgFx.must(b.pgFx.do("POST", apiBase+"/benchmarks", b.input(extra)), 201)
}

// worker starts one gateway process's benchmark worker.
func (b *benchFx) worker() (stop func()) {
	r := benchmark.New(benchmark.Config{Store: b.pgFx.st, Cipher: b.pgFx.cipher, Gateway: b.runner.g, Poll: 5 * time.Millisecond})
	r.Start(context.Background())
	var once sync.Once
	stop = func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r.Stop(ctx)
		})
	}
	b.pgFx.t.Cleanup(stop)
	return stop
}

type detail struct {
	Status         string             `json:"status"`
	StopReason     string             `json:"stop_reason"`
	DatasetName    string             `json:"dataset_name"`
	DatasetVersion int                `json:"dataset_version"`
	Settings       benchmark.Settings `json:"settings"`
	CallsDone      int                `json:"calls_done"`
	Report         benchmark.Report   `json:"report"`
}

func (b *benchFx) get(id string) detail {
	t := b.pgFx.t
	t.Helper()
	r := b.pgFx.do("GET", apiBase+"/benchmarks/"+id, nil)
	b.pgFx.must(r, 200)
	var d detail
	r.JSON(t, &d)
	return d
}

func (b *benchFx) wait(id string) detail {
	t := b.pgFx.t
	t.Helper()
	for range 2000 {
		if d := b.get(id); d.Status != "queued" && d.Status != "running" {
			return d
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("benchmark %s did not end: %+v", id, b.get(id))
	return detail{}
}

func (b *benchFx) run(extra map[string]any) detail {
	id := b.start(extra)
	stop := b.worker()
	defer stop()
	return b.wait(id)
}

// TestBenchmarkReport is the WI-77 "done when" for the report: the same rows and
// settings for every model, totals that match recorded usage, and the version,
// settings and verdict named.
func TestBenchmarkReport(t *testing.T) {
	b := newBenchFx(t)
	// Tracing is on for the key: a benchmark's bodies must still not be logged.
	b.pgFx.must(b.pgFx.do("PUT", apiBase+"/keys/"+b.keyID+"/policy", map[string]any{
		"allow": []string{"*"}, "rate_limits": map[string]any{"rpm": 0, "tpm": 0}, "unlimited_budget": true, "tracing": true,
	}), 200)
	b.publishUsage()

	r := b.pgFx.do("POST", apiBase+"/benchmarks/estimate", b.input(nil))
	var est struct {
		Calls  int     `json:"calls"`
		Likely float64 `json:"likely_usd"`
		Worst  float64 `json:"worst_usd"`
	}
	b.pgFx.must(r, 200)
	r.JSON(t, &est)
	if est.Calls != 2*rows || est.Likely <= 0 || est.Worst < est.Likely || len(b.up.sent()) != 0 {
		t.Fatalf("estimate = %+v, sent %v", est, b.up.sent())
	}

	id := b.start(nil)
	// An edit after the start leaves the run on the version it was started with.
	b.pgFx.must(b.pgFx.do("POST", apiBase+"/datasets/"+b.dataset+"/versions", map[string]any{
		"base_version": 1, "format": "rows", "rows": []datasets.Row{{Prompt: "later"}},
	}), 201)
	stop := b.worker()
	d := b.wait(id)
	stop()

	if d.Status != "done" || d.DatasetVersion != 1 || d.DatasetName != "set" || d.Settings.Scorer != "exact" || d.Settings.MaxOutputTokens != 100 {
		t.Fatalf("detail = %+v", d)
	}
	rep := d.Report
	if rep.Winner != "pg/a" || rep.ComparedRows != rows || *rep.Models[0].Quality != 1 || *rep.Models[1].Quality != 0 || !rep.Models[0].Current {
		t.Fatalf("report = %+v", rep)
	}
	sent := b.up.sent()
	for i := range rows {
		for _, m := range []string{"a", "b"} {
			if n := sent[fmt.Sprintf("%s q%d", m, i)]; n != 1 {
				t.Errorf("model %s row %d sent %d times", m, i, n)
			}
		}
	}
	// Apart from the model name, every model got the same bodies.
	shape := func(model string) (out []string) {
		for _, body := range b.up.bodies {
			if body["model"] == model {
				c := map[string]any{}
				for k, v := range body {
					if k != "model" {
						c[k] = v
					}
				}
				j, _ := json.Marshal(c)
				out = append(out, string(j))
			}
		}
		return out
	}
	if !slices.Equal(shape("a"), shape("b")) {
		t.Errorf("bodies differ: %v / %v", shape("a"), shape("b"))
	}

	var cost int64
	var tokens int
	for _, ev := range b.usage.all {
		if ev.Tags["gw.source"] != "benchmark" || ev.KeyID != b.keyID {
			t.Errorf("event = %+v", ev)
		}
		if ev.Trace != nil {
			t.Error("a benchmark call was request logged")
		}
		cost += ev.CostNanoUSD
		tokens += ev.Usage.PromptTokens + ev.Usage.CompletionTokens
	}
	got := rep.Models[0].PromptTokens + rep.Models[0].CompletionTokens + rep.Models[1].PromptTokens + rep.Models[1].CompletionTokens
	if len(b.usage.all) != 2*rows || cost != 2*rows*20_000 || rep.CostUSD != float64(cost)/1e9 || got != tokens {
		t.Errorf("usage: %d events, cost %d, tokens %d; report cost %v tokens %d", len(b.usage.all), cost, tokens, rep.CostUSD, got)
	}

	// The export has a line per call and no cell that a spreadsheet would run.
	r = b.pgFx.do("GET", apiBase+"/benchmarks/"+id+"/export", nil)
	lines, err := csv.NewReader(strings.NewReader(string(r.Body))).ReadAll()
	if r.Code != 200 || err != nil || len(lines) != 1+2*rows {
		t.Fatalf("export = %d, %d lines, %v", r.Code, len(lines), err)
	}

	// Answers are encrypted at rest.
	cells, err := b.pgFx.st.ListBenchmarkResults(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cells {
		if c.Answer == "" || strings.Contains(c.Answer, "pong") {
			t.Fatalf("answer at rest = %q", c.Answer)
		}
	}
	if strings.Contains(b.pgFx.logs.String(), "pong") {
		t.Error("an answer is in the log")
	}

	// The team reads it; others do not learn it exists.
	b.pgFx.must(b.as(b.memberTok, "GET", "/benchmarks/"+id, nil), 200)
	for _, path := range []string{"/benchmarks/" + id, "/benchmarks/" + id + "/export"} {
		b.pgFx.must(b.as(b.outsideTok, "GET", path, nil), 404)
	}
	b.pgFx.must(b.as(b.outsideTok, "DELETE", "/benchmarks/"+id, nil), 404)
	b.pgFx.must(b.as(b.memberTok, "DELETE", "/benchmarks/"+id, nil), 403)
	if r := b.as(b.outsideTok, "GET", "/benchmarks", nil); string(r.Body) != "{\"data\":[]}\n" {
		t.Errorf("outsider list = %s", r.Body)
	}
	// A member may not spend with a key that is not theirs.
	b.pgFx.must(b.as(b.memberTok, "POST", "/benchmarks", b.input(nil)), 404)
}

func TestBenchmarkScoring(t *testing.T) {
	b := newBenchFx(t)
	b.up.answer = func(string, string) string { return "pong" }
	d := b.run(nil)
	if d.Report.Winner != "" || d.Report.Verdict != benchmark.NoClearWinner || *d.Report.Models[0].Quality != 1 {
		t.Fatalf("equal models = %+v", d.Report)
	}

	d = b.run(map[string]any{"scorer": "rules", "rules": []map[string]any{{"type": "contains", "value": "po"}, {"type": "json"}}})
	if *d.Report.Models[0].Quality != 0.5 {
		t.Fatalf("rules quality = %v", *d.Report.Models[0].Quality)
	}

	// The judge is another call, counted apart.
	b.up.answer = func(model, prompt string) string {
		switch {
		case strings.HasPrefix(prompt, "{") && strings.Contains(prompt, `"answer":"good"`):
			return "5"
		case strings.HasPrefix(prompt, "{"):
			return "1"
		case model == "b":
			return "good"
		}
		return "bad"
	}
	d = b.run(map[string]any{"scorer": "judge", "judge_model": "pg/a", "criteria": "be right"})
	rep := d.Report
	if d.Status != "done" || rep.Winner != "pg/b" || *rep.Models[1].Quality != 1 || rep.JudgeCostUSD != float64(2*rows*20_000)/1e9 {
		t.Fatalf("judged = %s %+v", d.Status, rep)
	}
	if d.Settings.JudgeModel != "pg/a" || d.Settings.Criteria != "be right" {
		t.Errorf("settings = %+v", d.Settings)
	}
}

// TestBenchmarkStops is the "done when" for the cost cap and the budget.
func TestBenchmarkStops(t *testing.T) {
	b := newBenchFx(t)
	// The worst case of a call is about 218,000 nano-USD and each costs 20,000:
	// the third does not fit.
	d := b.run(map[string]any{"cost_cap_usd": 0.00025})
	if d.Status != "partial" || d.StopReason != "cost_cap" || d.CallsDone != 2 || len(b.up.sent()) != 2 || d.Report.CostUSD > 0.00025 {
		t.Fatalf("cost cap = %s %s, %d done, sent %v", d.Status, d.StopReason, d.CallsDone, b.up.sent())
	}
	d = b.run(map[string]any{"cost_cap_usd": 0.0000001})
	if d.Status != "partial" || d.StopReason != "cost_cap" || d.CallsDone != 0 {
		t.Fatalf("tiny cap = %s %s, %d done", d.Status, d.StopReason, d.CallsDone)
	}

	b.up.reset()
	key := b.pgFx.must(b.pgFx.do("POST", apiBase+"/keys", keyBody("poor", map[string]any{
		"unlimited_budget": false, "budgets": []map[string]any{{"period": "total", "limit_usd": 0.00021}},
	})), 201)
	b.publishUsage()
	d = b.run(map[string]any{"key_id": key})
	if d.Status != "partial" || d.StopReason != "budget" || d.CallsDone >= 2*rows {
		t.Fatalf("budget = %s %s, %d done", d.Status, d.StopReason, d.CallsDone)
	}
	total := 0
	for _, n := range b.up.sent() {
		total += n
	}
	if total != d.CallsDone {
		t.Errorf("sent %d, recorded %d", total, d.CallsDone)
	}
}

// limited refuses every other call the way a key's rate limit does.
type limited struct {
	benchmark.Gateway
	calls int
}

func (l *limited) RunAsKey(ctx context.Context, w http.ResponseWriter, r dataplane.JobRequest) (telemetry.Event, error) {
	if l.calls++; l.calls%2 == 1 {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return telemetry.Event{ErrorKind: "rate_limit_exceeded", LimitRejected: true, UsageSource: telemetry.UsageNone}, nil
	}
	return l.Gateway.RunAsKey(ctx, w, r)
}

// TestBenchmarkRateLimit: a rate-limited run waits and finishes, each call sent
// once; a limit that does not lift stops it as partial.
func TestBenchmarkRateLimit(t *testing.T) {
	b := newBenchFx(t)
	run := func(gw benchmark.Gateway, id string) detail {
		r := benchmark.New(benchmark.Config{Store: b.pgFx.st, Cipher: b.pgFx.cipher, Gateway: gw,
			Poll: 5 * time.Millisecond, MaxWait: time.Millisecond})
		r.Start(context.Background())
		defer r.Stop(context.Background())
		return b.wait(id)
	}
	d := run(&limited{Gateway: b.runner.g}, b.start(nil))
	if d.Status != "done" || d.CallsDone != 2*rows {
		t.Fatalf("rate limited run = %s %s, %d done", d.Status, d.StopReason, d.CallsDone)
	}
	for k, n := range b.up.sent() {
		if n != 1 {
			t.Errorf("%s sent %d times", k, n)
		}
	}

	b.up.reset()
	key := b.pgFx.must(b.pgFx.do("POST", apiBase+"/keys", keyBody("slow", map[string]any{
		"rate_limits": map[string]any{"rpm": 2, "tpm": 0},
	})), 201)
	b.publishUsage()
	d = run(b.runner.g, b.start(map[string]any{"key_id": key}))
	if d.Status != "partial" || d.StopReason != "rate_limited" || d.CallsDone != 2 || len(b.up.sent()) != 2 {
		t.Fatalf("limit that stays = %s %s, %d done, sent %v", d.Status, d.StopReason, d.CallsDone, b.up.sent())
	}
}

// TestBenchmarkRestart is the "done when": a restart never bills a row twice.
func TestBenchmarkRestart(t *testing.T) {
	b := newBenchFx(t)
	b.up.delay = 20 * time.Millisecond
	ctx := t.Context()

	// A process that stops cleanly hands the run back and the next one goes on.
	id := b.start(nil)
	stop := b.worker()
	for len(b.up.sent()) < 3 {
		time.Sleep(time.Millisecond)
	}
	stop()
	if s := b.get(id).Status; s != "queued" {
		t.Fatalf("after a stop the run is %s", s)
	}
	stop = b.worker()
	d := b.wait(id)
	stop()
	if d.Status != "done" || d.CallsDone != 2*rows {
		t.Fatalf("resumed = %s %s, %d done", d.Status, d.StopReason, d.CallsDone)
	}
	sent := b.up.sent()
	for k, n := range sent {
		if n != 1 {
			t.Errorf("%s sent %d times", k, n)
		}
	}

	// A process that dies leaves a call in flight: it is not sent again.
	b.up.reset()
	id = b.start(nil)
	past := time.Now().Add(-time.Hour)
	if ok, err := b.pgFx.st.ClaimBenchmark(ctx, id, past, past.Add(time.Minute)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := b.pgFx.st.StartBenchmarkResult(ctx, id, 0, 0, 5000); !ok || err != nil {
		t.Fatal(ok, err)
	}
	stop = b.worker()
	d = b.wait(id)
	stop()
	if d.Status != "partial" || d.StopReason != "interrupted" || d.CallsDone != 2*rows-1 ||
		d.Report.Models[0].Interrupted != 1 || d.Report.UnconfirmedUSD != 0.000005 {
		t.Fatalf("after a crash = %s %s, %d done, %+v", d.Status, d.StopReason, d.CallsDone, d.Report.Models)
	}
	if sent = b.up.sent(); sent["a q0"] != 0 || len(sent) != 2*rows-1 {
		t.Errorf("sent = %v", sent)
	}
}

func TestBenchmarkRefusals(t *testing.T) {
	b := newBenchFx(t)
	noB := b.pgFx.must(b.pgFx.do("POST", apiBase+"/keys", keyBody("only-a", map[string]any{"allowed_models": []string{"pg/a"}})), 201)
	withCfg := b.pgFx.must(b.pgFx.do("POST", apiBase+"/keys", keyBody("cfg", map[string]any{"config_id": b.cfgID})), 201)
	b.publishUsage()
	for _, tc := range []struct {
		name, code string
		in         map[string]any
	}{
		{"unpriced model", "model_unpriced", map[string]any{"models": []string{"pg/a", "pg/free"}}},
		{"unpriced judge", "model_unpriced", map[string]any{"scorer": "judge", "judge_model": "pg/free"}},
		{"not a model", "unknown_model", map[string]any{"models": []string{"pg/a", "fast"}}},
		{"model not allowed", "model_not_allowed", map[string]any{"key_id": noB}},
		{"key with a config", "key_has_config", map[string]any{"key_id": withCfg}},
		{"one model", "invalid_request", map[string]any{"models": []string{"pg/a"}}},
		{"five models", "invalid_request", map[string]any{"models": []string{"a/1", "a/2", "a/3", "a/4", "a/5"}}},
		{"no cap", "invalid_request", map[string]any{"cost_cap_usd": 0}},
	} {
		r := b.pgFx.do("POST", apiBase+"/benchmarks", b.input(tc.in))
		if r.Code != 400 || errorCode(r) != tc.code {
			t.Errorf("%s: %d %s", tc.name, r.Code, r.Body)
		}
	}
	if runs, _ := b.pgFx.st.ListBenchmarks(t.Context(), b.pgFx.orgID); len(runs) != 0 {
		t.Errorf("a refused benchmark was stored: %d", len(runs))
	}
	b.pgFx.must(b.pgFx.do("PUT", apiBase+"/teams/"+b.team+"/policy", map[string]any{"zero_retention": true}), 200)
	b.publishUsage()
	if r := b.pgFx.do("POST", apiBase+"/benchmarks", b.input(nil)); r.Code != 403 || errorCode(r) != "zero_retention" {
		t.Errorf("zero retention = %d %s", r.Code, r.Body)
	}
}

func errorCode(r resp) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &e)
	return e.Error.Code
}

// dumpExcept is every row of every table a benchmark has no business writing.
func dumpExcept(t *testing.T, path string, skip ...string) map[string]string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	query := func(q string) (out []string) {
		rows, err := db.QueryContext(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(vals...))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return out
	}
	dump := map[string]string{}
	for _, table := range query("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'") {
		if !slices.Contains(skip, table) {
			dump[table] = strings.Join(query("SELECT * FROM "+table), "\n")
		}
	}
	return dump
}

// TestBenchmarkChangesNothing is the "done when": no benchmark route, and no
// run, changes a model, key, config, alias, policy or anything else.
func TestBenchmarkChangesNothing(t *testing.T) {
	b := newBenchFx(t)
	b.pgFx.must(b.pgFx.do("POST", apiBase+"/aliases", map[string]any{"name": "fast", "config_id": b.cfgID}), 201)
	b.publishUsage()
	// Benchmarks and their results are what they write; the audit log records them.
	skip := []string{"benchmarks", "benchmark_results", "audit_events"}
	before := dumpExcept(t, b.pgFx.dbPath, skip...)
	for _, table := range []string{"providers", "models", "virtual_keys", "configs", "aliases", "policies", "budgets"} {
		if _, ok := before[table]; !ok {
			t.Fatalf("no table %q in %v", table, before)
		}
	}

	id := b.start(map[string]any{"scorer": "judge", "judge_model": "pg/b"})
	stop := b.worker()
	b.wait(id)
	stop()
	queued := b.start(nil)
	b.pgFx.must(b.pgFx.do("POST", apiBase+"/benchmarks/estimate", b.input(nil)), 200)
	b.pgFx.must(b.pgFx.do("GET", apiBase+"/benchmarks", nil), 200)
	b.pgFx.must(b.pgFx.do("GET", apiBase+"/benchmarks/"+id+"/export", nil), 200)
	b.pgFx.must(b.pgFx.do("POST", apiBase+"/benchmarks/"+queued+"/cancel", nil), 204)
	b.pgFx.must(b.pgFx.do("POST", apiBase+"/benchmarks/"+queued+"/cancel", nil), 409)
	if d := b.get(queued); d.Status != "canceled" {
		t.Errorf("cancelled run = %s", d.Status)
	}
	b.pgFx.must(b.pgFx.do("DELETE", apiBase+"/benchmarks/"+id, nil), 204)
	b.pgFx.must(b.pgFx.do("GET", apiBase+"/benchmarks/"+id, nil), 404)

	after := dumpExcept(t, b.pgFx.dbPath, skip...)
	for table, want := range before {
		if after[table] != want {
			t.Errorf("table %s changed:\n%s\n---\n%s", table, want, after[table])
		}
	}

	// Deleting the dataset deletes its benchmarks.
	b.pgFx.must(b.pgFx.do("DELETE", apiBase+"/datasets/"+b.dataset, nil), 204)
	if runs, err := b.pgFx.st.ListBenchmarks(t.Context(), b.pgFx.orgID); err != nil || len(runs) != 0 {
		t.Errorf("runs left = %d, %v", len(runs), err)
	}
}

// A run of a smart config takes its models from the targets, asks for one label
// a row as the key, and reports the three ways of choosing.
func TestBenchmarkOfASmartConfig(t *testing.T) {
	b := newBenchFx(t)
	decider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"up","answers":[{"type":"choice","name":"difficulty","choice":"simple","confidence":0.9},{"type":"choice","name":"kind","choice":"chat","confidence":0.9}],"usage":{"input_tokens":100,"output_tokens":10}}`)
	}))
	t.Cleanup(decider.Close)
	prov := b.pgFx.must(b.pgFx.do("POST", apiBase+"/providers", map[string]any{"slug": "dec", "type": "openai", "base_url": decider.URL + "/v1"}), 201)
	b.pgFx.must(b.pgFx.do("POST", apiBase+"/providers/"+prov+"/credentials", map[string]any{"secret": "sk-test-decider"}), 201)
	b.pgFx.must(b.pgFx.do("POST", apiBase+"/models", map[string]any{"provider_id": prov, "name": "m",
		"pricing_override": map[string]any{"input_per_mtok": 2, "output_per_mtok": 0}}), 201)
	answers := []map[string]string{{"value": "simple", "description": "d"}, {"value": "hard", "description": "d"}}
	kinds := []map[string]string{{"value": "chat", "description": "d"}, {"value": "code", "description": "d"}}
	cfg := b.pgFx.must(b.pgFx.do("POST", apiBase+"/configs", map[string]any{"name": "smart", "body": map[string]any{
		"strategy": map[string]any{"mode": "smart", "smart": map[string]any{
			"decision": map[string]any{"model": "dec/m", "receivers": []string{"dec"}},
			"share":    0, "default": "big",
			"answers": map[string]any{"difficulty": answers, "kinds": kinds},
			"table":   map[string]any{"chat": map[string]string{"simple": "small"}}}},
		"targets": []any{map[string]any{"name": "small", "model": "pg/a", "max_input_tokens": 1000},
			map[string]any{"name": "big", "model": "pg/b"}},
	}}), 201)
	b.publishUsage()

	d := b.run(map[string]any{"smart_config_id": cfg, "models": []string{}})
	got := d
	if d.Status != "done" || len(d.Report.Models) != 2 {
		t.Fatalf("run = %+v", d)
	}
	smart := got.Report.Smart
	if smart == nil || smart.ComparedRows != rows || smart.Lines[0].Quality == nil || *smart.Lines[0].Quality != 1 || *smart.Lines[1].Quality != 0 {
		t.Fatalf("smart = %+v", smart)
	}
	// Each row: pg/a's 10+2x5 tokens at 1 and 2 USD, and a label of 100 at 2.
	if want := float64(rows*(20_000+200_000)) / 1e9; smart.Lines[0].CostUSD != want {
		t.Errorf("smart cost %v, want %v", smart.Lines[0].CostUSD, want)
	}
	labels := 0
	for _, ev := range b.usage.all {
		if ev.Surface == "decisions" {
			labels++
		}
	}
	if labels != rows {
		t.Errorf("%d label calls", labels)
	}
	// A run of chosen models is as before: no decision call, no smart report.
	plain := b.run(map[string]any{})
	after := 0
	for _, ev := range b.usage.all {
		if ev.Surface == "decisions" {
			after++
		}
	}
	if plain.Status != "done" || plain.Report.Smart != nil || after != labels {
		t.Errorf("plain run = %s, %d decision calls", plain.Status, after-labels)
	}
	// A config of another mode is not one to test.
	b.pgFx.must(b.pgFx.do("POST", apiBase+"/benchmarks", b.input(map[string]any{"smart_config_id": b.cfgID})), 400)
}
