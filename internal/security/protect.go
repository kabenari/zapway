package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// Auto-protect (WI-82) pauses a key whose use looks stolen. The rule is fixed:
// far above the key's own normal, together with a model or a caller network it
// has not had.
const (
	protectEvery = time.Minute

	protectFactor = 5
	protectCost   = 5 * nanoPerUSD
	protectCount  = 500
	// settled is how long a key must have had a known network before a new one
	// means anything.
	settled = day
	// ResumeQuiet is how long a resumed key is not judged again.
	ResumeQuiet = day
	// addressKeep is how long an unused caller network is remembered.
	addressKeep = 60 * day

	kindKeyPaused  = "key_paused"
	kindWouldPause = "key_would_pause"
)

// verdict is why a key looks stolen.
type verdict struct {
	reason string
	detail map[string]any
}

// looksStolen judges one key in this clock hour and the one before. nil means
// it does not, or the key has no normal to compare with.
func looksStolen(k store.VirtualKey, s series, addresses []store.KeyAddress, now time.Time) *verdict {
	if len(s) == 0 {
		return nil
	}
	times := slices.Sorted(maps.Keys(s))
	current := now.Truncate(time.Hour)
	// One baseline for both hours, ending before either, so the first hour of
	// an attack does not raise the normal the second is held to.
	b := baselineOf(s, times, current.Add(-time.Hour))
	if b.hours < learnHours {
		return nil
	}
	costLimit, countLimit := max(protectFactor*b.p95Cost, protectCost), max(protectFactor*b.p95Count, protectCount)
	for _, at := range []time.Time{current.Add(-time.Hour), current} {
		h := s[at.Unix()]
		if h == nil || at.Sub(k.CreatedAt) < learnAge || (h.cost <= costLimit && h.requests <= countLimit) {
			continue
		}
		var new []string
		for m := range h.models {
			if !b.models[m] {
				new = append(new, "a model it had not used ("+m.provider+"/"+m.model+")")
			}
		}
		slices.Sort(new)
		// A new network counts only for a key whose networks are known.
		known := slices.ContainsFunc(addresses, func(a store.KeyAddress) bool { return a.FirstSeen.Before(at.Add(-settled)) })
		for _, a := range addresses {
			if known && !a.FirstSeen.Before(at) && a.FirstSeen.Before(at.Add(time.Hour)) {
				new = append(new, "a network it had not called from ("+a.Address+")")
			}
		}
		if len(new) == 0 {
			continue
		}
		amount := fmt.Sprintf("%d requests in one hour (normal up to %d)", h.requests, b.p95Count)
		if h.cost > costLimit {
			amount = fmt.Sprintf("$%.2f spent in one hour (normal up to $%.2f)", usd(h.cost), usd(b.p95Cost))
		}
		return &verdict{reason: amount + ", together with " + strings.Join(new, " and "),
			detail: map[string]any{"key_id": k.ID, "key_name": k.Name, "hour": at.Format(time.RFC3339), "requests": h.requests,
				"cost_usd": usd(h.cost), "normal_requests": b.p95Count, "normal_cost_usd": usd(b.p95Cost), "new": new}}
	}
	return nil
}

func (w *Worker) protectMode(ctx context.Context) (string, error) {
	v, err := w.o.Store.GetSetting(ctx, store.SettingProtectMode)
	if errors.Is(err, store.ErrNotFound) {
		return store.ProtectOff, nil
	}
	return v, err
}

