package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/reqtypes"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// builtSnapshot builds a fresh snapshot each time, so a test sees its writes.
type builtSnapshot struct{ f *fx }

func (b builtSnapshot) Current() *snapshot.Snapshot {
	s, err := snapshot.Build(context.Background(), b.f.st, b.f.cipher, 1, time.Now())
	if err != nil {
		panic(err)
	}
	return s
}

type decisions struct {
	mu    sync.Mutex
	calls int
	url   string
}

func (d *decisions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body)
	d.mu.Lock()
	d.calls++
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"model":"up","answers":[{"type":"choice","name":"difficulty","choice":"simple","confidence":0.9},{"type":"choice","name":"kind","choice":"chat","confidence":0.8}],"usage":{"input_tokens":100,"output_tokens":10}}`)
}

func (d *decisions) count() int { d.mu.Lock(); defer d.mu.Unlock(); return d.calls }

// withLabels wires request type labelling to a fake decision provider.
func withLabels(t *testing.T, d *decisions) fxOpt {
	t.Helper()
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close)
	d.url = srv.URL
	guard := loopback(t)
	return func(deps *admin.Deps, f *fx) {
		deps.Guard = guard
		w := reqtypes.New(reqtypes.Options{Store: f.st, Snapshots: builtSnapshot{f}})
		w.SetGateway(dataplane.New(dataplane.Deps{Snapshots: builtSnapshot{f}, Options: dataplane.Options{Guard: guard}}))
		deps.RequestTypes = w
	}
}

const everyLimit = `{"allow":["*/*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`

type labelSetup struct{ key, payKey string }

// seedLabels adds, straight into the store, the providers "dec" (decisions) and
// "plain" (chat only), an app key and a paying key.
func seedLabels(f *fx, d *decisions) labelSetup {
	f.t.Helper()
	ctx := f.t.Context()
	fail := func(err error) {
		if err != nil {
			f.t.Fatal(err)
		}
	}
	for slug, typ := range map[string]string{"dec": "openai", "plain": "openai-compatible"} {
		p, err := f.st.CreateProvider(ctx, store.Provider{OrgID: f.orgID, Slug: slug, Type: typ, Name: slug, BaseURL: d.url + "/v1", Enabled: true})
		fail(err)
		for name, price := range map[string]string{"m": `{"input_per_mtok":2,"output_per_mtok":8}`, "small": `{"input_per_mtok":1,"output_per_mtok":1}`} {
			_, err = f.st.CreateModel(ctx, store.Model{ProviderID: p.ID, Name: name, UpstreamID: name, Enabled: true, PricingOverride: json.RawMessage(price)})
			fail(err)
		}
		id := store.NewID(store.PrefixCredential)
		ct, err := f.cipher.Encrypt(secrets.NewSecret("sk-made-up"), secrets.CredentialAAD(id))
		fail(err)
		_, err = f.st.CreateCredential(ctx, store.ProviderCredential{ID: id, ProviderID: p.ID, Label: "k", Ciphertext: ct, KeyVersion: f.cipher.KeyVersion(), Weight: 1, Enabled: true})
		fail(err)
	}
	var ids []string
	for _, name := range []string{"labelled-app", "label-payer"} {
		gk, err := secrets.GenerateKey()
		fail(err)
		k, err := f.st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: f.orgID, Name: name, KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
		fail(err)
		_, err = f.st.UpsertPolicy(ctx, store.ScopeKey, k.ID, json.RawMessage(everyLimit))
		fail(err)
		ids = append(ids, k.ID)
	}
	return labelSetup{key: ids[0], payKey: ids[1]}
}

func (s labelSetup) body(enabled bool, over map[string]any) map[string]any {
	b := map[string]any{"enabled": enabled, "model": "dec/m", "pay_key_id": s.payKey, "share": 50,
		"key_ids": []string{s.key}, "daily_cap_usd": 1, "compare": map[string]string{"simple": "plain/small"}}
	for k, v := range over {
		b[k] = v
	}
	return b
}

func TestRequestTypesAPI(t *testing.T) {
	d := &decisions{}
	f := newFx(t, withLabels(t, d))
	s := seedLabels(f, d)
	const path = apiBase + "/request-types"

	var got struct {
		Configured bool     `json:"configured"`
		Enabled    bool     `json:"enabled"`
		Share      int      `json:"share"`
		Receivers  []string `json:"receivers"`
		Answers    struct {
			Difficulty []store.RequestAnswer `json:"difficulty"`
		} `json:"answers"`
	}
	f.got(f.do("GET", path+"/settings", nil), 200).JSON(t, &got)
	if got.Configured || got.Enabled || got.Share != 10 || len(got.Answers.Difficulty) != 3 {
		t.Fatalf("new = %+v", got)
	}

	// Only models of providers that can decide are offered.
	var models struct {
		Data []struct {
			Model string  `json:"model"`
			In    float64 `json:"input_usd_per_mtok"`
		} `json:"data"`
	}
	f.got(f.do("GET", path+"/models", nil), 200).JSON(t, &models)
	if len(models.Data) != 2 || models.Data[0].Model != "dec/m" || models.Data[0].In != 2 {
		t.Errorf("models = %+v", models.Data)
	}

	for name, over := range map[string]map[string]any{
		"no decisions":     {"model": "plain/m"},
		"unknown model":    {"model": "dec/none"},
		"same backup":      {"backup": "dec/m"},
		"no pay key":       {"pay_key_id": "key_none"},
		"unknown key":      {"key_ids": []string{"key_none"}},
		"unknown policy":   {"policy_ids": []string{"pol_none"}},
		"share":            {"share": 101},
		"cap":              {"daily_cap_usd": 0},
		"compare answer":   {"compare": map[string]string{"nope": "plain/small"}},
		"one answer":       {"answers": map[string]any{"difficulty": []any{}, "kinds": []any{}}},
		"nothing to label": {"key_ids": []string{}},
	} {
		if r := f.do("PUT", path+"/settings", s.body(true, over)); r.Code != 400 {
			t.Errorf("%s = %d %s", name, r.Code, r.Body)
		}
	}
	f.got(f.do("POST", path+"/try", map[string]any{"text": "hi"}), 409) // nothing saved

	// Switching on needs the receiver named.
	f.got(f.do("PUT", path+"/settings", s.body(true, nil)), 409)
	f.got(f.do("PUT", path+"/settings", s.body(true, map[string]any{"confirm_receiver": []string{"plain"}})), 409)
	f.got(f.do("PUT", path+"/settings", s.body(true, map[string]any{"confirm_receiver": []string{"dec"}})), 200).JSON(t, &got)
	if !got.Enabled || !slices.Equal(got.Receivers, []string{"dec"}) {
		t.Fatalf("on = %+v", got)
	}
	// Already on, same receiver: no second confirmation.
	f.got(f.do("PUT", path+"/settings", s.body(true, map[string]any{"share": 60})), 200)

	var try struct {
		Private      bool    `json:"private"`
		Difficulty   string  `json:"difficulty"`
		CompareModel string  `json:"compare_model"`
		Cost         float64 `json:"cost_usd"`
	}
	f.got(f.do("POST", path+"/try", map[string]any{"text": "SENTINEL-TRY hello"}), 200).JSON(t, &try)
	if try.Private || try.Difficulty != "simple" || try.CompareModel != "plain/small" || try.Cost <= 0 || d.count() != 1 {
		t.Errorf("try = %+v", try)
	}
	f.got(f.do("POST", path+"/try", map[string]any{"text": "mail a@example.com"}), 200).JSON(t, &try)
	if !try.Private || d.count() != 1 {
		t.Errorf("private try = %+v, calls %d", try, d.count())
	}

	var acc struct {
		Builtin bool `json:"builtin"`
		Rows    int  `json:"rows"`
		Run     int  `json:"run"`
		Kinds   []struct {
			Value        string
			Right, Total int
		} `json:"kinds"`
	}
	f.got(f.do("POST", path+"/accuracy", map[string]any{}), 200).JSON(t, &acc)
	if !acc.Builtin || acc.Run != acc.Rows || acc.Kinds[0].Value != "chat" || acc.Kinds[0].Right != acc.Kinds[0].Total || acc.Kinds[0].Total == 0 {
		t.Errorf("accuracy = %+v", acc)
	}
	f.got(f.do("POST", path+"/accuracy", map[string]any{"rows": make([]map[string]string, 201)}), 400)
	if strings.Contains(f.logs.String(), "SENTINEL-TRY") {
		t.Error("the text was logged")
	}

	// A member reads nothing; a viewer reads but may not spend.
	_, viewer := f.addUser("v@example.com", "viewer")
	f.got(f.send(req{method: "GET", path: path + "/summary", token: viewer}), 200)
	f.got(f.send(req{method: "POST", path: path + "/try", token: viewer, body: map[string]any{"text": "x"}}), 403)

	// Switching off works even when the setup no longer checks out.
	if err := f.st.DeleteVirtualKey(t.Context(), s.payKey); err != nil {
		t.Fatal(err)
	}
	f.got(f.do("PUT", path+"/settings", map[string]any{"enabled": false}), 200).JSON(t, &got)
	if got.Enabled || got.Share != 60 {
		t.Errorf("off = %+v", got)
	}
}

func TestRequestTypesSummaryAndEstimate(t *testing.T) {
	d := &decisions{}
	f := newFx(t, withLabels(t, d))
	s := seedLabels(f, d)
	const path = apiBase + "/request-types"
	type summary struct {
		Labelled int `json:"labelled"`
		Private  int `json:"private"`
		Groups   []struct {
			Name       string         `json:"name"`
			Difficulty map[string]int `json:"difficulty"`
		} `json:"groups"`
		Models []struct {
			Model string `json:"model"`
		} `json:"models"`
		LabelCost float64 `json:"label_cost_usd"`
		Estimate  *struct {
			Saved   float64 `json:"saved_usd"`
			Counted int     `json:"counted"`
		} `json:"estimate"`
	}
	add := func(l store.RequestLabel) {
		l.OrgID, l.KeyID, l.CreatedAt = f.orgID, s.key, f.clock.Now().Add(-time.Hour)
		if err := f.st.AddRequestLabel(t.Context(), l); err != nil {
			t.Fatal(err)
		}
	}
	// More than one page of the store's reading.
	for range 1001 {
		add(store.RequestLabel{Status: store.LabelPrivate})
	}
	add(store.RequestLabel{Status: store.LabelLabelled, Difficulty: "simple", DifficultyConfidence: 0.9, Kind: "chat",
		Provider: "plain", Model: "m", InputTokens: 1000, OutputTokens: 1000, CostNanoUSD: 10_000_000, LabelCostNanoUSD: 1_000_000})
	var got summary
	f.got(f.do("GET", path+"/summary", nil), 200).JSON(t, &got)
	if got.Labelled != 1 || got.Private != 1001 || got.Estimate != nil || got.Groups[0].Name != "labelled-app" ||
		got.Groups[0].Difficulty["simple"] != 1 || got.Models[0].Model != "plain/m" || got.LabelCost != 0.001 {
		t.Fatalf("no compare = %+v", got)
	}

	f.got(f.do("PUT", path+"/settings", s.body(false, nil)), 200)
	f.got(f.do("GET", path+"/summary?group=model", nil), 200).JSON(t, &got)
	// 0.01 spent, 2,000 tokens at $1 per million are 0.002, less 0.001 of labels.
	if got.Estimate == nil || math.Abs(got.Estimate.Saved-0.007) > 1e-12 || got.Estimate.Counted != 1 || got.Groups[0].Name != "plain/m" {
		t.Fatalf("estimate = %+v", got.Estimate)
	}
	f.got(f.do("GET", path+"/summary?group=nope", nil), 400)

	var est struct {
		Requests int64    `json:"requests_7d"`
		Daily    *float64 `json:"daily_usd"`
	}
	q := path + "/estimate?model=dec/m&share=50&key_id=" + s.key
	f.got(f.do("GET", q, nil), 200).JSON(t, &est)
	if est.Requests != 0 || est.Daily != nil {
		t.Errorf("no data = %+v", est)
	}
	if err := f.st.UpsertUsageRollups(t.Context(), []store.UsageRollup{{BucketStart: f.clock.Now().Add(-24 * time.Hour).Truncate(time.Hour),
		Granularity: store.GranularityHour, KeyID: s.key, Requests: 1400}}); err != nil {
		t.Fatal(err)
	}
	f.got(f.do("GET", q, nil), 200).JSON(t, &est)
	// 200 a day, half of them, at 1,200 tokens in and 50 out of $2 and $8.
	if est.Requests != 1400 || est.Daily == nil || math.Abs(*est.Daily-100*0.0028) > 1e-9 {
		t.Errorf("estimate = %+v", est)
	}
}

// Picks are read newest first and totalled per reason and target.
func TestRoutePicksAPI(t *testing.T) {
	f := newFx(t, withLabels(t, &decisions{}))
	at := f.clock.Now().Add(-time.Hour)
	for i, p := range []store.RoutePick{
		{Reason: "labelled", Target: "small", LabelModel: "dec/m", LabelMillis: 40, LabelCostNanoUSD: 2_000_000},
		{Reason: "labelled", Target: "small", LabelModel: "dec/m", LabelMillis: 60, LabelCostNanoUSD: 2_000_000},
		{Reason: "off_share", Target: "mid"},
	} {
		p.OrgID, p.ConfigID, p.KeyID, p.CreatedAt = f.orgID, "cfg_1", "key_1", at.Add(time.Duration(i)*time.Second)
		if err := f.st.AddRoutePick(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	const path = apiBase + "/request-types/picks"
	var list struct {
		Data []struct {
			Target string  `json:"target"`
			Cost   float64 `json:"label_cost_usd"`
		} `json:"data"`
	}
	f.got(f.do("GET", path+"?config_id=cfg_1&limit=2", nil), 200).JSON(t, &list)
	if len(list.Data) != 2 || list.Data[0].Target != "mid" || list.Data[1].Cost != 0.002 {
		t.Errorf("picks = %+v", list.Data)
	}
	var sum struct {
		Requests    int     `json:"requests"`
		Groups      []any   `json:"groups"`
		Cost        float64 `json:"label_cost_usd"`
		Asked       int     `json:"asked"`
		MeanLabelMS int     `json:"mean_label_ms"`
		P95LabelMS  int     `json:"p95_label_ms"`
	}
	f.got(f.do("GET", path+"/summary?config_id=cfg_1", nil), 200).JSON(t, &sum)
	if sum.Requests != 3 || len(sum.Groups) != 2 || sum.Cost != 0.004 || sum.Asked != 2 || sum.MeanLabelMS != 50 || sum.P95LabelMS != 60 {
		t.Errorf("summary = %+v", sum)
	}
	f.got(f.do("GET", path+"?limit=51", nil), 400)
	f.got(f.do("GET", path+"/summary", nil), 400)
}
