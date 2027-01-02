package headroom

import (
	"context"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/credpool"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var start = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

// call sends one watched request with credential cred and gets h back.
func call(t *testing.T, tr *Tracker, cred string, h http.Header) {
	t.Helper()
	rt := tr.Transport(roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(""))}, nil
	}))
	c := &credpool.Choice{}
	ctx := Watch(credpool.WithChoice(context.Background(), c), "prov", "m")
	c.ID = cred
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func header(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func leaf(creds ...string) *router.Leaf {
	p := &snapshot.Provider{ID: "prov"}
	for _, c := range creds {
		p.Credentials = append(p.Credentials, snapshot.Credential{ID: c})
	}
	return &router.Leaf{Provider: p, Model: &snapshot.Model{UpstreamID: "m"}}
}

func TestHeaderRoom(t *testing.T) {
	for _, tc := range []struct {
		name  string
		h     http.Header
		want  float64
		known bool
		// after is how long the counts are believed.
		after time.Duration
	}{
		{"openai", header("x-ratelimit-limit-requests", "100", "x-ratelimit-remaining-requests", "40", "x-ratelimit-reset-requests", "6m0s",
			"x-ratelimit-limit-tokens", "1000", "x-ratelimit-remaining-tokens", "900", "x-ratelimit-reset-tokens", "20ms"), 0.4, true, time.Minute},
		{"anthropic", header("anthropic-ratelimit-requests-limit", "10", "anthropic-ratelimit-requests-remaining", "3",
			"anthropic-ratelimit-requests-reset", start.Add(10*time.Second).Format(time.RFC3339)), 0.3, true, 10 * time.Second},
		{"anthropic input tokens", header("anthropic-ratelimit-input-tokens-limit", "200", "anthropic-ratelimit-input-tokens-remaining", "20"), 0.1, true, time.Minute},
		{"reset in seconds", header("x-ratelimit-limit-tokens", "10", "x-ratelimit-remaining-tokens", "5", "x-ratelimit-reset-tokens", "2.5"), 0.5, true, 2500 * time.Millisecond},
		{"bad reset ignored", header("x-ratelimit-limit-tokens", "10", "x-ratelimit-remaining-tokens", "5", "x-ratelimit-reset-tokens", "-5s"), 0.5, true, time.Minute},
		{"NaN reset ignored", header("x-ratelimit-limit-tokens", "10", "x-ratelimit-remaining-tokens", "5", "x-ratelimit-reset-tokens", "NaN"), 0.5, true, time.Minute},
		{"negative", header("x-ratelimit-limit-requests", "100", "x-ratelimit-remaining-requests", "-1"), 1, false, 0},
		{"NaN", header("x-ratelimit-limit-requests", "NaN", "x-ratelimit-remaining-requests", "NaN"), 1, false, 0},
		{"huge", header("x-ratelimit-limit-requests", "9999999999999999999999", "x-ratelimit-remaining-requests", "1"), 1, false, 0},
		{"above the bound", header("x-ratelimit-limit-requests", "2000000000000", "x-ratelimit-remaining-requests", "1"), 1, false, 0},
		{"remaining above limit", header("x-ratelimit-limit-requests", "10", "x-ratelimit-remaining-requests", "11"), 1, false, 0},
		{"zero limit", header("x-ratelimit-limit-requests", "0", "x-ratelimit-remaining-requests", "0"), 1, false, 0},
		{"long value", header("x-ratelimit-limit-requests", strings.Repeat("0", 80)+"10", "x-ratelimit-remaining-requests", "1"), 1, false, 0},
		{"none", header(), 1, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := start
			tr := New(Options{Now: func() time.Time { return now }})
			call(t, tr, "", tc.h)
			room, known := tr.Room(leaf())
			if known != tc.known || math.Abs(room-tc.want) > 1e-9 {
				t.Fatalf("room = %v %v, want %v %v", room, known, tc.want, tc.known)
			}
			if !tc.known {
				return
			}
			now = start.Add(tc.after - time.Millisecond)
			if _, known := tr.Room(leaf()); !known {
				t.Error("stale too early")
			}
			now = start.Add(tc.after)
			if room, known := tr.Room(leaf()); known || room != 1 {
				t.Errorf("stale counts still believed: %v", room)
			}
		})
	}
}

