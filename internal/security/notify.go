package security

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/store"
)

const (
	kindWrongKeys  = "wrong_keys"
	wrongKeyFrom   = 100 // in an hour, before an address is reported
	maxAlerts      = 20  // per scan and org; the rest go with the next
	alertTimeout   = 10 * time.Second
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

// findingAlert is the webhook body of a finding.
type findingAlert struct {
	Type      string    `json:"type"` // "security_finding"
	Text      string    `json:"text"`
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Severity  string    `json:"severity"`
	OrgID     string    `json:"org_id"`
	Title     string    `json:"title"`
	FirstSeen time.Time `json:"first_seen"`
}

// send delivers each new finding of medium or high severity once. It is
// claimed in the store first, so replicas do not send it twice, and released
// when every channel failed.
func (w *Worker) send(ctx context.Context, orgID string, now time.Time) error {
	if len(w.o.Alerts) == 0 {
		return nil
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
		w.deliver(ctx, f)
	}
	return nil
}

func (w *Worker) deliver(ctx context.Context, f store.SecurityFinding) {
	// Names come from users: no line breaks in a message.
	title := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, f.Title)
	text := fmt.Sprintf("Security finding (%s): %s. See the Security page.", f.Severity, title)
	msg := alerts.Alert{Type: "security_finding", Name: "security finding", Text: text, OrgID: f.OrgID,
		Data: findingAlert{Type: "security_finding", Text: text, ID: f.ID, Kind: f.Kind, Severity: string(f.Severity),
			OrgID: f.OrgID, Title: title, FirstSeen: f.FirstSeen}}
	delivered := false
	for _, s := range w.o.Alerts {
		sctx, cancel := context.WithTimeout(ctx, alertTimeout)
		err := s.Send(sctx, msg)
		cancel()
		if err != nil {
			w.o.Logger.Warn("security finding not delivered", "channel", s.Name(), "finding_id", f.ID, "error", err)
			continue
		}
		delivered = true
	}
	if delivered {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if err := w.o.Store.ReleaseFindingAlert(rctx, f.OrgID, f.ID); err != nil {
		w.o.Logger.Error("security finding alert not released; it will not be sent", "finding_id", f.ID, "error", err)
	}
}
