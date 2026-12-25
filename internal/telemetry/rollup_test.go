package telemetry

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/store"
)

var baseTime = time.Date(2026, 1, 1, 10, 0, 20, 0, time.UTC)

func testEvent(key string) Event {
	return Event{
		Time:         baseTime,
		KeyID:        key,
		ProviderSlug: "ollama",
		Model:        "llama3.2",
		Status:       200,
		Outcome:      OutcomeOK,
		Usage:        canonical.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5},
		Latency:      10 * time.Millisecond,
	}
}

func TestAddMapsEventToRollup(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Event)
		wantIn  int64
		wantOut int64
		wantCch int64
		wantLat int
		wantMs  int64
	}{
		{"tokens and cached", func(e *Event) {
			e.Usage = canonical.Usage{PromptTokens: 11, CompletionTokens: 7, CachedTokens: 4}
		}, 11, 7, 4, 0, 10},
		{"latency at the first bound", func(e *Event) { e.Latency = 50 * time.Millisecond }, 3, 2, 0, 0, 50},
		{"latency just past the first bound", func(e *Event) { e.Latency = 51 * time.Millisecond }, 3, 2, 0, 1, 51},
		{"latency at the last bound", func(e *Event) { e.Latency = 30000 * time.Millisecond }, 3, 2, 0, 8, 30000},
		{"latency past the last bound", func(e *Event) { e.Latency = 30001 * time.Millisecond }, 3, 2, 0, 9, 30001},
		{"sub-millisecond latency", func(e *Event) { e.Latency = 400 * time.Microsecond }, 3, 2, 0, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := testEvent("key1")
			ev.UserID, ev.TeamID = "usr1", "team1"
			ev.Time = time.Date(2026, 1, 1, 12, 34, 56, 789, time.FixedZone("x", 3600)) // 11:34:56 UTC
			tt.mutate(&ev)
			a := newAggregator()
			a.add(item{ev: ev}, 4, 100)
			rows := a.rollups()
			if len(rows) != 1 {
				t.Fatalf("rows = %d, want 1", len(rows))
			}
			r := rows[0]
			if r.Granularity != store.GranularityMinute {
				t.Errorf("granularity = %q", r.Granularity)
			}
			if want := time.Date(2026, 1, 1, 11, 34, 0, 0, time.UTC); !r.BucketStart.Equal(want) || r.BucketStart.Location() != time.UTC {
				t.Errorf("bucket = %v, want %v", r.BucketStart, want)
			}
			if r.KeyID != "key1" || r.UserID != "usr1" || r.TeamID != "team1" || r.Provider != "ollama" || r.Model != "llama3.2" || r.Status != 200 || r.Tag != "" {
				t.Errorf("dimensions = %+v", r)
			}
			if r.Requests != 1 || r.InputTokens != tt.wantIn || r.OutputTokens != tt.wantOut || r.CachedTokens != tt.wantCch || r.LatencyMsSum != tt.wantMs {
				t.Errorf("counters = %+v", r)
			}
			var want [10]int64
			want[tt.wantLat] = 1
			if r.LatencyBuckets != want {
				t.Errorf("latency buckets = %v, want %v", r.LatencyBuckets, want)
			}
			if r.CacheHits != 0 || r.CostNanoUSD != 0 {
				t.Errorf("cache hits and cost must stay 0 in WI-9: %+v", r)
			}
		})
	}
}

func TestAddClampsNegativeCounters(t *testing.T) {
	ev := testEvent("k")
	ev.Usage = canonical.Usage{PromptTokens: -5, CompletionTokens: -1, CachedTokens: -9}
	ev.Latency = -time.Second
	a := newAggregator()
	a.add(item{ev: ev}, 4, 100)
	r := a.rollups()[0]
	if r.InputTokens != 0 || r.OutputTokens != 0 || r.CachedTokens != 0 || r.LatencyMsSum != 0 || r.LatencyBuckets[0] != 1 {
		t.Errorf("negatives were not clamped: %+v", r)
	}
}

