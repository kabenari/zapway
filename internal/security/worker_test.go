package security

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

// now is a Wednesday afternoon, UTC.
var now = time.Date(2026, 6, 17, 15, 30, 0, 0, time.UTC)

type env struct {
	t    *testing.T
	st   *sqlite.Store
	org  string
	rows []store.UsageRollup
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	org, err := st.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, st: st, org: org.ID}
}

const limited = `{"allow":["*"],"rate_limits":{"rpm":60,"tpm":1000},"unlimited_budget":false}`

// key creates a key of the given age with rate limits and a budget.
func (e *env) key(name string, age time.Duration) store.VirtualKey {
	e.t.Helper()
	k, err := e.st.CreateVirtualKey(e.t.Context(), store.VirtualKey{OrgID: e.org, Name: name, KeyHash: name,
		KeyPrefix: "gw-" + name, CreatedAt: now.Add(-age)})
	if err != nil {
		e.t.Fatal(err)
	}
	e.policy(k.ID, limited)
	if _, err := e.st.UpsertBudget(e.t.Context(), store.Budget{ScopeType: store.ScopeKey, ScopeID: k.ID,
		Period: store.PeriodMonthly, LimitNanoUSD: 100 * nanoPerUSD}); err != nil {
		e.t.Fatal(err)
	}
	return k
}

func (e *env) policy(keyID, body string) {
	e.t.Helper()
	if _, err := e.st.UpsertPolicy(e.t.Context(), store.ScopeKey, keyID, json.RawMessage(body)); err != nil {
		e.t.Fatal(err)
	}
}

// use records n requests of one status at one time, each costing $0.001.
func (e *env) use(k store.VirtualKey, at time.Time, status int, model string, n int64) {
	e.rows = append(e.rows, store.UsageRollup{Granularity: store.GranularityMinute, BucketStart: at, KeyID: k.ID,
		Provider: "openai", Model: model, Status: status, Requests: n, CostNanoUSD: n * nanoPerUSD / 1000})
}

// normal replays a month of office-hours traffic up to the current hour: about
// 40 to 60 calls an hour, a few errors and refusals, two models.
func (e *env) normal(k store.VirtualKey) {
	for t := now.Add(-31 * day).Truncate(time.Hour); t.Before(now); t = t.Add(time.Hour) {
		if t.Weekday() == time.Saturday || t.Weekday() == time.Sunday || t.Hour() < 9 || t.Hour() > 17 {
			continue
		}
		e.use(k, t, 200, "small", 40+int64(t.Hour()+t.Day())%20)
		e.use(k, t, 200, "large", 3)
		e.use(k, t, 500, "small", int64(t.Hour())%2)
		e.use(k, t, 429, "small", int64(t.Day())%3)
	}
}

