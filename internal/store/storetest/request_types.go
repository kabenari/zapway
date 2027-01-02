package storetest

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func requestTypeStore(t *testing.T, e *env) {
	b := e.base()
	_, err := e.s.GetRequestTypeSettings(e.ctx, b.org.ID)
	eq(t, "no settings", errors.Is(err, store.ErrNotFound), true)

	changes := e.s.Changes(e.ctx)
	want := store.RequestTypeSettings{OrgID: b.org.ID, Model: "p/m", Backup: "q/m", PayKeyID: "key_pay", Share: 25,
		KeyIDs: []string{"key_1"}, PolicyIDs: []string{}, DailyCapNanoUSD: 100,
		Answers: store.RequestAnswers{Difficulty: []store.RequestAnswer{{Value: "easy", Description: "d"}}, Kinds: []store.RequestAnswer{{Value: "code"}}},
		Compare: map[string]string{"easy": "p/s"}}
	got := must(e.s.PutRequestTypeSettings(e.ctx, want))
	select {
	case <-changes:
	case <-time.After(5 * time.Second):
		t.Error("saving settings signalled no change")
	}
	want.UpdatedAt = got.UpdatedAt
	eq(t, "saved", reflect.DeepEqual(got, want), true)
	want.Enabled, want.Share = true, 100
	must(e.s.PutRequestTypeSettings(e.ctx, want))
	all := must(e.s.ListRequestTypeSettings(e.ctx))
	eq(t, "one row per org", len(all), 1)
	eq(t, "enabled", all[0].Enabled, true)
	eq(t, "share", all[0].Share, 100)

	at := epoch.Add(time.Hour)
	for i := range 3 {
		ok(e.s.AddRequestLabel(e.ctx, store.RequestLabel{OrgID: b.org.ID, CreatedAt: at.Add(time.Duration(i/2) * time.Second),
			KeyID: "key_1", Status: store.LabelLabelled, Difficulty: "easy", DifficultyConfidence: 0.75, CostNanoUSD: 7}))
	}
	page := must(e.s.ListRequestLabels(e.ctx, b.org.ID, epoch, "", at.Add(time.Hour), 2))
	eq(t, "first page", len(page), 2)
	eq(t, "confidence", page[0].DifficultyConfidence, 0.75)
	rest := must(e.s.ListRequestLabels(e.ctx, b.org.ID, page[1].CreatedAt, page[1].ID, at.Add(time.Hour), 2))
	eq(t, "second page", len(rest), 1)
	eq(t, "until is exclusive", len(must(e.s.ListRequestLabels(e.ctx, b.org.ID, epoch, "", at, 9))), 0)
	eq(t, "another org", len(must(e.s.ListRequestLabels(e.ctx, "org_other", epoch, "", at.Add(time.Hour), 9))), 0)
	eq(t, "pruned", must(e.s.PruneRequestTypes(e.ctx, at.Add(time.Second))), int64(2))

	// Two workers at once never pass the cap.
	var wg sync.WaitGroup
	results := make(chan bool, 40)
	for range 2 {
		wg.Go(func() {
			for range 20 {
				got, err := e.s.ReserveRequestTypeSpend(e.ctx, b.org.ID, "2025-01-02", 7, 100)
				if err != nil {
					t.Error(err)
				}
				results <- got
			}
		})
	}
	wg.Wait()
	close(results)
	n := 0
	for v := range results {
		if v {
			n++
		}
	}
	eq(t, "reservations", n, 14)
	eq(t, "spent", must(e.s.GetRequestTypeSpend(e.ctx, b.org.ID, "2025-01-02")), int64(98))
	ok(e.s.SettleRequestTypeSpend(e.ctx, b.org.ID, "2025-01-02", -7))
	eq(t, "given back", must(e.s.GetRequestTypeSpend(e.ctx, b.org.ID, "2025-01-02")), int64(91))
	eq(t, "another day", must(e.s.ReserveRequestTypeSpend(e.ctx, b.org.ID, "2025-01-03", 100, 100)), true)
	eq(t, "over the cap", must(e.s.ReserveRequestTypeSpend(e.ctx, b.org.ID, "2025-01-04", 101, 100)), false)
	eq(t, "no spend", must(e.s.GetRequestTypeSpend(e.ctx, b.org.ID, "2025-01-09")), int64(0))
}

func routePickStore(t *testing.T, e *env) {
	b := e.base()
	at := epoch.Add(time.Hour)
	for i := range 20 {
		p := store.RoutePick{OrgID: b.org.ID, CreatedAt: at.Add(time.Duration(i) * time.Second), ConfigID: "cfg_1", KeyID: "key_1",
			Reason: "labelled", Target: "small", LabelModel: "d/m", LabelCostNanoUSD: 3, LabelMillis: int64(20 - i),
			DifficultyConfidence: 0.75, TraceID: "trace"}
		if i >= 18 {
			p.Reason, p.Target, p.LabelModel, p.LabelCostNanoUSD, p.LabelMillis = "off_share", "mid", "", 0, 0
		}
		ok(e.s.AddRoutePick(e.ctx, p))
	}
	ok(e.s.AddRoutePick(e.ctx, store.RoutePick{OrgID: b.org.ID, CreatedAt: at, ConfigID: "cfg_2", KeyID: "key_1", Reason: "held", Target: "x"}))

	list := must(e.s.ListRoutePicks(e.ctx, b.org.ID, "cfg_1", 3))
	eq(t, "limit", len(list), 3)
	eq(t, "newest first", list[0].CreatedAt.Equal(at.Add(19*time.Second)), true)
	eq(t, "confidence", list[2].DifficultyConfidence, 0.75)
	eq(t, "every config", len(must(e.s.ListRoutePicks(e.ctx, b.org.ID, "", 50))), 21)
	eq(t, "another org", len(must(e.s.ListRoutePicks(e.ctx, "org_other", "", 50))), 0)

	sum := must(e.s.SummarizeRoutePicks(e.ctx, b.org.ID, "cfg_1", at, at.Add(time.Hour)))
	eq(t, "groups", reflect.DeepEqual(sum.Groups, []store.RoutePickGroup{{Reason: "labelled", Target: "small", Count: 18, LabelCostNanoUSD: 54},
		{Reason: "off_share", Target: "mid", Count: 2}}), true)
	// Delays 3 to 20 ms: the mean is 11 and the 18th of 18 is 20.
	eq(t, "asked", sum.Asked, int64(18))
	eq(t, "mean", sum.MeanLabelMillis, int64(11))
	eq(t, "p95", sum.P95LabelMillis, int64(20))
	eq(t, "empty range", must(e.s.SummarizeRoutePicks(e.ctx, b.org.ID, "cfg_1", at.Add(time.Hour), at.Add(2*time.Hour))).Asked, int64(0))

	eq(t, "pruned", must(e.s.PruneRequestTypes(e.ctx, at.Add(10*time.Second))), int64(11))
	eq(t, "left", len(must(e.s.ListRoutePicks(e.ctx, b.org.ID, "", 50))), 10)
}
