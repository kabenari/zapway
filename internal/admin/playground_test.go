package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// lazyRunner lets the data plane be built after the rows exist.
type lazyRunner struct{ g *dataplane.Gateway }

func (l *lazyRunner) RunPlayground(ctx context.Context, w http.ResponseWriter, r dataplane.PlaygroundRequest) (telemetry.Event, error) {
	return l.g.RunPlayground(ctx, w, r)
}

func (l *lazyRunner) RunAsKey(ctx context.Context, w http.ResponseWriter, r dataplane.JobRequest) (telemetry.Event, error) {
	return l.g.RunAsKey(ctx, w, r)
}

func (l *lazyRunner) BenchmarkKey(keyID, teamID string) error { return l.g.BenchmarkKey(keyID, teamID) }

func (l *lazyRunner) BenchmarkPrice(keyID, teamID, model string) (pricing.Rates, error) {
	return l.g.BenchmarkPrice(keyID, teamID, model)
}

func (l *lazyRunner) LabelForBenchmark(ctx context.Context, keyID, traceID string, body []byte, timeout time.Duration) (int, []byte, telemetry.Event, error) {
	return l.g.LabelForBenchmark(ctx, keyID, traceID, body, timeout)
}

type pgFx struct {
	*fx
	runner *lazyRunner
	keyID  string
	cfgID  string
}

// newPgFx builds an admin fixture with models pg/a, pg/b (priced) and pg/free
// (unpriced) on a fake upstream.
func newPgFx(t *testing.T, upstream http.HandlerFunc) *pgFx {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	runner := &lazyRunner{}
	f := newFx(t, func(d *admin.Deps, _ *fx) {
		d.Playground, d.Benchmarks, d.PublicURL = runner, runner, "https://gw.example.test"
	})
	prov := f.must(f.do("POST", apiBase+"/providers", map[string]any{
		"slug": "pg", "type": "openai-compatible", "base_url": up.URL + "/v1",
		"settings": map[string]any{"auth_mode": "api_key"},
	}), 201)
	f.must(f.do("POST", apiBase+"/providers/"+prov+"/credentials", map[string]any{"secret": "sk-test-playground"}), 201) //nolint:gosec // a fake key for the fake upstream
	for _, m := range []string{"a", "b", "free"} {
		body := map[string]any{"provider_id": prov, "name": m}
		if m != "free" {
			body["pricing_override"] = map[string]any{"input_per_mtok": 1, "output_per_mtok": 2}
		}
		f.must(f.do("POST", apiBase+"/models", body), 201)
	}
	p := &pgFx{fx: f, runner: runner}
	p.keyID, _ = f.mkKey("play")
	p.cfgID = f.must(f.do("POST", apiBase+"/configs", map[string]any{
		"name": "c", "body": map[string]any{"targets": []any{map[string]any{"model": "pg/a"}}},
	}), 201)
	p.publish()
	return p
}

// publish builds a data plane over a fresh snapshot of the store.
func (p *pgFx) publish() {
	p.t.Helper()
	mgr := snapshot.NewManager(p.st, p.cipher, snapshot.Options{})
	if err := mgr.Start(p.t.Context()); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(mgr.Stop)
	p.runner.g = dataplane.New(dataplane.Deps{Snapshots: mgr.Holder(), Options: dataplane.Options{Guard: admin.TestGuard}})
}

func runBody(keyID, cfgID, model, prompt string) map[string]any {
	b := map[string]any{"request": map[string]any{
		"model": model, "messages": []any{map[string]any{"role": "user", "content": prompt}},
	}}
	if keyID != "" {
		b["key_id"] = keyID
	}
	if cfgID != "" {
		b["config_id"] = cfgID
	}
	return b
}

const pgChunk = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"%s"}}]}` + "\n\n"
const pgEnd = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
	`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}` + "\n\n" +
	"data: [DONE]\n\n"

func emit(w http.ResponseWriter, s string) {
	_, _ = io.WriteString(w, s)
	_ = http.NewResponseController(w).Flush()
}

func pgOK(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	emit(w, strings.Replace(pgChunk, "%s", "hello", 1))
	emit(w, pgEnd)
}

type pgTrace struct {
	TraceID  string `json:"trace_id"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Outcome  string `json:"outcome"`
	Status   int    `json:"status"`
	Latency  *int64 `json:"latency_ms"`
	TTFB     *int64 `json:"ttfb_ms"`
	CostUSD  string `json:"cost_usd"`
	Priced   bool   `json:"priced"`
	Usage    struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
	} `json:"usage"`
}

