package security

import (
	"context"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/store"
)

const (
	kindWrongKeys  = "wrong_keys"
	wrongKeyFrom   = 100              // in an hour, before an address is reported
	maxAlerts      = 20               // per scan and org; the rest go with the next
	alertTimeout   = 10 * time.Second // the mail to a key's owner
	releaseTimeout = 5 * time.Second
)

// WrongKeySource is one address that sent wrong keys.
type WrongKeySource struct {
	Address string
	Count   int
}

func (w *Worker) wrongKeys(now time.Time) []finding {
	if w.o.WrongKeys == nil {
		return nil
	}
	var out []finding
	for _, s := range w.o.WrongKeys(wrongKeyFrom) {
		out = append(out, finding{kind: kindWrongKeys, severity: store.SeverityMedium, subjectType: "address", subjectID: s.Address,
			dedup:  kindWrongKeys + ":" + s.Address + ":" + now.Format(time.DateOnly),
			title:  fmt.Sprintf("%d requests with a wrong key from %s in an hour", s.Count, s.Address),
			detail: map[string]any{"address": s.Address, "requests": s.Count}, seen: now})
	}
	return out
}

// send hands each new finding of medium or high severity to the alert channels
// once. It is claimed in the store first, so replicas do not send it twice, and
// released when it could not be stored for sending. The channels' hub retries
// from there. With no channel for it, it stays unclaimed.
func (w *Worker) send(ctx context.Context, orgID string, now time.Time) error {
	if w.o.Alerts == nil {
		return nil
	}
	wanted, err := w.o.Alerts.Wants(ctx, orgID, "", alerts.KindSecurity)
	if err != nil || !wanted {
		return err
	}
	open, err := w.o.Store.ListSecurityFindings(ctx, orgID, store.FindingOpen, maxFindings)
	if err != nil {
		return err
	}
	sent := 0
	for _, f := range open {
		if !f.AlertedAt.IsZero() || f.Severity == store.SeverityLow || sent >= maxAlerts {
			continue
		}
		ok, err := w.o.Store.ClaimFindingAlert(ctx, orgID, f.ID, now)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		sent++
		w.publish(ctx, f)
	}
	return nil
}

func (w *Worker) publish(ctx context.Context, f store.SecurityFinding) {
	err := w.o.Alerts.Publish(ctx, alerts.FindingEvent(f))
	if err == nil {
		return
	}
	w.o.Logger.Warn("security finding not published", "finding_id", f.ID, "error", err)
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if err := w.o.Store.ReleaseFindingAlert(rctx, f.OrgID, f.ID); err != nil {
		w.o.Logger.Error("security finding alert not released; it will not be sent", "finding_id", f.ID, "error", err)
	}
}