func TestRollupStatus(t *testing.T) {
	tests := []struct {
		name string
		ev   Event
		want int
	}{
		{"200 stays 200", Event{Status: 200, Outcome: OutcomeOK}, 200},
		{"401 stays 401", Event{Status: 401, Outcome: OutcomeError}, 401},
		{"client closed is 499", Event{Status: 0, Outcome: OutcomeClientClosed}, 499},
		{"stream error is 502", Event{Status: 200, Outcome: OutcomeStreamError}, 502},
		{"ok with status 0 stays 0", Event{Status: 0, Outcome: OutcomeOK}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rollupStatus(tt.ev); got != tt.want {
				t.Errorf("rollupStatus = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSliceTags(t *testing.T) {
	tags := map[string]string{"zeta": "1", "alpha": "2", "mid": "3", "": "x", "a=b": "y", "beta": "4", "gamma": "5"}
	want := []string{"alpha=2", "beta=4", "gamma=5", "mid=3"}
	for range 50 { // map iteration order is random; the result must not be
		if got := sliceTags(tags, 4); !reflect.DeepEqual(got, want) {
			t.Fatalf("sliceTags = %v, want %v", got, want)
		}
	}
	if got := sliceTags(tags, 2); !reflect.DeepEqual(got, []string{"alpha=2", "beta=4"}) {
		t.Errorf("capped sliceTags = %v", got)
	}
	if got := sliceTags(nil, 4); got != nil {
		t.Errorf("nil tags = %v, want nil", got)
	}
	if got := sliceTags(map[string]string{"k": "v=w"}, 4); !reflect.DeepEqual(got, []string{"k=v=w"}) {
		t.Errorf("value with = : %v", got)
	}
}

func TestTagPolicyTotalsAreNotDoubleCounted(t *testing.T) {
	ev := testEvent("k")
	a := newAggregator()
	a.add(item{ev: ev, tags: []string{"a=1", "b=2", "c=3"}}, 4, 100)
	rows := a.rollups()
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 1 total + 3 slices", len(rows))
	}
	var total, slices int
	var sumTotal int64
	for _, r := range rows {
		if r.Requests != 1 || r.InputTokens != 3 || r.OutputTokens != 2 {
			t.Errorf("row %q carries %+v, want one event's counters", r.Tag, r)
		}
		if r.Tag == "" {
			total++
			sumTotal += r.Requests
		} else {
			slices++
		}
	}
	if total != 1 || slices != 3 || sumTotal != 1 {
		t.Errorf("total rows = %d, slices = %d, sum of tag=\"\" requests = %d", total, slices, sumTotal)
	}
}

func TestAggregatorMerge(t *testing.T) {
	a, b := newAggregator(), newAggregator()
	slow := testEvent("k")
	slow.Latency = 300 * time.Millisecond
	a.add(item{ev: testEvent("k"), tags: []string{"t=1"}}, 4, 100)
	b.add(item{ev: slow, tags: []string{"t=1"}}, 4, 100)
	b.add(item{ev: testEvent("other")}, 4, 100)
	a.merge(b)
	if a.events != 3 {
		t.Errorf("events = %d, want 3", a.events)
	}
	if a.slices != 1 {
		t.Errorf("slices = %d, want 1", a.slices)
	}
	got := map[string]store.UsageRollup{}
	for _, r := range a.rollups() {
		got[fmt.Sprintf("%s/%s", r.KeyID, r.Tag)] = r
	}
	if len(got) != 3 {
		t.Fatalf("rows = %d, want 3: %v", len(got), got)
	}
	r := got["k/"]
	if r.Requests != 2 || r.InputTokens != 6 || r.OutputTokens != 4 || r.LatencyMsSum != 310 || r.LatencyBuckets[0] != 1 || r.LatencyBuckets[3] != 1 {
		t.Errorf("merged total row = %+v", r)
	}
	if s := got["k/t=1"]; s.Requests != 2 {
		t.Errorf("merged slice row = %+v", s)
	}
}

func TestAggregatorSliceCapDropsSlicesNotTotals(t *testing.T) {
	a := newAggregator()
	dropped := 0
	for i := range 10 {
		ev := testEvent(fmt.Sprintf("k%d", i))
		dropped += a.add(item{ev: ev, tags: []string{"t=1"}}, 4, 3)
	}
	if dropped != 7 {
		t.Errorf("dropped slices = %d, want 7", dropped)
	}
	var totals, slices int
	var requests int64
	for _, r := range a.rollups() {
		if r.Tag == "" {
			totals++
			requests += r.Requests
		} else {
			slices++
		}
	}
	if totals != 10 || requests != 10 || slices != 3 {
		t.Errorf("totals = %d (requests %d), slices = %d; want 10 (10), 3", totals, requests, slices)
	}
	// An existing slice row still accepts counters past the cap.
	if d := a.add(item{ev: testEvent("k0"), tags: []string{"t=1"}}, 4, 3); d != 0 {
		t.Errorf("existing slice row refused: dropped = %d", d)
	}
}