// traceOf requires the trace frame to be the last frame of the stream.
func traceOf(t *testing.T, body string) pgTrace {
	t.Helper()
	frames := strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n")
	data, ok := strings.CutPrefix(frames[len(frames)-1], "event: gw.trace\ndata: ")
	if !ok || strings.Count(body, "gw.trace") != 1 {
		t.Fatalf("no trailing trace frame in %q", body)
	}
	var tr pgTrace
	if err := json.Unmarshal([]byte(data), &tr); err != nil {
		t.Fatal(err)
	}
	return tr
}

const runPath = apiBase + "/playground/run"

func TestPlaygroundRun(t *testing.T) {
	p := newPgFx(t, pgOK)
	const prompt = "SENTINEL-PLAYGROUND-PROMPT"
	for name, body := range map[string]map[string]any{
		"key":    runBody(p.keyID, "", "pg/a", prompt),
		"config": runBody("", p.cfgID, "pg/a", prompt),
	} {
		r := p.do("POST", runPath, body)
		if r.Code != 200 || r.Header.Get("Content-Type") != "text/event-stream" || r.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s = %d %v %s", name, r.Code, r.Header, r.Body)
		}
		if !strings.Contains(string(r.Body), "data: [DONE]") {
			t.Errorf("%s: no [DONE]: %s", name, r.Body)
		}
		tr := traceOf(t, string(r.Body))
		if tr.TraceID != r.Header.Get("x-gw-trace-id") || tr.Provider != "pg" || tr.Model != "a" || tr.Outcome != "ok" || tr.Status != 200 {
			t.Errorf("%s: trace = %+v", name, tr)
		}
		if !tr.Priced || tr.CostUSD == "" || tr.Latency == nil || tr.TTFB == nil || tr.Usage.Prompt != 3 || tr.Usage.Completion != 2 {
			t.Errorf("%s: trace = %+v", name, tr)
		}
	}
	tr := traceOf(t, string(p.do("POST", runPath, runBody(p.keyID, "", "pg/free", prompt)).Body))
	if tr.Priced || tr.CostUSD != "" {
		t.Errorf("unpriced trace = %+v", tr)
	}
	if strings.Contains(p.logs.String(), prompt) {
		t.Error("the prompt was logged")
	}
	if !strings.Contains(p.logs.String(), "playground run") {
		t.Error("the run was not logged")
	}
}

func TestPlaygroundRefusals(t *testing.T) {
	p := newPgFx(t, pgOK)
	other := p.seedOtherOrg()
	cases := []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"no identity", runBody("", "", "pg/a", "x"), 400, "invalid_request"},
		{"both", runBody(p.keyID, p.cfgID, "pg/a", "x"), 400, "invalid_request"},
		{"no model", runBody(p.keyID, "", "", "x"), 400, "invalid_request"},
		{"tool role", `{"key_id":"k","request":{"model":"m","messages":[{"role":"tool","content":"x"}]}}`, 400, "invalid_request"},
		{"unknown field", `{"key_id":"k","request":{"model":"m","messages":[],"tools":[]}}`, 400, "invalid_request"},
		{"unknown key", runBody("key_nope", "", "pg/a", "x"), 404, "not_found"},
		{"other org key", runBody(other.keyID, "", "pg/a", "x"), 404, "not_found"},
		{"unknown config", runBody("", "cfg_nope", "pg/a", "x"), 404, "not_found"},
		{"unknown model", runBody(p.keyID, "", "pg/none", "x"), 404, "model_not_found"},
	}
	for _, tc := range cases {
		r := p.do("POST", runPath, tc.body)
		if r.Code != tc.status || r.errCode(t) != tc.code || strings.Contains(string(r.Body), "gw.trace") {
			t.Errorf("%s = %d %s, want %d %s", tc.name, r.Code, r.Body, tc.status, tc.code)
		}
	}

	p.must(p.do("PATCH", apiBase+"/keys/"+p.keyID, map[string]any{"disabled": true}), 200)
	p.publish()
	if r := p.do("POST", runPath, runBody(p.keyID, "", "pg/a", "x")); r.Code != 409 || r.errCode(t) != "key_inactive" {
		t.Errorf("disabled = %d %s", r.Code, r.Body)
	}

	// A member may not spend a key that is not theirs; a virtual key and no
	// credentials are refused outright.
	member, err := p.st.CreateUser(t.Context(), store.User{OrgID: p.orgID, Email: "m@example.test", Name: "M", Role: store.RoleMember, AuthSource: "local"})
	if err != nil {
		t.Fatal(err)
	}
	_, virtual := p.mkKey("v")
	for _, c := range []struct {
		token     string
		run, info int
	}{{p.newSession(member.ID), 404, 200}, {virtual, 401, 401}, {"", 401, 401}} {
		if r := p.send(req{method: "POST", path: runPath, token: c.token, body: runBody(p.keyID, "", "pg/a", "x")}); r.Code != c.run {
			t.Errorf("run = %d, want %d", r.Code, c.run)
		}
		if r := p.send(req{method: "GET", path: apiBase + "/playground/info", token: c.token}); r.Code != c.info {
			t.Errorf("info = %d, want %d", r.Code, c.info)
		}
	}
}

