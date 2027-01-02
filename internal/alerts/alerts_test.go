package alerts

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

type recorder struct {
	mu   sync.Mutex
	name string
	got  []Alert
	fail bool
}

func (r *recorder) Name() string { return cmp.Or(r.name, "recorder") }

func (r *recorder) Send(_ context.Context, a Alert) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail {
		return errors.New("down")
	}
	r.got = append(r.got, a)
	return nil
}

// take returns what was sent since the last call.
func (r *recorder) take() []Alert {
	r.mu.Lock()
	defer r.mu.Unlock()
	got := r.got
	r.got = nil
	return got
}

var now = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

var tomorrow = time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)

const usd = int64(1e9)

type fixture struct {
	t    *testing.T
	st   store.Store
	org  store.Org
	key  store.VirtualKey
	now  time.Time
	rec  *recorder
	opts Options
	// server are the channels set on the server; hub sends to them.
	server []Sender
	hub    *Hub
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &fixture{t: t, st: st, now: now, rec: &recorder{}}
	f.org = must(t)(st.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"}))
	k, err := st.CreateVirtualKey(t.Context(), store.VirtualKey{OrgID: f.org.ID, Name: "ci", KeyHash: "h1", KeyPrefix: "gw-h1"})
	if err != nil {
		t.Fatal(err)
	}
	f.key = k
	f.opts = Options{Store: st, Now: func() time.Time { return f.now }}
	f.serve(f.rec)
	return f
}

// serve makes a hub with these channels set on the server.
func (f *fixture) serve(s ...Sender) {
	f.server = s
	f.hub = NewHub(HubOptions{Store: f.st, Server: s, Now: f.opts.Now, Logger: f.opts.Logger})
	if f.opts.Now == nil {
		f.hub.o.Now = func() time.Time { return f.now }
	}
	f.opts.Hub = f.hub
}

func must(t *testing.T) func(store.Org, error) store.Org {
	return func(o store.Org, err error) store.Org {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
}

// spend sets a budget of $10 to the given spend in the period ending at reset.
func (f *fixture) spend(scope store.ScopeType, id string, period store.Period, spent int64, reset time.Time) {
	f.t.Helper()
	ctx := f.t.Context()
	if _, err := f.st.UpsertBudget(ctx, store.Budget{ScopeType: scope, ScopeID: id, Period: period, LimitNanoUSD: 10 * usd}); err != nil {
		f.t.Fatal(err)
	}
	err := f.st.SaveBudgetSpend(ctx, []store.BudgetSpend{{ScopeType: scope, ScopeID: id, Period: period, SpentNanoUSD: spent, ResetAt: reset}})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) scan(al *Alerter) []Alert {
	f.t.Helper()
	if err := al.Scan(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	dispatch(f.t, f.hub)
	return f.rec.take()
}

func wantThresholds(t *testing.T, got []Alert, want ...int) {
	t.Helper()
	var at []int
	for _, a := range got {
		at = append(at, a.Threshold)
	}
	if !slices.Equal(at, want) {
		t.Fatalf("alerts %+v at %v%%, want %v%%", got, at, want)
	}
}

func TestOncePerThresholdPerPeriod(t *testing.T) {
	f := newFixture(t)
	al := New(f.opts)
	for _, step := range []struct {
		spent int64
		want  []int
	}{
		{4_999_999_999, nil}, {5 * usd, []int{50}}, {6 * usd, nil}, {8 * usd, []int{80}},
		{10 * usd, []int{100}}, {12 * usd, nil},
	} {
		f.spend(store.ScopeKey, f.key.ID, store.PeriodDaily, step.spent, tomorrow)
		wantThresholds(t, f.scan(al), step.want...)
		wantThresholds(t, f.scan(al)) // a second scan repeats nothing
	}
	// A restart remembers what was sent.
	wantThresholds(t, f.scan(New(f.opts)))

	// The next period starts over.
	f.now = tomorrow.Add(time.Hour)
	wantThresholds(t, f.scan(al)) // the old period's spend is not reported again
	f.spend(store.ScopeKey, f.key.ID, store.PeriodDaily, 5*usd, tomorrow.AddDate(0, 0, 1))
	got := f.scan(al)
	wantThresholds(t, got, 50)
	want := `Budget alert: the daily budget of key "ci" reached 50%: $5 spent of $10, resets 2026-03-03 00:00 UTC.`
	if got[0].Text != want || got[0].OrgID != f.org.ID || got[0].Name != "ci" {
		t.Fatalf("alert = %+v\nwant text %s", got[0], want)
	}
}

func TestSeveralThresholdsAtOnceSendOne(t *testing.T) {
	f := newFixture(t)
	al := New(f.opts)
	f.spend(store.ScopeKey, f.key.ID, store.PeriodTotal, 11*usd, time.Time{})
	wantThresholds(t, f.scan(al), 100)
	wantThresholds(t, f.scan(New(f.opts)))
}

func TestEveryScope(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	team, err := f.st.CreateTeam(ctx, store.Team{OrgID: f.org.ID, Slug: "core", Name: "Core"})
	if err != nil {
		t.Fatal(err)
	}
	sa, err := f.st.CreateServiceAccount(ctx, store.ServiceAccount{OrgID: f.org.ID, TeamID: team.ID, Name: "bot"})
	if err != nil {
		t.Fatal(err)
	}
	prov, err := f.st.CreateProvider(ctx, store.Provider{OrgID: f.org.ID, Slug: "azure", Type: "azure_openai", Name: "Azure", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	shared, err := f.st.CreateSharedBudget(ctx, store.SharedBudget{OrgID: f.org.ID, Name: "pool"})
	if err != nil {
		t.Fatal(err)
	}
	limited, err := f.st.CreateSharedBudget(ctx, store.SharedBudget{OrgID: f.org.ID, Name: "azure pool", ProviderID: &prov.ID})
	if err != nil {
		t.Fatal(err)
	}
	f.spend(store.ScopeKey, f.key.ID, store.PeriodMonthly, 8*usd, tomorrow)
	f.spend(store.ScopeServiceAccount, sa.ID, store.PeriodMonthly, 8*usd, tomorrow)
	f.spend(store.ScopeTeam, team.ID, store.PeriodMonthly, 8*usd, tomorrow)
	f.spend(store.ScopeOrg, f.org.ID, store.PeriodMonthly, 8*usd, tomorrow)
	f.spend(store.ScopeShared, shared.ID, store.PeriodMonthly, 8*usd, tomorrow)
	f.spend(store.ScopeShared, limited.ID, store.PeriodMonthly, 8*usd, tomorrow)

	names := map[string]string{}
	for _, a := range f.scan(New(f.opts)) {
		if a.Threshold != 80 || a.OrgID != f.org.ID {
			t.Fatalf("alert = %+v", a)
		}
		names[a.Name] = a.Scope + " " + a.Provider
	}
	want := map[string]string{"ci": "key ", "bot": "service_account ", "Core": "team ", "Acme": "org ", "pool": "shared ", "azure pool": "shared azure"}
	for name, w := range want {
		if names[name] != w {
			t.Errorf("%s: got %q, want %q (all: %v)", name, names[name], w, names)
		}
	}
}

func TestFailedDeliveryIsRetried(t *testing.T) {
	f := newFixture(t)
	f.spend(store.ScopeKey, f.key.ID, store.PeriodDaily, 5*usd, tomorrow)
	al := New(f.opts)
	f.rec.fail = true
	wantThresholds(t, f.scan(al))
	f.rec.fail = false
	f.now = f.now.Add(10 * time.Second) // the first retry
	wantThresholds(t, f.scan(al), 50)

	// One channel up is enough: nothing is sent twice for the sake of the other.
	down := &recorder{name: "down", fail: true}
	f.serve(down, f.rec)
	f.spend(store.ScopeKey, f.key.ID, store.PeriodDaily, 8*usd, tomorrow)
	al = New(f.opts)
	wantThresholds(t, f.scan(al), 80)
	down.fail = false
	wantThresholds(t, f.scan(al))
	wantThresholds(t, down.take())
}

// Strict enforcement refuses before spend reaches the limit; the refusal of a
// real admitter is what raises the 100% alert.
func TestStrictRefusalRaisesFullAlert(t *testing.T) {
	f := newFixture(t)
	f.spend(store.ScopeKey, f.key.ID, store.PeriodDaily, 9_999_999_000, tomorrow)

	mgr := snapshot.NewManager(f.st, nil, snapshot.Options{})
	if err := mgr.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()
	adm := policy.NewAdmitter(policy.AdmitterOptions{Now: f.opts.Now})
	f.opts.Refusals = adm
	al := New(f.opts)
	wantThresholds(t, f.scan(al), 80)

	snap := mgr.Holder().Current()
	key, ok := snap.KeyByID(f.key.ID)
	if !ok {
		t.Fatal("key not in snapshot")
	}
	_, err := adm.Admit(policy.AdmitRequest{
		Snap: snap, Key: key, InputTokens: 1000, RequestedOutput: 100,
		Rates: []pricing.Rates{pricing.NewRates(usd, usd)},
		Eff:   policy.Merge(policy.ScopedBody{Scope: store.ScopeKey, Body: policy.Body{BudgetEnforcement: "strict"}}),
	})
	if !errors.Is(err, policy.ErrBudgetExhausted) {
		t.Fatalf("Admit = %v, want budget exhausted", err)
	}
	got := f.scan(al)
	wantThresholds(t, got, 100)
	if !got[0].Refusing {
		t.Fatalf("alert = %+v, want Refusing", got[0])
	}
	wantThresholds(t, f.scan(al))
}

func TestStartStop(t *testing.T) {
	f := newFixture(t)
	f.spend(store.ScopeKey, f.key.ID, store.PeriodDaily, 5*usd, tomorrow)
	f.opts.Interval = time.Millisecond
	al := New(f.opts)
	al.Start(t.Context())
	f.hub.Start(t.Context())
	defer f.hub.Stop()
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.rec.mu.Lock()
		n := len(f.rec.got)
		f.rec.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	al.Stop()
	wantThresholds(t, f.rec.take(), 50)
}

// With no channel, nothing is claimed, so a channel added later is still told.
func TestNothingClaimedWithoutAChannel(t *testing.T) {
	f := newFixture(t)
	f.spend(store.ScopeKey, f.key.ID, store.PeriodDaily, 5*usd, tomorrow)
	f.serve()
	wantThresholds(t, f.scan(New(f.opts)))
	f.serve(f.server...)
	rec := &recorder{name: "slack"}
	f.serve(rec)
	wantThresholds(t, f.scan(New(f.opts)))
	if got := rec.got; len(got) != 1 || got[0].Threshold != 50 {
		t.Fatalf("sent %+v, want the 50%% alert", got)
	}
}
