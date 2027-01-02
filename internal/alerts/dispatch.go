package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/store"
)

const (
	pollEvery  = 2 * time.Second
	sweepEvery = 30 * time.Second
	pruneEvery = time.Hour
	// lease is how long a claimed delivery is left to its claimer. It is well
	// over sendTimeout.
	lease = time.Minute
	// giveUp is how long after an event a delivery is still tried.
	giveUp    = 24 * time.Hour
	keepFor   = 90 * 24 * time.Hour
	batch     = 20
	recordFor = 5 * time.Second

	reasonRemoved = "the channel was removed"
	reasonPaused  = "the channel is paused"
)

// retryAfter are the waits after each failed try; the last one repeats.
var retryAfter = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// Start sends what is due, resolves problems no longer seen and prunes old
// history, until ctx ends or Stop. Call it once.
func (h *Hub) Start(ctx context.Context) {
	ctx, h.cancel = context.WithCancel(ctx)
	h.loop.Go(func() {
		t := time.NewTicker(pollEvery)
		defer t.Stop()
		var swept, pruned time.Time
		for {
			if err := h.dispatch(ctx); err != nil && ctx.Err() == nil {
				h.o.Logger.Warn("alerts not dispatched", "error", err)
			}
			if time.Since(swept) >= sweepEvery {
				swept = time.Now()
				if err := h.Sweep(ctx); err != nil && ctx.Err() == nil {
					h.o.Logger.Warn("alerts not resolved", "error", err)
				}
			}
			if time.Since(pruned) >= pruneEvery {
				pruned = time.Now()
				if err := h.o.Store.PruneAlerts(ctx, h.o.Now().Add(-keepFor)); err != nil && ctx.Err() == nil {
					h.o.Logger.Warn("old alerts not removed", "error", err)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-h.wake:
			}
		}
	})
}

// Stop ends the goroutines Start launched and waits for them.
func (h *Hub) Stop() {
	if h.cancel != nil {
		h.cancel()
		h.loop.Wait()
		h.sends.Wait()
	}
}

// Dispatch sends what is due now and waits for it.
func (h *Hub) Dispatch(ctx context.Context) error {
	err := h.dispatch(ctx)
	h.sends.Wait()
	return err
}

// dispatch starts a goroutine for each channel with something due that is not
// already being sent to, so a slow channel holds back only itself.
func (h *Hub) dispatch(ctx context.Context) error {
	ids, err := h.o.Store.DueAlertChannels(ctx, h.o.Now())
	if err != nil {
		return err
	}
	for _, id := range ids {
		h.mu.Lock()
		busy := h.busy[id]
		h.busy[id] = true
		h.mu.Unlock()
		if busy {
			continue
		}
		h.sends.Go(func() {
			defer func() {
				h.mu.Lock()
				delete(h.busy, id)
				h.mu.Unlock()
			}()
			if err := h.drain(ctx, id); err != nil && ctx.Err() == nil {
				h.o.Logger.Warn("alerts not sent", "channel_id", id, "error", err)
			}
		})
	}
	return nil
}

// drain sends a channel's due deliveries one by one. Each is claimed just
// before it is sent, so its lease covers only that send.
func (h *Hub) drain(ctx context.Context, channelID string) error {
	for {
		due, err := h.o.Store.DueAlertDeliveries(ctx, channelID, h.o.Now(), batch)
		if err != nil {
			return err
		}
		progressed := false
		for _, d := range due {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// A server channel this replica does not have is left to the others.
			if isServer(d.ChannelID) && h.server[d.ChannelID] == nil && h.o.Now().Sub(d.CreatedAt) < giveUp {
				continue
			}
			now := h.o.Now()
			ok, err := h.o.Store.ClaimAlertDelivery(ctx, d.ID, now, now.Add(lease))
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			progressed = true
			if err := h.deliver(ctx, d); err != nil {
				return err
			}
		}
		if !progressed {
			return nil
		}
	}
}

// deliver sends one claimed delivery and records what happened.
func (h *Hub) deliver(ctx context.Context, d store.AlertDelivery) error {
	event, err := h.o.Store.GetAlertEvent(ctx, d.EventID)
	if err != nil {
		return err
	}
	if d.Phase == store.AlertEnded {
		all, err := h.o.Store.ListAlertEventDeliveries(ctx, d.EventID)
		if err != nil {
			return err
		}
		for _, f := range all {
			// Nothing is over for a channel that never heard of it.
			if f.Phase == store.AlertFired && f.ChannelID == d.ChannelID && f.Status == store.DeliveryFailed {
				return h.o.Store.DeleteAlertDelivery(ctx, d.ID)
			}
		}
	}

	sctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	refused := ""
	var sendErr error
	switch {
	case isServer(d.ChannelID):
		s := h.server[d.ChannelID]
		if s == nil {
			refused = reasonRemoved
			break
		}
		a, err := serverAlert(event)
		if err != nil {
			return err
		}
		sendErr = s.Send(sctx, a)
	default:
		c, err := h.o.Store.GetAlertChannel(ctx, d.ChannelID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			refused = reasonRemoved
		case err != nil:
			return err
		case !c.Enabled:
			refused = reasonPaused
		default:
			sendErr = h.send(sctx, c, message(event, d))
		}
	}

	now := h.o.Now().UTC()
	switch {
	case refused != "":
		d.Status, d.Error = store.DeliveryFailed, refused
	case sendErr == nil:
		d.Status, d.Error, d.Attempts, d.SentAt = store.DeliverySent, "", d.Attempts+1, now
		h.o.Logger.Info("alert sent", "channel", d.ChannelName, "kind", event.Kind, "phase", d.Phase)
	case ctx.Err() != nil:
		// Cut off by a shutdown: not a try. Only the lease is dropped.
	default:
		d.Attempts++
		d.Error = reason(sendErr)
		d.NextAt = now.Add(retryAfter[min(d.Attempts, len(retryAfter))-1])
		if d.NextAt.Sub(d.CreatedAt) >= giveUp {
			d.Status = store.DeliveryFailed
		}
		h.o.Logger.Warn("alert not delivered", "channel", d.ChannelName, "kind", event.Kind, "phase", d.Phase,
			"attempts", d.Attempts, "error", d.Error)
	}
	// Also after a shutdown: what was sent must be recorded.
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), recordFor)
	defer rcancel()
	if err := h.o.Store.FinishAlertDelivery(rctx, d); err != nil {
		return fmt.Errorf("record alert delivery: %w", err)
	}
	return nil
}

