// Package alerts tells the operator when a budget reaches 50%, 80% or 100% of
// its limit, once per threshold per period (WI-38).
//
// It runs beside the request path, never in it: one goroutine reads the budget
// rows the admission flusher writes, records each alert in the store before
// sending it, and sends to the configured webhook, Slack and email channels.
// A message holds names, ids and amounts, never a credential or a key.
package alerts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/store"
)

const (
	defaultInterval = 10 * time.Second
	sendTimeout     = 10 * time.Second
	releaseTimeout  = 5 * time.Second
	// endedGrace is how long after its end a period can still raise an alert, so
	// a crossing just before a reset is not lost and old spend is not reported.
	endedGrace = time.Minute
	// nearLimit is the spend, in percent, from which a budget that refuses
	// requests counts as used up. Below it the refusal is about one large
	// request, not about the budget.
	nearLimit = 80
)

var thresholds = [...]int{50, 80, 100}

// Alert is one budget reaching a threshold. It is the webhook's JSON body.
type Alert struct {
	Type      string  `json:"type"` // "budget_alert"
	Text      string  `json:"text"`
	Threshold int     `json:"threshold"`
	Scope     string  `json:"scope"`
	ScopeID   string  `json:"scope_id"`
	Name      string  `json:"name"`
	OrgID     string  `json:"org_id"`
	Provider  string  `json:"provider,omitempty"` // shared budgets limited to one
	Period    string  `json:"period"`
	LimitUSD  float64 `json:"limit_usd"`
	SpentUSD  float64 `json:"spent_usd"`
	// Refusing means the budget turned a request away before spend reached the
	// limit, as strict enforcement does.
	Refusing bool       `json:"refusing,omitempty"`
	ResetAt  *time.Time `json:"reset_at,omitempty"`
	// Data, when set, makes this a message that is not about a budget: it is
	// sent as the webhook body in place of the fields above, with Name as the
	// email subject and Text as its body.
	Data any `json:"-"`
}

// Sender delivers alerts to one channel. Its errors never contain the
// channel's URL or password.
type Sender interface {
	Name() string
	Send(ctx context.Context, a Alert) error
}

// Store is what the alerter reads and records.
type Store interface {
	store.BudgetAlerts
	ListBudgets(ctx context.Context) ([]store.Budget, error)
	GetOrg(ctx context.Context, id string) (store.Org, error)
	GetTeam(ctx context.Context, id string) (store.Team, error)
	GetVirtualKey(ctx context.Context, id string) (store.VirtualKey, error)
	GetServiceAccount(ctx context.Context, id string) (store.ServiceAccount, error)
	GetSharedBudget(ctx context.Context, id string) (store.SharedBudget, error)
	GetProvider(ctx context.Context, id string) (store.Provider, error)
}

// Refusals reports the budgets that turned requests away; *policy.Admitter
// implements it.
type Refusals interface{ Refused() []policy.BudgetRef }

// Options configure New. Store and Senders are required.
type Options struct {
	Store    Store
	Senders  []Sender
	Refusals Refusals         // nil: only recorded spend raises alerts
	Interval time.Duration    // default 10s
	Now      func() time.Time // default time.Now
	Logger   *slog.Logger     // default discard
}

// Alerter scans budgets and sends what is new.
type Alerter struct {
	o Options

	mu sync.Mutex // serialises Scan
	// done remembers alerts known to be recorded, so an exceeded budget does not
	// cost a store write on every scan.
	done map[store.BudgetAlert]bool

	cancel  context.CancelFunc
	stopped chan struct{}
}

