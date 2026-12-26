package admin_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

const applySecret = "sk-apply-secret-value-1"

const applyYAML = `
org:
  policy: {tracing: false}
  budgets: [{period: monthly, limit_usd: 1000}]
teams:
  - slug: platform
    name: Platform
    budgets: [{period: daily, limit_usd: 12.5}]
providers:
  - slug: oai
    type: openai
    settings: {}
    credentials:
      - {label: main, secret: ` + applySecret + `, weight: 2}
    models:
      - {name: gpt-4o-mini, capabilities: [chat]}
      - {name: gpt-4o}
configs:
  - name: fast
    body: {targets: [{model: oai/gpt-4o-mini}]}
model_deployments:
  - name: smart
    deployments: [{model: oai/gpt-4o}]
aliases:
  - {name: quick, config: fast}
service_accounts:
  - {team: platform, name: ci, budgets: [{period: total, limit_usd: 5}]}
shared_budgets:
  - {name: research, provider: oai, budgets: [{period: weekly, limit_usd: 3}]}
`

type applied struct {
	DryRun  bool `json:"dry_run"`
	Changes []struct{ Kind, Name, Action string }
}

func (f *fx) applyBundle(token, query, body string) (int, applied, string) {
	f.t.Helper()
	r := f.send(req{method: "POST", path: apiBase + "/apply" + query, body: body, token: token, contentType: "application/yaml"})
	var out applied
	if r.Code == 200 {
		if err := json.Unmarshal(r.Body, &out); err != nil {
			f.t.Fatal(err)
		}
	}
	return r.Code, out, string(r.Body)
}

func (f *fx) auditCount() int {
	f.t.Helper()
	ev, err := f.st.ListAuditEvents(f.t.Context(), store.AuditFilter{OrgID: f.orgID, Limit: 1000})
	if err != nil {
		f.t.Fatal(err)
	}
	return len(ev)
}

func TestApplyIdempotent(t *testing.T) {
	f := newFx(t)
	ctx := t.Context()
	before := f.auditCount()

	code, out, body := f.applyBundle(f.token, "?dry_run=true", applyYAML)
	if code != 200 || !out.DryRun || len(out.Changes) == 0 {
		t.Fatalf("dry run = %d %s", code, body)
	}
	if p, _ := f.st.ListProviders(ctx, f.orgID); len(p) != 0 || f.auditCount() != before {
		t.Fatal("a dry run wrote something")
	}

	code, first, body := f.applyBundle(f.token, "", applyYAML)
	if code != 200 || len(first.Changes) != len(out.Changes) {
		t.Fatalf("apply = %d %s", code, body)
	}
	events := f.auditCount()
	if events-before != len(first.Changes) {
		t.Errorf("audit events = %d, changes = %d", events-before, len(first.Changes))
	}

	code, second, body := f.applyBundle(f.token, "", applyYAML)
	if code != 200 || len(second.Changes) != 0 {
		t.Fatalf("second apply = %d %s", code, body)
	}
	if f.auditCount() != events {
		t.Error("an unchanged apply wrote audit events")
	}

	// One weight, one secret and one limit change; nothing else is touched.
	changed := strings.NewReplacer("weight: 2", "weight: 3", applySecret, "sk-rotated-value-2", "limit_usd: 12.5", "limit_usd: 20").Replace(applyYAML)
	code, third, body := f.applyBundle(f.token, "", changed)
	if code != 200 || len(third.Changes) != 2 || third.Changes[0].Kind != "team_budget" || third.Changes[1].Kind != "credential" {
		t.Fatalf("changed apply = %d %s", code, body)
	}

	// An empty bundle removes nothing.
	if code, out, body := f.applyBundle(f.token, "", "{}"); code != 200 || len(out.Changes) != 0 {
		t.Fatalf("empty apply = %d %s", code, body)
	}
	if m, _ := f.st.ListModels(ctx, mustProvider(t, f).ID); len(m) != 2 {
		t.Errorf("models = %d", len(m))
	}

	ev, _ := f.st.ListAuditEvents(ctx, store.AuditFilter{OrgID: f.orgID, Limit: 1000})
	all, _ := json.Marshal(ev)
	for _, leak := range []string{applySecret, "sk-rotated"} {
		if strings.Contains(string(all), leak) || strings.Contains(f.logs.String(), leak) || strings.Contains(body, leak) {
			t.Errorf("secret %q leaked", leak)
		}
	}
}

func mustProvider(t *testing.T, f *fx) store.Provider {
	t.Helper()
	p, err := f.st.GetProviderBySlug(t.Context(), f.orgID, "oai")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestApplyRollsBackAndGuards(t *testing.T) {
	f := newFx(t)
	ctx := t.Context()
	before := f.auditCount()
	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"private address": {"teams: [{slug: a}]\nproviders: [{slug: p, type: openai, base_url: 'http://169.254.169.254/v1'}]", "providers[0]: base_url"},
		"unknown model":   {"teams: [{slug: a}]\nmodel_deployments: [{name: m, deployments: [{model: x/y}]}]", "model_deployments[0]"},
		"unknown field":   {"teams: [{slug: a, nope: 1}]", "unknown"},
		"listed twice":    {"teams: [{slug: a}, {slug: a}]", "listed twice"},
		"empty policy":    {"teams: [{slug: a, policy: {}}]", "never removes"},
		"bad policy":      {"teams: [{slug: a, policy: {unlimited_budget: true}}]", "unlimited_budget"},
		"not yaml":        {"a: [sk-oops", "not valid YAML"},
	} {
		code, _, body := f.applyBundle(f.token, "", tc.body)
		if code < 400 || code >= 500 || !strings.Contains(body, tc.want) || strings.Contains(body, "sk-oops") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if teams, _ := f.st.ListTeams(ctx, f.orgID); len(teams) != 0 || f.auditCount() != before {
		t.Errorf("a refused bundle left %d teams", len(teams))
	}

	_, member := f.addUser("m@example.com", "member")
	if code, _, body := f.applyBundle(member, "", "teams: [{slug: a}]"); code != 403 {
		t.Errorf("member apply = %d %s", code, body)
	}
}

// Moving a provider needs its secrets again, exactly as the provider route does.
func TestApplyProviderMove(t *testing.T) {
	f := newFx(t)
	bundle := func(url, secret string) string {
		return "providers: [{slug: p, type: openai-compatible, base_url: '" + url + "', credentials: [{label: k" + secret + "}]}]"
	}
	if code, _, body := f.applyBundle(f.token, "", bundle("https://a.example.com/v1", ", secret: one")); code != 200 {
		t.Fatalf("create = %d %s", code, body)
	}
	if code, _, body := f.applyBundle(f.token, "", bundle("https://b.example.com/v1", "")); code != 409 || !strings.Contains(body, "credentials_required") {
		t.Fatalf("move without secret = %d %s", code, body)
	}
	code, out, body := f.applyBundle(f.token, "", bundle("https://b.example.com/v1", ", secret: one"))
	if code != 200 || len(out.Changes) != 1 || out.Changes[0].Kind != "provider" {
		t.Fatalf("move with secret = %d %s", code, body)
	}
}