func (e *env) scan() []store.SecurityFinding {
	e.t.Helper()
	ctx := e.t.Context()
	if err := e.st.UpsertUsageRollups(ctx, e.rows); err != nil {
		e.t.Fatal(err)
	}
	e.rows = nil
	w := New(Options{Store: e.st, Snapshots: snapshots(e), Components: []Component{}, Now: func() time.Time { return now }})
	if err := w.Scan(ctx); err != nil {
		e.t.Fatal(err)
	}
	if !w.LastScan().Equal(now) {
		e.t.Fatalf("LastScan = %v", w.LastScan())
	}
	got, err := e.st.ListSecurityFindings(ctx, e.org, "", 1000)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

type noSecrets struct{}

func (noSecrets) Decrypt(string, []byte) (secrets.Secret, error) { return secrets.NewSecret("x"), nil }

// snapshots builds the current snapshot of e's store.
func snapshots(e *env) Snapshots {
	e.t.Helper()
	m := snapshot.NewManager(e.st, noSecrets{}, snapshot.Options{})
	if err := m.Start(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(m.Stop)
	return m.Holder()
}

// kinds lists "kind subject" of the open findings.
func kinds(fs []store.SecurityFinding) []string {
	out := []string{}
	for _, f := range fs {
		if f.Status == store.FindingOpen {
			out = append(out, f.Kind+" "+f.SubjectID)
		}
	}
	slices.Sort(out)
	return out
}

func TestReplayedNormalUsageStaysQuiet(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"app", "batch", "web"} {
		e.normal(e.key(name, 90*day))
	}
	// A new key with modest traffic is learning and stays quiet too.
	fresh := e.key("fresh", 2*day)
	e.use(fresh, now.Add(-time.Hour), 200, "small", 500)
	if got := kinds(e.scan()); len(got) != 0 {
		t.Fatalf("findings on normal usage: %v", got)
	}
}

func TestReplayedPlantedProblemsAreFlagged(t *testing.T) {
	e := newEnv(t)
	last := now.Truncate(time.Hour).Add(-time.Hour) // 14:00 today
	steady := func(name string) store.VirtualKey {
		k := e.key(name, 90*day)
		e.normal(k)
		return k
	}
	spike, errs, refused, first := steady("spike"), steady("errors"), steady("refused"), steady("first")
	night := steady("night")
	e.use(spike, last, 200, "small", 3000) // $3, against about $0.06 normally
	e.use(errs, last, 502, "small", 60)
	e.use(refused, last, 403, "small", 60)
	e.use(first, last, 200, "brand-new", 1)
	e.use(night, now.Truncate(day).Add(3*time.Hour), 200, "small", 40)

	dormant := e.key("dormant", 90*day)
	e.use(dormant, now.Add(-25*day), 200, "small", 5)
	e.use(dormant, last, 200, "small", 5)
	fresh := e.key("fresh", 2*day)
	e.use(fresh, last, 200, "small", 6000) // over the fixed ceiling while learning

	got := e.scan()
	want := []string{
		"cost_spike " + spike.ID, "volume_spike " + spike.ID, "error_spike " + errs.ID,
		"refusal_spike " + refused.ID, "model_first_use " + first.ID, "unusual_hour " + night.ID,
		"dormant_key " + dormant.ID, "volume_spike " + fresh.ID,
	}
	slices.Sort(want)
	if have := kinds(got); !slices.Equal(have, want) {
		t.Fatalf("findings:\n%v\nwant:\n%v", have, want)
	}

	// A second scan changes nothing, and a dismissed finding stays dismissed.
	if err := e.st.SetSecurityFindingStatus(t.Context(), e.org, got[0].ID, store.FindingDismissed); err != nil {
		t.Fatal(err)
	}
	again := e.scan()
	if len(again) != len(got) || len(kinds(again)) != len(got)-1 {
		t.Fatalf("second scan: %d findings, %d open, want %d and %d", len(again), len(kinds(again)), len(got), len(got)-1)
	}
}

func TestSettingsChecksAndResolve(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	open := e.key("open", day)
	if err := e.st.DeleteBudget(ctx, store.ScopeKey, open.ID, store.PeriodMonthly); err != nil {
		t.Fatal(err)
	}
	e.policy(open.ID, `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`)
	idle := e.key("idle", 60*day)
	provider := func(slug, base string) store.Provider {
		p, err := e.st.CreateProvider(ctx, store.Provider{OrgID: e.org, Slug: slug, Type: "openai-compatible", Name: slug, BaseURL: base, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	remote := provider("remote", "http://llm.example.com/v1")
	provider("local", "http://localhost:11434/v1")
	safe := provider("safe", "https://api.example.com/v1")
	cred, err := e.st.CreateCredential(ctx, store.ProviderCredential{ProviderID: safe.ID, Ciphertext: "x", Weight: 1,
		Enabled: true, CreatedAt: now.Add(-100 * day), UpdatedAt: now.Add(-100 * day)})
	if err != nil {
		t.Fatal(err)
	}

	got := e.scan()
	want := []string{"credential_old " + cred.ID, "key_no_limits " + open.ID, "key_unused " + idle.ID, "provider_plain_http " + remote.ID}
	if have := kinds(got); !slices.Equal(have, want) {
		t.Fatalf("findings:\n%v\nwant:\n%v", have, want)
	}

	// Fixing a setting resolves its finding.
	remote.BaseURL = "https://llm.example.com/v1"
	if _, err := e.st.UpdateProvider(ctx, remote); err != nil {
		t.Fatal(err)
	}
	e.policy(open.ID, limited)
	if _, err := e.st.UpsertBudget(ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: e.org, Period: store.PeriodDaily, LimitNanoUSD: 1}); err != nil {
		t.Fatal(err)
	}
	want = []string{"credential_old " + cred.ID, "key_unused " + idle.ID}
	if have := kinds(e.scan()); !slices.Equal(have, want) {
		t.Fatalf("after fixing:\n%v\nwant:\n%v", have, want)
	}
}
