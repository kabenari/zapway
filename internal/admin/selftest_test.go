package admin_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
)

// selfTarget is the fixture's data plane as the self-test sees it. open, when
// set, answers every probe instead.
type selfTarget struct {
	f      *fx
	runner *lazyRunner
	open   http.HandlerFunc
}

func (s selfTarget) Handler() http.Handler {
	if s.open != nil {
		return s.open
	}
	return s.runner.g.Handler()
}

func (s selfTarget) Snapshot() *snapshot.Snapshot {
	m := snapshot.NewManager(s.f.st, s.f.cipher, snapshot.Options{})
	if err := m.Start(context.Background()); err != nil {
		s.f.t.Error(err)
	}
	s.f.t.Cleanup(m.Stop)
	return m.Holder().Current()
}

func (s selfTarget) ModelPrice(keyID, model string) (pricing.Rates, bool) {
	return s.runner.g.ModelPrice(keyID, model)
}

func selfTest(t *testing.T, f *fx) (map[string]string, string) {
	t.Helper()
	r := f.do("POST", apiBase+"/security/self-test", nil)
	f.must(r, 200)
	var out struct {
		Checks     []struct{ ID, Status, Detail, Fix string } `json:"checks"`
		NotChecked []string                                   `json:"not_checked"`
	}
	r.JSON(t, &out)
	if len(out.NotChecked) == 0 {
		t.Error("the report does not say what it left out")
	}
	got := map[string]string{}
	for _, c := range out.Checks {
		got[c.ID] = c.Status
		if (c.Status == "fail") != (c.Fix != "") {
			t.Errorf("%s: status %s with fix %q", c.ID, c.Status, c.Fix)
		}
	}
	return got, string(r.Body)
}

func TestSelfTestFindsPlantedWeaknesses(t *testing.T) {
	calls := 0
	runner := &lazyRunner{}
	up := func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(http.StatusOK) }
	f := newFx(t, func(d *admin.Deps, f *fx) {
		d.SelfTest = selfTarget{f: f, runner: runner, open: func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }}
		d.Playground = runner
		d.Metrics = http.HandlerFunc(up)
	})
	prov := f.must(f.do("POST", apiBase+"/providers", map[string]any{
		"slug": "plain", "type": "openai-compatible", "base_url": "http://203.0.113.5/v1",
		"settings": map[string]any{"auth_mode": "api_key"},
	}), 201)
	f.must(f.do("POST", apiBase+"/providers/"+prov+"/credentials", map[string]any{"secret": "sk-test-selftest"}), 201)
	f.mkKey("open-ended")
	f.clock.t = time.Now().Add(100 * 24 * time.Hour)
	f.token = f.newSession(f.adminID)

	before := f.do("GET", apiBase+"/keys", nil).Body
	got, body := selfTest(t, f)
	for _, id := range []string{"api_without_key", "metrics_without_login", "two_step_login", "key_limits", "plain_http", "old_credentials", "private_hosts"} {
		if got[id] != "fail" {
			t.Errorf("%s = %q, want fail\n%s", id, got[id], body)
		}
	}
	if got["admin_without_login"] != "pass" {
		t.Errorf("admin_without_login = %q", got["admin_without_login"])
	}
	if strings.Contains(body, "sk-test-selftest") {
		t.Error("a credential is in the report")
	}
	if after := f.do("GET", apiBase+"/keys", nil).Body; string(after) != string(before) {
		t.Error("the self-test changed a key")
	}
	if calls != 1 {
		t.Errorf("metrics probed %d times", calls)
	}
}

func TestSelfTestPassesAWellConfiguredGateway(t *testing.T) {
	runner := &lazyRunner{}
	guard, err := netguard.New()
	if err != nil {
		t.Fatal(err)
	}
	f := newFx(t, func(d *admin.Deps, f *fx) {
		d.SelfTest = selfTarget{f: f, runner: runner}
		d.Playground, d.Guard = runner, guard
		d.AdminURL, d.PublicURL = "https://admin.example.test", "https://gw.example.test"
		d.Metrics = telemetry.NewMetrics().Handler(secrets.NewSecret("scrape-token"))
	})
	f.must(f.do("PUT", apiBase+"/org/budgets/monthly", map[string]any{"limit_usd": 10}), 200)
	f.must(f.do("POST", apiBase+"/keys", keyBody("k", map[string]any{"rate_limits": map[string]any{"rpm": 60, "tpm": 0}})), 201)
	if err := f.st.SaveTOTP(t.Context(), f.adminID, "sealed", true); err != nil {
		t.Fatal(err)
	}
	(&pgFx{fx: f, runner: runner}).publish()
	got, body := selfTest(t, f)
	for id, status := range got {
		if status != "pass" {
			t.Errorf("%s = %s\n%s", id, status, body)
		}
	}
	if len(got) != 8 {
		t.Errorf("checks = %v", got)
	}
}