// Requests sent since the reply come off the remaining requests, and the best
// key decides.
func TestStartedAndBestKey(t *testing.T) {
	tr := New(Options{Now: func() time.Time { return start }})
	requests := func(left string) http.Header {
		return header("x-ratelimit-limit-requests", "10", "x-ratelimit-remaining-requests", left)
	}
	call(t, tr, "c1", requests("5"))
	call(t, tr, "c1", header()) // in flight, or a reply without counts
	call(t, tr, "c1", header())
	if room, _ := tr.Room(leaf("c1")); math.Abs(room-0.3) > 1e-9 {
		t.Errorf("room = %v, want 0.3", room)
	}
	if _, known := tr.Room(leaf("c1", "c2")); known {
		t.Error("an unseen key must leave the room unknown")
	}
	call(t, tr, "c2", requests("9"))
	if room, _ := tr.Room(leaf("c1", "c2")); math.Abs(room-0.9) > 1e-9 {
		t.Errorf("best key = %v, want 0.9", room)
	}
}

func TestUnwatchedAndTableBound(t *testing.T) {
	tr := New(Options{Now: func() time.Time { return start }})
	rt := tr.Transport(roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{Header: header("x-ratelimit-limit-requests", "10", "x-ratelimit-remaining-requests", "0"), Body: http.NoBody}, nil
	}))
	r, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://upstream.test", nil)
	if _, err := rt.RoundTrip(r); err != nil { //nolint:bodyclose // http.NoBody
		t.Fatal(err)
	}
	if len(tr.headers.m) != 0 {
		t.Error("a call Watch did not mark was read")
	}
	for i := range maxEntries + 100 {
		call(t, tr, strconv.Itoa(i), header("x-ratelimit-limit-requests", "10", "x-ratelimit-remaining-requests", "1"))
	}
	if n := len(tr.headers.m); n != maxEntries {
		t.Errorf("entries = %d, want %d", n, maxEntries)
	}
	// Stale entries make way.
	later := start.Add(time.Hour)
	tr.now = func() time.Time { return later }
	call(t, tr, "new", header("x-ratelimit-limit-requests", "10", "x-ratelimit-remaining-requests", "1"))
	if n := len(tr.headers.m); n != 1 {
		t.Errorf("entries after sweep = %d", n)
	}
}

func TestAssess(t *testing.T) {
	now := start
	today := now.Truncate(day)
	c := store.ProviderCommitment{Kind: store.CommitmentPromised, AmountNanoUSD: 1000,
		StartsAt: today.Add(-30 * day), EndsAt: now.Add(10 * day)}
	// spend is cost a day on the last n days.
	spend := func(n int, cost int64) []store.ProviderCost {
		var out []store.ProviderCost
		for i := range n {
			out = append(out, store.ProviderCost{KeyID: "k", Day: today.Add(-time.Duration(i) * day), CostNanoUSD: cost})
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		kind  store.CommitmentKind
		amt   int64
		prior int64
		costs []store.ProviderCost
		used  int64
		pace  bool
		warn  []string
	}{
		{"two days give no pace", store.CommitmentPromised, 1000, 0, spend(2, 10), 20, false, []string{}},
		{"under used", store.CommitmentPromised, 1000, 0, spend(3, 10), 30, true, []string{WarnUnderUsed}},
		// 70 over 6.5 days is 10 a day: 170 by the end.
		{"exactly on pace", store.CommitmentPromised, 170, 0, spend(7, 10), 70, true, []string{}},
		{"used before counts", store.CommitmentPromised, 1000, 990, spend(3, 10), 1020, true, []string{}},
		{"credit 90 percent", store.CommitmentCredit, 1000, 900, nil, 900, false, []string{WarnNearlyUsed}},
		{"credit just under", store.CommitmentCredit, 1000, 899, nil, 899, false, []string{}},
		{"credit runs out", store.CommitmentCredit, 1000, 500, spend(7, 60), 920, true, []string{WarnNearlyUsed}},
		{"pace runs out", store.CommitmentCredit, 1000, 0, spend(7, 60), 420, true, []string{WarnRunsOut}},
		{"pace lasts", store.CommitmentCredit, 1000, 0, spend(3, 10), 30, true, []string{}},
	} {
		v := c
		v.Kind, v.AmountNanoUSD, v.UsedBeforeNanoUSD = tc.kind, tc.amt, tc.prior
		s := assess(v, tc.costs, now)
		if s.UsedNanoUSD != tc.used || (s.PerDayNanoUSD > 0) != tc.pace || !slices.Equal(s.Warnings, tc.warn) {
			t.Errorf("%s: used %d pace %d warnings %v, want %d %v %v", tc.name, s.UsedNanoUSD, s.PerDayNanoUSD, s.Warnings, tc.used, tc.pace, tc.warn)
		}
		// Before the start and from the end on there is nothing to warn about.
		for _, at := range []time.Time{v.StartsAt.Add(-time.Second), v.EndsAt} {
			if got := assess(v, tc.costs, at); len(got.Warnings) != 0 {
				t.Errorf("%s at %s: warnings %v", tc.name, at, got.Warnings)
			}
		}
	}
}

// Commitment is true until the amount or the end date, reading the rollups.
func TestRefreshCommitment(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var provs [2]store.Provider
	var keys [2]store.VirtualKey
	for i, slug := range []string{"acme", "other"} {
		o, err := st.CreateOrg(ctx, store.Org{Slug: slug, Name: slug})
		must(err)
		provs[i], err = st.CreateProvider(ctx, store.Provider{OrgID: o.ID, Slug: "p", Type: "openai-compatible", Name: "p", BaseURL: "https://p.test", Enabled: true})
		must(err)
		keys[i], err = st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: o.ID, Name: "k", KeyHash: slug, KeyPrefix: "gw"})
		must(err)
	}
	now := start
	_, err = st.SetProviderCommitment(ctx, store.ProviderCommitment{ProviderID: provs[0].ID, Kind: store.CommitmentCredit,
		AmountNanoUSD: 100, UsedBeforeNanoUSD: 40, StartsAt: start.Add(-day), EndsAt: start.Add(day)})
	must(err)
	spend := func(key string, cost int64) {
		must(st.UpsertUsageRollups(ctx, []store.UsageRollup{{Granularity: store.GranularityMinute, BucketStart: start,
			KeyID: key, Provider: "p", Status: 200, Requests: 1, CostNanoUSD: cost}}))
	}
	tr := New(Options{Store: st, Now: func() time.Time { return now }})
	live := func() bool {
		t.Helper()
		must(tr.Refresh(ctx))
		_, ok := tr.Commitment(provs[0].ID)
		return ok
	}
	spend(keys[1].ID, 500) // another org's provider of the same slug
	spend(keys[0].ID, 59)
	if !live() {
		t.Fatal("99 of 100 used: still live")
	}
	now = start.Add(day - time.Second)
	if _, ok := tr.Commitment(provs[0].ID); !ok {
		t.Error("ended before its end date")
	}
	now = start.Add(day)
	if _, ok := tr.Commitment(provs[0].ID); ok {
		t.Error("still live at its end date, before any refresh")
	}
	now = start.Add(time.Minute)
	spend(keys[0].ID, 1)
	if live() {
		t.Error("used up: still live")
	}
}