// serverAlert is what a channel set on the server receives, as before the hub.
func serverAlert(e store.AlertEvent) (Alert, error) {
	if e.Kind == KindBudget {
		var a Alert
		if err := json.Unmarshal([]byte(e.Data), &a); err != nil {
			return a, fmt.Errorf("stored budget alert: %w", err)
		}
		return a, nil
	}
	return Alert{Text: e.Text, OrgID: e.OrgID, Name: e.Title, Data: json.RawMessage(e.Data)}, nil
}

// Sweep resolves the open problems that no producer has seen for a while. It
// resolves nothing until this process has run that long itself, so a restart
// does not end a problem before the producers had a chance to see it.
func (h *Hub) Sweep(ctx context.Context) error {
	open, err := h.o.Store.ListOpenAlertEvents(ctx)
	if err != nil {
		return err
	}
	now := h.o.Now()
	var errs []error
	for _, e := range open {
		limit := silence
		if e.Kind == KindModelWatch {
			limit = slowSilence
		}
		switch {
		case h.o.Active != nil && !h.o.Active(ctx, e.Kind):
			errs = append(errs, h.touch(ctx, e.OrgID, e.Dedup))
		case now.Sub(h.started) >= limit && now.Sub(e.SeenAt) >= limit:
			errs = append(errs, h.resolve(ctx, e, now.Add(-limit)))
		}
	}
	h.mu.Lock()
	for k, t := range h.seen {
		if now.Sub(t) >= seenEvery {
			delete(h.seen, k)
		}
	}
	h.mu.Unlock()
	return errors.Join(errs...)
}
