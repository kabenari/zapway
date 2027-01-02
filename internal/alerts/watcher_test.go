package alerts

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/gwerr"
)

func TestWatcherRaisesEachKind(t *testing.T) {
	f := newHubFix(t)
	ctx := t.Context()
	h := NewHub(f.o)
	f.hook(h, "/all", Change{Kinds: &[]string{KindProviderDown, KindErrorRate, KindPolicyRequest, KindBenchmark, KindSecurity}})
	prov, err := f.st.CreateProvider(ctx, store.Provider{OrgID: f.org.ID, Slug: "oa", Type: "openai", Name: "OpenAI", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.CreateModel(ctx, store.Model{ProviderID: prov.ID, Name: "m", UpstreamID: "gpt", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	key, err := f.st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: f.org.ID, Name: "ci", KeyHash: "h", KeyPrefix: "gw-h"})
	if err != nil {
		t.Fatal(err)
	}

	breaker := router.NewBreaker(router.BreakerOptions{Now: f.clock.now})
	leaf := &router.Leaf{Slug: "oa/m", Provider: &snapshot.Provider{ID: prov.ID, OrgID: f.org.ID, Slug: "oa"},
		Model: &snapshot.Model{UpstreamID: "gpt"}}
	for range 5 {
		breaker.Report(leaf, &gwerr.Error{Kind: gwerr.KindUpstream})
	}

	rollup := func(status int, n int64) {
		t.Helper()
		err := f.st.UpsertUsageRollups(ctx, []store.UsageRollup{{Granularity: store.GranularityMinute,
			BucketStart: f.clock.now().Add(-time.Minute), KeyID: key.ID, Provider: "oa", Model: "m", Status: status, Requests: n}})
		if err != nil {
			t.Fatal(err)
		}
	}
	rollup(200, 15)
	rollup(500, 5)

	policy, err := f.st.CreateLimitPolicy(ctx, store.LimitPolicy{OrgID: f.org.ID, Name: "p", BudgetMode: store.BudgetPerKey})
	if err != nil {
		t.Fatal(err)
	}
	req, err := f.st.CreatePolicyRequest(ctx, store.PolicyRequest{OrgID: f.org.ID, KeyID: key.ID, PolicyID: policy.ID,
		Reason: "private reason", Status: store.RequestPending})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.SaveSecurityFinding(ctx, store.SecurityFinding{OrgID: f.org.ID, DedupKey: "d", Kind: "spike",
		Severity: store.SeverityHigh, Title: "Usage spike", FirstSeen: f.clock.now(), LastSeen: f.clock.now()}); err != nil {
		t.Fatal(err)
	}

	w := NewWatcher(WatcherOptions{Store: f.st, Hub: h, Circuits: breaker, Now: f.clock.now})
	scan := func() []string {
		t.Helper()
		if err := w.Scan(ctx); err != nil {
			t.Fatal(err)
		}
		dispatch(t, h)
		var kinds []string
		for _, r := range f.history() {
			kinds = append(kinds, r.Kind)
		}
		slices.Sort(kinds)
		return kinds
	}
	// 5 of 20 requests failed, which is 25%.
	want := []string{KindErrorRate, KindPolicyRequest, KindProviderDown, KindSecurity}
	if got := scan(); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if got := scan(); !slices.Equal(got, want) {
		t.Fatalf("a second scan = %v", got)
	}
	all := strings.Join(f.sink.bodies("/all"), "\n")
	if !strings.Contains(all, "gpt") || strings.Contains(all, "private reason") {
		t.Fatalf("sent %s", all)
	}

	// Decided and recovered: the problems end once unseen.
	breaker.Report(leaf, nil)
	req.Status = store.RequestRejected
	if err := f.st.DecidePolicyRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	for range 8 {
		f.clock.add(time.Minute)
		scan()
		if err := h.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	open, err := f.st.ListOpenAlertEvents(ctx)
	if err != nil || len(open) != 2 { // the finding, and the error rate still in its window
		t.Fatalf("open = %+v, %v", open, err)
	}
}
