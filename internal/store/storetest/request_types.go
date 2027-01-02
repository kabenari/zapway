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