// costCounter counts the reads of provider costs.
type costCounter struct {
	store.Store
	n int
	// later moves UpdatedAt on, as a write in a later millisecond would.
	later time.Duration
}

func (c *costCounter) ListProviderCommitments(ctx context.Context) ([]store.ProviderCommitment, error) {
	list, err := c.Store.ListProviderCommitments(ctx)
	for i := range list {
		list[i].UpdatedAt = list[i].UpdatedAt.Add(c.later)
	}
	return list, err
}

func (c *costCounter) ListProviderCosts(ctx context.Context, provider string, from, to time.Time) ([]store.ProviderCost, error) {
	c.n++
	return c.Store.ListProviderCosts(ctx, provider, from, to)
}

// The use of an unchanged commitment is read once a minute; a changed one at
// once.
func TestRefreshReadsUsageSparingly(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	o, err := db.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.CreateProvider(ctx, store.Provider{OrgID: o.ID, Slug: "p", Type: "openai-compatible", Name: "p", BaseURL: "https://p.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	c := store.ProviderCommitment{ProviderID: p.ID, Kind: store.CommitmentCredit, AmountNanoUSD: 100,
		StartsAt: start.Add(-day), EndsAt: start.Add(day)}
	set := func() {
		t.Helper()
		if _, err := db.SetProviderCommitment(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	set()
	st := &costCounter{Store: db}
	now := start
	tr := New(Options{Store: st, Now: func() time.Time { return now }})
	refresh := func(after time.Duration, reads int, live bool) {
		t.Helper()
		now = start.Add(after)
		if err := tr.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		if _, ok := tr.Commitment(p.ID); st.n != reads || ok != live {
			t.Errorf("at %s: reads %d live %v, want %d %v", after, st.n, ok, reads, live)
		}
	}
	refresh(0, 1, true)
	refresh(10*time.Second, 1, true)
	refresh(59*time.Second, 1, true)
	refresh(time.Minute, 2, true)
	c.UsedBeforeNanoUSD = 100
	set()
	st.later = time.Second
	refresh(70*time.Second, 3, false)
	refresh(80*time.Second, 3, false)
}
