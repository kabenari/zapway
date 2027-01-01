package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/benchmark"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/pkg/provider"
)

// TestDefaultSkills is the "done when" of WI-71.
func TestDefaultSkills(t *testing.T) {
	var mu sync.Mutex
	var explained []string // what the explaining model was given
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		system, last, turns := "", "", 0
		for _, m := range req.Messages {
			switch m.Role {
			case "system":
				system = m.Content
			case "user":
				last = m.Content
			case "assistant":
				turns++
			}
		}
		tool := func(name string) {
			reply(w, `{"role":"assistant","content":"","tool_calls":[{"id":"a","type":"function","function":{"name":"`+name+`","arguments":"{}"}}]}`)
		}
		switch {
		case strings.Contains(system, "facts of a benchmark"):
			mu.Lock()
			explained = append(explained, last)
			mu.Unlock()
			reply(w, `{"role":"assistant","content":"EXPLAINED"}`)
		case strings.Contains(system, "Review what was spent") && turns == 0:
			tool("usage_summary")
		case strings.Contains(system, "Summarise recent errors") && turns == 0:
			tool("recent_errors")
		case system == "":
			reply(w, `{"role":"assistant","content":"yes"}`)
		case turns > 0:
			reply(w, `{"role":"assistant","content":"SUMMARY"}`)
		default: // the judge
			reply(w, `{"role":"assistant","content":"4"}`)
		}
	}))
	t.Cleanup(up.Close)

	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	must(t, err)
	t.Cleanup(func() { _ = st.Close() })
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	must(t, err)
	cipher, err := secrets.NewCipher(mk)
	must(t, err)
	hasher := auth.NewHasher(auth.HasherOptions{Iterations: 1_000})
	_, err = admin.Bootstrap(ctx, st, hasher, admin.BootstrapOptions{Email: "a@example.com", Password: secrets.NewSecret(testAdminPassword)})
	must(t, err)
	mgr := snapshot.NewManager(st, cipher, snapshot.Options{})
	must(t, mgr.Start(ctx))
	t.Cleanup(mgr.Stop)
	log := slog.New(slog.NewJSONHandler(&safeBuffer{}, nil))
	cfg := testConfig("127.0.0.1:0", "127.0.0.1:0")
	g := newGateway(cfg, log, dataplane.Deps{Snapshots: mgr.Holder(), Providers: provider.Default()},
		admin.Deps{Store: st, Cipher: cipher, Providers: provider.Default(), Hasher: hasher})
	must(t, g.start())
	t.Cleanup(func() { _ = g.shutdown(context.Background()) })

	var session string
	api := func(method, path, body string, want int) map[string]any {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, "http://"+g.adminAddr()+"/api/v1"+path, strings.NewReader(body))
		must(t, err)
		r.Header.Set("Content-Type", "application/json")
		if session != "" {
			r.Header.Set("Authorization", "Bearer "+session)
		}
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, resp.StatusCode, b, want)
		}
		out := map[string]any{}
		_ = json.Unmarshal(b, &out)
		return out
	}
	session = api("POST", "/auth/login", `{"email":"a@example.com","password":"`+testAdminPassword+`"}`, 200)["token"].(string)

	prov := api("POST", "/providers", `{"slug":"llm","type":"openai-compatible","base_url":"`+up.URL+`/v1"}`, 201)["id"].(string)
	for _, name := range []string{"one", "two"} {
		api("POST", "/models", `{"provider_id":"`+prov+`","name":"`+name+`","enabled":true,"pricing_override":{"input_per_mtok":1,"output_per_mtok":1}}`, 201)
	}
	key := api("POST", "/keys", `{"name":"runner","allowed_models":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true,"expires_at":null}`, 201)["id"].(string)
	team := api("POST", "/teams", `{"slug":"ops"}`, 201)["id"].(string)
	rows := strings.Repeat(`{"prompt":"SENTINEL-PROMPT","expected":"yes"},`, 6)
	dataset := api("POST", "/datasets", `{"team_id":"`+team+`","name":"tickets","format":"rows","rows":[`+strings.TrimSuffix(rows, ",")+`]}`, 201)["id"].(string)

	// Nothing is in the library, so nothing runs, until a default is added.
	if n := len(api("GET", "/skills", "", 200)["data"].([]any)); n != 0 {
		t.Fatalf("%d skills before any was added", n)
	}
	ids := map[string]string{}
	for _, d := range api("GET", "/default-skills", "", 200)["data"].([]any) {
		name := d.(map[string]any)["name"].(string)
		ids[name] = api("POST", "/default-skills/"+name, "", 201)["id"].(string)
	}
	if len(ids) != 3 {
		t.Fatalf("default skills = %v", ids)
	}
	api("POST", "/default-skills/error-summary", "", 409)
	api("POST", "/default-skills/nothing", "", 404)

	g.skills.Start(ctx)
	t.Cleanup(func() { g.skills.Stop(context.Background()) })
	bench := benchmark.New(benchmark.Config{Store: st, Cipher: cipher, Gateway: g.dp, Logger: log})
	bench.Start(ctx)
	t.Cleanup(func() { bench.Stop(context.Background()) })

	run := func(skill, input, extra string) map[string]any {
		t.Helper()
		in, _ := json.Marshal(input)
		id := api("POST", "/skill-runs", `{"skill_id":"`+ids[skill]+`","version":1,"key_id":"`+key+`","model":"llm/one","input":`+string(in)+extra+`}`, 202)["id"].(string)
		for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			d := api("GET", "/skill-runs/"+id, "", 200)
			if s := d["run"].(map[string]any)["status"]; s != "queued" && s != "running" {
				if s != "done" {
					t.Fatalf("%s ended %v %v", skill, s, d["run"].(map[string]any)["stop_reason"])
				}
				return d
			}
		}
		t.Fatalf("%s did not end", skill)
		return nil
	}

	// The comparison's cost is known before anything runs.
	settings := `"dataset_id":"` + dataset + `","models":["llm/one","llm/two"],"scorer":"judge","judge_model":"llm/one","cost_cap_usd":0.3`
	est := api("POST", "/benchmarks/estimate", `{`+settings+`,"key_id":"`+key+`"}`, 200)
	if est["likely_usd"].(float64) <= 0 || est["rows"].(float64) != 6 {
		t.Errorf("estimate = %v", est)
	}
	// A comparison that would not fit the run's limit is not started.
	in, _ := json.Marshal(`{` + settings + `}`)
	got := api("POST", "/skill-runs", `{"skill_id":"`+ids["model-comparison"]+`","version":1,"key_id":"`+key+
		`","model":"llm/one","input":`+string(in)+`,"max_cost_usd":0.3}`, 400)["error"].(map[string]any)["code"]
	if got != "comparison_cap" {
		t.Errorf("code = %v, want comparison_cap", got)
	}
	if n := len(api("GET", "/benchmarks", "", 200)["data"].([]any)); n != 0 {
		t.Fatalf("%d benchmarks before the run", n)
	}

	d := run("model-comparison", `{`+settings+`}`, `,"max_cost_usd":0.5`)
	out := d["output"].(string)
	for _, want := range []string{`dataset "tickets" version 1, 6 rows, 6 compared`, "judge model llm/one", "Verdict: no clear winner",
		"Estimated before running: $", "No model was changed.", "EXPLAINED"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "scored higher") || strings.Contains(out, "SENTINEL-PROMPT") {
		t.Errorf("output claims a winner or repeats a sample:\n%s", out)
	}
	mu.Lock()
	if len(explained) != 1 || !strings.Contains(explained[0], "no clear winner") || strings.Contains(explained[0], "SENTINEL-PROMPT") {
		t.Errorf("the model was given %q", explained)
	}
	mu.Unlock()
	if n := len(api("GET", "/benchmarks", "", 200)["data"].([]any)); n != 1 {
		t.Errorf("%d benchmarks, want 1", n)
	}
	// The run's cost includes the benchmark's.
	if c := d["run"].(map[string]any)["cost_usd"].(float64); c < 12*15e-6 {
		t.Errorf("cost = %v", c)
	}

	for skill, tool := range map[string]string{"weekly-cost-review": "usage_summary", "error-summary": "recent_errors"} {
		d := run(skill, "the last week", "")
		used, _ := json.Marshal(d["steps"])
		if d["output"] != "SUMMARY" || !strings.Contains(string(used), `"name":"`+tool+`"`) {
			t.Errorf("%s: output %v, steps %s", skill, d["output"], used)
		}
	}
}
