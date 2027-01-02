package storetest

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func alertStore(t *testing.T, e *env) {
	b := e.base()
	c := must(e.s.CreateAlertChannel(e.ctx, store.AlertChannel{OrgID: b.org.ID, Name: "ops", Type: "slack",
		Config: `{"host":"h"}`, Secret: "sealed", Kinds: []string{"budget"}, Enabled: true}))
	eq(t, "kinds", slices.Equal(c.Kinds, []string{"budget"}), true)
	eq(t, "no teams", len(c.TeamIDs), 0)
	c.Name, c.TeamIDs, c.Enabled = "Ops", []string{"team_1"}, false
	c = must(e.s.UpdateAlertChannel(e.ctx, c))
	got := must(e.s.GetAlertChannel(e.ctx, c.ID))
	eq(t, "name", got.Name, "Ops")
	eq(t, "teams", slices.Equal(got.TeamIDs, []string{"team_1"}), true)
	eq(t, "paused", got.Enabled, false)
	eq(t, "listed", len(must(e.s.ListAlertChannels(e.ctx))), 1)

	now := time.Now().UTC().Truncate(time.Millisecond)
	event := store.AlertEvent{OrgID: b.org.ID, Kind: "provider_down", Key: "k", Dedup: "k" + store.AlertOpenSuffix,
		Title: "t", Text: "x", Severity: "critical", Data: "{}", State: store.AlertOpen, CreatedAt: now, SeenAt: now}
	delivery := store.AlertDelivery{Phase: store.AlertFired, ChannelID: c.ID, ChannelName: "Ops", ChannelType: "slack", CreatedAt: now, NextAt: now}

	// Two replicas publishing at once make one event.
	var wg sync.WaitGroup
	made := make(chan bool, 8)
	for range 8 {
		wg.Go(func() {
			ok, err := e.s.PublishAlertEvent(e.ctx, event, []store.AlertDelivery{delivery, delivery})
			if err != nil {
				t.Error(err)
			}
			made <- ok
		})
	}
	wg.Wait()
	close(made)
	n := 0
	for ok := range made {
		if ok {
			n++
		}
	}
	eq(t, "one event", n, 1)
	open := must(e.s.ListOpenAlertEvents(e.ctx))
	eq(t, "open", len(open), 1)
	id := open[0].ID
	eq(t, "one delivery per channel", len(must(e.s.ListAlertEventDeliveries(e.ctx, id))), 1)

	// A lease keeps others off until it runs out.
	eq(t, "due channel", slices.Equal(must(e.s.DueAlertChannels(e.ctx, now)), []string{c.ID}), true)
	due := must(e.s.DueAlertDeliveries(e.ctx, c.ID, now, 10))
	var claims int
	var mu sync.Mutex
	for range 8 {
		wg.Go(func() {
			ok, err := e.s.ClaimAlertDelivery(e.ctx, due[0].ID, now, now.Add(time.Minute))
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				claims++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	eq(t, "one claim", claims, 1)
	eq(t, "leased", len(must(e.s.DueAlertDeliveries(e.ctx, c.ID, now, 10))), 0)
	eq(t, "lease ends", len(must(e.s.DueAlertDeliveries(e.ctx, c.ID, now.Add(time.Minute), 10))), 1)

	// Seen moves only when old enough, and resolving needs it unseen since.
	ok(e.s.TouchAlertEvent(e.ctx, b.org.ID, event.Dedup, now.Add(time.Hour), now.Add(-time.Second)))
	eq(t, "too fresh to touch", must(e.s.GetAlertEvent(e.ctx, id)).SeenAt.Equal(now), true)
	ok(e.s.TouchAlertEvent(e.ctx, b.org.ID, event.Dedup, now.Add(time.Second), now))
	eq(t, "touched", must(e.s.GetAlertEvent(e.ctx, id)).SeenAt.Equal(now.Add(time.Second)), true)
	ended := delivery
	ended.Phase = store.AlertEnded
	eq(t, "seen since", must(e.s.ResolveAlertEvent(e.ctx, id, now, now, []store.AlertDelivery{ended})), false)
	eq(t, "resolved", must(e.s.ResolveAlertEvent(e.ctx, id, now, now.Add(time.Hour), []store.AlertDelivery{ended})), true)
	eq(t, "once only", must(e.s.ResolveAlertEvent(e.ctx, id, now, now.Add(time.Hour), []store.AlertDelivery{ended})), false)
	eq(t, "it can open again", must(e.s.PublishAlertEvent(e.ctx, event, nil)), true)

	// The resolved message waits for the first one.
	later := now.Add(time.Hour)
	d := must(e.s.DueAlertDeliveries(e.ctx, c.ID, later, 10))
	eq(t, "only fired is due", len(d), 1)
	d[0].Status, d[0].Attempts, d[0].SentAt = store.DeliverySent, 1, later
	ok(e.s.FinishAlertDelivery(e.ctx, d[0]))
	d = must(e.s.DueAlertDeliveries(e.ctx, c.ID, later, 10))
	eq(t, "then resolved", len(d) == 1 && d[0].Phase == store.AlertEnded, true)
	d[0].Status, d[0].Error = store.DeliveryFailed, "timed out"
	ok(e.s.FinishAlertDelivery(e.ctx, d[0]))

	all := must(e.s.ListAlertHistory(e.ctx, store.AlertFilter{OrgID: b.org.ID}))
	eq(t, "history", len(all), 2)
	eq(t, "kind", all[0].Kind, "provider_down")
	eq(t, "by status", len(must(e.s.ListAlertHistory(e.ctx, store.AlertFilter{OrgID: b.org.ID, Status: store.DeliveryFailed}))), 1)
	eq(t, "by channel", len(must(e.s.ListAlertHistory(e.ctx, store.AlertFilter{OrgID: b.org.ID, ChannelID: "none"}))), 0)
	eq(t, "next page", len(must(e.s.ListAlertHistory(e.ctx, store.AlertFilter{OrgID: b.org.ID,
		BeforeTime: all[0].CreatedAt, BeforeID: all[0].ID}))), 1)
	eq(t, "other org", len(must(e.s.ListAlertHistory(e.ctx, store.AlertFilter{OrgID: "org_x"}))), 0)

	// A deleted channel leaves its history.
	ok(e.s.DeleteAlertChannel(e.ctx, c.ID))
	wantErr(t, e.s.DeleteAlertChannel(e.ctx, c.ID), store.ErrNotFound)
	eq(t, "history kept", len(must(e.s.ListAlertHistory(e.ctx, store.AlertFilter{OrgID: b.org.ID}))), 2)

	// Pruning never removes an open event.
	ok(e.s.PruneAlerts(e.ctx, now.Add(100*24*time.Hour)))
	eq(t, "ended pruned", len(must(e.s.ListAlertHistory(e.ctx, store.AlertFilter{OrgID: b.org.ID}))), 0)
	eq(t, "open kept", len(must(e.s.ListOpenAlertEvents(e.ctx))), 1)
}
