package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/telemetry"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/skillrun"
	"github.com/zapway/zapway/internal/skills"
	"github.com/zapway/zapway/internal/skilltrigger"
	"github.com/zapway/zapway/internal/store"
)

type auditEvent struct {
	ID           string    `json:"id"`
	Time         time.Time `json:"time"`
	ActorType    string    `json:"actor_type"`
	ActorID      string    `json:"actor_id"`
	Action       string    `json:"action"`
	ResourceType string    `json:"resource_type"`
	ResourceID   string    `json:"resource_id"`
	IP           string    `json:"ip"`
	Detail       struct {
		ActorEmail string            `json:"actor_email"`
		Outcome    string            `json:"outcome"`
		Fields     []string          `json:"fields"`
		Changes    map[string]any    `json:"changes"`
		Params     map[string]string `json:"params"`
		Created    []string          `json:"created"`
	} `json:"detail"`
}

type auditPage struct {
	Data      []auditEvent `json:"data"`
	NextAfter *string      `json:"next_after"`
}

func (f *fx) audit(query string) auditPage {
	f.t.Helper()
	r := f.do("GET", apiBase+"/audit"+query, nil)
	f.must(r, 200)
	var p auditPage
	r.JSON(f.t, &p)
	return p
}

// Every route that is not a read must say whether it is audited.
func TestEveryWriteRouteHasAnAuditDecision(t *testing.T) {
	audited, exempt := admin.AuditedOperations(), admin.AuditExemptOperations()
	seen := map[string]bool{}
	for _, rt := range admin.Routes() {
		if rt.Method == http.MethodGet {
			continue
		}
		seen[rt.OperationID] = true
		if _, ok := audited[rt.OperationID]; ok == exempt[rt.OperationID] {
			t.Errorf("%s: list it in exactly one of auditedOps and auditExempt", rt.OperationID)
		}
	}
	for id := range audited {
		if !seen[id] {
			t.Errorf("auditedOps names %s, which is no write route", id)
		}
	}
}

// TestEveryAdminWriteIsAudited is the "done when" of WI-39: every audited
// route is called successfully and each call leaves exactly one event, with
// the right actor and resource and no secret in it.
// stubBenchmarks accepts any key and prices every model.
type stubBenchmarks struct{}

func (stubBenchmarks) RunAsKey(context.Context, http.ResponseWriter, dataplane.JobRequest) (telemetry.Event, error) {
	return telemetry.Event{}, nil
}
func (stubBenchmarks) BenchmarkKey(string, string) error { return nil }
func (stubBenchmarks) BenchmarkPrice(string, string, string) (pricing.Rates, error) {
	return pricing.NewRates(1, 1), nil
}

func (stubBenchmarks) LabelForBenchmark(context.Context, string, string, []byte, time.Duration) (int, []byte, telemetry.Event, error) {
	return http.StatusOK, nil, telemetry.Event{}, nil
}

// stubRuns accepts any run of any key in the store.
type stubRuns struct {
	stubBenchmarks
	st store.Store
}

func (s stubRuns) SkillPrice(string, string) (pricing.Rates, error) {
	return pricing.NewRates(1, 1), nil
}

func (s stubRuns) Enqueue(context.Context, skillrun.Request) (store.SkillRun, error) {
	return store.SkillRun{}, nil
}

func (s stubRuns) KeyInfo(id string) (dataplane.KeyInfo, bool) {
	k, err := s.st.GetVirtualKey(context.Background(), id)
	return dataplane.KeyInfo{KeyID: id, OrgID: k.OrgID}, err == nil
}