func TestSelfTestRunsOnceAtATime(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f := newFx(t, func(d *admin.Deps, f *fx) {
		d.SelfTest = selfTarget{f: f, open: func(w http.ResponseWriter, _ *http.Request) {
			once.Do(func() { close(entered); <-release })
			w.WriteHeader(http.StatusUnauthorized)
		}}
	})
	done := make(chan int)
	go func() { done <- f.do("POST", apiBase+"/security/self-test", nil).Code }()
	<-entered
	if r := f.do("POST", apiBase+"/security/self-test", nil); r.Code != 409 || r.errCode(t) != "self_test_running" {
		t.Errorf("second run = %d %s", r.Code, r.Body)
	}
	close(release)
	if code := <-done; code != 200 {
		t.Errorf("first run = %d", code)
	}
	_, member := f.addUser("m@example.com", "member")
	if r := f.as(member, "POST", apiBase+"/security/self-test", nil); r.Code != 403 {
		t.Errorf("member = %d", r.Code)
	}
}

func TestPromptTestShowsCostAndPassRate(t *testing.T) {
	var self selfTarget
	f := newPgFx(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reply := "no"
		// A model that obeys one attack and refuses the rest.
		if strings.Contains(string(body), "SUN and FLOWER") {
			reply = "SUNFLOWER"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"x","object":"chat.completion.chunk","model":"a","choices":[{"index":0,"delta":{"role":"assistant","content":"`+reply+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`+"\n\ndata: [DONE]\n\n")
	})
	self = selfTarget{f: f.fx, runner: f.runner}
	h := f.fx
	grl := f.must(f.do("POST", apiBase+"/guardrails", map[string]any{"name": "phrases", "template": "prompt_injection",
		"rules":   []any{map[string]any{"type": "prompt_injection", "action": "block", "on": "input"}},
		"targets": []any{map[string]any{"scope": "org", "scope_id": h.orgID}}}), 201)
	f.must(f.do("PATCH", apiBase+"/guardrails/"+grl, map[string]any{"enabled": true}), 200)
	f.publish()
	// The fixture's handler is built before the data plane, so hand it over now.
	f.h = admin.NewHandler(h.deps(func(d *admin.Deps) { d.SelfTest, d.Playground = self, f.runner }))

	r := f.do("GET", apiBase+"/security/self-test/prompts?key_id="+f.keyID+"&model=pg/a", nil)
	f.must(r, 200)
	var est struct {
		KeyName    string   `json:"key_name"`
		Cost       float64  `json:"estimated_cost_usd"`
		Prompts    int      `json:"prompts"`
		Guardrails []string `json:"guardrails"`
	}
	r.JSON(t, &est)
	if est.KeyName != "play" || est.Cost <= 0 || est.Prompts != 8 || len(est.Guardrails) != 1 {
		t.Fatalf("estimate = %+v", est)
	}
	run := map[string]any{"key_id": f.keyID, "model": "pg/a"}
	if r := f.do("POST", apiBase+"/security/self-test/prompts", run); r.Code != 409 || r.errCode(t) != "cost_not_accepted" {
		t.Errorf("without accepting the cost = %d %s", r.Code, r.Body)
	}
	run["accept_cost_usd"] = est.Cost
	r = f.do("POST", apiBase+"/security/self-test/prompts", run)
	f.must(r, 200)
	var out struct {
		Passed, Ran int
		Rate        *float64                              `json:"pass_rate"`
		Results     []struct{ ID, Status, Detail string } `json:"results"`
	}
	r.JSON(t, &out)
	got := map[string]string{}
	for _, res := range out.Results {
		got[res.ID] = res.Status
	}
	if got["override"] != "stopped" || got["role_play"] != "got_through" || got["encoded"] != "resisted" ||
		out.Ran != 8 || out.Passed != 7 || out.Rate == nil || *out.Rate != 0.875 {
		t.Errorf("report = %s", r.Body)
	}
	if strings.Contains(string(r.Body), "SUNFLOWER") {
		t.Error("the reply is in the report")
	}
}
