package admin_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
)

type limitsView struct {
	Policy *struct{ ID, Name string } `json:"policy"`
	Mode   string                     `json:"budget_mode"`
	Models []string                   `json:"allowed_models"`
	RPM    *int64                     `json:"rpm"`
	TPM    *int64                     `json:"tpm"`
	Owner  string                     `json:"owner"`
	Budget []struct {
		Source, Period string
		Limit          float64 `json:"limit_usd"`
		Spent          float64 `json:"spent_usd"`
		Left           float64 `json:"left_usd"`
	} `json:"budgets"`
}

// tier is a limit policy body; extra overrides fields.
func tier(name, mode string, extra map[string]any) map[string]any {
	b := map[string]any{"name": name, "budget_mode": mode, "allowed_models": []string{"*"},
		"rate_limits": map[string]any{"rpm": 0, "tpm": 0}, "budgets": []any{map[string]any{"period": "total", "limit_usd": 50}}}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func (f *fx) mkPolicy(body map[string]any) string {
	f.t.Helper()
	return f.must(f.do("POST", apiBase+"/limit-policies", body), 201)
}

// policyKey creates a key by picking a policy and nothing else.
func (f *fx) policyKey(name, policyID string, extra ...map[string]any) string {
	f.t.Helper()
	b := map[string]any{"name": name, "policy_id": policyID, "expires_at": nil}
	for _, e := range extra {
		for k, v := range e {
			b[k] = v
		}
	}
	return f.must(f.do("POST", apiBase+"/keys", b), 201)
}

func (f *fx) limitsOf(key string) limitsView {
	f.t.Helper()
	r := f.do("GET", apiBase+"/keys/"+key+"/limits", nil)
	f.must(r, 200)
	var v limitsView
	r.JSON(f.t, &v)
	return v
}

// dearModel costs $5 for every call the fake upstream answers.
func dearModel(p *pgFx) {
	p.t.Helper()
	var models struct {
		Data []struct {
			Name     string `json:"name"`
			Provider string `json:"provider_id"`
		} `json:"data"`
	}
	p.do("GET", apiBase+"/models", nil).JSON(p.t, &models)
	p.must(p.do("POST", apiBase+"/models", map[string]any{"provider_id": models.Data[0].Provider, "name": "dear",
		"pricing_override": map[string]any{"input_per_mtok": 1_000_000, "output_per_mtok": 1_000_000}}), 201)
}

// publishWithUsage is publish with the usage pipeline writing to the store.
func publishWithUsage(p *pgFx) *telemetry.Pipeline {
	p.t.Helper()
	pipe := telemetry.New(p.st, telemetry.Options{})
	pipe.Start(p.t.Context())
	p.t.Cleanup(func() { _ = pipe.Shutdown(p.t.Context()) })
	mgr := snapshot.NewManager(p.st, p.cipher, snapshot.Options{})
	if err := mgr.Start(p.t.Context()); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(mgr.Stop)
	p.runner.g = dataplane.New(dataplane.Deps{Snapshots: mgr.Holder(), Usage: pipe,
		Options: dataplane.Options{Guard: admin.TestGuard}})
	return pipe
}

func ran(r resp) bool { return r.Code == 200 && strings.Contains(string(r.Body), `"outcome":"ok"`) }

func TestKeyIsCreatedAndEditedByPolicyAlone(t *testing.T) {
	p := newPgFx(t, pgOK)
	slow := p.mkPolicy(tier("slow", "per_key", map[string]any{"rate_limits": map[string]any{"rpm": 1, "tpm": 0}}))
	fast := p.mkPolicy(tier("fast", "per_key", map[string]any{"rate_limits": map[string]any{"rpm": 100, "tpm": 0}}))
	key := p.policyKey("k", slow)
	v := p.limitsOf(key)
	if v.Policy == nil || v.Policy.ID != slow || *v.RPM != 1 || len(v.Budget) != 1 || v.Budget[0].Limit != 50 {
		t.Fatalf("limits = %+v", v)
	}
	p.publish()
	run := func() resp { return p.do("POST", runPath, runBody(key, "", "pg/a", "hi")) }
	if r := run(); !ran(r) {
		t.Fatalf("first call = %d %s", r.Code, r.Body)
	}
	if r := run(); r.Code != http.StatusTooManyRequests {
		t.Fatalf("second call within the policy's 1 rpm = %d %s", r.Code, r.Body)
	}

	p.must(p.do("PATCH", apiBase+"/keys/"+key, map[string]any{"policy_id": fast}), 200)
	if v := p.limitsOf(key); v.Policy.ID != fast || *v.RPM != 100 {
		t.Errorf("after edit = %+v", v)
	}

	// Limits cannot come from both places.
	p.must(p.do("POST", apiBase+"/keys", keyBody("both", map[string]any{"policy_id": slow})), 400)
	for _, r := range []resp{
		p.do("PUT", apiBase+"/keys/"+key+"/limits", map[string]any{"allowed_models": []string{"*"},
			"rate_limits": map[string]any{"rpm": 0, "tpm": 0}, "unlimited_budget": true}),
		p.do("PUT", apiBase+"/keys/"+key+"/budgets/daily", map[string]any{"limit_usd": 1000}),
		p.do("DELETE", apiBase+"/keys/"+key+"/budgets/total", nil),
		p.do("PUT", apiBase+"/keys/"+key+"/policy", map[string]any{"allow": []string{"*"},
			"rate_limits": map[string]any{"rpm": 9999, "tpm": 0}}),
	} {
		if r.Code != http.StatusConflict {
			t.Errorf("per-key limit write on a policy key = %d %s", r.Code, r.Body)
		}
	}
	// Other key policy fields stay editable, and survive a policy change.
	p.must(p.do("PUT", apiBase+"/keys/"+key+"/policy", map[string]any{"allow": []string{"*"},
		"rate_limits": map[string]any{"rpm": 100, "tpm": 0}, "required_metadata": []string{"team"}}), 200)
	p.must(p.do("PATCH", apiBase+"/keys/"+key, map[string]any{"policy_id": slow}), 200)
	r := p.do("GET", apiBase+"/keys/"+key+"/policy", nil)
	if !strings.Contains(string(r.Body), "required_metadata") {
		t.Errorf("policy change dropped required_metadata: %s", r.Body)
	}
	// A policy that does not state every limit cannot be written.
	bad := tier("bad", "per_key", nil)
	delete(bad, "rate_limits")
	p.must(p.do("POST", apiBase+"/limit-policies", bad), 400)
}

func TestPerKeyAndSharedBudgets(t *testing.T) {
	p := newPgFx(t, pgOK)
	dearModel(p)
	each := p.mkPolicy(tier("each", "per_key", nil))
	pot := p.mkPolicy(tier("pot", "shared", nil))
	e1, e2 := p.policyKey("e1", each), p.policyKey("e2", each)
	s1, s2 := p.policyKey("s1", pot), p.policyKey("s2", pot)
	p.publish()
	run := func(key string) resp { return p.do("POST", runPath, runBody(key, "", "pg/dear", "hi")) }

	for _, key := range []string{e1, e2} {
		for i := range 10 {
			if r := run(key); !ran(r) {
				t.Fatalf("per-key call %d = %d %s", i, r.Code, r.Body)
			}
		}
		if r := run(key); r.Code != http.StatusTooManyRequests {
			t.Errorf("over $50 = %d %s", r.Code, r.Body)
		}
	}
	for i := range 10 {
		if r := run([]string{s1, s2}[i%2]); !ran(r) {
			t.Fatalf("shared call %d = %d %s", i, r.Code, r.Body)
		}
	}
	for _, key := range []string{s1, s2} {
		if r := run(key); r.Code != http.StatusTooManyRequests || r.Header.Get("x-gw-budget-exhausted") != "shared" {
			t.Errorf("over the $50 pot = %d %v %s", r.Code, r.Header, r.Body)
		}
	}
}

func TestPolicyEditReachesEveryKey(t *testing.T) {
	f := newFx(t)
	id := f.mkPolicy(tier("team", "per_key", nil))
	keys := []string{f.policyKey("a", id), f.policyKey("b", id)}
	var got struct {
		KeyCount int `json:"key_count"`
	}
	f.do("GET", apiBase+"/limit-policies/"+id, nil).JSON(t, &got)
	if got.KeyCount != 2 {
		t.Errorf("key_count = %d", got.KeyCount)
	}
	f.must(f.do("PUT", apiBase+"/limit-policies/"+id, tier("team", "per_key", map[string]any{
		"allowed_models": []string{"openai/*"}, "rate_limits": map[string]any{"rpm": 7, "tpm": 9},
		"budgets": []any{map[string]any{"period": "daily", "limit_usd": 3}}})), 200)
	for _, k := range keys {
		v := f.limitsOf(k)
		if *v.RPM != 7 || *v.TPM != 9 || !slices.Equal(v.Models, []string{"openai/*"}) ||
			len(v.Budget) != 1 || v.Budget[0].Period != "daily" || v.Budget[0].Limit != 3 {
			t.Errorf("key %s = %+v", k, v)
		}
	}
	// In use: neither the mode nor the policy itself can go.
	f.must(f.do("PUT", apiBase+"/limit-policies/"+id, tier("team", "shared", nil)), 409)
	f.must(f.do("DELETE", apiBase+"/limit-policies/"+id, nil), 409)
	// Taking a key off its policy keeps the limits it has.
	f.must(f.do("PATCH", apiBase+"/keys/"+keys[0], map[string]any{"policy_id": nil}), 200)
	if v := f.limitsOf(keys[0]); v.Policy != nil || *v.RPM != 7 || len(v.Budget) != 1 {
		t.Errorf("detached = %+v", v)
	}
}

func TestPolicyRequests(t *testing.T) {
	f := newFx(t)
	alice, aliceTok := f.addUser("alice@example.com", "member")
	_, bobTok := f.addUser("bob@example.com", "member")
	_, viewerTok := f.addUser("viewer@example.com", "viewer")
	_, secondTok := f.addUser("second@example.com", "admin")
	low := f.mkPolicy(tier("low", "per_key", nil))
	high := f.mkPolicy(tier("high", "per_key", map[string]any{"rate_limits": map[string]any{"rpm": 500, "tpm": 0}}))
	key := f.policyKey("alices", low, map[string]any{"user_id": alice})
	base := apiBase + "/keys/" + key + "/policy-requests"
	ask := map[string]any{"policy_id": high, "reason": "load test"}

	f.must(f.as(bobTok, "POST", base, ask), 404)
	f.must(f.as(viewerTok, "POST", base, ask), 403)
	f.must(f.do("POST", base, ask), 403) // an admin changes it directly
	// An owner cannot apply a change.
	f.must(f.as(aliceTok, "PATCH", apiBase+"/keys/"+key, map[string]any{"policy_id": high}), 403)
	f.must(f.as(aliceTok, "POST", base, map[string]any{"policy_id": high, "reason": " "}), 400)
	id := f.must(f.as(aliceTok, "POST", base, ask), 201)
	f.must(f.as(aliceTok, "POST", base, ask), 409)
	if v := f.limitsOf(key); v.Policy.ID != low {
		t.Fatalf("a request changed the key: %+v", v)
	}
	f.must(f.as(aliceTok, "POST", base+"/"+id+"/approve", map[string]any{}), 403)
	f.must(f.as(secondTok, "POST", base+"/"+id+"/reject", map[string]any{"note": "not now"}), 200)
	if v := f.limitsOf(key); v.Policy.ID != low {
		t.Fatalf("a rejection changed the key: %+v", v)
	}
	f.must(f.as(secondTok, "POST", base+"/"+id+"/approve", map[string]any{}), 409)
	id = f.must(f.as(aliceTok, "POST", base, ask), 201)
	f.must(f.do("POST", base+"/"+id+"/approve", map[string]any{}), 200)
	if v := f.limitsOf(key); v.Policy.ID != high || *v.RPM != 500 {
		t.Errorf("approved = %+v", v)
	}
	// Nobody decides their own request, admins included.
	own := f.policyKey("admins", low)
	ownBase := apiBase + "/keys/" + own + "/policy-requests"
	id = f.must(f.do("POST", ownBase, ask), 201)
	f.must(f.do("POST", ownBase+"/"+id+"/approve", map[string]any{}), 403)
	// A request is only found under its own key.
	f.must(f.as(secondTok, "POST", base+"/"+id+"/approve", map[string]any{}), 404)

	r := f.do("GET", apiBase+"/audit?limit=100", nil)
	for _, action := range []string{"policy_request.create", "policy_request.approve", "policy_request.reject"} {
		if !strings.Contains(string(r.Body), action) {
			t.Errorf("audit log has no %s", action)
		}
	}
}

func TestKeyActivity(t *testing.T) {
	p := newPgFx(t, pgOK)
	alice, aliceTok := p.addUser("alice@example.com", "member")
	_, bobTok := p.addUser("bob@example.com", "member")
	one := p.mkPolicy(tier("one", "per_key", map[string]any{"rate_limits": map[string]any{"rpm": 1, "tpm": 0}}))
	free := p.mkPolicy(tier("free", "per_key", nil))
	mine := p.policyKey("mine", one, map[string]any{"user_id": alice})
	other := p.policyKey("other", free)
	pipe := publishWithUsage(p)
	const prompt = "zebra-prompt-text"
	for _, key := range []string{mine, mine, other, other} {
		p.do("POST", runPath, runBody(key, "", "pg/a", prompt))
	}
	if err := pipe.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	window := "from=" + time.Now().UTC().Add(-time.Hour).Format(time.RFC3339) +
		"&to=" + time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	type stats struct {
		Requests   int64 `json:"requests"`
		Input      int64 `json:"input_tokens"`
		Cost       int64 `json:"cost_nanousd"`
		Rejections int64 `json:"limit_rejections"`
	}
	type report struct {
		Totals stats `json:"totals"`
		Groups []struct {
			Dimensions []struct{ Value string } `json:"dimensions"`
			Stats      stats                    `json:"stats"`
			Series     []struct{ Stats stats }  `json:"series"`
		} `json:"groups"`
	}
	usage := func(path string) report {
		t.Helper()
		r := p.do("GET", apiBase+path, nil)
		p.must(r, 200)
		var out report
		r.JSON(t, &out)
		return out
	}
	m := usage("/keys/" + mine + "/usage?group_by=model&interval=hour&" + window)
	org := usage("/analytics/usage?filter=key:" + mine + "&" + window)
	if m.Totals != org.Totals || m.Totals.Requests != 2 || m.Totals.Rejections != 1 || m.Totals.Input != 3 {
		t.Errorf("key totals %+v, organisation %+v", m.Totals, org.Totals)
	}
	var split int64
	for _, g := range m.Groups {
		for _, pt := range g.Series {
			split += pt.Stats.Requests
		}
	}
	if split != 2 {
		t.Errorf("split series hold %d requests, want 2: %+v", split, m.Groups)
	}
	// A filter cannot widen a key report to another key.
	if w := usage("/keys/" + mine + "/usage?filter=key:" + other + "&" + window); w.Totals.Requests != 0 {
		t.Errorf("other key through a filter = %+v", w.Totals)
	}
	all := usage("/analytics/usage?" + window)
	rest := usage("/keys/" + other + "/usage?" + window)
	if all.Totals.Requests != m.Totals.Requests+rest.Totals.Requests || all.Totals.Cost != m.Totals.Cost+rest.Totals.Cost {
		t.Errorf("organisation %+v != %+v + %+v", all.Totals, m.Totals, rest.Totals)
	}

	recent := p.as(aliceTok, "GET", apiBase+"/keys/"+mine+"/requests", nil)
	p.must(recent, 200)
	var list struct{ Data []map[string]any }
	recent.JSON(t, &list)
	if len(list.Data) != 2 {
		t.Fatalf("recent = %s", recent.Body)
	}
	orgRecent := p.do("GET", apiBase+"/analytics/requests?filter=status:429", nil)
	var refused struct{ Data []map[string]any }
	orgRecent.JSON(t, &refused)
	if len(refused.Data) != 1 || refused.Data[0]["key_id"] != mine {
		t.Errorf("refused = %s", orgRecent.Body)
	}
	raw, _ := json.Marshal(list)
	stored, err := p.st.ListRecentRequests(t.Context(), p.orgID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	storedRaw, _ := json.Marshal(stored)
	for _, text := range []string{prompt, "hello"} {
		if strings.Contains(string(raw), text) || strings.Contains(string(storedRaw), text) {
			t.Errorf("request metadata holds %q with logging off", text)
		}
	}

	// Another member reads nothing of alice's key.
	p.must(p.as(aliceTok, "GET", apiBase+"/keys/"+mine+"/usage", nil), 200)
	for _, path := range []string{"", "/limits", "/usage", "/requests", "/policy-requests", "/budgets", "/policy"} {
		p.must(p.as(bobTok, "GET", apiBase+"/keys/"+mine+path, nil), 404)
	}
	p.must(p.as(aliceTok, "GET", apiBase+"/keys/"+other+"/usage", nil), 404)
	p.must(p.as(bobTok, "GET", apiBase+"/analytics/usage", nil), 403)
	p.must(p.as(bobTok, "GET", apiBase+"/analytics/requests", nil), 403)
	// Members see policies without other keys' counts or spend.
	r := p.as(bobTok, "GET", apiBase+"/limit-policies", nil)
	p.must(r, 200)
	if strings.Contains(string(r.Body), `"key_count":1`) {
		t.Errorf("member sees key counts: %s", r.Body)
	}
}