func TestEveryAdminWriteIsAudited(t *testing.T) {
	dec := &decisions{}
	labelling := withLabels(t, dec)
	f := newFx(t, func(d *admin.Deps, fixture *fx) {
		labelling(d, fixture)
		d.Benchmarks = stubBenchmarks{}
		d.Playground = cannedSelf{selfTarget: selfTarget{f: fixture}} // only its presence is read elsewhere
		d.SelfTest = d.Playground.(cannedSelf)
		d.SkillRuns = skillrun.New(skillrun.Config{Store: d.Store, Cipher: d.Cipher, Gateway: stubRuns{st: d.Store}})
		d.SkillTriggers = skilltrigger.New(skilltrigger.Config{Store: d.Store, Cipher: d.Cipher, Gateway: stubRuns{st: d.Store},
			Queue: stubRuns{st: d.Store}})
	})
	audited := admin.AuditedOperations()
	ran := map[string]bool{}
	known := map[string]bool{}
	for _, e := range f.audit("?limit=1000").Data {
		known[e.ID] = true // the bootstrap
	}
	var details []string

	// event returns the one event that appeared since the last call.
	event := func(what string) auditEvent {
		t.Helper()
		var fresh []auditEvent
		for _, e := range f.audit("?limit=1000").Data {
			if !known[e.ID] {
				known[e.ID] = true
				fresh = append(fresh, e)
			}
		}
		if len(fresh) != 1 {
			t.Fatalf("%s left %d events, want 1", what, len(fresh))
		}
		raw, err := json.Marshal(fresh[0].Detail)
		if err != nil {
			t.Fatal(err)
		}
		details = append(details, string(raw))
		return fresh[0]
	}
	call := func(op, token, method, path string, body any, want int) (string, auditEvent) {
		t.Helper()
		id := f.must(f.send(req{method: method, path: apiBase + path, token: token, body: body}), want)
		e := event(op)
		ran[op] = true
		if e.Action != audited[op] || e.ResourceID == "" || e.ResourceType == "" || e.ActorType != "user" || e.ActorID == "" || e.IP != "192.0.2.1" {
			t.Errorf("%s event = %+v", op, e)
		}
		return id, e
	}
	do := func(op, method, path string, body any, want int) (string, auditEvent) {
		t.Helper()
		return call(op, f.token, method, path, body, want)
	}

	const (
		pw1      = "first-secret-passphrase"
		pw2      = "second-secret-passphrase"
		pw3      = "third-secret-passphrase"
		upstream = "sk-upstream-very-secret"
		rotated  = "sk-rotated-very-secret"
		budget   = 12.5
	)

	user, _ := do("createUser", "POST", "/users", map[string]any{"email": "bo@example.com", "name": "Bo", "role": "member", "password": pw1}, 201)
	_, e := do("updateUser", "PATCH", "/users/"+user, map[string]any{"role": "admin", "password": pw2}, 200)
	if e.Detail.Changes["role"] != "admin" || !slices.Contains(e.Detail.Fields, "password") || e.Detail.Changes["password"] != nil ||
		e.Detail.ActorEmail != adminEmail || e.ResourceID != user {
		t.Errorf("updateUser event = %+v", e)
	}

	team, _ := do("createTeam", "POST", "/teams", map[string]any{"slug": "ops"}, 201)
	do("updateTeam", "PATCH", "/teams/"+team, map[string]any{"name": "Operations"}, 200)
	_, e = do("addTeamMember", "POST", "/teams/"+team+"/members", map[string]any{"user_id": user}, 201)
	if e.ResourceID != team || e.Detail.Changes["user_id"] != user {
		t.Errorf("addTeamMember event = %+v", e)
	}
	_, e = do("removeTeamMember", "DELETE", "/teams/"+team+"/members/"+user, nil, 204)
	if e.Detail.Params["user_id"] != user {
		t.Errorf("removeTeamMember event = %+v", e)
	}

	sa, _ := do("createServiceAccount", "POST", "/service-accounts", map[string]any{"team_id": team, "name": "ci"}, 201)
	do("updateServiceAccount", "PATCH", "/service-accounts/"+sa, map[string]any{"disabled": true}, 200)

	policy := map[string]any{"deny": []string{"x/*"}}
	do("putOrgPolicy", "PUT", "/org/policy", policy, 200)
	do("putTeamPolicy", "PUT", "/teams/"+team+"/policy", policy, 200)
	do("putServiceAccountPolicy", "PUT", "/service-accounts/"+sa+"/policy", policy, 200)

	limit := map[string]any{"limit_usd": budget}
	for _, s := range []struct{ kind, path string }{
		{"Org", "/org"}, {"Team", "/teams/" + team}, {"ServiceAccount", "/service-accounts/" + sa},
	} {
		_, e = do("put"+s.kind+"Budget", "PUT", s.path+"/budgets/monthly", limit, 200)
		if e.Detail.Changes["limit_usd"] != budget || e.Detail.Params["period"] != "monthly" {
			t.Errorf("put%sBudget event = %+v", s.kind, e)
		}
		do("delete"+s.kind+"Budget", "DELETE", s.path+"/budgets/monthly", nil, 204)
	}

	provider, e := do("createProvider", "POST", "/providers", map[string]any{
		"slug": "up", "type": "openai-compatible", "base_url": "http://127.0.0.1:9/v1",
		"settings": map[string]any{"auth_mode": "api_key"},
	}, 201)
	if e.Detail.Changes["base_url"] != "http://127.0.0.1:9" {
		t.Errorf("createProvider event = %+v", e)
	}
	do("updateProvider", "PATCH", "/providers/"+provider, map[string]any{"name": "Upstream"}, 200)
	cred, _ := do("createCredential", "POST", "/providers/"+provider+"/credentials", map[string]any{"label": "main", "secret": upstream}, 201)
	_, e = do("updateCredential", "PATCH", "/providers/"+provider+"/credentials/"+cred, map[string]any{"secret": rotated}, 200)
	if e.ResourceID != cred || e.Detail.Params["id"] != provider || !slices.Equal(e.Detail.Fields, []string{"secret"}) {
		t.Errorf("updateCredential event = %+v", e)
	}

	model, _ := do("createModel", "POST", "/models", map[string]any{"provider_id": provider, "name": "m1"}, 201)
	do("updateModel", "PATCH", "/models/"+model, map[string]any{"enabled": true}, 200)
	_, e = do("importModels", "POST", "/providers/"+provider+"/models/import",
		map[string]any{"models": []map[string]any{{"upstream_id": "m2"}}}, 200)
	if len(e.Detail.Created) != 1 || e.ResourceID != provider {
		t.Errorf("importModels event = %+v", e)
	}

	cfgBody := map[string]any{"targets": []map[string]any{{"model": "up/m1"}}}
	cfg, _ := do("createConfig", "POST", "/configs", map[string]any{"name": "c", "body": cfgBody}, 201)
	do("updateConfig", "PATCH", "/configs/"+cfg, map[string]any{"name": "c2"}, 200)
	alias, _ := do("createAlias", "POST", "/aliases", map[string]any{"name": "fast", "config_id": cfg}, 201)
	do("updateAlias", "PATCH", "/aliases/"+alias, map[string]any{"name": "faster"}, 200)
	dep, _ := do("createModelDeployment", "POST", "/model-deployments",
		map[string]any{"name": "pool", "deployments": []map[string]any{{"model": "up/m1"}}}, 201)
	do("updateModelDeployment", "PATCH", "/model-deployments/"+dep,
		map[string]any{"deployments": []map[string]any{{"model": "up/m2", "weight": 2}}}, 200)

	shared, _ := do("createSharedBudget", "POST", "/shared-budgets",
		map[string]any{"name": "pot", "budgets": []map[string]any{{"period": "monthly", "limit_usd": budget}}}, 201)
	do("updateSharedBudget", "PATCH", "/shared-budgets/"+shared, map[string]any{"name": "pot2"}, 200)
	do("putSharedBudgetPeriod", "PUT", "/shared-budgets/"+shared+"/daily", limit, 200)
	do("deleteSharedBudgetPeriod", "DELETE", "/shared-budgets/"+shared+"/daily", nil, 204)

	r := f.do("POST", apiBase+"/keys", keyBody("k", map[string]any{"metadata": map[string]any{"note": "private-note"}}))
	key := f.must(r, 201)
	var created struct {
		Key string `json:"key"`
	}
	r.JSON(t, &created)
	ran["createKey"] = true
	if e := event("createKey"); e.Action != "key.create" || e.ResourceID != key {
		t.Errorf("createKey event = %+v", e)
	}
	do("updateKey", "PATCH", "/keys/"+key, map[string]any{"disabled": true}, 200)
	do("putKeyPolicy", "PUT", "/keys/"+key+"/policy",
		map[string]any{"allow": []string{"*"}, "rate_limits": map[string]any{"rpm": 1, "tpm": 0}, "unlimited_budget": true}, 200)
	_, e = do("putKeyLimits", "PUT", "/keys/"+key+"/limits", map[string]any{
		"allowed_models": []string{"*"}, "rate_limits": map[string]any{"rpm": 7, "tpm": 0}, "unlimited_budget": true,
	}, 200)
	if limits, _ := e.Detail.Changes["rate_limits"].(map[string]any); limits["rpm"] != 7.0 {
		t.Errorf("putKeyLimits event = %+v", e)
	}
	do("putKeyBudget", "PUT", "/keys/"+key+"/budgets/monthly", limit, 200)
	do("putKeyBudget", "PUT", "/keys/"+key+"/budgets/daily", limit, 200)
	do("deleteKeyBudget", "DELETE", "/keys/"+key+"/budgets/daily", nil, 204)

	tier, e := do("createLimitPolicy", "POST", "/limit-policies", map[string]any{"name": "tier", "budget_mode": "per_key",
		"allowed_models": []string{"*"}, "rate_limits": map[string]any{"rpm": 5, "tpm": 0}, "unlimited_budget": true}, 201)
	if e.Action != "limit_policy.create" || e.ResourceID != tier {
		t.Errorf("createLimitPolicy event = %+v", e)
	}
	do("updateLimitPolicy", "PUT", "/limit-policies/"+tier, map[string]any{"name": "tier", "budget_mode": "per_key",
		"allowed_models": []string{"*"}, "rate_limits": map[string]any{"rpm": 6, "tpm": 0}, "unlimited_budget": true}, 200)
	// The admin asks for a key of their own, so cannot decide it; approve and
	// reject by a second admin are covered in wi65_test.go.
	_, secondAdmin := f.addUser("second@example.com", "admin")
	event("second admin")
	ask := map[string]any{"policy_id": tier, "reason": "private-note"}
	first, e := do("createPolicyRequest", "POST", "/keys/"+key+"/policy-requests", ask, 201)
	if e.Action != "policy_request.create" || e.ResourceID != key || e.Detail.Changes["policy_id"] != tier {
		t.Errorf("createPolicyRequest event = %+v", e)
	}
	_, e = call("rejectPolicyRequest", secondAdmin, "POST", "/keys/"+key+"/policy-requests/"+first+"/reject",
		map[string]any{"note": "private-note"}, 200)
	if e.Action != "policy_request.reject" || e.ResourceID != key {
		t.Errorf("rejectPolicyRequest event = %+v", e)
	}
	next, _ := do("createPolicyRequest", "POST", "/keys/"+key+"/policy-requests", ask, 201)
	call("approvePolicyRequest", secondAdmin, "POST", "/keys/"+key+"/policy-requests/"+next+"/approve",
		map[string]any{}, 200)

	const mcpSecret = "Bearer mcp-very-secret" //nolint:gosec // a test value
	server, _ := do("createMCPServer", "POST", "/mcp-servers", map[string]any{"slug": "docs", "url": "https://mcp.example.com/mcp", "secret": mcpSecret}, 201)
	do("updateMCPServer", "PATCH", "/mcp-servers/"+server, map[string]any{"enabled": false}, 200)
	// The reply is a list, so the event's resource is the key in the path.
	do("putKeyMCPServers", "PUT", "/keys/"+key+"/mcp-servers", map[string]any{"server_ids": []string{server}}, 200)
	do("deleteMCPServer", "DELETE", "/mcp-servers/"+server, nil, 204)

	toolBody := map[string]any{"name": "lookup", "kind": "web", "description": "d", "method": "GET",
		"url": "https://tools.example.com/x", "secret": mcpSecret}
	tool, _ := do("createTool", "POST", "/tools", toolBody, 201)
	do("updateTool", "PUT", "/tools/"+tool, toolBody, 200)
	do("approveTool", "POST", "/tools/"+tool+"/approve", map[string]any{"revision": 2}, 200)
	do("rejectTool", "POST", "/tools/"+tool+"/reject", map[string]any{"revision": 2, "note": "private-note"}, 200)
	do("deleteTool", "DELETE", "/tools/"+tool, nil, 204)
	rules := []any{map[string]any{"type": "regex", "pattern": "SENTINEL-RULE", "action": "audit"}}
	guard, e := do("createGuardrail", "POST", "/guardrails", map[string]any{"name": "mine", "template": "custom", "rules": rules}, 201)
	if e.Detail.Changes["template"] != "custom" {
		t.Errorf("createGuardrail event = %+v", e)
	}
	_, e = do("updateGuardrail", "PATCH", "/guardrails/"+guard, map[string]any{"enabled": true, "rules": rules}, 200)
	if e.Detail.Changes["enabled"] != true {
		t.Errorf("updateGuardrail event = %+v", e)
	}
	call("tryGuardrail", f.token, "POST", "/guardrails/try", map[string]any{"rules": rules, "direction": "input", "text": "SENTINEL-TRY"}, 200)
	do("deleteGuardrail", "DELETE", "/guardrails/"+guard, nil, 204)

	const skillText = "---\nname: triage\ndescription: d\n---\nSENTINEL-SKILL-BODY"
	skill, _ := do("createSkill", "POST", "/skills", map[string]any{"skill_md": skillText}, 201)
	do("createSkillVersion", "POST", "/skills/"+skill+"/versions", map[string]any{"skill_md": skillText}, 201)
	do("submitSkillVersion", "POST", "/skills/"+skill+"/versions/2/submit", nil, 200)
	do("approveSkillVersion", "POST", "/skills/"+skill+"/versions/2/approve", nil, 200)
	trigger, _ := do("createSkillTrigger", "POST", "/keys/"+key+"/skill-triggers", map[string]any{"skill_id": skill, "model": "p/m",
		"kind": "calls", "every_calls": 10, "input": "SENTINEL-TRIGGER-INPUT"}, 201)
	do("deleteSkillTrigger", "DELETE", "/keys/"+key+"/skill-triggers/"+trigger, nil, 204)
	do("putKeySkillsAllowed", "PUT", "/keys/"+key+"/skills-allowed", map[string]any{"allowed": true}, 204)
	do("rejectSkillVersion", "POST", "/skills/"+skill+"/versions/2/reject", map[string]any{"note": "private-note"}, 200)
	run, _ := do("createSkillRun", "POST", "/skill-runs", map[string]any{"skill_id": skill, "version": 1, "key_id": key,
		"model": "p/m", "input": "SENTINEL-RUN-INPUT"}, 202)
	do("cancelSkillRun", "POST", "/skill-runs/"+run+"/cancel", nil, 204)
	do("deleteSkillRun", "DELETE", "/skill-runs/"+run, nil, 204)
	do("deleteSkill", "DELETE", "/skills/"+skill, nil, 204)
	zipped, err := skills.WriteZip("imported", []skills.File{{Path: "SKILL.md", Data: []byte("---\nname: imported\ndescription: d\n---\n")}})
	if err != nil {
		t.Fatal(err)
	}
	do("addDefaultSkill", "POST", "/default-skills/error-summary", nil, 201)
	do("importSkill", "POST", "/skill-imports", map[string]any{"archive": zipped}, 201)

	dsTeam, _ := do("createTeam", "POST", "/teams", map[string]any{"slug": "data-team"}, 201)
	rows := []any{map[string]any{"prompt": "SENTINEL-ROW"}}
	ds, _ := do("createDataset", "POST", "/datasets", map[string]any{"team_id": dsTeam, "name": "SENTINEL-ROW-set", "format": "rows", "rows": rows}, 201)
	do("createDatasetVersion", "POST", "/datasets/"+ds+"/versions", map[string]any{"base_version": 1, "format": "rows", "rows": rows}, 201)
	bench, _ := do("createBenchmark", "POST", "/benchmarks", map[string]any{"dataset_id": ds, "key_id": key,
		"models": []string{"p/SENTINEL-ROW-a", "p/b"}, "scorer": "rules", "cost_cap_usd": 1,
		"rules": []any{map[string]any{"type": "contains", "value": "SENTINEL-ROW"}}}, 201)
	do("cancelBenchmark", "POST", "/benchmarks/"+bench+"/cancel", nil, 204)
	do("deleteBenchmark", "DELETE", "/benchmarks/"+bench, nil, 204)
	do("deleteDataset", "DELETE", "/datasets/"+ds, nil, 204)

	do("deleteKey", "DELETE", "/keys/"+key, nil, 204)
	do("deleteLimitPolicy", "DELETE", "/limit-policies/"+tier, nil, 204)
	do("deleteSharedBudget", "DELETE", "/shared-budgets/"+shared, nil, 204)
	do("deleteModelDeployment", "DELETE", "/model-deployments/"+dep, nil, 204)
	do("deleteAlias", "DELETE", "/aliases/"+alias, nil, 204)
	do("deleteConfig", "DELETE", "/configs/"+cfg, nil, 204)
	do("deleteModel", "DELETE", "/models/"+model, nil, 204)
	do("putProviderLimits", "PUT", "/providers/"+provider+"/limits", map[string]any{"rpm": 60}, 200)
	do("putCredentialLimits", "PUT", "/providers/"+provider+"/credentials/"+cred+"/limits", map[string]any{"tpm": 1000, "budget_usd": 2, "budget_period": "daily"}, 200)
	do("putProviderCommitment", "PUT", "/providers/"+provider+"/commitment", map[string]any{"kind": "credit", "amount_usd": 100,
		"starts_at": "2026-01-01T00:00:00Z", "ends_at": "2027-06-01T00:00:00Z"}, 200)
	do("deleteProviderCommitment", "DELETE", "/providers/"+provider+"/commitment", nil, 204)
	do("deleteCredential", "DELETE", "/providers/"+provider+"/credentials/"+cred, nil, 204)
	do("deleteProvider", "DELETE", "/providers/"+provider, nil, 204)
	do("deleteServiceAccount", "DELETE", "/service-accounts/"+sa, nil, 204)
	do("deleteTeam", "DELETE", "/teams/"+team, nil, 204)

	if err := f.st.SaveSecurityFinding(t.Context(), store.SecurityFinding{ID: "find_1", OrgID: f.orgID, DedupKey: "d",
		Kind: "key_unused", Severity: store.SeverityLow, Title: "t"}); err != nil {
		t.Fatal(err)
	}
	do("updateSecurityFinding", "PATCH", "/security/findings/find_1", map[string]any{"status": "dismissed"}, 200)

	_, e = do("putAdvisories", "PUT", "/security/advisories", map[string]any{"enabled": false}, 200)
	if e.Detail.Changes["enabled"] != false {
		t.Errorf("putAdvisories event = %+v", e)
	}

	_, e = do("putModelFeed", "PUT", "/model-watch/feed", map[string]any{"enabled": false}, 200)
	if e.Detail.Changes["enabled"] != false {
		t.Errorf("putModelFeed event = %+v", e)
	}

	// Alert channels: what is secret is recorded by name only.
	channel, e := do("createAlertChannel", "POST", "/alert-channels", map[string]any{"type": "webhook", "name": "hook",
		"kinds": []string{"budget"}, "url": "https://alerts.invalid/SENTINEL-HOOK-PATH"}, 201)
	if e.ResourceID != channel {
		t.Errorf("createAlertChannel event = %+v", e)
	}
	do("updateAlertChannel", "PATCH", "/alert-channels/"+channel, map[string]any{"url": "https://alerts.invalid/SENTINEL-HOOK-TWO"}, 200)
	do("testAlertChannel", "POST", "/alert-channels/"+channel+"/test", nil, 200)
	do("rotateAlertSigningSecret", "POST", "/alert-channels/"+channel+"/signing-secret", nil, 200)
	do("deleteAlertChannel", "DELETE", "/alert-channels/"+channel, nil, 204)
	_, e = do("putSettings", "PUT", "/settings", map[string]any{"model_watch": false}, 200)
	if e.Detail.Changes["model_watch"] != false {
		t.Errorf("putSettings event = %+v", e)
	}

	// Request types: the typed text is recorded nowhere.
	labels := seedLabels(f, dec)
	_, e = do("putRequestTypes", "PUT", "/request-types/settings", labels.body(true, map[string]any{"confirm_receiver": []string{"dec"}}), 200)
	if e.Detail.Changes["share"] != 50.0 {
		t.Errorf("putRequestTypes event = %+v", e)
	}
	do("tryRequestType", "POST", "/request-types/try", map[string]any{"text": "SENTINEL-TRY"}, 200)
	do("checkRequestTypeAccuracy", "POST", "/request-types/accuracy", map[string]any{
		"rows": []any{map[string]any{"text": "SENTINEL-ROW", "difficulty": "simple", "kind": "chat"}}}, 200)

	// Logins: the user, a wrong password, and an email that matches nobody.
	login := f.login("bo@example.com", pw2, nil, "")
	f.must(login, 200)
	var session struct {
		Token string `json:"token"`
	}
	login.JSON(t, &session)
	ran["login"] = true
	if e := event("login"); e.Action != "user.login" || e.ActorID != user || e.ResourceID != user || e.Detail.Outcome != "" {
		t.Errorf("login event = %+v", e)
	}
	f.must(f.login("bo@example.com", "wrong-secret-passphrase", nil, ""), 401)
	if e := event("wrong password"); e.ActorID != user || e.Detail.Outcome != "failed" {
		t.Errorf("failed login event = %+v", e)
	}
	// People type passwords into the email field, so an unknown one is not kept.
	f.must(f.login("typed-secret-in-the-wrong-box", "wrong-secret-passphrase", nil, ""), 401)
	if e := event("unknown email"); e.ActorType != "anonymous" || e.ActorID != "" || e.Detail.Outcome != "failed" {
		t.Errorf("unknown login event = %+v", e)
	}
	f.must(f.send(req{method: "POST", path: apiBase + "/auth/password", token: session.Token,
		body: map[string]any{"current_password": "wrong-secret-passphrase", "new_password": pw3}}), 400)
	if e := event("wrong current password"); e.Action != "user.password_change" || e.Detail.Outcome != "failed" {
		t.Errorf("failed password change event = %+v", e)
	}
	call("changePassword", session.Token, "POST", "/auth/password", map[string]any{"current_password": pw2, "new_password": pw3}, 204)
	call("logout", session.Token, "POST", "/auth/logout", nil, 204)
	do("deleteUser", "DELETE", "/users/"+user, nil, 204)

	// Two-step login, sign-in rules, key addresses and password reset.
	factorUser := f.mkUser("mo@example.com", store.RoleMember, nil)
	mo := f.newSession(factorUser.ID)
	call("startTwoStep", mo, "POST", "/auth/two-step/setup", map[string]any{"password": adminPassword}, 200)
	sec, secErr := f.st.GetUserSecurity(t.Context(), factorUser.ID)
	if secErr != nil {
		t.Fatal(secErr)
	}
	totpSecret, err := f.cipher.Open(sec.TOTPSecret, admin.TOTPSecretLabel(factorUser.ID))
	if err != nil {
		t.Fatal(err)
	}
	totpNow, err := auth.TOTPCode(string(totpSecret), f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	var codes struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	resp := f.as(mo, "POST", apiBase+"/auth/two-step/confirm", map[string]any{"code": totpNow})
	resp.JSON(t, &codes)
	event("confirmTwoStep")
	ran["confirmTwoStep"] = true
	resp = f.as(mo, "POST", apiBase+"/auth/two-step/recovery-codes", map[string]any{"password": adminPassword, "code": codes.RecoveryCodes[0]})
	resp.JSON(t, &codes)
	event("replaceRecoveryCodes")
	ran["replaceRecoveryCodes"] = true
	call("disableTwoStep", mo, "POST", "/auth/two-step/disable", map[string]any{"password": adminPassword, "code": codes.RecoveryCodes[0]}, 204)
	do("resetUserTwoStep", "DELETE", "/users/"+factorUser.ID+"/two-step", nil, 204)
	do("putSignInSettings", "PUT", "/security/sign-in", map[string]any{"require_two_step": false}, 200)
	limited, _ := f.mkKey("limited")
	event("createKey")
	do("putKeyAllowedSources", "PUT", "/keys/"+limited+"/allowed-sources", map[string]any{"sources": []string{"192.0.2.0/24"}}, 200)
	if err := f.st.SavePasswordReset(t.Context(), auth.HashResetToken("reset-token-value"), factorUser.ID, f.clock.Now().Add(time.Hour), f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	call("confirmPasswordReset", "", "POST", "/auth/password-reset/confirm", map[string]any{"token": "reset-token-value", "password": pw3}, 204) //nolint:gosec // a test value
	details = append(details, string(totpSecret))

	// The security self-test.
	do("runSelfTest", "POST", "/security/self-test", nil, 200)
	est := map[string]any{"key_id": limited, "model": "any/model", "accept_cost_usd": 1}
	do("runPromptTest", "POST", "/security/self-test/prompts", est, 200)

	// Auto-protect and the emergency stop.
	do("putProtection", "PUT", "/protection", map[string]any{"mode": "off"}, 200)
	do("putKeyProtection", "PUT", "/keys/"+limited+"/protection", map[string]any{"exempt": false}, 200)
	if ok, err := f.st.PauseKey(t.Context(), limited, "test", f.clock.Now()); err != nil || !ok {
		t.Fatalf("pause = %v, %v", ok, err)
	}
	do("resumeKey", "POST", "/keys/"+limited+"/resume", nil, 200)
	do("stopTraffic", "POST", "/traffic/stop", map[string]any{"confirm": "STOP"}, 200)
	do("startTraffic", "POST", "/traffic/start", map[string]any{"confirm": "START"}, 200)

	for op := range audited {
		if !ran[op] {
			t.Errorf("%s was never called: add it to this test", op)
		}
	}
	all := strings.Join(details, "\n") + f.logs.String()
	for _, secret := range []string{pw1, pw2, pw3, upstream, rotated, mcpSecret, created.Key, session.Token, f.token,
		"wrong-secret-passphrase", "typed-secret-in-the-wrong-box", "private-note", "SENTINEL-SKILL-BODY", "SENTINEL-ROW", "SENTINEL-RULE", "SENTINEL-TRY", "SENTINEL-HOOK", "whsec_"} {
		if strings.Contains(all, secret) {
			t.Errorf("audit detail or log holds %q", secret)
		}
	}
}

func TestFailedWritesLeaveNoEvent(t *testing.T) {
	f := newFx(t)
	before := len(f.audit("").Data)
	f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "Not A Slug"}), 400)
	f.must(f.do("DELETE", apiBase+"/teams/team_missing", nil), 404)
	if after := len(f.audit("").Data); after != before {
		t.Errorf("events %d -> %d after refused writes", before, after)
	}
}