// New returns an Alerter. It starts nothing.
func New(o Options) *Alerter {
	if o.Interval <= 0 {
		o.Interval = defaultInterval
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Alerter{o: o, done: map[store.BudgetAlert]bool{}}
}

// Start scans now and then every interval, until ctx ends or Stop. Call it once.
func (al *Alerter) Start(ctx context.Context) {
	ctx, al.cancel = context.WithCancel(ctx)
	al.stopped = make(chan struct{})
	go func() {
		defer close(al.stopped)
		t := time.NewTicker(al.o.Interval)
		defer t.Stop()
		for {
			if err := al.Scan(ctx); err != nil && ctx.Err() == nil {
				al.o.Logger.Warn("budget alert scan failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Stop ends the goroutine Start launched and waits for it.
func (al *Alerter) Stop() {
	if al.cancel != nil {
		al.cancel()
		<-al.stopped
	}
}

type budgetRef struct {
	scope  store.ScopeType
	id     string
	period store.Period
}

// Scan sends the alerts that are due. One failing budget does not hide the
// others; the joined errors are returned.
func (al *Alerter) Scan(ctx context.Context) error {
	al.mu.Lock()
	defer al.mu.Unlock()
	budgets, err := al.o.Store.ListBudgets(ctx)
	if err != nil {
		return fmt.Errorf("list budgets: %w", err)
	}
	refused := map[budgetRef]time.Time{}
	if al.o.Refusals != nil {
		for _, r := range al.o.Refusals.Refused() {
			refused[budgetRef{r.Scope, r.ID, r.Period}] = r.ResetAt
		}
	}
	now := al.o.Now()
	var errs []error
	for _, b := range budgets {
		if ctx.Err() != nil {
			break
		}
		if b.LimitNanoUSD <= 0 || (!b.ResetAt.IsZero() && now.Sub(b.ResetAt) > endedGrace) {
			continue
		}
		at, ok := refused[budgetRef{b.ScopeType, b.ScopeID, b.Period}]
		refusing := ok && at.Equal(b.ResetAt) &&
			reached(b.SpentNanoUSD, b.LimitNanoUSD, nearLimit) && !reached(b.SpentNanoUSD, b.LimitNanoUSD, 100)
		var due []store.BudgetAlert
		for _, th := range thresholds {
			if !reached(b.SpentNanoUSD, b.LimitNanoUSD, th) && (th != 100 || !refusing) {
				continue
			}
			key := store.BudgetAlert{ScopeType: b.ScopeType, ScopeID: b.ScopeID, Period: b.Period, ResetAt: b.ResetAt.UTC(), Threshold: th}
			if !al.done[key] {
				due = append(due, key)
			}
		}
		if len(due) == 0 {
			continue
		}
		if err := al.fire(ctx, b, due, refusing); err != nil {
			errs = append(errs, fmt.Errorf("%s %s %s budget: %w", b.ScopeType, b.ScopeID, b.Period, err))
		}
	}
	return errors.Join(errs...)
}

// reached reports whether spent is at least pct percent of limit, without
// overflowing.
func reached(spent, limit int64, pct int) bool {
	p := int64(pct)
	return spent >= limit/100*p+(limit%100*p+99)/100
}

// fire claims the due thresholds and sends one alert naming the highest one
// this process claimed. With every channel down the claims are released, so the
// next scan tries again.
func (al *Alerter) fire(ctx context.Context, b store.Budget, due []store.BudgetAlert, refusing bool) error {
	a, err := al.describe(ctx, b)
	if errors.Is(err, store.ErrNotFound) {
		return nil // deleted since the rows were read
	}
	if err != nil {
		return err
	}
	var claimed []store.BudgetAlert
	for _, key := range due {
		ok, err := al.o.Store.ClaimBudgetAlert(ctx, key)
		if err != nil {
			al.release(ctx, claimed)
			return fmt.Errorf("claim: %w", err)
		}
		if ok {
			claimed = append(claimed, key)
		} else {
			al.done[key] = true
		}
	}
	if len(claimed) == 0 {
		return nil
	}
	a.Threshold = claimed[len(claimed)-1].Threshold
	a.Refusing = refusing && a.Threshold == 100
	a.Text = text(a)

	sent := false
	for _, s := range al.o.Senders {
		sctx, cancel := context.WithTimeout(ctx, sendTimeout)
		err := s.Send(sctx, a)
		cancel()
		if err != nil {
			al.o.Logger.Warn("budget alert not delivered", "channel", s.Name(), "scope", a.Scope, "scope_id", a.ScopeID,
				"period", a.Period, "threshold", a.Threshold, "error", err)
			continue
		}
		sent = true
		al.o.Logger.Info("budget alert sent", "channel", s.Name(), "scope", a.Scope, "scope_id", a.ScopeID,
			"period", a.Period, "threshold", a.Threshold)
	}
	if !sent {
		al.release(ctx, claimed)
		return nil
	}
	for _, key := range claimed {
		al.done[key] = true
	}
	return nil
}

func (al *Alerter) release(ctx context.Context, keys []store.BudgetAlert) {
	// Also after a shutdown: a claim that was never sent must not stay.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	for _, key := range keys {
		if err := al.o.Store.ReleaseBudgetAlert(ctx, key); err != nil {
			al.o.Logger.Error("budget alert claim not released; it will not be sent", "scope_id", key.ScopeID,
				"period", key.Period, "threshold", key.Threshold, "error", err)
		}
	}
}

// describe fills an alert with the budget's figures and its owner's name.
func (al *Alerter) describe(ctx context.Context, b store.Budget) (Alert, error) {
	a := Alert{
		Type: "budget_alert", Scope: string(b.ScopeType), ScopeID: b.ScopeID, Period: string(b.Period),
		LimitUSD: float64(b.LimitNanoUSD) / 1e9, SpentUSD: float64(b.SpentNanoUSD) / 1e9,
	}
	if !b.ResetAt.IsZero() {
		t := b.ResetAt.UTC()
		a.ResetAt = &t
	}
	st := al.o.Store
	var err error
	switch b.ScopeType {
	case store.ScopeOrg:
		var o store.Org
		o, err = st.GetOrg(ctx, b.ScopeID)
		a.Name, a.OrgID = o.Name, o.ID
	case store.ScopeTeam:
		var t store.Team
		t, err = st.GetTeam(ctx, b.ScopeID)
		a.Name, a.OrgID = t.Name, t.OrgID
	case store.ScopeKey:
		var k store.VirtualKey
		k, err = st.GetVirtualKey(ctx, b.ScopeID)
		a.Name, a.OrgID = k.Name, k.OrgID
	case store.ScopeServiceAccount:
		var s store.ServiceAccount
		s, err = st.GetServiceAccount(ctx, b.ScopeID)
		a.Name, a.OrgID = s.Name, s.OrgID
	case store.ScopeShared:
		var s store.SharedBudget
		s, err = st.GetSharedBudget(ctx, b.ScopeID)
		a.Name, a.OrgID = s.Name, s.OrgID
		if err == nil && s.ProviderID != nil {
			var p store.Provider
			p, err = st.GetProvider(ctx, *s.ProviderID)
			a.Provider = p.Slug
		}
	default:
		err = store.ErrNotFound
	}
	return a, err
}

// text is the one-line form of an alert.
func text(a Alert) string {
	usd := func(v float64) string { return "$" + strconv.FormatFloat(v, 'f', -1, 64) }
	scope := a.Scope
	switch store.ScopeType(a.Scope) {
	case store.ScopeOrg:
		scope = "organisation"
	case store.ScopeServiceAccount:
		scope = "service account"
	}
	s := fmt.Sprintf("Budget alert: the %s budget of %s %q", a.Period, scope, clean(a.Name))
	if store.ScopeType(a.Scope) == store.ScopeShared {
		s = fmt.Sprintf("Budget alert: the %s limit of shared budget %q", a.Period, clean(a.Name))
	}
	if a.Provider != "" {
		s += " (provider " + a.Provider + ")"
	}
	s += fmt.Sprintf(" reached %d%%", a.Threshold)
	if a.Refusing {
		s += " and is refusing requests"
	}
	s += fmt.Sprintf(": %s spent of %s", usd(a.SpentUSD), usd(a.LimitUSD))
	if a.ResetAt != nil {
		s += ", resets " + a.ResetAt.Format("2006-01-02 15:04 UTC")
	}
	return s + "."
}
