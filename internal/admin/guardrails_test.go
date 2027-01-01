package admin_test

import (
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func TestGuardrailRequests(t *testing.T) {
	f := newFx(t)
	rules := []any{map[string]any{"type": "secrets", "action": "audit"}}
	create := func(body map[string]any, want int) {
		t.Helper()
		f.must(f.send(req{method: "POST", path: apiBase + "/guardrails", token: f.token, body: body}), want)
	}
	good := func() map[string]any { return map[string]any{"name": "g", "template": "secrets", "rules": rules} }
	for name, change := range map[string]map[string]any{
		"no name":          {"name": "  "},
		"long name":        {"name": strings.Repeat("n", 121)},
		"unknown template": {"template": "nope"},
		"no rules":         {"rules": []any{}},
		"bad rule":         {"rules": []any{map[string]any{"type": "json", "action": "redact"}}},
		"unknown target":   {"targets": []any{map[string]any{"scope": "team", "scope_id": "team_other"}}},
		"unknown scope":    {"targets": []any{map[string]any{"scope": "user", "scope_id": f.adminID}}},
		"enabled":          {"enabled": true},
	} {
		body := good()
		for k, v := range change {
			body[k] = v
		}
		if res := f.send(req{method: "POST", path: apiBase + "/guardrails", token: f.token, body: body}); res.Code != 400 {
			t.Errorf("%s = %d", name, res.Code)
		}
	}
	for range 100 {
		create(good(), 201)
	}
	create(good(), 409)

	try := func(text string, want int) {
		t.Helper()
		f.must(f.send(req{method: "POST", path: apiBase + "/guardrails/try", token: f.token,
			body: map[string]any{"rules": rules, "direction": "input", "text": text}}), want)
	}
	try(strings.Repeat("a", 64<<10), 200)
	try(strings.Repeat("a", 64<<10+1), 400)

	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	f.send(req{method: "GET", path: apiBase + "/guardrails", token: f.token}).JSON(t, &list)
	id := list.Data[0].ID
	now := f.clock.Now()
	if err := f.st.AddGuardrailHits(t.Context(), []store.GuardrailHit{
		{GuardrailID: id, Hour: now.Truncate(time.Hour), Direction: "input", Verdict: "blocked", Requests: 2},
		{GuardrailID: id, Hour: now.Add(-24 * time.Hour).Truncate(time.Hour), Direction: "output", Verdict: "audit", Requests: 3},
		{GuardrailID: id, Hour: now.Add(-30 * 24 * time.Hour).Truncate(time.Hour), Direction: "output", Verdict: "redacted", Requests: 5},
	}); err != nil {
		t.Fatal(err)
	}
	var hits struct {
		Data []struct {
			Blocked, Redacted, Recorded int
		} `json:"data"`
	}
	f.send(req{method: "GET", path: apiBase + "/guardrails/" + id + "/hits", token: f.token}).JSON(t, &hits)
	if len(hits.Data) != 7 || hits.Data[6].Blocked != 2 || hits.Data[5].Recorded != 3 {
		t.Errorf("hits = %+v", hits.Data)
	}
	f.must(f.send(req{method: "GET", path: apiBase + "/guardrails/" + id + "/hits?days=91", token: f.token}), 400)
	f.must(f.send(req{method: "GET", path: apiBase + "/guardrails/grl_nothing", token: f.token}), 404)
}