func TestAuditListFiltersPagesAndExpires(t *testing.T) {
	f := newFx(t)
	for i := range 3 {
		f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "t" + strconv.Itoa(i)}), 201)
		f.clock.Advance(time.Minute)
	}
	var seen []string
	q := "?action=team.create&limit=2"
	p := f.audit(q)
	for {
		for _, e := range p.Data {
			seen = append(seen, e.ResourceID)
		}
		if p.NextAfter == nil {
			break
		}
		p = f.audit(q + "&after=" + *p.NextAfter)
	}
	if len(seen) != 3 {
		t.Fatalf("paged %d events, want 3", len(seen))
	}
	if got := f.audit("?resource_type=team&resource_id=" + seen[0]).Data; len(got) != 1 {
		t.Errorf("by resource = %d events", len(got))
	}
	since := f.clock.Now().Add(-90 * time.Second).Format(time.RFC3339)
	if got := f.audit("?action=team.create&since=" + since).Data; len(got) != 1 {
		t.Errorf("since = %d events, want 1", len(got))
	}
	for _, bad := range []string{"?after=nonsense", "?since=yesterday", "?limit=0"} {
		f.must(f.do("GET", apiBase+"/audit"+bad, nil), 400)
	}
	// Another org's events are not listed.
	other := f.seedOtherOrg()
	for _, e := range f.audit("?limit=1000").Data {
		if e.ResourceID == other.keyID {
			t.Errorf("listed another org's event %+v", e)
		}
	}

	// After 90 days the events are gone.
	f.clock.Advance(91 * 24 * time.Hour)
	f.token = f.newSession(f.adminID)
	f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "late"}), 201)
	got := f.audit("?action=team.create&since=2000-01-01T00:00:00Z").Data
	if len(got) != 1 {
		t.Errorf("after 90 days = %d team events, want 1", len(got))
	}
}

// cannedSelf answers the self-test without a data plane.
type cannedSelf struct {
	selfTarget
}

func (cannedSelf) Handler() http.Handler                        { return http.NotFoundHandler() }
func (cannedSelf) ModelPrice(_, _ string) (pricing.Rates, bool) { return pricing.Rates{}, true }

func (cannedSelf) RunAsKey(context.Context, http.ResponseWriter, dataplane.JobRequest) (telemetry.Event, error) {
	return telemetry.Event{}, nil
}

func (cannedSelf) RunPlayground(context.Context, http.ResponseWriter, dataplane.PlaygroundRequest) (telemetry.Event, error) {
	return telemetry.Event{}, nil
}
