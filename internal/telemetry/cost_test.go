package telemetry

import (
	"fmt"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func TestAddSumsCost(t *testing.T) {
	a := newAggregator()
	for _, c := range []int64{1500, 2500} {
		ev := testEvent("k")
		ev.CostNanoUSD, ev.Priced = c, true
		a.add(item{ev: ev, tags: []string{"team=x"}}, 4, 100)
	}
	rows := a.rollups()
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want total + one slice", len(rows))
	}
	for _, r := range rows {
		if r.CostNanoUSD != 4000 {
			t.Errorf("tag %q cost = %d, want 4000", r.Tag, r.CostNanoUSD)
		}
	}
}

func TestAddClampsNegativeCost(t *testing.T) {
	a := newAggregator()
	ev := testEvent("k")
	ev.CostNanoUSD = -7
	a.add(item{ev: ev}, 4, 100)
	if got := a.rollups()[0].CostNanoUSD; got != 0 {
		t.Fatalf("cost = %d, want 0", got)
	}
}

func TestAggregatorMergeAddsCost(t *testing.T) {
	a, b := newAggregator(), newAggregator()
	ev := testEvent("k")
	ev.CostNanoUSD = 10
	a.add(item{ev: ev}, 4, 100)
	ev.CostNanoUSD = 32
	b.add(item{ev: ev}, 4, 100)
	a.merge(b)
	if got := a.rollups()[0].CostNanoUSD; got != 42 {
		t.Fatalf("cost = %d, want 42", got)
	}
}

func TestStatsCountUnpricedEvents(t *testing.T) {
	p := startPipe(t, newFakeStore(), Options{FlushInterval: time.Hour})
	unpriced := testEvent("k")
	unpriced.UsageSource = UsageProvider
	priced := unpriced
	priced.Priced = true
	none := testEvent("k")
	none.UsageSource = UsageNone
	p.Emit(unpriced)
	p.Emit(priced)
	p.Emit(none)
	if got := p.Stats().UnpricedEvents; got != 1 {
		t.Fatalf("UnpricedEvents = %d, want 1", got)
	}
}

func TestPipelineRollupsCarryCost(t *testing.T) {
	st := openStore(t)
	p := startPipe(t, st, Options{FlushInterval: time.Hour})
	emit := func(minute int, cost int64) {
		ev := testEvent("k")
		ev.Time = baseTime.Add(time.Duration(minute) * time.Minute)
		ev.CostNanoUSD, ev.Priced = cost, true
		ev.Tags = map[string]string{"team": "x"}
		p.Emit(ev)
	}
	emit(0, 100)
	emit(0, 200)
	emit(1, 1000)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	emit(0, 5)
	emit(1, 7)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListUsageRollups(t.Context(), store.RollupFilter{Granularity: store.GranularityMinute})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, r := range rows {
		got[fmt.Sprintf("%d|%s", r.BucketStart.Unix(), r.Tag)] = r.CostNanoUSD
	}
	m0 := baseTime.Truncate(time.Minute).Unix()
	m1 := baseTime.Add(time.Minute).Truncate(time.Minute).Unix()
	want := map[string]int64{
		fmt.Sprintf("%d|", m0): 305, fmt.Sprintf("%d|team=x", m0): 305,
		fmt.Sprintf("%d|", m1): 1007, fmt.Sprintf("%d|team=x", m1): 1007,
	}
	if len(got) != len(want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s cost = %d, want %d", k, got[k], w)
		}
	}
}