// Protect runs auto-protect once: it stores the caller networks noted and,
// unless the mode is off, judges every key.
func (w *Worker) Protect(ctx context.Context) error {
	w.protecting.Lock()
	defer w.protecting.Unlock()
	var noted []store.KeyAddress
	if w.o.Addresses != nil {
		noted = w.o.Addresses()
	}
	mode, err := w.protectMode(ctx)
	if err != nil || (mode != store.ProtectOn && mode != store.ProtectRecord) {
		return err
	}
	now := w.o.Now().UTC()
	if err := w.o.Store.SaveKeyAddresses(ctx, noted); err != nil {
		return err
	}
	if err := w.o.Store.PruneKeyAddresses(ctx, now.Add(-addressKeep)); err != nil {
		return err
	}
	rows, err := w.o.Store.ListHourlyUsage(ctx, now.Add(-baselineSpan-2*time.Hour), now.Add(time.Hour))
	if err != nil {
		return err
	}
	usage := bySeries(rows)
	all, err := w.o.Store.ListKeyAddresses(ctx)
	if err != nil {
		return err
	}
	addresses := map[string][]store.KeyAddress{}
	for _, a := range all {
		addresses[a.KeyID] = append(addresses[a.KeyID], a)
	}
	states, err := w.o.Store.ListKeyProtections(ctx)
	if err != nil {
		return err
	}
	skip := map[string]bool{}
	for _, p := range states {
		skip[p.KeyID] = p.Exempt || !p.PausedAt.IsZero() || now.Before(p.QuietUntil)
	}
	orgs, err := w.o.Store.ListOrgs(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, org := range orgs {
		keys, err := w.o.Store.ListVirtualKeys(ctx, org.ID)
		if err != nil {
			return err
		}
		acted := false
		for _, k := range keys {
			if k.Disabled || skip[k.ID] {
				continue
			}
			v := looksStolen(k, usage[k.ID], addresses[k.ID], now)
			if v == nil {
				continue
			}
			did, err := w.act(ctx, mode, k, *v, now)
			if err != nil {
				errs = append(errs, fmt.Errorf("key %s: %w", k.ID, err))
			}
			acted = acted || did
		}
		if acted {
			// Do not wait for the next scan to tell the admins.
			if err := w.send(ctx, org.ID, now); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// act pauses the key, or records that it would have.
func (w *Worker) act(ctx context.Context, mode string, k store.VirtualKey, v verdict, now time.Time) (bool, error) {
	kind, severity, title, action := kindKeyPaused, store.SeverityHigh, "paused", "key.auto_paused"
	var did bool
	var err error
	if mode == store.ProtectOn {
		did, err = w.o.Store.PauseKey(ctx, k.ID, v.reason, now)
	} else {
		kind, severity, title, action = kindWouldPause, store.SeverityLow, "would have been paused", "key.auto_pause_recorded"
		did, err = w.o.Store.RecordWouldPause(ctx, k.ID, v.reason, now)
	}
	if err != nil || !did {
		return false, err
	}
	w.o.Logger.Warn("auto-protect", "action", action, "key_id", k.ID)
	detail, err := json.Marshal(v.detail)
	if err != nil {
		return true, err
	}
	_, auditErr := w.o.Store.AppendAuditEvent(ctx, store.AuditEvent{OrgID: k.OrgID, TS: now, ActorType: "system",
		Action: action, ResourceType: "key", ResourceID: k.ID})
	findingErr := w.o.Store.SaveSecurityFinding(ctx, store.SecurityFinding{OrgID: k.OrgID,
		DedupKey: fmt.Sprintf("%s:%s:%d", kind, k.ID, now.Unix()), Kind: kind, Severity: severity,
		SubjectType: "key", SubjectID: k.ID, Title: fmt.Sprintf("Key %q %s: %s", k.Name, title, v.reason),
		Detail: detail, FirstSeen: now, LastSeen: now})
	if mode == store.ProtectOn {
		w.tellOwner(ctx, k, v.reason)
	}
	return true, errors.Join(auditErr, findingErr)
}

// tellOwner mails the user who owns the key, when SMTP is set up. A service
// account has no address.
func (w *Worker) tellOwner(ctx context.Context, k store.VirtualKey, reason string) {
	if w.o.Mailer == nil || k.UserID == nil {
		return
	}
	u, err := w.o.Store.GetUser(ctx, *k.UserID)
	if err != nil || u.Disabled {
		return
	}
	to, err := mail.ParseAddress(u.Email)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, alertTimeout)
	defer cancel()
	body := "Your zapway API key " + fmt.Sprintf("%q", k.Name) + " was paused because its use looked stolen:\r\n" +
		reason + ".\r\n\r\nRequests with it are refused until an administrator resumes it. If this was not you, ask for a new key."
	if err := w.o.Mailer.SendMail(ctx, to, "zapway: your API key was paused", body); err != nil {
		w.o.Logger.Warn("key owner not told", "key_id", k.ID, "error", err)
	}
}