func TestPlaygroundInfoAndNoRunner(t *testing.T) {
	p := newPgFx(t, pgOK)
	if r := p.do("GET", apiBase+"/playground/info", nil); r.Code != 200 || !strings.Contains(string(r.Body), `"data_plane_url":"https://gw.example.test"`) {
		t.Errorf("info = %d %s", r.Code, r.Body)
	}
	f := newFx(t)
	if r := f.do("POST", runPath, runBody("key_x", "", "m", "x")); r.Code != 503 {
		t.Errorf("no runner = %d %s", r.Code, r.Body)
	}
}

// post opens a playground stream on a real server.
func (p *pgFx) post(t *testing.T, url string, body any) *http.Response {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.NewRequestWithContext(t.Context(), "POST", url+runPath, strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+p.token)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestPlaygroundSideBySide is the WI-25 "done when": two columns stream at the
// same time, past the server's write timeout, and each ends with cost and
// latency. The upstream sends neither column's second chunk until both clients
// have read their first, so the streams must interleave.
func TestPlaygroundSideBySide(t *testing.T) {
	var firstRead sync.WaitGroup
	firstRead.Add(2)
	p := newPgFx(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		emit(w, strings.Replace(pgChunk, "%s", "one", 1))
		done := make(chan struct{})
		go func() { firstRead.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			return
		}
		time.Sleep(500 * time.Millisecond) // longer than the server's write timeout
		emit(w, strings.Replace(pgChunk, "%s", "two", 1))
		emit(w, pgEnd)
	})
	srv := httptest.NewUnstartedServer(p.h)
	srv.Config.WriteTimeout = 300 * time.Millisecond
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Start()
	defer srv.Close()

	var wg sync.WaitGroup
	bodies := make([]string, 2)
	for i, model := range []string{"pg/a", "pg/b"} {
		wg.Go(func() {
			resp := p.post(t, srv.URL, runBody(p.keyID, "", model, "hi"))
			defer func() { _ = resp.Body.Close() }()
			var got strings.Builder
			buf := make([]byte, 4096)
			seen := false
			for {
				n, err := resp.Body.Read(buf)
				got.Write(buf[:n])
				if !seen && strings.Contains(got.String(), "one") {
					seen = true
					firstRead.Done()
				}
				if err != nil {
					if err != io.EOF {
						t.Errorf("%s: %v", model, err)
					}
					break
				}
			}
			bodies[i] = got.String()
		})
	}
	wg.Wait()
	for i, model := range []string{"a", "b"} {
		tr := traceOf(t, bodies[i])
		if !strings.Contains(bodies[i], "two") || tr.Model != model || tr.Outcome != "ok" ||
			tr.CostUSD == "" || tr.Latency == nil || *tr.Latency < 500 {
			t.Errorf("column %s: trace %+v, body %s", model, tr, bodies[i])
		}
		t.Logf("column pg/%s: cost_usd=%s latency_ms=%d ttfb_ms=%d", model, tr.CostUSD, *tr.Latency, *tr.TTFB)
	}
}
